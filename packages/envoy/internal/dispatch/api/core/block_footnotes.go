package core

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
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type BlockTreeSource struct {
	Labels []string `json:"-" dispatch:"private"`
	Piece  bool     `json:"-" dispatch:"private"`
}

func RegisterBlockTree(trees *texttrees.Reader, mode pmdoc.DisplayMode, field *displaymodel.DisplayTree, markdown string, source BlockTreeSource) {
	if trees == nil || markdown == "" {
		return
	}
	if source.Piece {
		markdown = pmdoc.PieceMarkdown(markdown)
	}
	if len(source.Labels) == 0 {
		trees.TextIn(mode, field, markdown)
		return
	}
	trees.Into(mode, func(tree json.RawMessage) {
		if shown, ok := WithoutStandInDefinitions(tree, len(source.Labels)); ok {
			*field = displaymodel.DisplayTree(shown)
			return
		}
		*field = displaymodel.DisplayTree(texttrees.Build(pmdoc.TextSum(markdown), markdown, mode))
	}, pmdoc.WithStandInDefinitions(markdown, source.Labels))
}

func BoundedBlockTree(mode pmdoc.DisplayMode, markdown string, source BlockTreeSource, allowance int) (json.RawMessage, bool) {
	if source.Piece {
		markdown = pmdoc.PieceMarkdown(markdown)
	}
	if len(source.Labels) == 0 {
		return pmdoc.DisplayJSONBounded(markdown, mode, allowance)
	}
	parsed := pmdoc.ReadForDisplay(pmdoc.WithStandInDefinitions(markdown, source.Labels), mode)
	kept := len(parsed.Children) - len(source.Labels)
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
	return pmdoc.DisplayJSONBounded(markdown, mode, allowance)
}

