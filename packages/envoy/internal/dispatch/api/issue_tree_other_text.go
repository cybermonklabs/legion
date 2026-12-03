package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// A node of another issue the answer returns carries the comments on its text as a node of the
// issue does, whatever issue they are written on (readOtherText): a node of an issue under the
// issue that the read of the others adds, and a context node of another issue, as an ancestor's
// requirement on a child's spec view. The walk takes none of them, so the read adds each once it
// knows every node it returns, a comment R2's test passes as a node of the tree, each marked with
// its issue, and they count toward the same page (pageOtherText).

// otherTextCommentsStatement is, at the cut, every comment of a thread on the text of one of the
// nodes the arrays $6 and $7 name by their kind and their id, the nodes of other issues the answer
// returns (readOtherText), that no comment of the issue $1 begins, which textCommentsStatement
// reads. The text of such a node is the node and each block under it that is its own text, at
// most $8 links down (pmdoc.MaxTreeDepth), each placed under the one above by its current part_of
// (texts) and, as typedOwnText reads a typed block's own text at the read's cut, no typed block -
// its node row's supertag is a block's - placed by the text: its placement value at the cut
// (refs.AsOfValue) is refs.PlacementText, which only the block index states, of a block of a
// document's text. A block a move of the node route placed under the node (refs.PlacementStored)
// and a finding moved there, which holds no placement, are no text of it: a comment on one stands
// on it only where the answer returns it as a node of its own (R8). A paragraph of a typed block's
// words, which a document anchor names, is no node the read returns, and the read with no view
// lifts a comment on one of the issue's own to the typed block (keep).
//
// An address reaches a text, as refs.TreeMovedTo carries the address of a comment of the issue's
// own to a node (resolveTextThreads), where it is one, and where it is the start of a walk of
// moved_to tuples of at most graphstore.MovedToHops steps, each the newest standing moved_to of its
// address at the read's cut (refs.MovedToStepSQL), that ends at a block of a text or at the same
// block id in a document edited in that block's room (block_room_address, read as headRowsView
// reads it), the end holding no such step of its own (ends): the walk is read back from its end,
// each step into an address through graph_tuples_as_of_in and tested against that address's own
// step (reached).
//
// The heads are each first comment written by $2, of another issue, one that answers nothing,
// that holds an anchor, and whose current anchored_in (textCommentAnchoredIn) names an address
// that reaches a text, found through the anchored_in tuples into it; each stands on the node whose
// text it reaches. Each comment of a head's thread comes with it (textThreadsSQL). Each row is a
// row of textCommentsStatement, the node it answers that node, with the issue the thread is written
// on, and with the comment's current blocks whether or not a person wrote in its thread: no walk of
// the issue takes a comment of another issue. The tuples into each address, which
// graph_tuples_as_of_in keys by their far end and kind, and each comment they come from, by its
// key, are read in lateral subqueries Postgres keeps (`offset 0`), so the read starts from the
// nodes, as the issue's own starts from its documents.
var otherTextCommentsStatement = `
	with recursive nodes (kind, id) as (
		select * from unnest($6::text[], $7::text[])
	),
	texts (kind, id, node_kind, node_id, depth) as (
		select nodes.kind, nodes.id, nodes.kind, nodes.id, 0 from nodes
		union all
		select '` + refs.BlockNodeKind + `', below.from_id, texts.node_kind, texts.node_id, texts.depth + 1
		from texts
		cross join lateral (
			select distinct t.from_id from graph_tuples t
			where t.to_kind = texts.kind and t.to_id = texts.id and t.kind = '` + graphstore.TuplePartOf + `'
			  and t.from_kind = '` + refs.BlockNodeKind + `' and ` + treeCutSQL + `
			offset 0
		) below
		cross join lateral (
			select parents.to_kind, parents.to_id from (
				` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
	`t.from_kind = '`+refs.BlockNodeKind+`' and t.from_id = below.from_id and t.kind = '`+graphstore.TuplePartOf+`'
				  and t.to_kind <> '`+graphstore.KindValue+`' and `+treeCutSQL) + `
			) parents
			where parents.asserted
			order by parents.seq desc limit 1
		) placed
		cross join lateral (` + refs.AsOfValue(`'`+refs.BlockNodeKind+`'`, `below.from_id`, refs.AttributePlacement, treeCutSQL, false) + `) placement
		left join graph_nodes typed on typed.kind = '` + refs.BlockNodeKind + `' and typed.id = below.from_id
		where texts.kind = '` + refs.BlockNodeKind + `' and texts.depth < $8
		  and placed.to_kind = texts.kind and placed.to_id = texts.id
		  and coalesce(nullif(typed.supertag, ''), '` + refs.BlockNodeKind + `') = '` + refs.BlockNodeKind + `'
		  and placement.held = '` + refs.PlacementText + `'
	),
	ends (id, node_kind, node_id) as (
		select ended.id, ended.node_kind, ended.node_id from (
			select texts.id, texts.node_kind, texts.node_id from texts where texts.kind = '` + refs.BlockNodeKind + `'
			union
			select document.ref_key || substr(texts.id, strpos(texts.id, '#')), texts.node_kind, texts.node_id
			from texts
			join artifacts tree on tree.ref_key = split_part(texts.id, '#', 1)
			join document_rooms room on room.room = tree.id
			join artifacts document on document.id = room.artifact_id
			where texts.kind = '` + refs.BlockNodeKind + `' and document.ref_key is not null
		) ended
		where not exists (
			select 1 from (` + refs.MovedToStepSQL("ended.id", treeCutSQL) + `
			) step
			where step.to_kind = '` + refs.BlockNodeKind + `')
	),
	reached (id, node_kind, node_id, hop) as (
		select ends.id, ends.node_kind, ends.node_id, 0 from ends
		union all
		select entering.from_id, reached.node_kind, reached.node_id, reached.hop + 1
		from reached
		cross join lateral (
			select distinct t.from_id from graph_tuples t
			where t.to_kind = '` + refs.BlockNodeKind + `' and t.to_id = reached.id and t.kind = '` + graphstore.TupleMovedTo + `'
			  and t.from_kind = '` + refs.BlockNodeKind + `' and ` + treeCutSQL + `
			offset 0
		) entering
		cross join lateral (` + refs.MovedToStepSQL("entering.from_id", treeCutSQL) + `
		) step
		where reached.hop < ` + fmt.Sprint(graphstore.MovedToHops) + `
		  and step.to_kind = '` + refs.BlockNodeKind + `' and step.to_id = reached.id
	),
	addresses (kind, id, node_kind, node_id) as (
		select texts.kind, texts.id, texts.node_kind, texts.node_id from texts
		union
		select '` + refs.BlockNodeKind + `', reached.id, reached.node_kind, reached.node_id from reached
	),
	heads as (
		select distinct on (c.id) c.id, c.issue_key, anchoring.node_kind as to_kind, anchoring.node_id as to_id
		from (
			select distinct addresses.kind, addresses.id, addresses.node_kind, addresses.node_id, anchored.from_id
			from addresses
			cross join lateral (
				select t.from_id from graph_tuples t
				where t.to_kind = addresses.kind and t.to_id = addresses.id and t.kind = '` + graphstore.TupleAnchoredIn + `'
				  and t.from_kind = '` + graphstore.KindComment + `' and ` + treeCutSQL + `
				offset 0
			) anchored
		) anchoring
		cross join lateral (
			select c.id, c.issue_key from comments c
			where c.id = anchoring.from_id::uuid and c.issue_key <> $1 and c.created_at <= $2
			  and (c.anchor is not null or exists (select 1 from comment_node_anchors na where na.comment_id = c.id))
			  and c.reply_to is null and c.answers is null and c.ask_id is null
			offset 0
		) c
		cross join lateral (` + textCommentAnchoredIn + `
		) held
		where held.to_kind = anchoring.kind and held.to_id = anchoring.id
		order by c.id, anchoring.node_kind, anchoring.node_id
	),` + textThreadsSQL + `
	select m.head::text, m.id::text, m.created_at, m.answers::text, m.voiced, h.to_kind, h.to_id, h.issue_key,
	       array(select b.node_id from comment_blocks b where b.comment_id = m.id and b.position is not null order by b.position)
	from members m join heads h on h.id = m.head`

