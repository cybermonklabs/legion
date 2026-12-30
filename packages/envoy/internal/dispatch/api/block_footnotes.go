package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type blockTreeSource struct {
	labels []string
	piece  bool
}

func registerBlockTree(trees *displayTreeReader, mode pmdoc.DisplayMode, field *displaymodel.DisplayTree, markdown string, source blockTreeSource) {
	if trees == nil || markdown == "" {
		return
	}
	if source.piece {
		markdown = pmdoc.PieceMarkdown(markdown)
	}
	if len(source.labels) == 0 {
		trees.textIn(mode, field, markdown)
		return
	}
	trees.project(mode, field, pmdoc.WithStandInDefinitions(markdown, source.labels), func(schema pmdoc.Schema, tree json.RawMessage) json.RawMessage {
		if shown, ok := withoutStandInDefinitions(tree, len(source.labels)); ok {
			return shown
		}
		return builtDisplayTreeUnder(schema, pmdoc.TextSum(markdown), markdown, mode)
	})
}

func boundedBlockTreeUnder(ctx context.Context, mode pmdoc.DisplayMode, markdown string, source blockTreeSource, allowance int) (json.RawMessage, bool) {
	if source.piece {
		markdown = pmdoc.PieceMarkdown(markdown)
	}
	if len(source.labels) == 0 {
		return boundedIssueTreeText(ctx, markdown, mode, allowance)
	}
	parsed := pmdoc.ReadForDisplay(pmdoc.WithStandInDefinitions(markdown, source.labels), mode)
	kept := len(parsed.Children) - len(source.labels)
	if kept > 0 {
		definitions := true
		for _, child := range parsed.Children[kept:] {
			if child.Type != "footnote_definition" {
				definitions = false
				break
			}
		}
		if definitions {
			parsed.Children = parsed.Children[:kept]
			return parsed.DisplayJSONBounded(allowance)
		}
	}
	return boundedIssueTreeText(ctx, markdown, mode, allowance)
}

func withoutStandInDefinitions(tree json.RawMessage, count int) (json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(tree))
	if opening, err := decoder.Token(); err != nil || opening != json.Delim('{') {
		return nil, false
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, false
		}
		if key != "content" {
			if err := decoder.Decode(new(json.RawMessage)); err != nil {
				return nil, false
			}
			continue
		}
		if opening, err := decoder.Token(); err != nil || opening != json.Delim('[') {
			return nil, false
		}
		var ends []int64
		definitions := 0
		for decoder.More() {
			var child struct {
				Type string `json:"type"`
			}
			if err := decoder.Decode(&child); err != nil {
				return nil, false
			}
			ends = append(ends, decoder.InputOffset())
			if child.Type == "footnote_definition" {
				definitions++
			} else {
				definitions = 0
			}
		}
		if closing, err := decoder.Token(); err != nil || closing != json.Delim(']') {
			return nil, false
		}
		kept := len(ends) - count
		if definitions < count || kept < 1 {
			return nil, false
		}
		cut, closing := ends[kept-1], decoder.InputOffset()-1
		return slices.Concat(tree[:cut], tree[closing:]), true
	}
	return nil, false
}

const footnoteDocumentsMax = 16

type footnoteDocuments struct {
	read, unread, ambiguousUnread, unplacedUnread int
}

func (d *footnoteDocuments) warnUnread(route string) {
	if d.unread == 0 {
		return
	}
	slog.Warn("dispatch: leave the footnote definitions and nested blocks of documents past one request's bound unread for their blocks' trees",
		"read", route, "unread_documents", d.unread, "ambiguous_unread", d.ambiguousUnread, "unplaced_unread", d.unplacedUnread,
		"footnote_documents_max", footnoteDocumentsMax)
}

