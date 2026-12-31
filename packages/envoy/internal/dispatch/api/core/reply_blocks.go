package core

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type namedBlock struct {
	kind       refs.ItemKind
	node       string
	item       string
	id         string
	excerpt    string
	quote      *string
	occurrence *int
}

func (block *namedBlock) ReplyBlock(issueKey *string, project, slug string) *model.ReplyBlock {
	if block == nil {
		return nil
	}
	return &model.ReplyBlock{
		Node:       block.node,
		Ref:        refs.ItemBlockRef(block.kind, issueKey, project, slug, block.item, block.id),
		BlockID:    block.id,
		Text:       block.excerpt,
		Quote:      block.quote,
		Occurrence: block.occurrence,
	}
}

// DeleteEventReplyBlock returns a copy of block without its text and quote, as a deleted comment's or message's event carries it.
func DeleteEventReplyBlock(block *model.ReplyBlock) *model.ReplyBlock {
	if block == nil {
		return nil
	}
	carried := *block
	carried.Text, carried.Quote, carried.Occurrence = "", nil, nil
	return &carried
}

func ReplyQuote(block *model.ReplyBlock) (quote *string, occurrence *int) {
	if block == nil {
		return nil, nil
	}
	return block.Quote, block.Occurrence
}

func (s *Server) OwnerAddress(ctx context.Context, tx pgx.Tx, owner Owner) (issueKey *string, project, slug string, err error) {
	if owner.ArtifactID == nil {
		return owner.IssueKey, "", "", nil
	}
	if err := tx.QueryRow(ctx, `
		select coalesce(project_key, ''), slug from artifacts where id = $1
	`, *owner.ArtifactID).Scan(&project, &slug); err != nil {
		return nil, "", "", fmt.Errorf("load the address of document %s: %w", *owner.ArtifactID, err)
	}
	return owner.IssueKey, project, slug, nil
}

// AnsweredPost is the comment or ask whose block a reply names.
type AnsweredPost struct {
	kind   refs.ItemKind
	id     string
	author model.Actor
}

// AnsweredComment takes the whole comment, since its author decides whether its text can name an
// issue that the replier may not see.
func AnsweredComment(comment model.Comment) AnsweredPost {
	return AnsweredPost{kind: refs.ItemComment, id: comment.ID, author: comment.Author}
}

func AnsweredAsk(id string) AnsweredPost {
	return AnsweredPost{kind: refs.ItemAsk, id: id}
}

func (s *Server) PlanReplyBlock(
	ctx context.Context, q Queryer, who model.Actor, post AnsweredPost, blockID, field string, code apicode.Code,
	quote *string, occurrence *int,
) (refs.ItemRepair, *namedBlock, error) {
	kind, itemID := post.kind, post.id
	repair, err := refs.PlanItemIfOwed(ctx, q, kind, itemID, s.Deps.Origins)
	if err != nil {
		return refs.ItemRepair{}, nil, err
	}
	node, excerpt, found := "", "", false
	if repair.Owed() {
		node, excerpt, found = repair.Block(blockID)
	} else if node, excerpt, found, err = refs.CurrentItemBlock(ctx, q, who, kind, itemID, blockID); err != nil {
		return refs.ItemRepair{}, nil, err
	}
	if !found {
		noun := string(kind)
		if kind == refs.ItemComment && OnMessageRoute(ctx) {
			field, noun = "in_reply_to_block", "message"
		}
		return refs.ItemRepair{}, nil, Errorf(code, "%s %s is not a block of %s %s", field, blockID, noun, itemID)
	}
	block := &namedBlock{kind: kind, node: node, item: itemID, id: blockID, excerpt: excerpt}
	if quote == nil {
		return repair, block, nil
	}
	var text string
	if repair.Owed() {
		text, _ = repair.BlockText(blockID)
	} else if text, err = refs.CurrentItemBlockText(ctx, q, kind, node); err != nil {
		return refs.ItemRepair{}, nil, err
	}
	if ShownCommentBody(ctx, post.author, text) != text {
		return refs.ItemRepair{}, nil, Errorf(code,
			"block %s of %s %s names an issue you may not see, so its words cannot be quoted; leave quote out to answer the whole block",
			blockID, kind, itemID)
	}
	if err := block.setQuote(text, quote, occurrence); err != nil {
		return refs.ItemRepair{}, nil, err
	}
	return repair, block, nil
}

func ReplyQuoteRefusal(code apicode.Code, field string, block, quote *string, occurrence *int) error {
	switch {
	case occurrence != nil && quote == nil:
		return Errorf(code, "occurrence requires quote, the words whose matches it counts")
	case quote != nil && block == nil:
		return Errorf(code, "quote requires %s, the block whose words it quotes", field)
	case quote != nil && *quote == "":
		return Errorf(code, "quote must not be empty")
	case occurrence != nil && *occurrence < 0:
		return Errorf(code, "occurrence must be 0 or more: it counts the quote's matches from 0")
	}
	return nil
}

