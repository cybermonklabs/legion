package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// replyBlockOwner is the kind of item the block a reply names belongs to, read from the node id
// replies_to_block stores (refs.ParseItemBlockNode): `ask/<id>#<part>` is a part of an ask,
// which a reply naming that ask names, and `comment/<id>#<block>` a block of the comment the
// reply answers. A node id of no shape this build knows is read as a comment's, the kind every
// reply written before ask parts named.
func replyBlockOwner(nodeID string) refs.ItemKind {
	if kind, _, _, ok := refs.ParseItemBlockNode(nodeID); ok {
		return kind
	}
	return refs.ItemComment
}

// itemBodyBlock reports whether a block of an item of kind is cut from inside the item's body
// (itemblocks.Split), a comment's or a message's, so that its text read alone is a piece whose
// leading U+FEFF is read as text (pmdoc.PieceMarkdown): content where a later block stands, and in
// the first block the mark the body starts with, which the block index keeps there. A part of an
// ask is its question, an option or its answer whole, a whole text whose leading U+FEFF a read
// drops as a byte order mark, as the reads of the ask's own texts drop it.
func itemBodyBlock(kind refs.ItemKind) bool {
	return kind == refs.ItemComment || kind == refs.ItemMessage
}

// namedBlock is the block of its parent a reply names (reply_to_block, in_reply_to_block): the
// kind of item holding it, since a comment's reply may name a block of the comment it answers or
// a part of the ask it was asked under, the node id replies_to_block stores, the item holding the
// block, the block's own id and its stored excerpt, and the words of it the reply quotes with the
// match of them it quotes (namedBlock.setQuote), both nil for a reply that quotes none.
type namedBlock struct {
	kind       refs.ItemKind
	node       string
	item       string
	id         string
	excerpt    string
	quote      *string
	occurrence *int
}

// replyBlock is the block as a reply carries it (model.ReplyBlock), for a write whose reply row
// is queued and so has nothing for the read of a stored reply to join (refs.ReplyBlocks). The
// block is one the item holds now, so it is not removed; the item's own kind addresses it, with
// issueKey, project and slug, as that read addresses it, under the reply's owner (ownerAddress).
// It carries the words the reply quotes, which the reply's insert stores from it (replyQuote).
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

// replyQuote is what a reply's insert stores in replies_to_quote and replies_to_occurrence: the
// words of block, the block the reply carries as its write read it (namedBlock.replyBlock), that
// the reply quotes, both null for a reply that names no block or quotes none of it.
func replyQuote(block *model.ReplyBlock) (quote *string, occurrence *int) {
	if block == nil {
		return nil, nil
	}
	return block.Quote, block.Occurrence
}

// ownerAddress is how refs addresses an item under owner: an issue's comments and messages by
// its key, a document's comments by its project and slug (refs.ItemBlockRef, refs.ReplyBlocks).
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

// deferredRefusal splits what a delivery reply's planning returned into the refusal its route
// holds back and the failure it answers at once. The two delivery replies plan the reply above
// their row locks and raise what that planning refuses where the refusal was raised before,
// after the mention and the attempt have been checked, so that no answer of either route moves
// (planCommentReply, planMessageReply). Only an *apiError is such a refusal: it is this
// request's own answer, and the transaction is sound.
//
// Anything else is a database failure, which must not be held back. A failed query aborts the
// transaction, so every statement after it answers 25P02 "current transaction is aborted", and
// a route that held the first failure back would log that one and lose the cause.
func deferredRefusal(err error) (refusal, failure error) {
	var refused *apiError
	if errors.As(err, &refused) {
		return err, nil
	}
	return nil, err
}

// replyRowPlan is the reply row a delivery callback's route plans above its first row lock and
// may then write, so that the transaction holds its transaction id for its writes alone
// (INFRA-636). Both routes write as they go rather than through a ledger, so each planned
// statement is run where that route makes its write. The half that differs between them - the
// thread a comment reply joins, the body and the named block a message reply carries - each
// embeds this in a plan of its own (commentReplyPlan, messageReplyPlan).
type replyRowPlan struct {
	// parentIndex is the index the item the reply answers was found to owe, written before the
	// reply's own writes (refs.ItemRepair.Write).
	parentIndex refs.ItemRepair
	// id and createdAt are the reply row's, reserved while planning because its index and its
	// references are planned for them before the insert runs.
	id        string
	createdAt time.Time
	// replyBlock is the block of its parent the reply names as the reply carries it, nil when
	// it names none. It is read while planning, because the reply's row is not inserted then
	// and the read that gives a stored reply its block would find nothing
	// (namedBlock.replyBlock).
	replyBlock *model.ReplyBlock
	// changes are the reference graph changes the reply's event counts, and write is the step
	// that writes its blocks, their mentions and its references.
	changes model.ReferenceChanges
	write   docs.WriteStep
	// refusal is the *apiError this planning earned, held back to the branch that answers with
	// it so that no answer of the route moves. A failure that is not a refusal is returned at
	// once instead (deferredRefusal).
	refusal error
}

