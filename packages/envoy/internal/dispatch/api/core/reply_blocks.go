package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type NamedBlock struct {
	Kind       refs.ItemKind `json:"-" dispatch:"private"`
	Node       string        `json:"-" dispatch:"private"`
	Item       string        `json:"-" dispatch:"private"`
	Id         string        `json:"-" dispatch:"private"`
	Excerpt    string        `json:"-" dispatch:"private"`
	quote      *string
	occurrence *int
}

func (block *NamedBlock) ReplyBlock(issueKey *string, project, slug string) *model.ReplyBlock {
	if block == nil {
		return nil
	}
	return &model.ReplyBlock{
		Node:       block.Node,
		Ref:        refs.ItemBlockRef(block.Kind, issueKey, project, slug, block.Item, block.Id),
		BlockID:    block.Id,
		Text:       block.Excerpt,
		Quote:      block.quote,
		Occurrence: block.occurrence,
	}
}

func (block *NamedBlock) SetQuote(ctx context.Context, codec doctext.Codec, text string, quote *string, occurrence *int) error {
	piece := doctext.Piece{Markdown: text, Source: doctext.Stored, Place: doctext.Whole}
	if refs.ItemBodyBlock(block.Kind) {
		piece.Place = doctext.Inside
	}
	read, err := codec.Read(ctx, []doctext.Piece{piece})
	if err == nil {
		err = read[0].Refused
	}
	if err != nil {
		return fmt.Errorf("read the text of block %s of %s %s: %w", block.Id, block.Kind, block.Item, err)
	}
	_, err = pmdoc.NewQuoteFinder(&pmdoc.Node{Type: "doc", Children: read[0].Blocks}).FindPlain(*quote, occurrence)
	var ambiguous *pmdoc.ErrTargetAmbiguous
	var missing *pmdoc.ErrQuoteNotFound
	switch {
	case err == nil:
		if occurrence == nil {
			occurrence = new(0)
		}
		block.quote, block.occurrence = LineFeedsOf(quote), occurrence
		return nil
	case errors.As(err, &ambiguous):
		return Errorf(apicode.TargetAmbiguous,
			"quote %q matches %d places in block %s of %s %s; send occurrence, counted from 0, to name one",
			*quote, len(ambiguous.Candidates), block.Id, block.Kind, block.Item)
	case errors.As(err, &missing) && missing.Matches > 0:
		return Errorf(apicode.TargetNotFound,
			"occurrence %d is past the last of the %d matches of quote %q in block %s of %s %s, counted from 0",
			*occurrence, missing.Matches, *quote, block.Id, block.Kind, block.Item)
	case errors.As(err, &missing):
		return Errorf(apicode.TargetNotFound, "quote %q is not in the text of block %s of %s %s", *quote, block.Id, block.Kind, block.Item)
	}
	return fmt.Errorf("find the quote in block %s of %s %s: %w", block.Id, block.Kind, block.Item, err)
}

func (block *NamedBlock) NodeID() *string {
	if block == nil {
		return nil
	}
	return &block.Node
}
