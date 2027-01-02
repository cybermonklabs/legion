package conversationkit

import (
	"context"

	"fmt"
	"maps"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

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

func (s *Server) OwnerAddress(ctx context.Context, q core.Queryer, owner core.Owner) (issueKey *string, project, slug string, err error) {
	if owner.ArtifactID == nil {
		return owner.IssueKey, "", "", nil
	}
	if err := q.QueryRow(ctx, `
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

// AnsweredBlockMissing is the refusal of a reply to a block that the answered text does not have.
type AnsweredBlockMissing struct{ refused *apicode.Refused }

func (missing *AnsweredBlockMissing) Error() string { return missing.refused.Error() }

func (missing *AnsweredBlockMissing) Unwrap() error { return missing.refused }

func (s *Server) PlanReplyBlock(
	ctx context.Context, q core.Queryer, who model.Actor, post AnsweredPost, blockID, field string, code apicode.Code,
	quote *string, occurrence *int,
) (refs.ItemRepair, *core.NamedBlock, error) {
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
		return refs.ItemRepair{}, nil, &AnsweredBlockMissing{core.Errorf(code, "%s %s is not a block of %s %s", field, blockID, noun, itemID)}
	}
	block := &core.NamedBlock{Kind: kind, Node: node, Item: itemID, Id: blockID, Excerpt: excerpt}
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
		return refs.ItemRepair{}, nil, core.Errorf(code,
			"block %s of %s %s names an issue you may not see, so its words cannot be quoted; leave quote out to answer the whole block",
			blockID, kind, itemID)
	}
	if err := block.SetQuote(text, quote, occurrence); err != nil {
		return refs.ItemRepair{}, nil, err
	}
	return repair, block, nil
}

func ReplyQuoteRefusal(code apicode.Code, field string, block, quote *string, occurrence *int) error {
	switch {
	case occurrence != nil && quote == nil:
		return core.Errorf(code, "occurrence requires quote, the words whose matches it counts")
	case quote != nil && block == nil:
		return core.Errorf(code, "quote requires %s, the block whose words it quotes", field)
	case quote != nil && *quote == "":
		return core.Errorf(code, "quote must not be empty")
	case occurrence != nil && *occurrence < 0:
		return core.Errorf(code, "occurrence must be 0 or more: it counts the quote's matches from 0")
	}
	return nil
}

func HydrateCommentReplyBlocks(ctx context.Context, q core.Queryer, who model.Actor, comments ...*model.Comment) error {
	ids := map[refs.ItemKind][]string{}
	var direct []string
	viewer, held := core.ViewerFrom(ctx)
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
	if core.ViewerHidesRows(ctx) {
		return core.ProjectSeen(ctx)
	}
	return nil
}

func queueCommentReplyBlocks(ctx context.Context, b *pgx.Batch, who model.Actor, comments []model.Comment) (func(), error) {
	kinds := [...]refs.ItemKind{refs.ItemAsk, refs.ItemComment}
	var ids [len(kinds)][]string
	var direct []string
	viewer, held := core.ViewerFrom(ctx)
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
