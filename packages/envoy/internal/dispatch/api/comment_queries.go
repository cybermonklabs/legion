package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// listComments answers an issue's comment list, scoped by ?artifact= to the comments anchored
// in one of its documents. Under order=activity it answers threads, and the artifact scope
// applies to the root so the page keeps its replies.
func (s *server) listComments(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	s.answerCommentList(
		w, r,
		issueOwner(r.PathValue("key")),
		strings.TrimSpace(r.URL.Query().Get("artifact")),
		r.PathValue("key"),
	)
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
// comment_deliveries (migrations 20261106020619 and 20261213074229), and that the index of a
// comment's or an ask's blocks raises by marking each reply that names a block whose text it
// changed (refs.ItemIndexing.Queue): a reply carries the text of the block it answers, read from
// the blocks the index writes (hydrateCommentReplyBlocks), and the block-index reconciliation and
// the restoration of a decided ask's wording write them with no event and no row of the three
// tables. It cannot stand on the issue's last_seq the way the feed's does, because a delivery
// claim and the resolution recorded before a send write a delivery row and append no event at all
// (comment_delivery.go), and a reader whose list now shows that attempt would be answered 304.
// Deferred to commit, the triggers' counter rises inside the writing transaction, and the index
// raises it in its own, so a reader sees the new rows and the new counter together or neither.
//
// last_seq is hashed in beside it for the one part of the answer those writes do not decide: a
// reply that answers a block carries that block's reference, built from the owner's
// project key and the document's slug (refs.ReplyBlocks), and a rename of either moves the
// owner's event sequence without touching a comment row. The owner and the ?artifact= scope are
// in the hash too, and so is an issue's created_at, so no two lists of one deploy can be given
// one validator.
//
// created_at is there because an issue key comes back, and neither counter tells the issue that
// held it from the one that holds it now. The browser harness empties issues between scenarios
// and restarts each project's numbering, under a server process that keeps running
// (packages/dispatch/e2e/reset.ts), and it leaves comment_watermarks in place: a new issue under
// an old key with no comment of its own stands at the old list's count, and the two validators
// meet once its last_seq reaches the one the old list was read at. Its reader would be answered
// 304, or written the old issue's comments this server kept. The feed hashes the same stamp for
// the same reason (eventFeedETag). A document's list needs none, since its owner is a uuid that
// never comes back.
//
// The transaction that last raised the watermark, the start of the database server and the
// identity of the tables and triggers that keep the list's history are in the hash too
// (commentListStamp), on an issue's list and a document's alike: a database taken back under a
// running process sets both counters back and keeps the issue's created_at, and the writes after
// it can bring both counters to a reading this process answered before, with other comments.
//
// name is the owner as the request spells it: the key the kept answer is filed under beside its
// ETag, and the subject the display tree read is logged against.
//
// A list at the present that asks for no page of threads, and that the kept answers cannot write,
// is built from the list this server kept at its last build, reading only the comments marked
// since (commentListAnswer).
//
// A list at a cut is read whole every time, as a page of the feed at a cut is (listIssueEvents):
// it reads no basis (readCommentListBasis), whose counters keep no history, and nothing kept, and
// it goes out under an ETag over the cut and its own bytes, kept under no key
// (writePastListAnswer). An issue's list at a cut answers no page of threads
// (refuseThreadPageAtCut).
func (s *server) answerCommentList(w http.ResponseWriter, r *http.Request, owner owner, artifactFilter, name string) {
	var page *threadPage
	if owner.IssueKey != nil {
		// Only the issue route accepts paging parameters, and only at the present.
		if refuseThreadPageAtCut(w, r) {
			return
		}
		var err error
		page, err = parseThreadPage(r.URL.Query(), "in", "none")
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	trees := wantsDisplayTrees(r)
	cut, atCut := asof.CutFrom(r.Context())
	var key listAnswerKey
	var basis commentListBasis
	if !atCut {
		var err error
		basis, err = s.readCommentListBasis(r.Context(), owner)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		etag := s.commentListETag(owner, artifactFilter, basis, trees, page)
		if answerNotModified(w, r, etag) {
			return
		}
		key = listAnswerKeyFor(r, commentListRoute, name, etag)
		if s.listAnswers.answer(w, key) {
			return
		}
		if page == nil {
			answer, err := s.commentListAnswer(r.Context(), owner, artifactFilter, name, trees, basis)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			s.writeCommentListAnswer(w, key, answer, basis.keeps())
			return
		}
	}
	// What is left is a page of threads at the present, kept and handed to every reader whose
	// request names this owner and ETag (listAnswers), and the whole list at a cut, kept under no
	// key. Both are read as everyReader: one reader's view of a block reserved for its author must
	// never be the answer kept for the next, and the list at a cut shows what the list at the
	// present shows every reader.
	var reads any
	var err error
	if page == nil {
		var comments []model.Comment
		comments, err = s.loadOwnerComments(r.Context(), s.deps.Store.Pool, everyReader, owner, artifactFilter)
		if err == nil {
			_, err = s.commentsAtTheCut(r.Context(), comments, elementsOf(""), trees)
		}
		if err == nil {
			reader := s.readDisplayTrees(r.Context(), trees)
			reads = shapedComments(comments, reader)
			reader.resolve()
		}
	} else {
		reads, err = s.readCommentThreadPage(r.Context(), *owner.IssueKey, artifactFilter, *page, trees)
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
	s.writeListAnswer(w, key, encoded, basis.keeps())
}

// commentListBasis is what a comment list's validator is built on (commentListETag), with whether
// a row holds the list's owner at all.
type commentListBasis struct {
	// commentListStamp is the list's own counter, which every write the list shows raises, the
	// transaction that last raised it, the start of the database server and the identity of the
	// tables and triggers that keep it.
	commentListStamp
	lastSeq   int64     // the newest event sequence of the list's owner
	createdAt time.Time // an issue's, which tells it from every other issue to hold its key
	ownerHeld bool
}

// keeps says whether what is built on b may be kept for later reads: a row holds its owner
// (writeKeptListAnswer says why that matters), and b has a storage another read can match.
func (b commentListBasis) keeps() bool {
	return b.ownerHeld && !b.unstored
}

// readCommentListBasis reads a comment list's basis in one statement. Each counter reads 0 and
// created_at the zero time where no row answers - an owner nothing has written carries no counter
// and a stamp of no transaction, a document has no created_at, and a key no issue holds answers
// the empty list rather than a refusal, as this route has always done - so a list never written
// and one whose owner does not exist are one case in the answer. They are two for the server's
// own keeping: the empty list of an owner no row holds is kept under no key, since that key is the
// path the caller spelled (writeKeptListAnswer). The issue's row and the watermark's are each read
// once, joined to a one-row table so that a key no row holds still answers a row.
func (s *server) readCommentListBasis(ctx context.Context, owner owner) (commentListBasis, error) {
	var query, value string
	switch {
	case owner.IssueKey != nil:
		query, value = `
			select `+commentListStampSQL+`,
			       coalesce(i.last_seq, 0), i.created_at, i.key is not null
			from (values (1)) as one(x)
			left join issues i on i.key = $1
			left join (select seq, xmin from comment_watermarks where issue_key = $1) w on true
		`, *owner.IssueKey
	case owner.ArtifactID != nil:
		query, value = `
			select `+commentListStampSQL+`,
			       coalesce((select max(seq) from events where artifact_id = $1), 0),
			       null::timestamptz,
			       exists(select 1 from artifacts where id = $1)
			from (values (1)) as one(x)
			left join (select seq, xmin from comment_watermarks where artifact_id = $1) w on true
		`, *owner.ArtifactID
	default:
		return commentListBasis{}, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	var basis commentListBasis
	var createdAt *time.Time
	if err := s.deps.Store.Pool.QueryRow(ctx, query, value).Scan(&basis.watermark, &basis.raisedBy, &basis.epoch, &basis.storage,
		&basis.lastSeq, &createdAt, &basis.ownerHeld); err != nil {
		return commentListBasis{}, fmt.Errorf("read the comment list's watermark: %w", err)
	}
	basis.settle()
	basis.createdAt = timeOrZero(createdAt)
	return basis, nil
}

// commentListETag is a comment list answer's validator: the list it is of and its basis
// (commentListBasis), closed with the lines both lists' ETags carry (listETag): one line per
// part, then the hash of them. Unlike the feed's, it names its owner, so two lists standing at
// one count never share a validator. An issue's key alone does not name it, since a new issue
// takes the key of one gone (answerCommentList), so its created_at is written beside the key as
// eventFeedETag writes it. The watermark alone names no state of the list either, since a
// database taken back under the server sets it back (commentListStamp), so the transaction that
// raised it, the start of the database server and the storage are written beside it.
func (s *server) commentListETag(owner owner, artifactFilter string, basis commentListBasis, trees bool, page *threadPage) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "issue=%s\ncreated=%d\nartifact=%s\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\n",
		deref(owner.IssueKey), basis.createdAt.UnixMicro(), deref(owner.ArtifactID), artifactFilter, basis.watermark, basis.raisedBy, basis.epoch,
		basis.storage, basis.lastSeq)
	if page != nil {
		before := ""
		if page.before != nil {
			before = page.before.cursor()
		}
		_, _ = fmt.Fprintf(hash, "order=activity\nlimit=%d\nbefore=%q\nauthor=%q\nperson=%q\n",
			page.limit, before, page.author, page.person)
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
	return queryOwnerComments(ctx, q, owner, artifactFilter, "")
}

// readOwnerCommentsAmong reads only the comments ids names. A comment that is gone or has moved
// off the list or out of its scope is absent, so updateCommentList drops its kept row.
func readOwnerCommentsAmong(ctx context.Context, q queryer, owner owner, artifactFilter string, ids []string) ([]model.Comment, error) {
	return queryOwnerComments(ctx, q, owner, artifactFilter, ` and id = any($3::uuid[])`, ids)
}

func queryOwnerComments(ctx context.Context, q queryer, owner owner, artifactFilter, among string, extra ...any) ([]model.Comment, error) {
	column, value, err := commentOwnerColumn(owner)
	if err != nil {
		return nil, err
	}
	args := append([]any{value, artifactFilter}, extra...)
	rows, err := q.Query(ctx, `
		select `+commentColumns+`
		from comments
		where `+column+` = $1 and ($2 = '' or anchor->>'artifact_id' = $2)`+among+`
		order by created_at, id
	`, args...)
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

// commentOwnerColumn is the column of a comments row that names owner, with the value it holds.
func commentOwnerColumn(owner owner) (column, value string, err error) {
	switch {
	case owner.IssueKey != nil:
		return "issue_key", *owner.IssueKey, nil
	case owner.ArtifactID != nil:
		return "artifact_id", *owner.ArtifactID, nil
	}
	return "", "", errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
}

func commentHasOwner(comment model.Comment, owner owner) bool {
	switch {
	case owner.IssueKey != nil:
		return comment.IssueKey != nil && *comment.IssueKey == *owner.IssueKey
	case owner.ArtifactID != nil:
		return comment.ArtifactID != nil && *comment.ArtifactID == *owner.ArtifactID
	case owner.SessionID != nil:
		return comment.IssueKey == nil && comment.ArtifactID == nil &&
			comment.DirectSessionID != nil && *comment.DirectSessionID == *owner.SessionID
	}
	return false
}

// commentRead is the body GET /api/v1/comments/{id} answers, and the read GET
// /api/v2/comments/{id} builds its own answer from (readCommentThread, getCommentV2).
type commentRead struct {
	Comment shapedComment   `json:"comment"`
	Replies []shapedComment `json:"replies"`
	// ReplacedSession names the session the reader replaced: the first recipient of the
	// requested role attempt, or the session of a direct conversation whose successor the
	// listener confirmed the reader as (admitsDirectPostReadAs).
	ReplacedSession string `json:"replaced_session,omitempty"`
}

type commentReadQuery struct {
	AsOf            string `query:"as_of"`
	DeliverySession string `query:"delivery_session"`
	DeliveryTarget  string `query:"delivery_target"`
	DeliveryAttempt int    `query:"delivery_attempt"`
}

func (s *server) getComment(w http.ResponseWriter, r *http.Request) {
	replaced, ok := s.admitsDirectPostReadAs(w, r)
	if !ok {
		return
	}
	if !s.requireAuthenticated(w, r) || !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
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
	read.ReplacedSession, err = s.commentDeliveryPredecessor(r, read.Comment)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if replaced != "" {
		read.ReplacedSession = replaced
	}
	WriteJSON(w, http.StatusOK, read)
}

// commentDeliveryPredecessor reads the authority for one accepted attempt at the current time.
// The attempt keeps its original recipient. Holding its role now is not proof of a handover.
func (s *server) commentDeliveryPredecessor(r *http.Request, comment shapedComment) (string, error) {
	if r.URL.RawQuery == "" {
		return "", nil
	}
	if _, historical := asof.CutFrom(r.Context()); historical {
		return "", nil
	}
	query := r.URL.Query()
	session, target := query.Get("delivery_session"), query.Get("delivery_target")
	attempt, err := strconv.Atoi(query.Get("delivery_attempt"))
	if session == "" || target == "" || err != nil || attempt < 1 {
		return "", nil
	}
	route, err := model.ParseRoute(target)
	if err != nil || route.Kind != "role" {
		return "", nil
	}
	actor, _, err := s.optionalActor(r)
	if err != nil || !actor.Proven || actor.Kind != "session" || actor.ID != session {
		return "", err
	}
	principal := s.callerPrincipal(r)
	if principal == "" {
		return "", nil
	}
	for _, delivery := range comment.Deliveries {
		old := delivery.SessionID
		if delivery.Target != target || delivery.Attempt != attempt {
			continue
		}
		if delivery.State == model.DeliveryStatePending {
			return "", errorf(apicode.EnvoyUnavailable, "Dispatch is still recording delivery attempt %d", attempt)
		}
		if old == nil || *old == session || !model.DeliveryTaken(delivery.State) {
			return "", nil
		}
		holder, err := s.lookUpRoleHolderReply(r.Context(), target, old, actor, principal)
		if err != nil {
			return "", err
		}
		if !holder.allows(target) {
			// The role may have moved after the relay chose this session. Retry so the
			// relay can send the kept frame to the new holder.
			return "", errorf(apicode.EnvoyUnavailable, "the listener does not name this session as the current role holder")
		}
		successors, err := s.deps.Envoy.Successors(r.Context(), *old)
		if errors.Is(err, dispatchenvoy.ErrUnavailable) || successors.ReadPending {
			return "", errorf(apicode.EnvoyUnavailable, "the listener could not yet confirm the role delivery handover")
		}
		if err != nil || (successors.Principal != "" && successors.Principal != principal) {
			return "", nil
		}
		if !slices.Contains(successors.Successors, session) || successors.Principal == "" {
			// A role's kept frames may arrive before the same-principal handover record.
			return "", errorf(apicode.EnvoyUnavailable, "the listener has not confirmed the role delivery handover")
		}
		return *old, nil
	}
	return "", nil
}

// readCommentThread is the comment id names with its mentions, its delivery attempts and its
// anchor's block position, and every comment replying to it, as who may see them, as GET
// /api/v1/comments/{id} and GET /api/v2/comments/{id} both read it; a comment that does not exist
// is pgx.ErrNoRows.
func (s *server) readCommentThread(ctx context.Context, who model.Actor, id string, trees bool) (commentRead, error) {
	comment, replies, err := s.readCommentThreadRows(ctx, s.deps.Store.Pool, who, id)
	if err != nil {
		return commentRead{}, err
	}
	return s.shapeCommentThread(ctx, comment, replies, trees)
}

// readCommentThreadWithBlocks is readCommentThread with the comment's blocks (itemBlocks), as GET
// /api/v2/comments/{id}?include=blocks reads them. The rows of both are read in one read-only
// transaction at repeatable read, so the body the answer carries is the body its revision and its
// blocks are of. A client that edits from this answer sends that revision back as base_revision
// beside the block ids it carries: read apart, a save that committed between the two reads paired
// the body from before it with the save's revision, and the ids carried at that revision were
// placed on a body their editor never read. GET /api/v2/comments/{id}/body reads its body the
// same way (readCommentBody). The answer is shaped once the transaction has ended
// (shapeCommentThread), since the shaping reads the pool, which a request that holds a
// transaction may not (poolguard.ErrNestedAcquire), and the document service.
func (s *server) readCommentThreadWithBlocks(ctx context.Context, who model.Actor, id string, trees bool) (commentRead, *model.ItemBlocks, error) {
	var comment model.Comment
	var replies []model.Comment
	var blocks model.ItemBlocks
	err := pgx.BeginTxFunc(ctx, s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if comment, replies, err = s.readCommentThreadRows(ctx, tx, who, id); err != nil {
			return err
		}
		blocks, err = s.itemBlocks(ctx, tx, who, refs.ItemComment, id)
		return err
	})
	if err != nil {
		return commentRead{}, nil, err
	}
	read, err := s.shapeCommentThread(ctx, comment, replies, trees)
	if err != nil {
		return commentRead{}, nil, err
	}
	return read, &blocks, nil
}

// readCommentThreadRows is the rows readCommentThread answers, read through q: the comment id
// names with its side tables (hydrateCommentSideTables), and every comment replying to it with
// theirs, oldest first; a comment that does not exist is pgx.ErrNoRows.
func (s *server) readCommentThreadRows(ctx context.Context, q queryer, who model.Actor, id string) (model.Comment, []model.Comment, error) {
	comment, err := s.loadComment(ctx, q, id)
	if err != nil {
		return model.Comment{}, nil, err
	}
	comments, err := s.hydrateCommentSideTables(ctx, q, who, []model.Comment{comment})
	if err != nil {
		return model.Comment{}, nil, err
	}
	query := focusedReplyChainQuery
	if comment.ReplyTo == nil && comment.AskID == nil {
		query = fmt.Sprintf(replyChainQuery, "reply_to")
	}
	replies, err := s.readReplyChain(ctx, q, who, query, comment.ID)
	if err != nil {
		return model.Comment{}, nil, err
	}
	return comments[0], replies, nil
}

// shapeCommentThread is the answer readCommentThread makes of comment and its replies as
// readCommentThreadRows read them: at a cut, what the cut leaves out of each (commentsAtTheCut),
// the place of the comment's anchor's block (anchorBlock), and each shaped, with its display
// trees where trees asks for them.
func (s *server) shapeCommentThread(ctx context.Context, comment model.Comment, replies []model.Comment, trees bool) (commentRead, error) {
	// At a cut one call reads the comment and its replies: the comment at /comment, each reply
	// at /replies/<n>. It answers whether no record gives the block id of the comment's anchor at
	// the cut, which anchorAtTheCut takes to leave out the place of the comment's block.
	var undatedBlocks map[string]bool
	var err error
	if _, atCut := asof.CutFrom(ctx); atCut {
		thread := append([]model.Comment{comment}, replies...)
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
	if !anchorAtTheCut(ctx, comment.Anchor, "/comment", undatedBlocks[comment.ID]) {
		comment.AnchorPosition, err = s.anchorBlock(ctx, comment.Anchor)
		if err != nil {
			return commentRead{}, err
		}
	}
	reader := s.readDisplayTrees(ctx, trees)
	read := commentRead{Replies: shapedComments(replies, reader)}
	read.Comment.Comment = comment
	read.Comment.shape(reader)
	reader.resolve()
	return read, nil
}

// replyChainQuery returns comments matching "<seedColumn> = $1" and all their descendants,
// oldest first. It carries comment rows through the walk rather than fetching them again.
// UNION keeps each row once, even when a cycle or multiple paths reach it.
// query_plan_test.go explains this exact statement.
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
// reply_to walk answers. On an issue or a document it locks no row: the caller holds the owner's
// lock (requireOpenOwner), which every writer of a comment takes before it reads one, so the
// comment cannot change under the caller until it commits. A direct conversation has no owner
// lock, so a post of it is read after its own row's lock (lockDirectPost).
func (s *server) loadOwnedComment(
	ctx context.Context, tx pgx.Tx, owner owner, id string,
) (model.Comment, error) {
	if owner.SessionID != nil {
		if err := lockDirectPost(ctx, tx, id); err != nil {
			return model.Comment{}, err
		}
	}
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
const commentColumns = `id::text, issue_key, artifact_id::text, author, body, anchor, reply_to::text, ask_id::text, turn, resolved, resolved_by, resolved_at, edited_at, suggestion, created_at, replies_to_block, answers::text, deleted_at, deleted_by, direct_session_id, broadcast_id::text`

// commentThreadColumns is commentColumns without the ::text casts, qualified to the comments
// alias `c`. A recursive walk joins c.reply_to to the visited row's id, so those columns have
// to stay uuid inside the CTE; and a recursive union cannot take c.* because comments.search
// is a tsvector, which has no hash operator.
const commentThreadColumns = `c.id, c.issue_key, c.artifact_id, c.author, c.body, c.anchor, c.reply_to,
		c.ask_id, c.turn, c.resolved, c.resolved_by, c.resolved_at, c.edited_at, c.suggestion, c.created_at, c.replies_to_block,
		c.answers, c.deleted_at, c.deleted_by, c.direct_session_id, c.broadcast_id`

func scanComment(row pgx.Row, extra ...any) (model.Comment, error) {
	var comment model.Comment
	var author, anchor, resolvedBy, suggestion, deletedBy []byte
	var resolvedAt, editedAt, deletedAt *time.Time
	destinations := []any{
		&comment.ID, &comment.IssueKey, &comment.ArtifactID, &author, &comment.Body, &anchor, &comment.ReplyTo, &comment.AskID, &comment.Turn, &comment.Resolved,
		&resolvedBy, &resolvedAt, &editedAt, &suggestion, &comment.CreatedAt, &comment.RepliesToBlock, &comment.Answers, &deletedAt, &deletedBy,
		&comment.DirectSessionID, &comment.BroadcastID,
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

// hydrateCommentSideTables reads a page's mentions and delivery attempts in one statement,
// then loads the blocks its replies answer for who.
func (s *server) hydrateCommentSideTables(ctx context.Context, q queryer, who model.Actor, comments []model.Comment) ([]model.Comment, error) {
	if len(comments) == 0 {
		return comments, nil
	}
	if err := hydrateCommentSides(ctx, q, comments); err != nil {
		return nil, err
	}
	replies := make([]*model.Comment, len(comments))
	for index := range comments {
		replies[index] = &comments[index]
	}
	if err := hydrateCommentReplyBlocks(ctx, q, who, replies...); err != nil {
		return nil, err
	}
	return comments, nil
}

// hydrateCommentDeliveriesAndReplies is hydrateCommentSideTables for a writer that holds the
// comments' mentions already: the edit, whose own write decides them (editCommentAs,
// allMentions), so the mentions the side tables' read answers - what that write is about to
// change - are read in the same statement and dropped, and each comment keeps its own.
func (s *server) hydrateCommentDeliveriesAndReplies(
	ctx context.Context, q queryer, who model.Actor, comments []model.Comment,
) ([]model.Comment, error) {
	held := make([][]model.Mention, len(comments))
	for index := range comments {
		held[index] = comments[index].Mentions
	}
	hydrated, err := s.hydrateCommentSideTables(ctx, q, who, comments)
	if err != nil {
		return nil, err
	}
	for index := range hydrated {
		hydrated[index].Mentions = held[index]
	}
	return hydrated, nil
}

// loadCommentMentions reads the mentions of each of commentIDs, by comment, each comment's in
// target order and an empty list for a comment with none. At a cut (asof.WithCut) a mention an
// edit added after the cut is left out (mentionAtCut).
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
		where comment_id = any($1::uuid[]) and `+mentionAtCut+`
		order by comment_id, target
	`, commentIDs, mentionCut(ctx))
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

// mentionAtCut holds for a comment_mentions row a read at the cut $2 sees: every row off a cut
// ($2 null), a mention written with its comment (added_at null, which the comment's own row
// decides), and a mention an edit added at or before the cut. Each reader binds $2 with
// mentionCut.
const mentionAtCut = `($2::timestamptz is null or added_at is null or added_at <= $2)`

// mentionCut is ctx's cut as mentionAtCut binds it: its time at a cut, and nil off one.
func mentionCut(ctx context.Context) *time.Time {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	at := cut.Time()
	return &at
}

// hydrateCommentSides sets each comment's mentions and delivery attempts, read in one statement.
func hydrateCommentSides(ctx context.Context, q queryer, comments []model.Comment) error {
	ids := make([]string, len(comments))
	for index := range comments {
		ids[index] = comments[index].ID
	}
	rows, err := q.Query(ctx, commentSideTablesQuery, ids, mentionCut(ctx))
	if err != nil {
		return err
	}
	sides, err := scanCommentSideTables(rows)
	rows.Close()
	if err != nil {
		return err
	}
	for index := range comments {
		comment := &comments[index]
		side := sides[comment.ID]
		comment.Mentions, comment.Deliveries = side.mentions, side.deliveries
		if comment.Mentions == nil {
			comment.Mentions = []model.Mention{}
		}
		if comment.Deliveries == nil {
			comment.Deliveries = []model.CommentDelivery{}
		}
	}
	return nil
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
// answerCommentDelivery answers it. A definition's side question's answer (202) is the definition's
// (replayDefinitionAnswer).
func (s *server) rereadCommentReply(w http.ResponseWriter, r *http.Request, id string, status int, stored []byte) {
	switch {
	case status == http.StatusAccepted && s.replayDefinitionAnswer(w, r, id, status, stored):
	case status == http.StatusCreated:
		s.rereadComment(w, r, id, status, stored)
	default:
		s.rereadDeletedComment(w, r, id, status, stored)
	}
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

// commentSideTablesQuery reads the mentions and the delivery attempts of the comments $1 names, in
// one statement, the mentions as a read at the cut $2 sees them (mentionAtCut). Both tables can
// have rows without a match in the other. Keep them separate so an attempt neither duplicates a
// mention nor needs one to be returned: an attempt's row selects commentDeliveryColumns and a
// mention's commentMentionColumns, and each ends with its kind, the column named mention, false
// for an attempt and true for a mention, which scanCommentSideTables finds by that name.
const commentSideTablesQuery = `
	select ` + commentDeliveryColumns + `, false as mention
	from comment_deliveries
	where comment_id = any($1::uuid[])
	union all
	select ` + commentMentionColumns + `, true
	from comment_mentions
	where comment_id = any($1::uuid[]) and ` + mentionAtCut + `
	order by comment_id, target, attempt
`

type commentSideRows struct {
	mentions   []model.Mention
	deliveries []model.CommentDelivery
}

// scanCommentSideTables reads commentSideTablesQuery's rows into each comment's mentions and
// delivery attempts. It reads each row's kind first, from the column it finds by the name mention,
// and then the row as that kind: a mention's comment id, target, delivery and resolved session id
// from commentMentionColumns, or an attempt by scanCommentDelivery, whose nil extra destination
// skips the kind after commentDeliveryColumns. pgx's Scan decodes the row Next read each time it
// is called and skips a nil destination, so one row is scanned twice.
func scanCommentSideTables(rows pgx.Rows) (map[string]commentSideRows, error) {
	fields := rows.FieldDescriptions()
	kindColumn := slices.IndexFunc(fields, func(field pgconn.FieldDescription) bool { return field.Name == "mention" })
	var isMention bool
	kind := make([]any, len(fields))
	if kindColumn >= 0 {
		kind[kindColumn] = &isMention
	}
	sides := make(map[string]commentSideRows)
	for rows.Next() {
		if kindColumn < 0 {
			return nil, errors.New("read comment side tables: no column is named mention")
		}
		if err := rows.Scan(kind...); err != nil {
			return nil, err
		}
		if isMention {
			var commentID string
			var mention model.Mention
			if err := rows.Scan(&commentID, &mention.Target, nil, &mention.Delivery, &mention.SessionID,
				nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
				return nil, err
			}
			side := sides[commentID]
			side.mentions = append(side.mentions, mention)
			sides[commentID] = side
			continue
		}
		delivery, err := scanCommentDelivery(rows, nil)
		if err != nil {
			return nil, err
		}
		side := sides[delivery.CommentID]
		side.deliveries = append(side.deliveries, delivery)
		sides[delivery.CommentID] = side
	}
	return sides, rows.Err()
}