func WithoutStandInDefinitions(tree json.RawMessage, count int) (json.RawMessage, bool) {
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

const FootnoteDocumentsMax = 16

type FootnoteDocuments struct {
	read, unread, ambiguousUnread, unplacedUnread int
}

func (d *FootnoteDocuments) WarnUnread(route string) {
	if d.unread == 0 {
		return
	}
	slog.Warn("dispatch: leave the footnote definitions and nested blocks of documents past one request's bound unread for their blocks' trees",
		"read", route, "unread_documents", d.unread, "ambiguous_unread", d.ambiguousUnread, "unplaced_unread", d.unplacedUnread,
		"footnote_documents_max", FootnoteDocumentsMax)
}

func CalledFootnotes[K comparable](ctx context.Context, s *Server, keys []K, texts map[K]DrawnText, version int, budget *FootnoteDocuments) (called map[K]BlockTreeSource, placed map[K]string, err error) {
	var order []string
	calling := map[string]map[K]DrawnText{}
	ranged := map[string][]K{}
	for _, key := range keys {
		text := texts[key]
		calls, parsed := strings.Contains(text.Text, "[^"), text.Ambiguous || text.Unplaced
		if !calls && !parsed {
			continue
		}
		artifactID := text.Block.ArtifactID
		if _, taken := calling[artifactID]; !taken {
			order = append(order, artifactID)
			calling[artifactID] = map[K]DrawnText{}
		}
		calling[artifactID][key] = text
		if parsed {
			ranged[artifactID] = append(ranged[artifactID], key)
		}
	}
	if len(order) == 0 {
		return nil, nil, nil
	}
	called, placed = map[K]BlockTreeSource{}, map[K]string{}
	for _, artifactID := range order {
		if budget.read == FootnoteDocumentsMax {
			budget.unread++
			for _, key := range ranged[artifactID] {
				if texts[key].Unplaced {
					budget.unplacedUnread++
				} else {
					budget.ambiguousUnread++
				}
			}
			continue
		}
		budget.read++
		stored, err := s.DocumentVersionAt(ctx, artifactID, version)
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
		parse, err := footnoteParseOf(stored.Text, artifactID, version != 0 || len(ranged[artifactID]) > 0)
		if err != nil {
			return nil, nil, err
		}
		sources, prefixes := footnoteContext(parse, stored.Text, calling[artifactID])
		for key, source := range sources {
			if strings.Contains(texts[key].Text, "[^") {
				called[key] = source
			}
		}
		maps.Copy(placed, prefixes)
	}
	return called, placed, nil
}

func (s *Server) DocumentVersionAt(ctx context.Context, artifactID string, version int) (versions.Stored, error) {
	if version == 0 {
		return s.Deps.Docs.TextWithSchemaVersion(ctx, artifactID)
	}
	return DocumentVersionIn(ctx, s.Deps.Store.Pool, artifactID, version)
}

func DocumentVersionIn(ctx context.Context, query store.Queryer, artifactID string, version int) (versions.Stored, error) {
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

func DocumentFootnoteContext[K comparable](stored versions.Stored, texts map[K]DrawnText, ranged bool) (map[K]BlockTreeSource, map[K]string, error) {
	if err := stored.Admit(); err != nil {
		return nil, nil, err
	}
	parse, err := readFootnoteParse(stored.Text, ranged, true)
	if err != nil {
		return nil, nil, err
	}
	called, placed := footnoteContext(parse, stored.Text, texts)
	return called, placed, nil
}

func footnoteContext[K comparable](parse footnoteParse, markdown string, texts map[K]DrawnText) (map[K]BlockTreeSource, map[K]string) {
	called := footnotesCalledIn(parse, texts)
	var placed map[K]string
	for key, text := range texts {
		if !text.Ambiguous && !text.Unplaced {
			continue
		}
		if prefix, found := rangedPrefix(markdown, parse.Nested, text.Text); found {
			if placed == nil {
				placed = make(map[K]string)
			}
			placed[key] = prefix
		}
	}
	return called, placed
}

type DrawnText struct {
	Block     refs.DocumentBlock `json:"-" dispatch:"private"`
	Text      string             `json:"-" dispatch:"private"`
	Ambiguous bool               `json:"-" dispatch:"private"`
	Unplaced  bool               `json:"-" dispatch:"private"`
}

func footnotesCalledIn[K comparable](parse footnoteParse, texts map[K]DrawnText) map[K]BlockTreeSource {
	if !parse.Read {
		return nil
	}
	called := make(map[K]BlockTreeSource, len(texts))
	var (
		defined pmdoc.FootnoteLabelKeys
		keyed   bool
	)
	for key, text := range texts {
		labels, held := parse.Called[text.Block.BlockID]
		if !held {
			if !keyed {
				defined, keyed = pmdoc.KeyFootnoteLabels(parse.Defined), true
			}
			labels = defined.Written(text.Text)
		}
		if len(labels) > 0 {
			called[key] = BlockTreeSource{Labels: labels}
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

func footnoteParseOf(markdown, artifactID string, ranged bool) (footnoteParse, error) {
	parse, err := readFootnoteParse(markdown, ranged, false)
	if errors.Is(err, docs.ErrSchemaChangedDuringRead) {
		return footnoteParse{}, err
	}
	if err != nil {
		slog.Warn("dispatch: parse a document's footnote definitions for its blocks' trees", "artifact", artifactID, "error", docs.LoggedError(err))
	}
	return parse, nil
}

func readFootnoteParse(markdown string, ranged, strict bool) (footnoteParse, error) {
	parse, _, err := pmdoc.UnderOneSchema(func(schema pmdoc.Schema) (footnoteParse, error) {
		return footnoteParseUnder(markdown, ranged, strict, schema)
	})
	if errors.Is(err, pmdoc.ErrSchemaChangedTwice) {
		return footnoteParse{}, docs.ErrSchemaChangedDuringRead
	}
	return parse, err
}

func footnoteParseUnder(markdown string, ranged, strict bool, schema pmdoc.Schema) (footnoteParse, error) {
	sum := pmdoc.TextSum(markdown)
	keep := func(parse footnoteParse, ranged bool) {
		if pmdoc.ServedSchema() == schema {
			encoded, _ := json.Marshal(parse)
			footnoteParses.PutSize(footnoteParseKey{sum: sum, schema: schema, ranged: ranged}, encoded, int64(len(encoded))+footnoteParseEntryBytes)
		}
	}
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
		if !strict {
			keep(footnoteParse{}, true)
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
	keep(parse, ranged)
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
