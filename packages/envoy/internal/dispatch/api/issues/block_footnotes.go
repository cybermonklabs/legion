package issues

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func boundedBlockTreeUnder(ctx context.Context, mode pmdoc.DisplayMode, markdown string, source core.BlockTreeSource, allowance int) (json.RawMessage, bool) {
	if source.Piece {
		markdown = pmdoc.PieceMarkdown(markdown)
	}
	if len(source.Labels) == 0 {
		return boundedIssueTreeText(ctx, markdown, mode, allowance)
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
	return boundedIssueTreeText(ctx, markdown, mode, allowance)
}

func documentFootnoteContext[K comparable](ctx context.Context, stored versions.Stored, texts map[K]core.DrawnText, ranged bool) (map[K]core.BlockTreeSource, map[K]string, error) {
	if err := stored.Admit(); err != nil {
		return nil, nil, err
	}
	parse, err := core.ReadFootnoteParse(ctx, stored.Text, ranged, true)
	if err != nil {
		return nil, nil, err
	}
	called, placed := core.FootnoteContext(parse, stored.Text, texts)
	return called, placed, nil
}
