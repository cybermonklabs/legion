package core

import (
	"bytes"

	"encoding/json"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