func calledFootnotes[K comparable](ctx context.Context, s *server, keys []K, texts map[K]drawnText, version int, budget *footnoteDocuments) (called map[K]blockTreeSource, placed map[K]string, err error) {
	var order []string
	calling := map[string]map[K]drawnText{}
	ranged := map[string][]K{}
	for _, key := range keys {
		text := texts[key]
		calls, parsed := strings.Contains(text.text, "[^"), text.ambiguous || text.unplaced
		if !calls && !parsed {
			continue
		}
		artifactID := text.block.ArtifactID
		if _, taken := calling[artifactID]; !taken {
			order = append(order, artifactID)
			calling[artifactID] = map[K]drawnText{}
		}
		calling[artifactID][key] = text
		if parsed {
			ranged[artifactID] = append(ranged[artifactID], key)
		}
	}
	if len(order) == 0 {
		return nil, nil, nil
	}
	called, placed = map[K]blockTreeSource{}, map[K]string{}
	for _, artifactID := range order {
		if budget.read == footnoteDocumentsMax {
			budget.unread++
			for _, key := range ranged[artifactID] {
				if texts[key].unplaced {
					budget.unplacedUnread++
				} else {
					budget.ambiguousUnread++
				}
			}
			continue
		}
		budget.read++
		stored, err := s.documentVersionAt(ctx, artifactID, version)
		if errors.Is(err, docs.ErrSchemaChangedDuringRead) {
			return nil, nil, err
		}
		if err != nil {
			slog.Warn("dispatch: read a document's footnote definitions and nested blocks for its blocks' trees", "artifact", artifactID, "error", docs.LoggedError(err))
			continue
		}
		if err := stored.Admit(); err != nil {
			slog.Warn("dispatch: parse a document's footnote definitions for its blocks' trees", "artifact", artifactID, "error", docs.LoggedError(err))
			continue
		}
		parse, err := footnoteParseOf(ctx, stored.Text, artifactID, version != 0 || len(ranged[artifactID]) > 0)
		if err != nil {
			return nil, nil, err
		}
		sources, prefixes := footnoteContext(parse, stored.Text, calling[artifactID])
		for key, source := range sources {
			if strings.Contains(texts[key].text, "[^") {
				called[key] = source
			}
		}
		maps.Copy(placed, prefixes)
	}
	return called, placed, nil
}

func (s *server) documentVersionAt(ctx context.Context, artifactID string, version int) (versions.Stored, error) {
	if version == 0 {
		return s.deps.Docs.TextWithSchemaVersion(ctx, artifactID)
	}
	return documentVersionIn(ctx, s.deps.Store.Pool, artifactID, version)
}

func documentVersionIn(ctx context.Context, query store.Queryer, artifactID string, version int) (versions.Stored, error) {
	stored, err := versions.Text(ctx, query, artifactID, version)
	if errors.Is(err, pgx.ErrNoRows) {
		return versions.Stored{}, fmt.Errorf("the document holds no version %d", version)
	}
	if err != nil {
		return versions.Stored{}, fmt.Errorf("read version %d: %w", version, err)
	}
	if stored.File {
		return versions.Stored{}, fmt.Errorf("version %d of the document stores no Markdown", version)
	}
	return stored, nil
}

func documentFootnoteContext[K comparable](ctx context.Context, stored versions.Stored, texts map[K]drawnText, ranged bool) (map[K]blockTreeSource, map[K]string, error) {
	if err := stored.Admit(); err != nil {
		return nil, nil, err
	}
	parse, err := readFootnoteParse(ctx, stored.Text, ranged, true)
	if err != nil {
		return nil, nil, err
	}
	called, placed := footnoteContext(parse, stored.Text, texts)
	return called, placed, nil
}

func footnoteContext[K comparable](parse footnoteParse, markdown string, texts map[K]drawnText) (map[K]blockTreeSource, map[K]string) {
	called := footnotesCalledIn(parse, texts)
	var placed map[K]string
	for key, text := range texts {
		if !text.ambiguous && !text.unplaced {
			continue
		}
		if prefix, found := rangedPrefix(markdown, parse.Nested, text.text); found {
			if placed == nil {
				placed = make(map[K]string)
			}
			placed[key] = prefix
		}
	}
	return called, placed
}

type drawnText struct {
	block               refs.DocumentBlock
	text                string
	ambiguous, unplaced bool
}

func footnotesCalledIn[K comparable](parse footnoteParse, texts map[K]drawnText) map[K]blockTreeSource {
	if !parse.Read {
		return nil
	}
	called := make(map[K]blockTreeSource, len(texts))
	var (
		defined pmdoc.FootnoteLabelKeys
		keyed   bool
	)
	for key, text := range texts {
		labels, held := parse.Called[text.block.BlockID]
		if !held {
			if !keyed {
				defined, keyed = pmdoc.KeyFootnoteLabels(parse.Defined), true
			}
			labels = defined.Written(text.text)
		}
		if len(labels) > 0 {
			called[key] = blockTreeSource{labels: labels}
		}
	}
	return called
}