// planReplyBlock checks that blockID is a current block of item itemID — the comment or the
// message a reply answers, or the ask a reply names, whose blocks are the parts of its question,
// its options and its answer — and returns it with the index the item owes, which the caller
// writes where it makes its own writes: queued on its write phase (namedReplyBlock) or run at
// once beside them (refs.ItemRepair.Write, the two delivery replies). The caller holds the
// item's owner (when it has one), which assigns no transaction id (store.LockOwner), and takes
// the item row of a message with the index it writes, never with this read; an item an older
// build wrote, or wrote after its last index, is indexed by the same transaction
// (refs.PlanItemIfOwed), so the block named is one the item holds now: the repaired index is
// read from its plan, the stored one from the block rows. A block the item does not hold now
// answers 400 with code, naming field and the block, and so does one who, the reply's writer,
// may not see.
//
// quote and occurrence are the words of the block the reply quotes and which of their matches,
// which replyQuoteRefusal has let stand. A quote is checked on the block's whole text, where the
// excerpt keeps at most the first 480 runes and stops earlier where a reference would cross the
// cut (refs.BlockExcerpt): the repair's plan holds it for an item this transaction indexes, and
// the index's record of the block holds it otherwise (refs.CurrentItemBlockText).
// The block keeps the quote with the occurrence it resolves to (namedBlock.setQuote), and a
// quote the block does not hold is the *apiError that method answers.
//
// The live write of this request is the reply, which its own route stamps; the item indexed here
// is the parent, whose text an earlier write already carried an event for, so a block mention
// this records takes the source_seq of the parent's own refs row for its target at the item's
// first indexing (refs.PlanItemIndex) and none after it, and either way it is no new fact of this
// request.
func (s *server) planReplyBlock(
	ctx context.Context, tx pgx.Tx, who model.Actor, kind refs.ItemKind, itemID, blockID, field string, code apicode.Code,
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
	var text string
	if repair.Owed() {
		text, _ = repair.BlockText(blockID)
	} else if text, err = refs.CurrentItemBlockText(ctx, tx, kind, node); err != nil {
		return refs.ItemRepair{}, nil, err
	}
	if err := block.setQuote(text, quote, occurrence); err != nil {
		return refs.ItemRepair{}, nil, err
	}
	return repair, block, nil
}

// replyQuoteRefusal is the refusal a reply's quote and occurrence take before anything is read,
// with code, the code the reply's route gives a bad block field, field the name of that field and
// block its value: an occurrence counts the matches of a quote, and a quote is words of the block
// the reply names, so neither stands without the other; a quote holds some text, as an anchor's
// does (resolveAnchor); and an occurrence counts from 0. Each message opens with the field it is
// about. It is nil for a request that may name them.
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

