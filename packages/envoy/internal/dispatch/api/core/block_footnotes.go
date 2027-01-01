package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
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