type footnoteParse struct {
	Read    bool                `json:"read"`
	Called  map[string][]string `json:"called,omitempty"`
	Defined []string            `json:"defined,omitempty"`
	Nested  [][2]int            `json:"nested,omitempty"`
}

func footnoteParseOf(ctx context.Context, markdown, artifactID string, ranged bool) (footnoteParse, error) {
	parse, err := readFootnoteParse(ctx, markdown, ranged, false)
	if errors.Is(err, docs.ErrSchemaChangedDuringRead) {
		return footnoteParse{}, err
	}
	if err != nil {
		slog.Warn("dispatch: parse a document's footnote definitions for its blocks' trees", "artifact", artifactID, "error", docs.LoggedError(err))
	}
	return parse, nil
}

func readFootnoteParse(ctx context.Context, markdown string, ranged, strict bool) (footnoteParse, error) {
	type parsedFootnotes struct {
		parse footnoteParse
		err   error
	}
	made, _, err := underDisplaySchema(ctx, func(ctx context.Context, schema pmdoc.Schema) (parsedFootnotes, error) {
		parse, err := readFootnoteParseUnder(ctx, markdown, ranged, strict, schema)
		return parsedFootnotes{parse: parse, err: err}, nil
	})
	if errors.Is(err, pmdoc.ErrSchemaChangedTwice) {
		return footnoteParse{}, docs.ErrSchemaChangedDuringRead
	}
	if err != nil {
		return footnoteParse{}, err
	}
	return made.parse, made.err
}

func readFootnoteParseUnder(ctx context.Context, markdown string, ranged, strict bool, schema pmdoc.Schema) (footnoteParse, error) {
	if pmdoc.ServedSchema() != schema {
		return footnoteParse{}, docs.ErrSchemaChangedDuringRead
	}
	sum := pmdoc.TextSum(markdown)
	held, ok := footnoteParses.Get(footnoteParseKey{sum: sum, schema: schema, ranged: true})
	if !ok && !ranged {
		held, ok = footnoteParses.Get(footnoteParseKey{sum: sum, schema: schema})
	}
	if ok {
		var parse footnoteParse
		if err := json.Unmarshal(held, &parse); err != nil {
			return footnoteParse{}, err
		}
		if parse.Read || !strict {
			return parse, nil
		}
	}
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		if !strict && pmdoc.ServedSchema() == schema {
			encoded, _ := json.Marshal(footnoteParse{})
			key := footnoteParseKey{sum: sum, schema: schema, ranged: true}
			keepDisplayAnswer(ctx, func() {
				if pmdoc.ServedSchema() == schema {
					footnoteParses.PutSize(key, encoded, int64(len(encoded))+footnoteParseEntryBytes)
				}
			})
		}
		return footnoteParse{}, err
	}
	parse := footnoteParse{Read: true, Called: map[string][]string{}, Defined: pmdoc.FootnoteDefinitionLabels(tree)}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !pmdoc.IsTypedBlock(node.Type) {
			return true
		}
		id := node.ID()
		if _, found := parse.Called[id]; id != "" && !found {
			parse.Called[id] = pmdoc.CalledFootnoteLabels(node)
		}
		return true
	})
	if ranged {
		parse.Nested = nestedBlocks(markdown, tree)
	}
	if pmdoc.ServedSchema() == schema {
		encoded, _ := json.Marshal(parse)
		key := footnoteParseKey{sum: sum, schema: schema, ranged: ranged}
		keepDisplayAnswer(ctx, func() {
			if pmdoc.ServedSchema() == schema {
				footnoteParses.PutSize(key, encoded, int64(len(encoded))+footnoteParseEntryBytes)
			}
		})
	}
	return parse, nil
}

func nestedBlocks(markdown string, tree *pmdoc.Node) [][2]int {
	rendering, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil || rendering != markdown {
		return nil
	}
	var nested [][2]int
	for _, offset := range offsets {
		if offset.From > 0 && markdown[offset.From-1] != '\n' && strings.Contains(markdown[offset.From:offset.To], "\n") {
			nested = append(nested, [2]int{offset.From, offset.To})
		}
	}
	return nested
}

const footnoteParseEntryBytes = 256

const footnoteParsesBytes = 1 << 20

type footnoteParseKey struct {
	sum    [32]byte
	schema pmdoc.Schema
	ranged bool
}

var footnoteParses = bytelru.New[footnoteParseKey, []byte](footnoteParsesBytes)