// setQuote checks quote against text, the block's whole markdown read as its plain text
// (pmdoc.QuoteFinder.FindPlain), and keeps on the block the quote with the occurrence the reply
// stores with it: the one sent, or 0 for a quote the text holds once. A block of a comment's or a
// message's body is a piece of that body, so a U+FEFF its text starts with is read as text
// (itemBodyBlock); a part of an ask is read as the whole text it is. A quote the text does not
// hold, or an occurrence past its last match, is 404 TARGET_NOT_FOUND, and a quote it holds more
// than once with no occurrence 409 TARGET_AMBIGUOUS, as a document anchor's quote is answered
// (handler_errors.go), but with no candidates: a position inside the tree of one block means
// nothing to the reply's writer. A refused quote leaves the block as it was.
//
// The quote is matched as sent, against plain text that holds a carriage return where the block's
// markdown spelled one as &#13;, and kept with line feeds alone (pmdoc.LineFeeds), as every text
// a write stores is: every reply's row, answer and event take the quote from here, and nothing
// matches a stored quote against the block again.
func (block *namedBlock) setQuote(text string, quote *string, occurrence *int) error {
	if itemBodyBlock(block.kind) {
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

// nodeID is the block's node id for replies_to_block, null for a reply naming no block.
func (block *namedBlock) nodeID() *string {
	if block == nil {
		return nil
	}
	return &block.node
}

// queueReplyParentMessageLock queues the lock of message id, the parent a reply names a block of,
// `for no key update` as the first write of the reply's write phase, after its issue's owner
// lock, the order recordPendingMessageDelivery takes them in, so the index of that parent the
// transaction may queue (planReplyBlock) and the reply's own writes run under it. It is not FOR
// UPDATE: the reply's insert then takes the row FOR KEY SHARE through its foreign key, which this
// lock does not block.
func queueReplyParentMessageLock(b *store.WriteBatch, id string) {
	b.Queue("", `select 1 from messages where id = $1 for no key update`, id)
}

// lockReplyParentMessage takes queueReplyParentMessageLock's lock at once, in a transaction that
// writes as it goes (replyMessage, a session's reply to a message delivery).
func lockReplyParentMessage(ctx context.Context, tx pgx.Tx, id string) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueReplyParentMessageLock(b, id)
		return nil
	})
}

// replyBlockSlice is the most replies, or the most named blocks of whole items, one statement
// reads for hydrateCommentReplyBlocks (refs.ReplyBlocksWithin). Among 400,000 other comments and
// blocks, analyzed, and with every buffer of the database emptied first, a statement of 250
// replies' own rows touched at most 731 pages and one of 250 blocks 2,072 - about 8 a block,
// however many replies name it - 1.4 s at the 0.687 ms per page read Cloud SQL took in production,
// where one statement that read 1,500 replies each with the block it names touched 6,068, 4.2 s,
// near the 5 s a transaction keeps. The slice holds a statement's reads to its own 250 however
// long a comment list grows.
const replyBlockSlice = 250

// replyBlockItemLimit is the most blocks an item may hold for its named blocks to be read in one
// statement by its key (refs.ReplyBlockBounds.ItemBlocks), which stops one block past the limit;
// an item that holds more is read in slices between reads of its version. It is the largest count
// measured to read in at most 1.5 s at 0.687 ms a page, whole or stopped: among 400,000 other
// comments and blocks, analyzed, with every buffer emptied first, and excerpts each 480 four-byte
// characters, which TOAST stores apart, that statement read 640 blocks in 2,068 pages on a generic
// plan (1.42 s) and 1,951 on a custom one, and stopped at 641 of an item of 8,192 in 2,074 and
// 2,047 (Job linux2878-cl8-shipped-7b7gr); with no row bound, 704 blocks touched 2,274 (1.56 s;
// Job linux2878-cl7-limit-xrpv2).
const replyBlockItemLimit = 640

// replyBlockKeyRange is the most blocks an item read in slices may hold for each block its replies
// name for its slices to be read by its key, in ranges of replyBlockItemLimit blocks
// (refs.ReplyBlockBounds.KeyRange), rather than replyBlockSlice named blocks a statement by their
// node ids. A range reads every block the item holds and a slice by node only the named ones, at a
// higher cost each, so the factor is where the two costs meet. Among 400,000 other comments and
// blocks, analyzed, with every buffer emptied first and excerpts of 480 four-byte characters, an
// item of 8,192 blocks took 26,509 pages in key ranges, 3.24 a block, and 2,048 or 4,096 of its
// blocks named took 19,713 and 39,224 by node, 9.6 a block, the same on custom and generic plans:
// the two meet at 2,768 named blocks, 2.96 held for each (Job linux2878-cl10-m-head2-nln5r).
const replyBlockKeyRange = 2.96

// hydrateCommentReplyBlocks sets each comment's ReplyBlock, the block of its parent it answers
// (null when it names none, or names one who may not see), in one query per kind of item the
// named blocks belong to while they number replyBlockSlice or fewer, and otherwise in the
// statements refs.ReplyBlocksWithin cuts along items (hydrateCommentReplyBlocksWithin): a reply
// under an ask names a part of that ask, every other reply a block of the comment it answers
// (replyBlockOwner). A comment that already carries its block is left alone: its writer read that
// block before its row was written, and its insert may still be queued, where this read would find
// nothing (namedBlock.replyBlock).
func hydrateCommentReplyBlocks(ctx context.Context, q queryer, who model.Actor, comments ...*model.Comment) error {
	return hydrateCommentReplyBlocksWithin(ctx, q, who, replyBlockSlice, replyBlockItemLimit, comments...)
}

