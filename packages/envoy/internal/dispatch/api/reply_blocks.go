package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func replyBlockOwner(nodeID string) refs.ItemKind {
	if kind, _, _, ok := refs.ParseItemBlockNode(nodeID); ok {
		return kind
	}
	return refs.ItemComment
}

func itemBodyBlock(kind refs.ItemKind) bool {
	return kind == refs.ItemComment || kind == refs.ItemMessage
}

type namedBlock struct {
	kind       refs.ItemKind
	node       string
	item       string
	id         string
	excerpt    string
	quote      *string
	occurrence *int
}

func (block *namedBlock) replyBlock(issueKey *string, project, slug string) *model.ReplyBlock {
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

func replyQuote(block *model.ReplyBlock) (quote *string, occurrence *int) {
	if block == nil {
		return nil, nil
	}
	return block.Quote, block.Occurrence
}

func (s *server) ownerAddress(ctx context.Context, tx pgx.Tx, owner owner) (issueKey *string, project, slug string, err error) {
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

func deferredRefusal(err error) (refusal, failure error) {
	var refused *apiError
	if errors.As(err, &refused) {
		return err, nil
	}
	return nil, err
}

type replyRowPlan struct {
	parentIndex refs.ItemRepair
	id          string
	createdAt   time.Time
	replyBlock  *model.ReplyBlock
	changes     model.ReferenceChanges
	write       writequeue.Step
	refusal     error
}

func (s *server) planReplyBlock(
	ctx context.Context, tx pgx.Tx, who model.Actor, kind refs.ItemKind, itemID string, commentAuthor model.Actor, blockID, field string, code apicode.Code,
	quote *string, occurrence *int,
) (refs.ItemRepair, *namedBlock, error) {
	repair, err := refs.PlanItemIfOwed(ctx, tx, kind, itemID, s.deps.Origins)
	if err != nil {
		return refs.ItemRepair{}, nil, err
	}
	node, excerpt, found := "", "", false
	if repair.Owed() {
		node, excerpt, found = repair.Block(blockID)
	} else if node, excerpt, found, err = refs.CurrentItemBlock(ctx, tx, who, kind, itemID, blockID); err != nil {
		return refs.ItemRepair{}, nil, err
	}
	if !found {
		return refs.ItemRepair{}, nil, errorf(code, "%s %s is not a block of %s %s", field, blockID, kind, itemID)
	}
	block := &namedBlock{kind: kind, node: node, item: itemID, id: blockID, excerpt: excerpt}
	if quote == nil {
		return repair, block, nil
	}
	var stored string
	if repair.Owed() {
		stored, _ = repair.BlockText(blockID)
	} else if stored, err = refs.CurrentItemBlockText(ctx, tx, kind, node); err != nil {
		return refs.ItemRepair{}, nil, err
	}
	if err := block.setQuote(stored, shownCommentBody(ctx, commentAuthor, stored), quote, occurrence); err != nil {
		return refs.ItemRepair{}, nil, err
	}
	return repair, block, nil
}

func replyQuoteRefusal(code apicode.Code, field string, block, quote *string, occurrence *int) error {
	switch {
	case occurrence != nil && quote == nil:
		return errorf(code, "occurrence requires quote, the words whose matches it counts")
	case quote != nil && block == nil:
		return errorf(code, "quote requires %s, the block whose words it quotes", field)
	case quote != nil && *quote == "":
		return errorf(code, "quote must not be empty")
	case occurrence != nil && *occurrence < 0:
		return errorf(code, "occurrence must be 0 or more: it counts the quote's matches from 0")
	}
	return nil
}

func (block *namedBlock) document(markdown string) (*pmdoc.Node, error) {
	if itemBodyBlock(block.kind) {
		markdown = pmdoc.PieceMarkdown(markdown)
	}
	doc, err := pmdoc.Parse(markdown)
	if err != nil {
		return nil, fmt.Errorf("read the text of block %s of %s %s: %w", block.id, block.kind, block.item, err)
	}
	return doc, nil
}

func (block *namedBlock) setQuote(stored, shown string, quote *string, occurrence *int) error {
	doc, err := block.document(shown)
	if err != nil {
		return err
	}
	place, err := pmdoc.NewQuoteFinder(doc).FindPlain(*quote, occurrence)
	var ambiguous *pmdoc.ErrTargetAmbiguous
	var missing *pmdoc.ErrQuoteNotFound
	switch {
	case err == nil:
		if occurrence == nil {
			occurrence = new(0)
		}
		if shown != stored {
			whole, err := block.document(stored)
			if err != nil {
				return err
			}
			kept, held, err := keptOccurrence(doc, whole, *quote, place)
			if err != nil {
				return fmt.Errorf("find the quote in block %s of %s %s: %w", block.id, block.kind, block.item, err)
			}
			if !held {
				return errorf(apicode.TargetNotFound,
					"quote %q holds words of block %s of %s %s that stand for an issue you may not see; quote other words, or leave quote out to answer the whole block",
					*quote, block.id, block.kind, block.item)
			}
			occurrence = &kept
		}
		block.quote, block.occurrence = lineFeedsOf(quote), occurrence
		return nil
	case errors.As(err, &ambiguous):
		return errorf(apicode.TargetAmbiguous,
			"quote %q matches %d places in block %s of %s %s; send occurrence, counted from 0, to name one",
			*quote, len(ambiguous.Candidates), block.id, block.kind, block.item)
	case errors.As(err, &missing) && missing.Matches > 0:
		return errorf(apicode.TargetNotFound,
			"occurrence %d is past the last of the %d matches of quote %q in block %s of %s %s, counted from 0",
			*occurrence, missing.Matches, *quote, block.id, block.kind, block.item)
	case errors.As(err, &missing):
		return errorf(apicode.TargetNotFound, "quote %q is not in the text of block %s of %s %s", *quote, block.id, block.kind, block.item)
	}
	return fmt.Errorf("find the quote in block %s of %s %s: %w", block.id, block.kind, block.item, err)
}

type neutralPlace struct {
	pmdoc.Range
	grows int
}

func keptOccurrence(shown, stored *pmdoc.Node, quote string, place pmdoc.Range) (occurrence int, held bool, err error) {
	moved := place
	for _, neutral := range neutralPlaces(nil, shown, stored, 0) {
		switch {
		case neutral.To <= place.From:
			moved.From += neutral.grows
			moved.To += neutral.grows
		case neutral.From < place.To:
			return 0, false, nil
		}
	}
	found, err := pmdoc.NewQuoteFinder(stored).FindPlain(quote, nil)
	var ambiguous *pmdoc.ErrTargetAmbiguous
	switch {
	case errors.As(err, &ambiguous):
		occurrence = slices.IndexFunc(ambiguous.Candidates, func(candidate pmdoc.Candidate) bool { return candidate.Range == moved })
		return occurrence, occurrence >= 0, nil
	case errors.Is(err, pmdoc.ErrTargetNotFound):
		return 0, false, nil
	}
	return 0, found == moved, err
}

func neutralPlaces(places []neutralPlace, shown, stored *pmdoc.Node, from int) []neutralPlace {
	inside := from
	if shown.Type != "doc" {
		inside++
	}
	switch words, whole := inlineText(shown), inlineText(stored); {
	case words != "" || whole != "":
		return neutralWords(places, words, whole, inside)
	case len(shown.Children) != len(stored.Children):
		size := pmdoc.Size(shown)
		return append(places, neutralPlace{pmdoc.Range{From: from, To: from + size}, pmdoc.Size(stored) - size})
	}
	for index, child := range shown.Children {
		places = neutralPlaces(places, child, stored.Children[index], inside)
		inside += pmdoc.Size(child)
	}
	return places
}

func inlineText(node *pmdoc.Node) string {
	if !slices.ContainsFunc(node.Children, func(child *pmdoc.Node) bool { return child.Type == "text" }) {
		return ""
	}
	var inline strings.Builder
	for _, child := range node.Children {
		if child.Type == "text" {
			inline.WriteString(child.Text)
		} else {
			inline.WriteString(strings.Repeat("\n", pmdoc.Size(child)))
		}
	}
	return inline.String()
}

func neutralWords(places []neutralPlace, shown, stored string, at int) []neutralPlace {
	intro := strings.HasPrefix(stored, contracts.DispatchStatusCommentIntroPrefix)
	for shown != stored {
		start, shownEnd, storedEnd := 0, len(shown), len(stored)
		if intro {
			same := 0
			for same < len(shown) && same < len(stored) && shown[same] == stored[same] {
				same++
			}
			if strings.HasPrefix(shown[same:], contracts.DispatchStatusCommentHiddenIssue) {
				start, shownEnd = same, same+len(contracts.DispatchStatusCommentHiddenIssue)
				if key := strings.IndexAny(stored[same:], contracts.DispatchStatusCommentIntroDelimiters); key >= 0 {
					storedEnd = same + key
				}
			}
		}
		at += text.Units16(shown[:start])
		units := text.Units16(shown[start:shownEnd])
		places = append(places, neutralPlace{pmdoc.Range{From: at, To: at + units}, text.Units16(stored[start:storedEnd]) - units})
		at += units
		shown, stored = shown[shownEnd:], stored[storedEnd:]
	}
	return places
}

func (block *namedBlock) nodeID() *string {
	if block == nil {
		return nil
	}
	return &block.node
}

func queueReplyParentMessageLock(b *store.WriteBatch, id string) {
	b.QueueLockWait("", `select 1 from messages where id = $1 for no key update`, id)
}

func lockReplyParentMessage(ctx context.Context, tx pgx.Tx, id string) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueReplyParentMessageLock(b, id)
		return nil
	})
}

