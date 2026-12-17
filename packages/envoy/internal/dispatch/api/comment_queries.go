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
	"github.com/jackc/pgx/v5/pgtype"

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
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	s.answerCommentList(
		w, r, who,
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
// Each comment names the document its body's `#id`s resolve against for who, the reader
// (question_document, hydrateCommentReads), so the answer is who's own: its validator hashes
// who's credential (refs.VisibilityArg) and the scopes the basis reads (commentListBasis.scopes),
// and so does the key the answer is kept under, which carries the validator. A validator one
// reader was given is no other reader's, so it is never answered 304 nor written the bytes kept
// for another reader. The rest of the answer - each reply's block, the mentions and the delivery
// attempts - is still read as everyReader, as every reader was answered it before. A page of
// threads reads the scopes of its own threads' comments alone (readCommentThreadPageBasis).
//
// name is the owner as the request spells it: the key the kept answer is filed under beside its
// ETag, and the subject the display tree read is logged against.
//
// A list at the present that asks for no page of threads, and that the kept answers cannot write,
// is built from the list this server kept at its last build, reading only the comments marked
// since and those whose body names another document for who than the kept row of it names
// (commentListAnswer), so a list kept from another reader's read answers who's own rows.
//
// A list at a cut is read whole every time, as a page of the feed at a cut is (listIssueEvents):
// it reads no basis (readCommentListBasis), whose counters keep no history, and nothing kept, and
// it goes out under an ETag over the cut and its own bytes, kept under no key
// (writePastListAnswer). An issue's list at a cut answers no page of threads
// (refuseThreadPageAtCut).
func (s *server) answerCommentList(w http.ResponseWriter, r *http.Request, who model.Actor, owner owner, artifactFilter, name string) {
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
	var basis commentListBasis
	if !atCut {
		var err error
		if page == nil {
			basis, err = s.readCommentListBasis(r.Context(), owner)
		} else {
			basis, err = s.readCommentThreadPageBasis(r.Context(), *owner.IssueKey, artifactFilter, *page)
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		etag := s.commentListETag(who, owner, artifactFilter, basis, trees, page)
		if answerNotModified(w, r, etag) {
			return
		}
		key = listAnswerKeyFor(r, commentListRoute, name, etag)
		if s.listAnswers.answer(w, key) {
			return
		}
		if page == nil {
			answer, err := s.commentListAnswer(r.Context(), who, owner, artifactFilter, name, trees, basis)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			s.writeCommentListAnswer(w, key, answer, basis.keeps())
			return
		}
	}
	// What is left is a page of threads at the present, kept and handed to every request of who's
	// whose request names this owner and ETag (listAnswers), and the whole list at a cut, kept
	// under no key. Beside who's scopes, both are read as everyReader: one reader's view of a
	// block reserved for its author must never be the answer kept for the next, and the list at a
	// cut shows what the list at the present shows every reader.
	var reads any
	var err error
	if page == nil {
		var comments []model.Comment
		comments, err = s.loadOwnerComments(r.Context(), s.deps.Store.Pool, everyReader, who, owner, artifactFilter)
		if err == nil {
			_, err = s.commentsAtTheCut(r.Context(), comments, elementsOf(""), trees)
		}
		if err == nil {
			reader := s.readDisplayTrees(r.Context(), trees)
			reads = shapedComments(comments, reader)
			reader.resolve()
		}
	} else {
		reads, err = s.readCommentThreadPage(r.Context(), who, *owner.IssueKey, artifactFilter, *page, trees)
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
	// scopes is what the document of each comment the answer holds is decided from, for every
	// reader (refs.CommentListScopeEvidence): each input of each comment's scope walk and the
	// newest record of each visibility it tests, so a change to any of them - one no event and no
	// comment write records, as a node's visibility written with no event is - moves the
	// validator, whether the answer named that document or not. A whole list reads it for every
	// comment of its owner (readCommentListBasis), and a page for the comments it answers alone
	// (readCommentPageBasis, readCommentThreadPageBasis). Empty for an answer with no comment.
	scopes    string
	ownerHeld bool
}

// keeps says whether what is built on b may be kept for later reads: a row holds its owner
// (writeKeptListAnswer says why that matters), and b has a storage another read can match.
func (b commentListBasis) keeps() bool {
	return b.ownerHeld && !b.unstored
}

// issueCommentListBasis is the basis statement of an issue's comment list, the issue's key bound at
// $1: the list's stamp (commentListStampSQL), the issue's last_seq and created_at, whether a row
// holds the issue, and the scope evidence of the comments where names
// (refs.CommentListScopeEvidence), opened by with, the common table expressions where reads, or
// nothing. artifactCommentListBasis is the same for a document's list, the document's id bound at
// $1.
func issueCommentListBasis(with, where string) string {
	return with + `
			select ` + commentListStampSQL + `,
			       coalesce(i.last_seq, 0), i.created_at, i.key is not null,
			       coalesce(` + refs.CommentListScopeEvidence(where) + `, '')
			from (values (1)) as one(x)
			left join issues i on i.key = $1
			left join (select seq, xmin from comment_watermarks where issue_key = $1) w on true
		`
}

func artifactCommentListBasis(with, where string) string {
	return with + `
			select ` + commentListStampSQL + `,
			       coalesce((select max(seq) from events where artifact_id = $1), 0),
			       null::timestamptz,
			       exists(select 1 from artifacts where id = $1),
			       coalesce(` + refs.CommentListScopeEvidence(where) + `, '')
			from (values (1)) as one(x)
			left join (select seq, xmin from comment_watermarks where artifact_id = $1) w on true
		`
}

// commentPageWith is the common table expression comment_page of a /api/v2 page of the comments
// ownerIs holds (commentPageV2): their ids, narrowed by $2 to the comments anchored in one document
// where it names one, oldest first, from offset $4 and at most $3 of them - a limit of 0 being
// none - as readOwnerComments reads the list and pageOf cuts it.
func commentPageWith(ownerIs string) string {
	return `
			with comment_page as (
			  select id from comments
			  where ` + ownerIs + ` and ($2 = '' or anchor->>'artifact_id' = $2)
			  order by created_at, id
			  limit nullif($3, 0) offset $4
			)`
}

// issueCommentListBasisQuery and artifactCommentListBasisQuery are readCommentListBasis'
// statements for an issue's whole list and a document's, each with the scope evidence of every
// comment of the owner, all of which the list answers. The other three are those of a page, each
// with the evidence of the comments the page answers alone, inside the same one statement; each
// comment's evidence walks its whole chain of replies (refs.ScopeEvidence), so a chain above the
// page still moves it:
//
//   - issueCommentPageBasisQuery and artifactCommentPageBasisQuery, readCommentPageBasis' for a
//     /api/v2 page, bound as the owner, the artifact filter, the limit and the offset: the comments
//     of comment_page (commentPageWith);
//   - commentThreadPageBasisQuery, readCommentThreadPageBasis' for a page of an issue's comment
//     threads, bound as commentThreadPageQuery is (threadPage.commentArgs): the threads that
//     statement's own selection picks (commentThreadsWith, selectThreadPage), and each comment of
//     them, its root and every reply, as readCommentThreadPage reads them.
//
// Each is built once rather than per read.
var (
	issueCommentListBasisQuery    = issueCommentListBasis(``, `c.issue_key = $1`)
	artifactCommentListBasisQuery = artifactCommentListBasis(``, `c.artifact_id = $1::uuid`)
	issueCommentPageBasisQuery    = issueCommentListBasis(commentPageWith(`issue_key = $1`), `c.id in (select id from comment_page)`)
	artifactCommentPageBasisQuery = artifactCommentListBasis(commentPageWith(`artifact_id = $1::uuid`), `c.id in (select id from comment_page)`)
	commentThreadPageBasisQuery   = issueCommentListBasis(commentThreadsWith+`,
 thread_page (root, last_activity_at, total) as (`+selectThreadPage+`
 )`, `c.issue_key = $1 and c.ask_id is null and (c.id = any(array(select root::uuid from thread_page))
			or c.reply_to = any(array(select root::uuid from thread_page)))`)
)

// readCommentListBasis reads, in one statement, the basis of a list that answers every comment of
// its owner. Each counter reads 0, the stamp no transaction and created_at the zero time where no
// row answers - an owner nothing has written carries no counter, a document has no created_at,
// and a key no issue holds answers the empty list rather than a refusal, as this route has always
// done - so a list never written and one whose owner does not exist are one case in the answer.
// They are two for the server's own keeping: the empty list of an owner no row holds is kept under
// no key, since that key is the path the caller spelled (writeKeptListAnswer). The issue's row and
// the watermark's are each read once, joined to a one-row table so that a key no row holds still
// answers a row. The scopes of the owner's comments are read in the same statement
// (commentListBasis.scopes), so the validator costs no statement more.
func (s *server) readCommentListBasis(ctx context.Context, owner owner) (commentListBasis, error) {
	switch {
	case owner.IssueKey != nil:
		return s.queryCommentListBasis(ctx, issueCommentListBasisQuery, *owner.IssueKey)
	case owner.ArtifactID != nil:
		return s.queryCommentListBasis(ctx, artifactCommentListBasisQuery, *owner.ArtifactID)
	}
	return commentListBasis{}, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
}

// readCommentPageBasis is readCommentListBasis for the /api/v2 page query asks for of owner's
// comments, artifactFilter keeping one document's where it names one (commentPageV2): the same
// counters and stamp, and the scopes of the page's comments alone, in the same one statement.
func (s *server) readCommentPageBasis(ctx context.Context, owner owner, artifactFilter string, query pageQuery) (commentListBasis, error) {
	switch {
	case owner.IssueKey != nil:
		return s.queryCommentListBasis(ctx, issueCommentPageBasisQuery, *owner.IssueKey, artifactFilter, query.Limit, query.Offset)
	case owner.ArtifactID != nil:
		return s.queryCommentListBasis(ctx, artifactCommentPageBasisQuery, *owner.ArtifactID, artifactFilter, query.Limit, query.Offset)
	}
	return commentListBasis{}, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
}

// readCommentThreadPageBasis is readCommentListBasis for one page of the issue key's comment
// threads, artifactFilter keeping the threads whose root is anchored in one document where it
// names one (readCommentThreadPage): the same counters and stamp, and the scopes of the comments
// of the page's threads alone, in the same one statement.
func (s *server) readCommentThreadPageBasis(ctx context.Context, key, artifactFilter string, page threadPage) (commentListBasis, error) {
	return s.queryCommentListBasis(ctx, commentThreadPageBasisQuery, page.commentArgs(key, artifactFilter)...)
}

// queryCommentListBasis runs query, one of the comment lists' basis statements, with args, and
// reads its one row.
func (s *server) queryCommentListBasis(ctx context.Context, query string, args ...any) (commentListBasis, error) {
	var basis commentListBasis
	var createdAt *time.Time
	if err := s.deps.Store.Pool.QueryRow(ctx, query, args...).Scan(&basis.watermark, &basis.raisedBy, &basis.epoch, &basis.storage,
		&basis.lastSeq, &createdAt, &basis.ownerHeld, &basis.scopes); err != nil {
		return commentListBasis{}, fmt.Errorf("read the comment list's watermark: %w", err)
	}
	basis.settle()
	basis.createdAt = timeOrZero(createdAt)
	return basis, nil
}

// commentListETag is a comment list answer's validator for who: the list it is of and its basis
// (commentListBasis), with who's credential and the basis's scopes (writeReaderScopes), closed
// with the lines both lists' ETags carry (listETag): one line per part, then the hash of them.
// Unlike the feed's, it names its owner, so two lists standing at one count never share a
// validator. An issue's key alone does not name it, since a new issue takes the key of one gone
// (answerCommentList), so its created_at is written beside the key as eventFeedETag writes it.
// The watermark alone names no state of the list either, since a database taken back under the
// server sets it back (commentListStamp), so the transaction that raised it, the start of the
// database server and the storage are written beside it.
func (s *server) commentListETag(who model.Actor, owner owner, artifactFilter string, basis commentListBasis, trees bool, page *threadPage) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "issue=%s\ncreated=%d\nartifact=%s\nfilter=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\n",
		deref(owner.IssueKey), basis.createdAt.UnixMicro(), deref(owner.ArtifactID), artifactFilter, basis.watermark, basis.raisedBy, basis.epoch,
		basis.storage, basis.lastSeq)
	writeReaderScopes(hash, who, basis.scopes)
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
// adds to each (mentions, delivery attempts, the block a reply answers) as who may see it, and
// the document each body resolves against for scopeFor (hydrateCommentReads), as /api/v1's lists
// answer them whole.
func (s *server) loadOwnerComments(ctx context.Context, q queryer, who, scopeFor model.Actor, owner owner, artifactFilter string) ([]model.Comment, error) {
	comments, err := readOwnerComments(ctx, q, owner, artifactFilter)
	if err != nil {
		return nil, err
	}
	return s.hydrateCommentReads(ctx, q, who, scopeFor, comments)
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
	// ReplacedSession names the first recipient only for the requested role attempt.
	ReplacedSession string `json:"replaced_session,omitempty"`
}

type commentReadQuery struct {
	AsOf            string `query:"as_of"`
	DeliverySession string `query:"delivery_session"`
	DeliveryTarget  string `query:"delivery_target"`
	DeliveryAttempt int    `query:"delivery_attempt"`
}

func (s *server) getComment(w http.ResponseWriter, r *http.Request) {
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
// anchor's block position, and every comment replying to it, as who may see them, each naming the
// document its body resolves against for who (hydrateCommentReads), as GET /api/v1/comments/{id}
// and GET /api/v2/comments/{id} both read it; a comment that does not exist is pgx.ErrNoRows.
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
// names with its side tables and the document its body resolves against for who
// (hydrateCommentReads), and every comment replying to it with theirs, oldest first; a comment
// that does not exist is pgx.ErrNoRows.
func (s *server) readCommentThreadRows(ctx context.Context, q queryer, who model.Actor, id string) (model.Comment, []model.Comment, error) {
	comment, err := s.loadComment(ctx, q, id)
	if err != nil {
		return model.Comment{}, nil, err
	}
	comments, err := s.hydrateCommentReads(ctx, q, who, who, []model.Comment{comment})
	if err != nil {
		return model.Comment{}, nil, err
	}
	query := focusedReplyChainQuery
	if comment.ReplyTo == nil && comment.AskID == nil {
		query = fmt.Sprintf(replyChainQuery, "reply_to")
	}
	replies, err := s.readReplyChainFor(ctx, q, who, &who, query, comment.ID)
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
	return s.readReplyChainFor(ctx, q, who, nil, fmt.Sprintf(replyChainQuery, seedColumn), seedValue)
}

// readReplyChainFor returns every comment query answers for seedValue, in its order, each reply's
// block read for who, naming for scopeFor the document each reply's body resolves against
// (hydrateCommentReads); nil names none, as a write's answer does.
func (s *server) readReplyChainFor(ctx context.Context, q queryer, who model.Actor, scopeFor *model.Actor, query, seedValue string) ([]model.Comment, error) {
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
	return s.hydrateComments(ctx, q, who, scopeFor, replies)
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

// hydrateCommentSideTables loads the blocks a page's replies answer for who, and reads its mentions
// and delivery attempts in one statement (commentSideTablesQuery). It names no comment's document:
// a write's answer reads through it (hydrateWrittenComment, freshComment), and a read that answers
// its reader reads through hydrateCommentReads instead.
func (s *server) hydrateCommentSideTables(ctx context.Context, q queryer, who model.Actor, comments []model.Comment) ([]model.Comment, error) {
	return s.hydrateComments(ctx, q, who, nil, comments)
}

// hydrateCommentReads is hydrateCommentSideTables for a read that answers scopeFor: each comment
// also names the document its body's `#id`s resolve against for that reader (model.TextScope,
// refs.ScopeColumn), which the statement that reads the comments' mentions and delivery attempts
// reads beside them (scopedCommentSideTablesQuery), so the read costs no statement and no round
// trip more. who is the reader of each reply's block, which a kept list reads as everyReader while
// it names the documents for its own reader.
func (s *server) hydrateCommentReads(ctx context.Context, q queryer, who, scopeFor model.Actor, comments []model.Comment) ([]model.Comment, error) {
	return s.hydrateComments(ctx, q, who, &scopeFor, comments)
}

// hydrateComments is the hydration both of those make: hydrateCommentReplyBlocks loads the block
// each reply answers for who, then hydrateCommentSides reads the comments' mentions and delivery
// attempts, and where scopeFor is not nil each comment's documents for that reader beside them. A
// comment with no mention or attempt answers empty lists, and its Scope and its block's are set
// only where scopeFor is not nil.
func (s *server) hydrateComments(ctx context.Context, q queryer, who model.Actor, scopeFor *model.Actor, comments []model.Comment) ([]model.Comment, error) {
	if len(comments) == 0 {
		return comments, nil
	}
	replies := make([]*model.Comment, len(comments))
	for index := range comments {
		replies[index] = &comments[index]
	}
	if err := hydrateCommentReplyBlocks(ctx, q, who, replies...); err != nil {
		return nil, err
	}
	if err := hydrateCommentSides(ctx, q, scopeFor, comments); err != nil {
		return nil, err
	}
	return comments, nil
}

// hydrateCommentSides sets each comment's mentions and delivery attempts, read in one statement,
// and where scopeFor is not nil the documents its texts resolve against for that reader
// (commentScopes), read in the same statement (scopedCommentSideTablesQuery): the comment's Scope,
// and its block's where the comment carries one. A block is set before this runs
// (hydrateCommentReplyBlocks), or its document is not set.
func hydrateCommentSides(ctx context.Context, q queryer, scopeFor *model.Actor, comments []model.Comment) error {
	ids := make([]string, len(comments))
	for index := range comments {
		ids[index] = comments[index].ID
	}
	var rows pgx.Rows
	var err error
	if scopeFor == nil {
		rows, err = q.Query(ctx, commentSideTablesQuery, ids)
	} else {
		rows, err = q.Query(ctx, scopedCommentSideTablesQuery, ids, refs.VisibilityArg(*scopeFor))
	}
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
		if scopeFor == nil {
			continue
		}
		comment.Scope = side.scopes.body
		if comment.ReplyBlock != nil {
			comment.ReplyBlock.Scope = side.scopes.block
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

// commentScopes are the documents a read names for one comment for its reader (model.TextScope):
// its body's, and the excerpt's of the block it answers, which is the scope of the item holding
// that block.
type commentScopes struct {
	body, block model.TextScope
}

// commentSideTablesQuery reads the mentions and the delivery attempts of the comments $1 names, in
// one statement. Both tables can have rows without a match in the other. Keep them separate so an
// attempt neither duplicates a mention nor needs one to be returned: an attempt's row selects
// commentDeliveryColumns and a mention's commentMentionColumns, and each ends with its kind, the
// column named mention, false for an attempt and true for a mention, which scanCommentSideTables
// finds by that name.
const commentSideTablesQuery = `
	select ` + commentDeliveryColumns + `, false as mention
	from comment_deliveries
	where comment_id = any($1::uuid[])
	union all
	select ` + commentMentionColumns + `, true
	from comment_mentions
	where comment_id = any($1::uuid[])
	order by comment_id, target, attempt
`

// commentScopeRowColumns is the select list of scopedCommentSideTablesQuery's arm of scopes, in
// the places of commentDeliveryColumns: the id of the listed comment, aliased ids, and a typed null
// in every other place. Like commentMentionColumns, it must list the same columns in the same
// order and types as commentDeliveryColumns.
const commentScopeRowColumns = `ids.id::text, null::text, null::integer, null::text, null::text, null::text, null::boolean, null::text, null::text, null::text, null::text, null::timestamptz`

// scopedCommentSideTablesQuery is commentSideTablesQuery for a read that names each comment's
// documents for the reader bound at $2: its two arms, each with a null body_scope and block_scope
// after its kind, and one more arm with a row for each distinct comment of $1, which carries the
// comment's id (commentScopeRowColumns), a null kind, and the scope of the comment's body
// (refs.ScopeColumn) and of the block it answers (refs.ReplyBlockScopeColumn), each read once per
// comment. A comment two Inbox threads hold is listed twice (loadInboxAskReplyChains), so the ids
// are made distinct before each one's scopes are read. It is a var, not a const, because refs
// builds the two scope columns.
var scopedCommentSideTablesQuery = `
	select ` + commentDeliveryColumns + `, false as mention, null::text as body_scope, null::text as block_scope
	from comment_deliveries
	where comment_id = any($1::uuid[])
	union all
	select ` + commentMentionColumns + `, true, null::text, null::text
	from comment_mentions
	where comment_id = any($1::uuid[])
	union all
	select ` + commentScopeRowColumns + `, null::boolean,
		` + refs.ScopeColumn("comment", "ids.id", "$2") + `,
		` + refs.ReplyBlockScopeColumn("listed_comment.replies_to_block", "$2") + `
	from (select distinct id from unnest($1::uuid[]) as listed_ids(id)) ids
	left join comments listed_comment on listed_comment.id = ids.id
	order by comment_id, target, attempt
`

type commentSideRows struct {
	mentions   []model.Mention
	deliveries []model.CommentDelivery
	scopes     commentScopes
}

// scanCommentSideTables reads the rows of commentSideTablesQuery or scopedCommentSideTablesQuery
// into each comment's mentions, delivery attempts and scopes. It reads each row's kind first, from
// the column it finds by the name mention: true for a mention, false for an attempt, and null for
// a comment's scopes, which only scopedCommentSideTablesQuery answers. Then it reads the row as
// that kind: a mention's comment id, target, delivery and resolved session id from
// commentMentionColumns, an attempt by scanCommentDelivery, or a comment's id and its two scopes,
// from the columns it finds by the names body_scope and block_scope. For a mention and an attempt,
// the nil destinations after commentDeliveryColumns' places skip the kind and every column after
// it. pgx's Scan decodes the row Next read each time it is called and skips a nil destination, so
// one row is scanned twice.
func scanCommentSideTables(rows pgx.Rows) (map[string]commentSideRows, error) {
	fields := rows.FieldDescriptions()
	named := func(name string) int {
		return slices.IndexFunc(fields, func(field pgconn.FieldDescription) bool { return field.Name == name })
	}
	kindColumn, bodyColumn, blockColumn := named("mention"), named("body_scope"), named("block_scope")
	var isMention pgtype.Bool
	kind := make([]any, len(fields))
	var afterDelivery []any
	if kindColumn >= 0 {
		kind[kindColumn] = &isMention
		afterDelivery = make([]any, len(fields)-kindColumn)
	}
	var commentID string
	var mention model.Mention
	mentioned := slices.Concat([]any{&commentID, &mention.Target, nil, &mention.Delivery, &mention.SessionID,
		nil, nil, nil, nil, nil, nil, nil}, afterDelivery)
	var body, block *string
	var scoped []any
	if bodyColumn >= 0 && blockColumn >= 0 {
		scoped = make([]any, len(fields))
		scoped[0], scoped[bodyColumn], scoped[blockColumn] = &commentID, &body, &block
	}
	sides := make(map[string]commentSideRows)
	for rows.Next() {
		if kindColumn < 0 {
			return nil, errors.New("read comment side tables: no column is named mention")
		}
		if err := rows.Scan(kind...); err != nil {
			return nil, err
		}
		switch {
		case !isMention.Valid:
			if scoped == nil {
				return nil, errors.New("read comment side tables: a row of scopes, and no column is named body_scope or block_scope")
			}
			commentID, body, block = "", nil, nil
			if err := rows.Scan(scoped...); err != nil {
				return nil, err
			}
			side := sides[commentID]
			side.scopes = commentScopes{body: model.ScopeNamed(body), block: model.ScopeNamed(block)}
			sides[commentID] = side
		case isMention.Bool:
			commentID, mention = "", model.Mention{}
			if err := rows.Scan(mentioned...); err != nil {
				return nil, err
			}
			side := sides[commentID]
			side.mentions = append(side.mentions, mention)
			sides[commentID] = side
		default:
			delivery, err := scanCommentDelivery(rows, afterDelivery...)
			if err != nil {
				return nil, err
			}
			side := sides[delivery.CommentID]
			side.deliveries = append(side.deliveries, delivery)
			sides[delivery.CommentID] = side
		}
	}
	return sides, rows.Err()
}