// readOtherText reads, once every node the answer returns is known, the comments of the threads on
// the text of each node of another issue it returns: each node of an issue under the issue read
// that the read of the others added (readOthers: through part_of, through serves or through the
// plan view's ordered read) that the reader may see (visible) and no query of the tree leaves out
// (excluded), but a child issue's own node, whose text is no node's; and each context node of
// another issue (readContext), such as an ancestor's requirement a child's spec view carries. It
// reads them in one statement where the answer returns any (otherTextCommentsStatement), into
// textComments, textThreads and textOrder beside the issue's own, each thread with the issue it is
// written on and on the node whose text it is on; pages them (pageOtherText); and adds each its
// page holds, every one of a view, to the answer's candidates (addTextComments), reads what each
// states and whether the reader may see it (readFacts), and keeps it as keep would (keepTargets). A
// comment holds no has_kind, constrained_by, changed_by_run or decided_by, so it brings in no
// context.
func (b *issueTreeBuilder) readOtherText() error {
	var kinds, ids []string
	other := func(target refs.Target) bool {
		return b.entries[target].issue != "" && target.Kind != graphstore.KindIssue
	}
	for _, target := range b.extras {
		if other(target) && b.visible(target) && !b.excluded(target) {
			kinds, ids = append(kinds, target.Kind), append(ids, target.ID)
		}
	}
	for _, target := range b.context {
		if other(target) {
			kinds, ids = append(kinds, target.Kind), append(ids, target.ID)
		}
	}
	if len(ids) == 0 {
		return b.pageOtherText()
	}
	seq, at := treeCutBounds(b.cut)
	rows, err := b.q.Query(b.ctx, otherTextCommentsStatement, b.key, b.cut.At, seq, at, refs.IssueDepthCap, kinds, ids, pmdoc.MaxTreeDepth)
	if err != nil {
		return fmt.Errorf("read the comments on the text of the nodes of other issues the tree of %s returns: %w", b.key, err)
	}
	var head, id, onKind, onID, issue string
	var answers *string
	var voiced bool
	var blocks []string
	var madeAt time.Time
	if _, err := pgx.ForEachRow(rows, []any{&head, &id, &madeAt, &answers, &voiced, &onKind, &onID, &issue, &blocks}, func() error {
		b.holdTextComment(head, id, madeAt, answers, voiced, onKind, onID, issue, blocks)
		return nil
	}); err != nil {
		return fmt.Errorf("read the comments on the text of the nodes of other issues the tree of %s returns: %w", b.key, err)
	}
	b.orderTextComments()
	if err := b.pageOtherText(); err != nil {
		return err
	}
	var placing []refs.Target
	for _, target := range b.textOrder {
		if thread := b.textThreads[b.textComments[target].head]; thread.issue != "" && (b.skeleton == nil || b.textPage[target.ID]) {
			thread.node = thread.on
			placing = append(placing, target)
		}
	}
	if len(placing) == 0 {
		return nil
	}
	b.addTextComments(placing)
	added := make([]refs.Target, 0, len(placing))
	for _, target := range placing {
		added = append(append(added, target), b.textComments[target].blocks...)
	}
	if err := b.readFacts(added); err != nil {
		return err
	}
	b.keepTargets(slices.Values(added))
	return nil
}