func hydrateCommentReplyBlocks(ctx context.Context, q queryer, who model.Actor, comments ...*model.Comment) error {
	ids := map[refs.ItemKind][]string{}
	for _, comment := range comments {
		if comment.RepliesToBlock != nil && comment.ReplyBlock == nil {
			owner := replyBlockOwner(*comment.RepliesToBlock)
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
	if viewerHidesRows(ctx) {
		return projectSeen(ctx)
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
		switch replyBlockOwner(*comment.RepliesToBlock) {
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

func hydrateMessageReplyBlocks(ctx context.Context, q queryer, who model.Actor, messages ...*model.Message) error {
	ids := make([]string, 0, len(messages))
	for _, message := range messages {
		if message.RepliesToBlock != nil {
			ids = append(ids, message.ID)
		}
	}
	blocks, err := refs.ReplyBlocks(ctx, q, who, refs.ItemMessage, ids, nil)
	if err != nil {
		return err
	}
	for _, message := range messages {
		message.ReplyBlock = blocks[message.ID]
	}
	return nil
}

func hydrateThreadReplyBlocks(ctx context.Context, q queryer, who model.Actor, roots []model.Message, chains map[string][]model.Message) error {
	messages := make([]*model.Message, 0, len(roots))
	for index := range roots {
		messages = append(messages, &roots[index])
		chain := chains[roots[index].ID]
		for reply := range chain {
			messages = append(messages, &chain[reply])
		}
	}
	return hydrateMessageReplyBlocks(ctx, q, who, messages...)
}

func deleteEventReplyBlock(block *model.ReplyBlock) *model.ReplyBlock {
	if block == nil {
		return nil
	}
	carried := *block
	carried.Text, carried.Quote, carried.Occurrence = "", nil, nil
	return &carried
}
