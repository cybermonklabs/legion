package graphkit

import (
	"context"
	"encoding/json"

	"log/slog"
	"maps"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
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
		calling[artifactID][key] = text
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
		if err != nil {
			slog.Warn("dispatch: read a document's footnote definitions and nested blocks for its blocks' trees", "artifact", artifactID, "error", docs.LoggedError(err))
			continue
		}
		err = stored.AdmitWith(ctx, s.Deps.Text)
		if failed := doctext.Unanswered(ctx, err); failed != nil {
			return nil, nil, docs.NoAnswer(artifactID, failed)
		}
		if err != nil {
			slog.Warn("dispatch: parse a document's footnote definitions for its blocks' trees", "artifact", artifactID, "error", docs.LoggedError(err))
			continue
		}
		parse, err := footnoteParseOf(ctx, s.Deps.Text, stored.Text, artifactID, version != 0 || len(ranged[artifactID]) > 0)
		if err != nil {
			return nil, nil, err
		}
		sources, prefixes, err := footnoteContext(ctx, s.Deps.Text, parse, stored.Text, calling[artifactID])
		if err != nil {
			return nil, nil, docs.NoAnswer(artifactID, err)
		}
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
	return core.DocumentVersionIn(ctx, s.Deps.Store.Pool, artifactID, version)
}

func DocumentFootnoteContext[K comparable](ctx context.Context, codec doctext.Codec, stored versions.Stored, texts map[K]DrawnText, ranged bool) (map[K]core.BlockTreeSource, map[K]string, error) {
	if err := stored.AdmitWith(ctx, codec); err != nil {
		return nil, nil, docs.StoredTextError(err)
	}
	parse, err := readFootnoteParse(ctx, codec, stored.Text, ranged, true)
	if err != nil {
		return nil, nil, docs.StoredTextError(err)
	}
	return footnoteContext(ctx, codec, parse, stored.Text, texts)
}

func footnoteContext[K comparable](ctx context.Context, codec doctext.Codec, parse footnoteParse, markdown string, texts map[K]DrawnText) (map[K]core.BlockTreeSource, map[K]string, error) {
	called, err := footnotesCalledIn(ctx, codec, parse, texts)
	if err != nil {
		return nil, nil, err
	}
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
	return called, placed, nil
}

type DrawnText struct {
	Block     refs.DocumentBlock `json:"-" dispatch:"private"`
	Text      string             `json:"-" dispatch:"private"`
	Ambiguous bool               `json:"-" dispatch:"private"`
	Unplaced  bool               `json:"-" dispatch:"private"`
}

func footnotesCalledIn[K comparable](ctx context.Context, codec doctext.Codec, parse footnoteParse, texts map[K]DrawnText) (map[K]core.BlockTreeSource, error) {
	if !parse.Read {
		return nil, nil
	}
	called := make(map[K]core.BlockTreeSource, len(texts))
	var unread []K
	var pieces []doctext.Piece
	for key, text := range texts {
		if labels, held := parse.Called[text.Block.BlockID]; held {
			if len(labels) > 0 {
				called[key] = core.BlockTreeSource{Labels: labels}
			}
		} else if len(parse.Defined) > 0 && strings.Contains(text.Text, "[^") {
			unread = append(unread, key)
			pieces = append(pieces, doctext.Piece{
				Markdown: text.Text, Source: doctext.Stored, Place: doctext.Inside, Footnotes: parse.Defined,
			})
		}
	}
	if len(pieces) == 0 {
		return called, nil
	}
	readings, err := codec.Read(ctx, pieces)
	if err != nil {
		return nil, err
	}
	for index, reading := range readings {
		if labels := pmdoc.CalledFootnoteLabels(&pmdoc.Node{Type: "doc", Children: reading.Blocks}); len(labels) > 0 {
			called[unread[index]] = core.BlockTreeSource{Labels: labels}
		}
	}
	return called, nil
}

type footnoteParse struct {
	Read    bool                `json:"read"`
	Called  map[string][]string `json:"called,omitempty"`
	Defined []string            `json:"defined,omitempty"`
	Nested  [][2]int            `json:"nested,omitempty"`
}

func footnoteParseOf(ctx context.Context, codec doctext.Codec, markdown, artifactID string, ranged bool) (footnoteParse, error) {
	parse, err := readFootnoteParse(ctx, codec, markdown, ranged, false)
	if failed := doctext.Unanswered(ctx, err); err != nil && failed != nil {
		return footnoteParse{}, docs.NoAnswer(artifactID, failed)
	}
	if err != nil {
		slog.Warn("dispatch: parse a document's footnote definitions for its blocks' trees", "artifact", artifactID, "error", docs.LoggedError(err))
	}
	return parse, nil
}

func readFootnoteParse(ctx context.Context, codec doctext.Codec, markdown string, ranged, strict bool) (footnoteParse, error) {
	parse, _, err := pmdoc.UnderOneSchema(ctx, func(schema pmdoc.Schema) (footnoteParse, error) {
		return footnoteParseUnder(ctx, codec, markdown, ranged, strict, schema)
	})
	return parse, err
}

func footnoteParseUnder(ctx context.Context, codec doctext.Codec, markdown string, ranged, strict bool, schema pmdoc.Schema) (footnoteParse, error) {
	key := footnoteParseKey{sum: pmdoc.TextSum(markdown), writer: codec.Writer(), schema: schema}
	rangedKey := key
	rangedKey.ranged = true
	keep := func(parse footnoteParse, ranged bool) {
		if pmdoc.ServedSchema() == schema {
			encoded, _ := json.Marshal(parse)
			at := key
			at.ranged = ranged
			footnoteParses.PutSize(at, encoded, int64(len(encoded))+footnoteParseEntryBytes)
		}
	}
	held, ok := footnoteParses.Get(rangedKey)
	if !ok && !ranged {
		held, ok = footnoteParses.Get(key)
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
	tree, reading, err := doctext.ReadStored(ctx, codec, markdown, nil)
	if err != nil {
		if !strict && doctext.Unanswered(ctx, err) == nil {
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
		if parse.Nested, err = nestedBlocks(markdown, tree, reading.Source); err != nil {
			return footnoteParse{}, err
		}
	}
	keep(parse, ranged)
	return parse, nil
}

func nestedBlocks(markdown string, tree *pmdoc.Node, source []pmdoc.SourceBlock) ([][2]int, error) {
	offsets, err := pmdoc.StoredOffsets(tree, source)
	if err != nil {
		return nil, err
	}
	var nested [][2]int
	for _, offset := range offsets {
		if offset.From > 0 && markdown[offset.From-1] != '\n' && strings.Contains(markdown[offset.From:offset.To], "\n") {
			nested = append(nested, [2]int{offset.From, offset.To})
		}
	}
	return nested, nil
}

const footnoteParseEntryBytes = 256

const footnoteParsesBytes = 1 << 20

type footnoteParseKey struct {
	sum    [32]byte
	writer int
	schema pmdoc.Schema
	ranged bool
}

var footnoteParses = bytelru.New[footnoteParseKey, []byte](footnoteParsesBytes)