// hydrateCommentReplyBlocksWithin is hydrateCommentReplyBlocks in statements of slice and items of
// itemBlocks at most (refs.ReplyBlockBounds). Where an item moved during every read of it, the
// answer shows parts of different writes, and it sets ctx's unsettled mark (withUnsettledMark).
func hydrateCommentReplyBlocksWithin(ctx context.Context, q queryer, who model.Actor, slice, itemBlocks int, comments ...*model.Comment) error {
	ids := map[refs.ItemKind][]string{}
	for _, comment := range comments {
		if comment.RepliesToBlock != nil && comment.ReplyBlock == nil {
			owner := replyBlockOwner(*comment.RepliesToBlock)
			ids[owner] = append(ids[owner], comment.ID)
		}
	}
	blocks := make(map[string]*model.ReplyBlock, len(ids))
	for owner, owned := range ids {
		found, stable, err := refs.ReplyBlocksWithin(ctx, q, who, owner, owned,
			refs.ReplyBlockBounds{Slice: slice, ItemBlocks: itemBlocks, Attempts: commentListUpdateAttempts, KeyRange: replyBlockKeyRange})
		if err != nil {
			return err
		}
		if mark, marked := ctx.Value(unsettledKey{}).(*atomic.Bool); marked && !stable {
			mark.Store(true)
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

type unsettledKey struct{}

// withUnsettledMark is ctx carrying the mark a read of reply blocks sets where an item moved during
// every read of it (hydrateCommentReplyBlocksWithin), and the mark: ctx's own where it carries one.
// Such an answer is no state any stamp of its list names, so a list read under the mark keeps
// neither the list nor its bytes, and answers under no validator; the next read builds again.
func withUnsettledMark(ctx context.Context) (context.Context, *atomic.Bool) {
	if mark, marked := ctx.Value(unsettledKey{}).(*atomic.Bool); marked {
		return ctx, mark
	}
	mark := &atomic.Bool{}
	return context.WithValue(ctx, unsettledKey{}, mark), mark
}

// hydrateMessageReplyBlocks sets each message's ReplyBlock, the block of the message it answers
// (null when it names none, or names one who may not see), in one query over every message that
// names one (RepliesToBlock), however many there are, and none when no message does.
func hydrateMessageReplyBlocks(ctx context.Context, q queryer, who model.Actor, messages ...*model.Message) error {
	ids := make([]string, 0, len(messages))
	for _, message := range messages {
		if message.RepliesToBlock != nil {
			ids = append(ids, message.ID)
		}
	}
	blocks, err := refs.ReplyBlocks(ctx, q, who, refs.ItemMessage, ids)
	if err != nil {
		return err
	}
	for _, message := range messages {
		message.ReplyBlock = blocks[message.ID]
	}
	return nil
}

// hydrateThreadReplyBlocks sets ReplyBlock on every message of the threads roots head: each root
// (a message read by id may be a reply itself) and each reply chains holds under it, in one
// query, for who.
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

// deleteEventReplyBlock is block, the block of its parent a reply names, as the reply's delete
// event carries it: every field that routes the event and says which block it is - its node id,
// which names the kind and the id of the item holding it, its reference, its id, whether it is
// removed and the quoted post's marks - and no text, and so neither the quote nor its occurrence,
// which are words of that post too. A delete event carries no text of another post
// (dispatch://INFRA-1523, the architect's ruling of 2026-11-19): the reply's creation froze a
// preview of its parent, which the event log keeps, and the delete is a new event written after
// it, so it writes no new copy of that text. Both correction builders apply it on a delete
// (commentCorrectionPayload, messageCorrectionEvent), and a message's delete leaves out
// reply_body with it, the preview of the parent or of this block a message event carries beside
// it. The block is copied, so the reply a route answers keeps the text its read serves. A reply
// naming no block carries nil, which stays nil.
func deleteEventReplyBlock(block *model.ReplyBlock) *model.ReplyBlock {
	if block == nil {
		return nil
	}
	carried := *block
	carried.Text, carried.Quote, carried.Occurrence = "", nil, nil
	return &carried
}
