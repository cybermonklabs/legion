package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// listComments answers an issue's comment list, scoped by ?artifact= to the comments anchored
// in one of its documents. Under order=activity it answers threads, and the artifact scope
// applies to the root so the page keeps its replies. With ?node_anchor=true each comment of the
// list or of the page carries the member node_anchor (answerCommentList).
func (s *server) listComments(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	nodeAnchors, err := wantsNodeAnchors(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	owner, artifactFilter := issueOwner(r.PathValue("key")), strings.TrimSpace(r.URL.Query().Get("artifact"))
	s.answerCommentList(w, r, owner, artifactFilter, r.PathValue("key"), nodeAnchors)
}

// wantsNodeAnchors reports whether the request asks for the member node_anchor on each comment
// whose anchor names a node or a block (this issue's spec R31): ?node_anchor=true. A deployed
// client parses a comment with the strict CommentSchema of packages/contracts, so only a caller
// that asks gets the member, and parses it with CommentWithNodeAnchorSchema. Any value but true and
// false is 400 INVALID_QUERY naming the parameter.
func wantsNodeAnchors(r *http.Request) (bool, error) {
	switch value := r.URL.Query().Get("node_anchor"); value {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, errorf(apicode.InvalidQuery, "node_anchor %q is neither true nor false", value)
	}
}

// nodeAnchoredComment is a comment as a read asked with ?node_anchor=true answers it: the comment
// as every read shapes it, and, where its anchor names a node or a block, node_anchor
// (model.CommentNodeAnchor). The comment page's rows hold it whether or not the read asked
// (commentThreadRow); without the parameter NodeAnchor is nil, which the encoding leaves out.
type nodeAnchoredComment struct {
	shapedComment
	NodeAnchor *model.CommentNodeAnchor `json:"node_anchor,omitempty"`
}

// nodeAnchoredComments is shaped, comments read for a caller that sent ?node_anchor=true, each
// with its node_anchor from anchors (loadNodeAnchors), in the same order. shaped's display trees
// are resolved first, since each comment is copied here.
func nodeAnchoredComments(shaped []shapedComment, anchors map[string]*model.CommentNodeAnchor) []nodeAnchoredComment {
	reads := make([]nodeAnchoredComment, len(shaped))
	for index := range shaped {
		reads[index] = nodeAnchoredComment{shapedComment: shaped[index], NodeAnchor: anchors[shaped[index].ID]}
	}
	return reads
}

// anchoredNodeStateExpr is the state a node-anchored comment's node answers: gone where the node is
// stale (refs.StaleOfKindSQL, which reads nothing for a node of a kind that cannot be stale), else
// the state of its graph_nodes row aliased row, live where there is none.
func anchoredNodeStateExpr(row, kindExpr, idExpr string) string {
	return `case when ` + refs.StaleOfKindSQL(kindExpr, idExpr) + ` then '` + graphstore.StateGone + `' else coalesce(` + row + `.state, '` + graphstore.StateLive + `') end`
}

// commentAnchorNodeSQL joins to the comments row c, as the lateral `named`, the node its anchor
// names - a node anchor's node (nodeAnchor, SQL text answering the comment's node anchor as its
// comment_node_anchors row holds it, null where it has none), and a document anchor's block,
// addressed as the block index addresses it (graphstore.AnchorBlockAddressSQL), its id null where
// the anchor names none - and that node's graph_nodes row as n, missing where the store holds none.
func commentAnchorNodeSQL(nodeAnchor string) string {
	return `
	cross join lateral (
		select case when ` + nodeAnchor + ` is not null then ` + nodeAnchor + `->>'node_kind' else '` + refs.BlockNodeKind + `' end as kind,
		       case when ` + nodeAnchor + ` is not null then ` + nodeAnchor + `->>'node_id' else ` + graphstore.AnchorBlockAddressSQL("c") + ` end as id
	) named
	left join graph_nodes n on n.kind = named.kind and n.id = named.id`
}

// commentHoldsNodeAnchorSQL is true of the comments row aliased comment where it holds a node
// anchor: its comment_node_anchors row, probed by the comment's id.
func commentHoldsNodeAnchorSQL(comment string) string {
	return `exists (select 1 from comment_node_anchors na where na.comment_id = ` + comment + `.id)`
}

// anchoredNodeStateSQL is the state the node commentAnchorNodeSQL names answers
// (anchoredNodeStateExpr).
var anchoredNodeStateSQL = anchoredNodeStateExpr(`n`, `named.kind`, `named.id`)

// nodeAnchorsStatement is the node each comment $1 names whose anchor names one
// (commentAnchorNodeSQL), with the node's state (anchoredNodeStateSQL), the anchor's quote, its
// occurrence, null for a document anchor, which stores none, and its orphaned mark as stored. It
// reads each comment's node anchor by the comment's id.
var nodeAnchorsStatement = `
	select c.id::text, named.kind, named.id, ` + anchoredNodeStateSQL + `,
	       coalesce(case when na.node_anchor is not null then na.node_anchor->>'quote' else c.anchor->>'quote' end, ''),
	       case when na.node_anchor is not null then (na.node_anchor->>'occurrence')::int end,
	       coalesce(case when na.node_anchor is not null then (na.node_anchor->>'orphaned')::boolean
	                     else (c.anchor->>'orphaned')::boolean end, false)
	from comments c
	left join comment_node_anchors na on na.comment_id = c.id` + commentAnchorNodeSQL(`na.node_anchor`) + `
	where c.id = any($1::uuid[]) and named.id is not null`

// issueAnchoredNodesSQL is SQL text answering text: the md5 of the node each comment of the issue
// $1 names by its anchor, of that node's state, as nodeAnchorsStatement answers them, and of the
// comment's node anchor as its comment_node_anchors row holds it, one line per comment in the
// order of its id, and the empty text where no comment's anchor names a node. These are the parts
// of a node_anchor that no comments row holds (answerCommentList). It reaches the comments as the
// tree read reaches the issue's comments on text (textCommentsStatement): those anchored in a
// document of the issue through that document (comments_anchor_artifact), since an issue's comment
// is anchored in a document of its own issue alone (loadAnchorArtifact), and those on a node
// through the issue's node anchors (comment_node_anchors_issue), rather than through every
// comment of the issue. A comment anchored in a document holds no node anchor (resolveNodeAnchor).
var issueAnchoredNodesSQL = `(
	select coalesce(md5(string_agg(c.id::text || ' ' || named.kind || ' ' || named.id || ' ' || ` + anchoredNodeStateSQL + `
	                               || ' ' || coalesce(c.node_anchor::text, ''), E'\n' order by c.id)), '')
	from (
		select c.id, c.anchor, null::jsonb as node_anchor from artifacts a
		join comments c on (c.anchor->>'artifact_id')::uuid = a.id
		where a.issue_key = $1 and c.issue_key = $1
		union all
		select na.comment_id, null::jsonb, na.node_anchor from comment_node_anchors na
		where na.issue_key = $1
	) c` + commentAnchorNodeSQL(`c.node_anchor`) + `
	where named.id is not null)`

// loadNodeAnchors is the node_anchor of each of comments whose anchor names a node or a block
// (nodeAnchorsStatement), by comment id, read through q in one statement. A comment's row read
// (scanComment) carries no node anchor, so every comment is asked for, and the statement answers
// those whose anchor names a node or a block.
func loadNodeAnchors(ctx context.Context, q queryer, comments []model.Comment) (map[string]*model.CommentNodeAnchor, error) {
	anchors := map[string]*model.CommentNodeAnchor{}
	ids := make([]string, len(comments))
	for index, comment := range comments {
		ids[index] = comment.ID
	}
	if len(ids) == 0 {
		return anchors, nil
	}
	rows, err := q.Query(ctx, nodeAnchorsStatement, ids)
	if err != nil {
		return nil, fmt.Errorf("read the node anchors of %d comments: %w", len(ids), err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var anchor model.CommentNodeAnchor
		if err := rows.Scan(&id, &anchor.Node.Kind, &anchor.Node.ID, &anchor.Node.State, &anchor.Quote, &anchor.Occurrence, &anchor.Orphaned); err != nil {
			return nil, fmt.Errorf("read a comment's node anchor: %w", err)
		}
		anchors[id] = &anchor
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the node anchors of %d comments: %w", len(ids), err)
	}
	return anchors, nil
}

// answerCommentList answers one comment list - an issue's (listComments) or an unlinked
// document's (listArtifactComments) - in the order the activity feed answers a page of events
// (listIssueEvents): the validator is read first, in one statement over metadata, and the
// comments are loaded only for a reader that neither holds that validator nor can be written the
// bytes this server kept under it (list_answers.go). A warm read therefore builds nothing - no
// comment row, no mention, no delivery attempt, no display tree, no encode, no compression -
// which is what a validator over the answer's own bytes could never do, since the answer had to
// exist before its key was known.
//
// The validator stands on the list's watermark: a counter per comment-list owner that three
// deferred constraint triggers raise for every write of comments, comment_mentions and
// comment_deliveries (migration 20261106020619). It cannot stand on the issue's last_seq the way
// the feed's does, because a delivery claim and the resolution recorded before a send write a
// delivery row and append no event at all (comment_delivery.go), and a reader whose list now
// shows that attempt would be answered 304. Deferred to commit, the counter rises inside the
// writing transaction, so a reader sees the new rows and the new counter together or neither.
//
// last_seq is hashed in beside it for the one part of the answer those three tables do not
// decide: a reply that answers a block carries that block's reference, built from the owner's
// project key and the document's slug (refs.ReplyBlocks), and a rename of either moves the
// owner's event sequence without touching a comment row. The owner and the ?artifact= scope are
// in the hash too, and so is an issue's created_at, so no two lists of one deploy can be given
// one validator.
//
// created_at is there because an issue key comes back, and neither counter tells the issue that
// held it from the one that holds it now. The browser harness empties issues between scenarios
// and restarts each project's numbering, under a server process that keeps running
// (packages/dispatch/e2e/seed.ts), and it leaves comment_watermarks in place: a new issue under
// an old key with no comment of its own stands at the old list's count, and the two validators
// meet once its last_seq reaches the one the old list was read at. A database restored under a
// running process starts both counters again, and gives it the same reading. Either way its
// reader would be answered 304, or written the old issue's comments this server kept. The feed
// hashes the same stamp for the same reason (eventFeedETag). A document's list needs none, since
// its owner is a uuid that never comes back.
//
// Under ?node_anchor=true (nodeAnchors) each comment, of the list or of the page, carries its
// node_anchor (loadNodeAnchors), and the validator hashes the parameter and, beside the rest, the
// node each comment of the issue names by its anchor, that node's state and the comment's node
// anchor as its comment_node_anchors row holds it (issueAnchoredNodesSQL), the parts of a
// node_anchor that no comments row holds. A write of a node's state appends no event and writes no
// comment row (writeNodeState), so neither counter moves for it, and a document anchor's block is
// spelled from its document's room. The refresh and the node DELETE that orphan a node anchor
// write its comment_node_anchors row and no comments row (docs.NodeAnchorOrphans), so the
// watermark does not move for its orphaned mark either; a document anchor's quote and orphaned mark
// are the comment's own row, which the watermark covers. With the parameter in the hash, a reader
// holding the validator of the answer without it is answered this one whole, never 304, and the
// kept answer, whose key holds its ETag, is never the other's.
//
// name is the owner as the request spells it: the key the kept answer is filed under beside its
// ETag, and the subject the display tree read is logged against.
//
// A list at a cut is read whole every time, as a page of the feed at a cut is (listIssueEvents):
// it reads no basis (readCommentListBasis), whose counters keep no history, and nothing kept, and
// it goes out under an ETag over the cut and its own bytes, kept under no key
// (writePastListAnswer). An issue's list at a cut answers no page of threads
// (refuseThreadPageAtCut).
func (s *server) answerCommentList(w http.ResponseWriter, r *http.Request, owner owner, artifactFilter, name string, nodeAnchors bool) {
	var page *threadPage
	if owner.IssueKey != nil {
		// Only the issue route accepts paging parameters, and only at the present.
		if refuseThreadPageAtCut(w, r) {
			return
		}
		var err error
		page, err = parseThreadPage(r.URL.Query(), "in")
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	trees := wantsDisplayTrees(r)
	cut, atCut := asof.CutFrom(r.Context())
	var key listAnswerKey
	ownerHeld := false
	if !atCut {
		basis, err := s.readCommentListBasis(r.Context(), owner, nodeAnchors)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		etag := s.commentListETag(owner, artifactFilter, basis, trees, page, nodeAnchors)
		if answerNotModified(w, r, etag) {
			return
		}
		key = listAnswerKeyFor(r, commentListRoute, name, etag)
		if s.listAnswers.answer(w, key) {
			return
		}
		ownerHeld = basis.ownerHeld
	}
	// The answer is kept and handed to every reader whose request names this owner and ETag
	// (listAnswers), so it is read as everyReader: one reader's view of a block reserved for its
	// author must never be the answer kept for the next.
	var reads any
	var err error
	if page == nil {
		reads, err = s.readCommentList(r.Context(), owner, artifactFilter, trees, nodeAnchors)
	} else {
		reads, err = s.readCommentThreadPage(r.Context(), *owner.IssueKey, artifactFilter, *page, trees, nodeAnchors)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	encoded, err := encodeListAnswer(reads)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if atCut {
		s.writePastListAnswer(w, r, cut, encoded, trees)
		return
	}
	s.writeListAnswer(w, key, encoded, ownerHeld)
}

// readCommentList is the comments of owner, scoped by artifactFilter, as the list answers them,
// read as everyReader (answerCommentList): each shaped as the dashboard reads it, as the records
// at the cut give it where the request reads at one (commentsAtTheCut), and under nodeAnchors each
// with its node_anchor (nodeAnchoredComments).
func (s *server) readCommentList(ctx context.Context, owner owner, artifactFilter string, trees, nodeAnchors bool) (any, error) {
	comments, err := s.loadOwnerComments(ctx, s.deps.Store.Pool, everyReader, owner, artifactFilter)
	if err != nil {
		return nil, err
	}
	if _, err := s.commentsAtTheCut(ctx, comments, elementsOf(""), trees); err != nil {
		return nil, err
	}
	var anchors map[string]*model.CommentNodeAnchor
	if nodeAnchors {
		if anchors, err = loadNodeAnchors(ctx, s.deps.Store.Pool, comments); err != nil {
			return nil, err
		}
	}
	reader := s.readDisplayTrees(ctx, trees)
	shaped := shapedComments(comments, reader)
	reader.resolve()
	if !nodeAnchors {
		return shaped, nil
	}
	return nodeAnchoredComments(shaped, anchors), nil
}

// commentListBasis is what a comment list's validator is built on (commentListETag), with whether
// a row holds the list's owner at all.
type commentListBasis struct {
	watermark     int64     // the list's own counter, which every write the list shows raises
	lastSeq       int64     // the newest event sequence of the list's owner
	createdAt     time.Time // an issue's, which tells it from every other issue to hold its key
	anchoredNodes string    // under ?node_anchor=true, the digest of issueAnchoredNodesSQL
	ownerHeld     bool
}

// issueCommentListBasisSQL is readCommentListBasis's statement of an issue's list: its watermark,
// its last_seq, its created_at, anchored, SQL text answering the digest of the list's anchored
// nodes, and whether an issue holds the key. The issue's row is read once, joined to a one-row
// table so that a key no issue holds still answers a row.
func issueCommentListBasisSQL(anchored string) string {
	return `
		select coalesce((select seq from comment_watermarks where issue_key = $1), 0),
		       coalesce(i.last_seq, 0), i.created_at, ` + anchored + `, i.key is not null
		from (values (1)) as one(x) left join issues i on i.key = $1`
}

// issueCommentListBasis and issueNodeAnchoredCommentListBasis are an issue's list's basis
// statement for a reader that does not send ?node_anchor=true, which reads no node, and for one
// that does, which reads the digest of its anchored nodes (issueAnchoredNodesSQL).
var (
	issueCommentListBasis             = issueCommentListBasisSQL(`''`)
	issueNodeAnchoredCommentListBasis = issueCommentListBasisSQL(issueAnchoredNodesSQL)
)

// readCommentListBasis reads a comment list's basis in one statement, under nodeAnchors with the
// digest of an issue's anchored nodes; a document's list takes no ?node_anchor
// (listArtifactComments). Each counter reads 0 and the stamp the zero time where no row answers -
// an owner nothing has written carries no counter, a document has no stamp, and a key no issue
// holds answers the empty list rather than a refusal, as this route has always done - so a list
// never written and one whose owner does not exist are one case in the answer. They are two for
// the server's own keeping: the empty list of an owner no row holds is kept under no key, since
// that key is the path the caller spelled (writeListAnswer).
func (s *server) readCommentListBasis(ctx context.Context, owner owner, nodeAnchors bool) (commentListBasis, error) {
	var query, value string
	switch {
	case owner.IssueKey != nil:
		query, value = issueCommentListBasis, *owner.IssueKey
		if nodeAnchors {
			query = issueNodeAnchoredCommentListBasis
		}
	case owner.ArtifactID != nil:
		query, value = `
			select coalesce((select seq from comment_watermarks where artifact_id = $1), 0),
			       coalesce((select max(seq) from events where artifact_id = $1), 0),
			       null::timestamptz, '',
			       exists(select 1 from artifacts where id = $1)
		`, *owner.ArtifactID
	default:
		return commentListBasis{}, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	var basis commentListBasis
	var createdAt *time.Time
	if err := s.deps.Store.Pool.QueryRow(ctx, query, value).Scan(&basis.watermark, &basis.lastSeq, &createdAt, &basis.anchoredNodes, &basis.ownerHeld); err != nil {
		return commentListBasis{}, fmt.Errorf("read the comment list's watermark: %w", err)
	}
	basis.createdAt = timeOrZero(createdAt)
	return basis, nil
}

// commentListETag is a comment list answer's validator: the list it is of and its basis
// (commentListBasis), closed with the lines both lists' ETags carry (listETag): one line per
// part, then the hash of them. Unlike the feed's, it names its owner, so two lists standing at
// one count never share a validator. An issue's key alone does not name it, since a new issue
// takes the key of one gone (answerCommentList), so its created_at is written beside the key as
// eventFeedETag writes it.
func (s *server) commentListETag(owner owner, artifactFilter string, basis commentListBasis, trees bool, page *threadPage, nodeAnchors bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "issue=%s\ncreated=%d\nartifact=%s\nfilter=%s\nwatermark=%d\nlast_seq=%d\n",
		deref(owner.IssueKey), basis.createdAt.UnixMicro(), deref(owner.ArtifactID), artifactFilter, basis.watermark, basis.lastSeq)
	if page != nil {
		before := ""
		if page.before != nil {
			before = page.before.cursor()
		}
		_, _ = fmt.Fprintf(hash, "order=activity\nlimit=%d\nbefore=%q\nauthor=%q\nperson=%q\n",
			page.limit, before, page.author, page.person)
	}
	if nodeAnchors {
		_, _ = fmt.Fprintf(hash, "node_anchor=true\nanchored_nodes=%s\n", basis.anchoredNodes)
	}
	return s.listETag(hash, trees)
}

// loadOwnerComments is every comment of owner, oldest first, with what hydrateCommentSideTables
// adds to each (mentions, delivery attempts, the block a reply answers) as who may see it, as
// /api/v1's lists answer them whole.
func (s *server) loadOwnerComments(ctx context.Context, q queryer, who model.Actor, owner owner, artifactFilter string) ([]model.Comment, error) {
	comments, err := readOwnerComments(ctx, q, owner, artifactFilter)
	if err != nil {
		return nil, err
	}
	return s.hydrateCommentSideTables(ctx, q, who, comments)
}

// readOwnerComments is every comment of owner, oldest first, its rows alone: a /api/v2 list
// hydrates the page it answers (hydrateCommentSideTables reads the side tables of only the
// comments it is given), and none of the rows before or after it.
func readOwnerComments(ctx context.Context, q queryer, owner owner, artifactFilter string) ([]model.Comment, error) {
	var ownerColumn, ownerValue string
	switch {
	case owner.IssueKey != nil:
		ownerColumn, ownerValue = "issue_key", *owner.IssueKey
	case owner.ArtifactID != nil:
		ownerColumn, ownerValue = "artifact_id", *owner.ArtifactID
	default:
		return nil, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	rows, err := q.Query(ctx, fmt.Sprintf(`
		select `+commentColumns+`
		from comments
		where %s = $1 and ($2 = '' or anchor->>'artifact_id' = $2)
		order by created_at, id
	`, ownerColumn), ownerValue, artifactFilter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	comments := []model.Comment{}
	for rows.Next() {
		comment, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		comments = append(comments, comment)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return comments, nil
}

func commentHasOwner(comment model.Comment, owner owner) bool {
	if owner.IssueKey != nil {
		return comment.IssueKey != nil && *comment.IssueKey == *owner.IssueKey
	}
	return owner.ArtifactID != nil && comment.ArtifactID != nil && *comment.ArtifactID == *owner.ArtifactID
}

// commentRead is the body GET /api/v1/comments/{id} answers, and the read GET
// /api/v2/comments/{id} builds its own answer from (readCommentThread, getCommentV2).
type commentRead struct {
	Comment shapedComment   `json:"comment"`
	Replies []shapedComment `json:"replies"`
}

// nodeAnchoredCommentRead is the body GET /api/v1/comments/{id}?node_anchor=true answers: the
// comment with its node_anchor where its anchor names a node or a block (this issue's spec R31),
// and its replies, which carry no anchor, as commentRead answers them.
type nodeAnchoredCommentRead struct {
	Comment nodeAnchoredComment `json:"comment"`
	Replies []shapedComment     `json:"replies"`
}

func (s *server) getComment(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	nodeAnchors, err := wantsNodeAnchors(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	read, err := s.readCommentThread(r.Context(), who, r.PathValue("id"), wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Under ?node_anchor=true the comment carries its node_anchor where its anchor names a node or
	// a block (loadNodeAnchors); its replies carry no anchor.
	if nodeAnchors {
		anchors, err := loadNodeAnchors(r.Context(), s.deps.Store.Pool, []model.Comment{read.Comment.Comment})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, nodeAnchoredCommentRead{
			Comment: nodeAnchoredComment{shapedComment: read.Comment, NodeAnchor: anchors[read.Comment.Comment.ID]},
			Replies: read.Replies,
		})
		return
	}
	WriteJSON(w, http.StatusOK, read)
}

// readCommentThread is the comment id names with its mentions, its delivery attempts and its
// anchor's block position, and every comment replying to it, as who may see them, as GET
// /api/v1/comments/{id} and GET /api/v2/comments/{id} both read it; a comment that does not exist
// is pgx.ErrNoRows.
func (s *server) readCommentThread(ctx context.Context, who model.Actor, id string, trees bool) (commentRead, error) {
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, id)
	if err != nil {
		return commentRead{}, err
	}
	comments, err := s.hydrateCommentSideTables(ctx, s.deps.Store.Pool, who, []model.Comment{comment})
	if err != nil {
		return commentRead{}, err
	}
	query := focusedReplyChainQuery
	if comment.ReplyTo == nil && comment.AskID == nil {
		query = fmt.Sprintf(replyChainQuery, "reply_to")
	}
	replies, err := s.readReplyChain(ctx, s.deps.Store.Pool, who, query, comment.ID)
	if err != nil {
		return commentRead{}, err
	}
	// At a cut one call reads the comment and its replies: the comment at /comment, each reply
	// at /replies/<n>. It answers whether no record gives the block id of the comment's anchor at
	// the cut, which anchorAtTheCut takes to leave out the place of the comment's block.
	var undatedBlocks map[string]bool
	if _, atCut := asof.CutFrom(ctx); atCut {
		thread := append([]model.Comment{comments[0]}, replies...)
		reply := elementsOf("/replies")
		undatedBlocks, err = s.commentsAtTheCut(ctx, thread, func(index int) string {
			if index == 0 {
				return "/comment"
			}
			return reply(index - 1)
		}, trees)
		if err != nil {
			return commentRead{}, err
		}
	}
	if !anchorAtTheCut(ctx, comments[0].Anchor, "/comment", undatedBlocks[comments[0].ID]) {
		comments[0].AnchorPosition, err = s.anchorBlock(ctx, comments[0].Anchor)
		if err != nil {
			return commentRead{}, err
		}
	}
	reader := s.readDisplayTrees(ctx, trees)
	read := commentRead{Replies: shapedComments(replies, reader)}
	read.Comment.Comment = comments[0]
	read.Comment.shape(reader)
	reader.resolve()
	return read, nil
}

// replyChainQuery is every comment transitively replying to the row(s) matching
// "<seedColumn> = $1", oldest first; %s is that seed column. comments.reply_to has no
// acyclicity constraint, so the walk unions on the visited row: a cycle repeats a row already
// in the set and adds nothing, rather than spinning the request. query_plan_test.go plans
// this exact text, so the plan it checks is the one the server runs.
const replyChainQuery = `
		with recursive replies as (
			select ` + commentThreadColumns + `
			from comments c where c.%s = $1
			union
			select ` + commentThreadColumns + `
			from comments c join replies r on c.reply_to = r.id
		)
		select ` + commentColumns + `
		from replies
		order by created_at, id`

// focusedReplyChainQuery follows direct answers below a comment within a thread. A
// newer reply stores the thread head in reply_to and the comment it answers in
// answers. The reply_to edges also reach older replies without an answers value.
const focusedReplyChainQuery = `
		with recursive replies as (
			select ` + commentThreadColumns + `
			from comments c where c.answers = $1 or c.reply_to = $1
			union
			select ` + commentThreadColumns + `
			from comments c join replies r on c.answers = r.id or c.reply_to = r.id
		)
		select ` + commentColumns + `
		from replies
		order by created_at, id`

// inboxAskReplyChainsQuery hydrates every Inbox card's thread in one walk: the same recursion
// as replyChainQuery, seeded from a set of asks and carrying the ask each row belongs to, so a
// comment under two asks yields one row per ask. Planned by query_plan_test.go too.
const inboxAskReplyChainsQuery = `
		with recursive replies as (
			select c.ask_id as thread_id, ` + commentThreadColumns + `
			from comments c
			where c.ask_id = any($1::uuid[])
			union
			select r.thread_id, ` + commentThreadColumns + `
			from comments c join replies r on c.reply_to = r.id
		)
		select ` + commentColumns + `, thread_id::text
		from replies
		order by thread_id, created_at, id`

// loadReplyChain returns every comment transitively replying to the row(s)
// matching "<seedColumn> = seedValue", ordered oldest first, each reply's block read for who.
// seedColumn selects the thread root: "reply_to" for a comment's own replies, "ask_id"
// for an ask's directly-replying comments (plus, either way, every comment
// that replies to one of those via reply_to). seedColumn is caller-controlled
// and never derived from request input.
func (s *server) loadReplyChain(ctx context.Context, q queryer, who model.Actor, seedColumn, seedValue string) ([]model.Comment, error) {
	return s.readReplyChain(ctx, q, who, fmt.Sprintf(replyChainQuery, seedColumn), seedValue)
}

func (s *server) readReplyChain(ctx context.Context, q queryer, who model.Actor, query, seedValue string) ([]model.Comment, error) {
	rows, err := q.Query(ctx, query, seedValue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	replies := []model.Comment{}
	for rows.Next() {
		reply, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		replies = append(replies, reply)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return s.hydrateCommentSideTables(ctx, q, who, replies)
}

// withReply is replies, a chain loadReplyChain read, with reply, a reply to the chain's root this
// transaction has queued the insert of and the table does not hold yet, in the place the chain's
// query would have returned it: ordered by created_at, then id (a uuid orders as its canonical
// text does).
func withReply(replies []model.Comment, reply model.Comment) []model.Comment {
	index, _ := slices.BinarySearchFunc(replies, reply, func(stored, added model.Comment) int {
		if order := stored.CreatedAt.Compare(added.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(stored.ID, added.ID)
	})
	return slices.Insert(replies, index, reply)
}

func (s *server) loadComment(ctx context.Context, q queryer, id string) (model.Comment, error) {
	return scanComment(q.QueryRow(ctx, `
		select `+commentColumns+`
		from comments where id = $1
	`, id))
}

// loadOwnedComment reads a comment and refuses one that is not on this owner, with the 400 every
// reply_to walk answers. It locks no row: the caller holds the owner's lock (requireOpenOwner),
// which every writer of a comment takes before it reads one, so the comment cannot change under
// the caller until it commits.
func (s *server) loadOwnedComment(
	ctx context.Context, tx pgx.Tx, owner owner, id string,
) (model.Comment, error) {
	comment, err := s.loadComment(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !commentHasOwner(comment, owner)) {
		return model.Comment{}, errorf(apicode.InvalidComment, "reply_to must identify a comment on this owner")
	}
	if err != nil {
		return model.Comment{}, err
	}
	return comment, nil
}

// commentColumns is the comments select list scanComment reads, in scan order.
const commentColumns = `id::text, issue_key, artifact_id::text, author, body, anchor, reply_to::text, ask_id::text, turn, resolved, resolved_by, resolved_at, edited_at, suggestion, created_at, replies_to_block, answers::text, deleted_at, deleted_by`

// commentThreadColumns is commentColumns without the ::text casts, qualified to the comments
// alias `c`. A recursive walk joins c.reply_to to the visited row's id, so those columns have
// to stay uuid inside the CTE; and a recursive union cannot take c.* because comments.search
// is a tsvector, which has no hash operator.
const commentThreadColumns = `c.id, c.issue_key, c.artifact_id, c.author, c.body, c.anchor, c.reply_to,
		c.ask_id, c.turn, c.resolved, c.resolved_by, c.resolved_at, c.edited_at, c.suggestion, c.created_at, c.replies_to_block,
		c.answers, c.deleted_at, c.deleted_by`

func scanComment(row pgx.Row, extra ...any) (model.Comment, error) {
	var comment model.Comment
	var author, anchor, resolvedBy, suggestion, deletedBy []byte
	var resolvedAt, editedAt, deletedAt *time.Time
	destinations := []any{
		&comment.ID, &comment.IssueKey, &comment.ArtifactID, &author, &comment.Body, &anchor, &comment.ReplyTo, &comment.AskID, &comment.Turn, &comment.Resolved,
		&resolvedBy, &resolvedAt, &editedAt, &suggestion, &comment.CreatedAt, &comment.RepliesToBlock, &comment.Answers, &deletedAt, &deletedBy,
	}
	destinations = append(destinations, extra...)
	if err := row.Scan(destinations...); err != nil {
		return model.Comment{}, err
	}
	if err := json.Unmarshal(author, &comment.Author); err != nil {
		return model.Comment{}, fmt.Errorf("decode comment author: %w", err)
	}
	if len(anchor) > 0 {
		var value model.Anchor
		if err := model.DecodeAnchor(anchor, &value); err != nil {
			return model.Comment{}, fmt.Errorf("decode comment anchor: %w", err)
		}
		comment.Anchor = &value
	}
	if len(resolvedBy) > 0 {
		var value model.Actor
		if err := json.Unmarshal(resolvedBy, &value); err != nil {
			return model.Comment{}, fmt.Errorf("decode comment resolved_by: %w", err)
		}
		comment.ResolvedBy = &value
	}
	var err error
	if comment.DeletedAt, comment.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return model.Comment{}, err
	}
	comment.ResolvedAt = timestampPtr(resolvedAt)
	comment.EditedAt = timestampPtr(editedAt)
	if len(suggestion) > 0 {
		var value model.Suggestion
		if err := json.Unmarshal(suggestion, &value); err != nil {
			return model.Comment{}, fmt.Errorf("decode comment suggestion: %w", err)
		}
		comment.Suggestion = &value
	}
	comment.Mentions = []model.Mention{}
	comment.Deliveries = []model.CommentDelivery{}
	return comment, nil
}

// hydrateCommentSideTables loads mentions, delivery attempts and the block each reply answers once
// per comment page, avoiding a per-comment query while keeping all reads of a Comment's visible
// delivery state consistent.
func (s *server) hydrateCommentSideTables(ctx context.Context, q queryer, who model.Actor, comments []model.Comment) ([]model.Comment, error) {
	ids := make([]string, len(comments))
	replies := make([]*model.Comment, len(comments))
	for index := range comments {
		ids[index] = comments[index].ID
		replies[index] = &comments[index]
	}
	mentions, err := s.loadCommentMentions(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	deliveries, err := s.loadCommentDeliveries(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	if err := hydrateCommentReplyBlocks(ctx, q, who, replies...); err != nil {
		return nil, err
	}
	for index := range comments {
		comments[index].Mentions = mentions[comments[index].ID]
		comments[index].Deliveries = deliveries[comments[index].ID]
	}
	return comments, nil
}

// hydrateWrittenComment is the comment a write answers, with the side tables GET
// /api/v1/comments/{id} and GET /api/v2/comments/{id} read it with (hydrateCommentSideTables): its
// mentions, its delivery attempts and the block it replies to, read for who, the writer the answer
// goes to. A write calls it on its own transaction, tx, in its read phase, before Commit runs its
// queued writes, so a read that fails ends the request with nothing written. The rows it reads are
// ones no write that answers this way queues a change to, but for the delete's settle of the
// attempts still pending, which the delete sets in what this returns as its settle leaves them
// (deleteCommentAs). The anchor's position stays out: readCommentThread computes it from the
// document, and no side table holds it.
func (s *server) hydrateWrittenComment(ctx context.Context, tx pgx.Tx, who model.Actor, comment model.Comment) (model.Comment, error) {
	comments, err := s.hydrateCommentSideTables(ctx, tx, who, []model.Comment{comment})
	if err != nil {
		return model.Comment{}, err
	}
	return comments[0], nil
}

// freshComment is one comment as GET /api/v1/comments/{id} and GET /api/v2/comments/{id} read it
// for who and a write of it answers it (hydrateWrittenComment): the row with its mentions, its
// delivery attempts and the block it replies to, read now from the pool.
func (s *server) freshComment(ctx context.Context, who model.Actor, id string) (model.Comment, error) {
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, id)
	if err != nil {
		return model.Comment{}, err
	}
	comments, err := s.hydrateCommentSideTables(ctx, s.deps.Store.Pool, who, []model.Comment{comment})
	if err != nil {
		return model.Comment{}, err
	}
	return comments[0], nil
}

// rereadComment is the keyedReread of each route that answers one comment shaped for the
// dashboard - its edit, resolve, reopen, accept and reject, PATCH /api/v1/comments/{id} and the
// POSTs of /api/v1, and PATCH /api/v2/comments/{id} and PUT /api/v2/comments/{id}/state: the
// comment as it stands now, read for the caller the repeat answers (freshComment), shaped as those
// routes shape it, an accept's lost kept from the first answer.
func (s *server) rereadComment(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.freshComment(r.Context(), who, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRefreshed(w, r, status, stored, newShapedComment(comment, wantsDisplayTrees(r)))
}

// rereadCommentReply is the keyedReread of POST /api/v1/comments/{id}/reply and POST
// /api/v2/comments/{id}/replies, whose answer is the reply, not the comment the path names: a reply
// the session posted (201) as rereadComment answers a comment, its ask_waiting_on kept, and the
// stored reply handed back for an attempt already answered (200) unshaped, as
// answerCommentDelivery answers it.
func (s *server) rereadCommentReply(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	if status == http.StatusCreated {
		s.rereadComment(w, r, id, status, stored)
		return
	}
	s.rereadDeletedComment(w, r, id, status, stored)
}

// rereadDeletedComment is the keyedReread of DELETE /api/v2/comments/{id}, whose answer is the
// comment as the delete left it, unshaped (deleteCommentAs): the comment as it stands now, read
// for the caller the repeat answers (freshComment). /api/v1 keys no DELETE (keyedMethod), so its
// route rereads nothing. rereadCommentReply answers a stored reply by it too.
func (s *server) rereadDeletedComment(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	comment, err := s.freshComment(r.Context(), who, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRefreshed(w, r, status, stored, comment)
}

func (s *server) loadCommentMentions(ctx context.Context, q queryer, commentIDs []string) (map[string][]model.Mention, error) {
	mentions := make(map[string][]model.Mention, len(commentIDs))
	for _, id := range commentIDs {
		mentions[id] = []model.Mention{}
	}
	if len(commentIDs) == 0 {
		return mentions, nil
	}
	rows, err := q.Query(ctx, `
		select comment_id::text, target, delivery, resolved_session_id
		from comment_mentions
		where comment_id = any($1::uuid[])
		order by comment_id, target
	`, commentIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var commentID string
		var mention model.Mention
		if err := rows.Scan(&commentID, &mention.Target, &mention.Delivery, &mention.SessionID); err != nil {
			return nil, err
		}
		mentions[commentID] = append(mentions[commentID], mention)
	}
	return mentions, rows.Err()
}

func (s *server) loadCommentDeliveries(ctx context.Context, q queryer, commentIDs []string) (map[string][]model.CommentDelivery, error) {
	deliveries := make(map[string][]model.CommentDelivery, len(commentIDs))
	for _, id := range commentIDs {
		deliveries[id] = []model.CommentDelivery{}
	}
	if len(commentIDs) == 0 {
		return deliveries, nil
	}
	rows, err := q.Query(ctx, `
		select `+commentDeliveryColumns+`
		from comment_deliveries
		where comment_id = any($1::uuid[])
		order by comment_id, target, attempt
	`, commentIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		delivery, err := scanCommentDelivery(rows)
		if err != nil {
			return nil, err
		}
		deliveries[delivery.CommentID] = append(deliveries[delivery.CommentID], delivery)
	}
	return deliveries, rows.Err()
}
