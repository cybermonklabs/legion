package graphkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"

	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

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

func CalledFootnotes[K comparable](ctx context.Context, s *core.Server, keys []K, texts map[K]DrawnText, version int, budget *FootnoteDocuments) (called map[K]core.BlockTreeSource, placed map[K]string, err error) {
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
		if calls {
			calling[artifactID][key] = text
		}
		if parsed {
			ranged[artifactID] = append(ranged[artifactID], key)
		}
	}
	if len(order) == 0 {
		return nil, nil, nil
	}
	called, placed = map[K]core.BlockTreeSource{}, map[K]string{}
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
		stored, err := Of(s).DocumentVersionAt(ctx, artifactID, version)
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
		markdown := stored.Text
		parse, err := footnoteParseOf(markdown, artifactID, version != 0 || len(ranged[artifactID]) > 0)
		if err != nil {
			return nil, nil, err
		}
		if wanted := calling[artifactID]; len(wanted) > 0 {
			maps.Copy(called, footnotesCalledIn(parse, wanted))
		}
		for _, key := range ranged[artifactID] {
			if prefix, found := rangedPrefix(markdown, parse.Nested, texts[key].Text); found {
				placed[key] = prefix
			}
		}
	}
	return called, placed, nil
}

func (s *Server) DocumentVersionAt(ctx context.Context, artifactID string, version int) (versions.Stored, error) {
	if version == 0 {
		return s.Deps.Docs.TextWithSchemaVersion(ctx, artifactID)
	}
	stored, err := versions.Text(ctx, s.Deps.Store.Pool, artifactID, version)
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

type DrawnText struct {
	Block     refs.DocumentBlock `json:"-" dispatch:"private"`
	Text      string             `json:"-" dispatch:"private"`
	Ambiguous bool               `json:"-" dispatch:"private"`
	Unplaced  bool               `json:"-" dispatch:"private"`
}

func footnotesCalledIn[K comparable](parse footnoteParse, texts map[K]DrawnText) map[K]core.BlockTreeSource {
	if !parse.Read {
		return nil
	}
	called := make(map[K]core.BlockTreeSource, len(texts))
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
			called[key] = core.BlockTreeSource{Labels: labels}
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
	parse, _, err := pmdoc.UnderOneSchema(func(schema pmdoc.Schema) (footnoteParse, error) {
		return footnoteParseUnder(markdown, artifactID, ranged, schema), nil
	})
	if errors.Is(err, pmdoc.ErrSchemaChangedTwice) {
		return footnoteParse{}, docs.ErrSchemaChangedDuringRead
	}
	return parse, err
}

func footnoteParseUnder(markdown, artifactID string, ranged bool, schema pmdoc.Schema) footnoteParse {
	sum := pmdoc.TextSum(markdown)
	held, ok := footnoteParses.Get(footnoteParseKey{sum: sum, schema: schema, ranged: true})
	if !ok && !ranged {
		held, ok = footnoteParses.Get(footnoteParseKey{sum: sum, schema: schema})
	}
	if ok {
		var parse footnoteParse
		_ = json.Unmarshal(held, &parse)
		return parse
	}
	var parse footnoteParse
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		slog.Warn("dispatch: parse a document's footnote definitions for its blocks' trees", "artifact", artifactID, "error", docs.LoggedError(err))
	} else {
		parse = footnoteParse{Read: true, Called: map[string][]string{}, Defined: pmdoc.FootnoteDefinitionLabels(tree)}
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
	}
	if pmdoc.ServedSchema() == schema {
		encoded, _ := json.Marshal(parse)
		footnoteParses.PutSize(footnoteParseKey{sum: sum, schema: schema, ranged: ranged || !parse.Read}, encoded, int64(len(encoded))+footnoteParseEntryBytes)
	}
	return parse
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