func (block *namedBlock) setQuote(text string, quote *string, occurrence *int) error {
	if refs.ItemBodyBlock(block.kind) {
		text = pmdoc.PieceMarkdown(text)
	}
	doc, err := pmdoc.Parse(text)
	if err != nil {
		return fmt.Errorf("read the text of block %s of %s %s: %w", block.id, block.kind, block.item, err)
	}
	_, err = pmdoc.NewQuoteFinder(doc).FindPlain(*quote, occurrence)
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
			*quote, len(ambiguous.Candidates), block.id, block.kind, block.item)
	case errors.As(err, &missing) && missing.Matches > 0:
		return Errorf(apicode.TargetNotFound,
			"occurrence %d is past the last of the %d matches of quote %q in block %s of %s %s, counted from 0",
			*occurrence, missing.Matches, *quote, block.id, block.kind, block.item)
	case errors.As(err, &missing):
		return Errorf(apicode.TargetNotFound, "quote %q is not in the text of block %s of %s %s", *quote, block.id, block.kind, block.item)
	}
	return fmt.Errorf("find the quote in block %s of %s %s: %w", block.id, block.kind, block.item, err)
}

func (block *namedBlock) NodeID() *string {
	if block == nil {
		return nil
	}
	return &block.node
}

func HydrateCommentReplyBlocks(ctx context.Context, q Queryer, who model.Actor, comments ...*model.Comment) error {
	ids := map[refs.ItemKind][]string{}
	var direct []string
	viewer, held := ViewerFrom(ctx)
	hides := held && !access.SeesEveryRow(viewer)
	for _, comment := range comments {
		switch {
		case comment.RepliesToBlock == nil || comment.ReplyBlock != nil:
		case hides && comment.DirectSessionID != nil:
			direct = append(direct, comment.ID)
		default:
			owner := refs.ReplyBlockOwner(*comment.RepliesToBlock)
			ids[owner] = append(ids[owner], comment.ID)
		}
	}
	blocks := make(map[string]*model.ReplyBlock, len(ids))
	if len(direct) != 0 {
		found, err := refs.DirectReplyBlocks(ctx, q, who, access.VisibilityArgument(viewer), direct)
		if err != nil {
			return err
		}
		maps.Copy(blocks, found)
	}
	seesStatusProject := statusProjectSight(ctx)
	for owner, owned := range ids {
		found, err := refs.ReplyBlocks(ctx, q, who, owner, owned, seesStatusProject)
		if err != nil {
			return err
		}
		maps.Copy(blocks, found)
	}
	for _, comment := range comments {
		if block, read := blocks[comment.ID]; read {
			comment.ReplyBlock = block
		}
	}
	return nil
}

func statusProjectSight(ctx context.Context) func(string) bool {
	if ViewerHidesRows(ctx) {
		return ProjectSeen(ctx)
	}
	return nil
}

func queueCommentReplyBlocks(ctx context.Context, b *pgx.Batch, who model.Actor, comments []model.Comment) (func(), error) {
	kinds := [...]refs.ItemKind{refs.ItemAsk, refs.ItemComment}
	var ids [len(kinds)][]string
	var direct []string
	viewer, held := ViewerFrom(ctx)
	hides := held && !access.SeesEveryRow(viewer)
	for index := range comments {
		comment := &comments[index]
		if comment.RepliesToBlock == nil || comment.ReplyBlock != nil {
			continue
		}
		if hides && comment.DirectSessionID != nil {
			direct = append(direct, comment.ID)
			continue
		}
		switch refs.ReplyBlockOwner(*comment.RepliesToBlock) {
		case refs.ItemAsk:
			ids[0] = append(ids[0], comment.ID)
		case refs.ItemComment:
			ids[1] = append(ids[1], comment.ID)
		}
	}
	var blocks [len(kinds) + 1]map[string]*model.ReplyBlock
	if len(direct) != 0 {
		if err := refs.QueueDirectReplyBlocks(b, who, access.VisibilityArgument(viewer), direct, &blocks[len(kinds)]); err != nil {
			return nil, err
		}
	}
	seesStatusProject := statusProjectSight(ctx)
	for index, kind := range kinds {
		if err := refs.QueueReplyBlocks(b, who, kind, ids[index], seesStatusProject, &blocks[index]); err != nil {
			return nil, err
		}
	}
	return func() {
		for index := range comments {
			comment := &comments[index]
			for _, byID := range blocks {
				if block, found := byID[comment.ID]; found {
					comment.ReplyBlock = block
				}
			}
		}
	}, nil
}