// errOtherTextPaged is a read with no view, or with kind, whose comments on the text of the nodes
// of other issues would take a place on its comment page from a comment its walk took
// (pageOtherText): readIssueTree reads it again with those comments in its page from its start
// (otherText).
var errOtherTextPaged = errors.New("the comments on the text of other issues' nodes take places on the read's comment page")

// pageOtherText pages the comments on the text of the nodes of other issues the read holds
// (readOtherText), those older than the read's position, which count toward its one page as the
// issue's own do. A position past the end (pastEnd) that none of them follows is 400
// INVALID_QUERY. A view pages them with its own comments on text (pageViewComments). The read with
// no view and the read with kind chose their page, whose conversation comments the walk takes,
// before they knew the others (mergeCommentPage): each of them stands on that page (textPage)
// where the page and they hold at most issueTreeCommentPageSize comments and no older comment
// remains, and all of them stand on a later page where older comments remain and each is older
// than the page's oldest; otherwise one would take a place from a comment of the page, and the
// read is read again with them merged into its page (errOtherTextPaged). A read again (otherText)
// paged them already.
func (b *issueTreeBuilder) pageOtherText() error {
	if b.otherText != nil {
		return nil
	}
	var others []refs.CommentPosition
	for _, target := range b.textOrder {
		text := b.textComments[target]
		if b.textThreads[text.head].issue != "" && commentOlder(text.madeAt, target.ID, b.before) {
			others = append(others, refs.CommentPosition{MadeAt: text.madeAt, ID: target.ID})
		}
	}
	if b.pastEnd && len(others) == 0 {
		return errorf(http.StatusBadRequest, "INVALID_QUERY", "%s", commentsBeforeRefusal(b.key))
	}
	if b.skeleton == nil || len(others) == 0 {
		return nil
	}
	page := b.skeleton.Comments
	switch {
	case page.Next == nil && len(page.IDs)+len(b.textPage)+len(others) <= issueTreeCommentPageSize:
		for _, other := range others {
			b.textPage[other.ID] = true
		}
	case page.Next != nil && !slices.ContainsFunc(others, func(other refs.CommentPosition) bool {
		return !commentOlder(other.MadeAt, other.ID, page.Next)
	}):
	default:
		b.otherText = others
		return errOtherTextPaged
	}
	return nil
}
