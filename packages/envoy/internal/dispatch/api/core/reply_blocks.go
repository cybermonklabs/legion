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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type NamedBlock struct {
	kind       refs.ItemKind
	node       string
	item       string
	id         string
	Excerpt    string `json:"-" dispatch:"private"`
	quote      *string
	occurrence *int
}

func (block *NamedBlock) ReplyBlock(issueKey *string, project, slug string) *model.ReplyBlock {
	if block == nil {
		return nil
	}
	return &model.ReplyBlock{
		Node:       block.node,
		Ref:        refs.ItemBlockRef(block.kind, issueKey, project, slug, block.item, block.id),
		BlockID:    block.id,
		Text:       block.Excerpt,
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

// AnsweredPost is the comment, ask or message whose block a reply names.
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

func AnsweredMessage(id string) AnsweredPost {
	return AnsweredPost{kind: refs.ItemMessage, id: id}
}

func (s *Server) PlanReplyBlock(
	ctx context.Context, q Queryer, who model.Actor, post AnsweredPost, blockID, field string, code apicode.Code,
	quote *string, occurrence *int,
) (refs.ItemRepair, *NamedBlock, error) {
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
		return refs.ItemRepair{}, nil, Errorf(code, "%s %s is not a block of %s %s", field, blockID, kind, itemID)
	}
	block := &NamedBlock{kind: kind, node: node, item: itemID, id: blockID, Excerpt: excerpt}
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

func (block *NamedBlock) setQuote(text string, quote *string, occurrence *int) error {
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

func (block *NamedBlock) NodeID() *string {
	if block == nil {
		return nil
	}
	return &block.node
}

func QueueReplyParentMessageLock(b *store.WriteBatch, id string) {
	b.QueueLockWait("", `select 1 from messages where id = $1 for no key update`, id)
}

func HydrateCommentReplyBlocks(ctx context.Context, q Queryer, who model.Actor, comments ...*model.Comment) error {
	ids := map[refs.ItemKind][]string{}
	for _, comment := range comments {
		if comment.RepliesToBlock != nil && comment.ReplyBlock == nil {
			owner := refs.ReplyBlockOwner(*comment.RepliesToBlock)
			ids[owner] = append(ids[owner], comment.ID)
		}
	}
	blocks := make(map[string]*model.ReplyBlock, len(ids))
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
	for index := range comments {
		comment := &comments[index]
		if comment.RepliesToBlock == nil || comment.ReplyBlock != nil {
			continue
		}
		switch refs.ReplyBlockOwner(*comment.RepliesToBlock) {
		case refs.ItemAsk:
			ids[0] = append(ids[0], comment.ID)
		case refs.ItemComment:
			ids[1] = append(ids[1], comment.ID)
		}
	}
	var blocks [len(kinds)]map[string]*model.ReplyBlock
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

func callerCredential(ctx context.Context) ([]byte, error) {
	caller, _, admitted := AdmittedCallerIn(ctx)
	if !admitted {
		return nil, ErrNoAdmittedCaller
	}
	return access.CredentialArgument(caller)
}

// HydrateMessageReplyBlocks gives each message the block that it answers, where the admitted caller may read that block's
// message.
func HydrateMessageReplyBlocks(ctx context.Context, q Queryer, who model.Actor, messages ...*model.Message) error {
	credential, err := callerCredential(ctx)
	if err != nil {
		return err
	}
	return hydrateMessageReplyBlocks(ctx, q, who, credential, messages)
}

// HydrateMessageReplyBlocksForServer gives each message the block that it answers, whoever calls: an event or a frame goes to
// more readers than the caller. The answer to an edit or a delete shows the block too, and only an issue's message takes one.
func HydrateMessageReplyBlocksForServer(ctx context.Context, q Queryer, messages ...*model.Message) error {
	return hydrateMessageReplyBlocks(ctx, q, EveryReader, nil, messages)
}

func hydrateMessageReplyBlocks(ctx context.Context, q Queryer, who model.Actor, credential []byte, messages []*model.Message) error {
	ids := make([]string, 0, len(messages))
	for _, message := range messages {
		if message.RepliesToBlock != nil {
			ids = append(ids, message.ID)
		}
	}
	blocks, err := refs.MessageReplyBlocks(ctx, q, who, credential, ids)
	if err != nil {
		return err
	}
	for _, message := range messages {
		message.ReplyBlock = blocks[message.ID]
	}
	return nil
}

func HydrateThreadReplyBlocks(ctx context.Context, q Queryer, who model.Actor, roots []model.Message, chains map[string][]model.Message) error {
	messages := make([]*model.Message, 0, len(roots))
	for index := range roots {
		messages = append(messages, &roots[index])
		chain := chains[roots[index].ID]
		for reply := range chain {
			messages = append(messages, &chain[reply])
		}
	}
	return HydrateMessageReplyBlocks(ctx, q, who, messages...)
}
