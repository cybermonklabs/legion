package api

// comment_body.go is a comment's body as a singleton under the comment, the one place the
// dashboard's editor reads and saves it: GET /api/v2/comments/{id}/body answers the body and the
// place of each of its blocks from one snapshot under the comment's revision as a strong ETag, and
// is its own validator, and PUT /api/v2/comments/{id}/body replaces the body only where If-Match
// names that ETag. The guard is a route of its own, never a member of PATCH /api/v1/comments/{id}
// or PATCH /api/v2/comments/{id}: a build that does not know a member or a header ignores it and
// makes the edit without it (cmd/dispatch/README.md, "Request bodies"), and those two keep the
// answer the clients already deployed rely on.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The refusals of a PUT of a comment's body: one that names no ETag to hold the write to, and one
// whose ETag is not the body's the comment holds now.
var (
	ifMatchMissingRefusal   = apicode.Refusal{Condition: apicode.IfMatchMissing, Code: apicode.PreconditionRequired}
	commentBodyMovedRefusal = apicode.Refusal{Condition: apicode.CommentBodyMoved, Code: apicode.PreconditionFailed}
)

// commentBodyV2 is what GET and PUT /api/v2/comments/{id}/body answer: the comment's id, the body
// it stores, whether its blocks are indexed from that body, and each block's id, text and place in
// it (commentBodyBlockV2), all read in one statement (readCommentBody). It holds only what the
// comment's revision decides, so the revision, the answer's ETag (commentBodyETag), is a strong
// validator of its bytes: an edit or a delete that changes the body moves the revision
// (refs.IndexItem), and so does an index that moves the blocks. A block's embedding state, its
// graph node and its reference, which can move while the revision stands, are GET
// /api/v2/comments/{id}?include=blocks's to answer. ID is the comment's own id, by which the keyed
// layer finds that a kept answer of a PUT holds the text of a comment deleted since
// (answerEndedByDelete), and answers its repeat ANSWER_NOT_KEPT rather than that text.
type commentBodyV2 struct {
	ID      string               `json:"id"`
	Body    string               `json:"body"`
	Indexed bool                 `json:"indexed"`
	Blocks  []commentBodyBlockV2 `json:"blocks"`
	// revision is the comment's revision the body and the blocks were read at, which the answer
	// carries as its ETag and not as a member.
	revision int
}

// commentBodyBlockV2 is one current block of a comment's body as its editor follows it: its id,
// where it starts and ends in the body, from and to in UTF-16 code units (a JavaScript string
// index), and its whole text, the body's from to to.
type commentBodyBlockV2 struct {
	ID   string `json:"id"`
	From int    `json:"from"`
	To   int    `json:"to"`
	Text string `json:"text"`
}

// etag is the answer's ETag: the revision it was read at.
func (answer commentBodyV2) etag() string {
	return commentBodyETag(answer.revision)
}

// commentBodyInput is PUT /api/v2/comments/{id}/body's body: the body that replaces the
// comment's, actor as an edit names it (editCommentInput), and blocks, the ids the editor carried
// through the edit, each block's id and where its span starts in body, in UTF-16 code units, in
// body order. The revision the blocks were read at is the one the request's If-Match names, so
// the body carries no base_revision.
type commentBodyInput struct {
	Body   string               `json:"body" required:"true"`
	Actor  *model.Actor         `json:"actor"`
	Blocks []itemblocks.Carried `json:"blocks"`
}

// commentBodyETag is the strong entity tag of a comment's body at revision: the revision, quoted.
// Every edit that changes the body moves the revision (refs.IndexItem), so one tag never names two
// bodies of one comment.
func commentBodyETag(revision int) string {
	return `"` + strconv.Itoa(revision) + `"`
}

// ifMatch is the entity tags a request's If-Match lists, each as the request writes it.
type ifMatch []string

// ifMatchOf is the entity tags r's If-Match lists, and false where it names none a write could be
// held to: no If-Match at all, one that lists nothing, or `*`, which any body matches (RFC 9110
// 13.1.1) and so names no body its editor read.
func ifMatchOf(r *http.Request) (ifMatch, bool) {
	var tags ifMatch
	for _, field := range r.Header.Values("If-Match") {
		for tag := range strings.SplitSeq(field, ",") {
			tag = strings.TrimSpace(tag)
			if tag == "*" {
				return nil, false
			}
			if tag != "" {
				tags = append(tags, tag)
			}
		}
	}
	return tags, len(tags) > 0
}

// names reports whether one tag of match is etag, compared strongly (RFC 9110 8.8.3.2): a weak
// tag, W/"<revision>", names no body.
func (match ifMatch) names(etag string) bool {
	return slices.Contains(match, etag)
}

// readCommentBody is comment id's body read through q (commentBodyV2): one statement reads the
// body with the block state and the block rows its index wrote (readItemBlockRows), so the
// revision and the blocks are the body's own, and the blocks are placed in it from those rows
// (indexedBlocks). It reads no graph node and no embedding state, which the answer does not hold.
func readCommentBody(ctx context.Context, q queryer, id string) (commentBodyV2, error) {
	stored, err := readItemBlockRows(ctx, q, refs.ItemComment, id)
	if err != nil {
		return commentBodyV2{}, err
	}
	indexed, ok, err := indexedBlocks(refs.ItemComment, id, stored)
	if err != nil {
		return commentBodyV2{}, err
	}
	answer := commentBodyV2{ID: id, Body: stored.body, Indexed: ok, Blocks: make([]commentBodyBlockV2, len(indexed)), revision: stored.commentRevision()}
	for index, block := range indexed {
		answer.Blocks[index] = commentBodyBlockV2{ID: block.row.blockID, From: block.from, To: block.to, Text: block.text}
	}
	return answer, nil
}

// writeCommentBody answers answer under its ETag, as a PUT of the body answers what it wrote or
// found unchanged.
func writeCommentBody(w http.ResponseWriter, answer commentBodyV2) {
	w.Header().Set("ETag", answer.etag())
	WriteJSON(w, http.StatusOK, answer)
}

// getCommentBodyV2 answers GET /api/v2/comments/{id}/body: the comment's body (readCommentBody),
// read in a read-only transaction at repeatable read, whose snapshot is taken when its statement
// begins, before the statement waits on any lock a save holds, as the comment's read with
// include=blocks is read (readCommentThreadWithBlocks). It is its own validator: the read is made
// whatever the request names, since the revision is what it reads, and a request whose
// If-None-Match names the answer's ETag is answered 304 with no body (answerNotModified), which
// the conditional-read layer passes through with that tag (tagAnswers). The tag is one for every
// content coding.
func (s *server) getCommentBodyV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	id := r.PathValue("id")
	if !s.requireCommentV2(w, r, id) {
		return
	}
	var answer commentBodyV2
	err := pgx.BeginTxFunc(r.Context(), s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		answer, err = readCommentBody(r.Context(), tx, id)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if answerNotModified(w, r, answer.etag()) {
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// putCommentBodyV2 answers PUT /api/v2/comments/{id}/body: the edit PATCH /api/v2/comments/{id}
// makes (editCommentAs), by the caller correctionActor resolves from the body's actor, held to the
// ETag the request's If-Match names (commentBodyPrecondition). A request whose If-Match names no
// ETag is refused 400 PRECONDITION_REQUIRED before anything is locked.
func (s *server) putCommentBodyV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireCommentV2(w, r, r.PathValue("id")) {
		return
	}
	match, named := ifMatchOf(r)
	if !named {
		writeError(w, r, apicode.PreconditionRequired,
			"If-Match is required: name the ETag GET /api/v2/comments/{id}/body answered for the body this edit was made over (* names no body)")
		return
	}
	input := v2Body[commentBodyInput](r)
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editCommentAs(w, r, actor, editCommentInput{Body: input.Body, Actor: input.Actor, Blocks: input.Blocks}, &match)
}

// commentBodyPrecondition holds an edit of comment, whose owner lock tx holds
// (lockedCommentForCorrection), to match, the ETags the PUT's If-Match names: the revision it
// reads now, after that lock, which every writer of the comment and of its block index takes, is
// the one a matching tag names, or the edit is refused 409 PRECONDITION_FAILED and writes nothing.
// So of two saves made at one revision, the one that takes the lock second reads the revision the
// first one's index wrote and is refused. It answers that revision, the base of the blocks the
// edit carries.
func commentBodyPrecondition(ctx context.Context, tx pgx.Tx, comment model.Comment, match ifMatch) (int, error) {
	var revision int
	if err := tx.QueryRow(ctx, `
		select coalesce((select revision from comment_block_state where comment_id = $1), 0)
	`, comment.ID).Scan(&revision); err != nil {
		return 0, fmt.Errorf("read the revision of comment %s: %w", comment.ID, err)
	}
	if current := commentBodyETag(revision); !match.names(current) {
		return 0, errorf(apicode.PreconditionFailed,
			"If-Match names no ETag of this comment's body: another save changed it after it was read, and its ETag is %s now; read GET /api/v2/comments/%s/body again and edit what it says",
			current, comment.ID)
	}
	return revision, nil
}

// commentBodyUnchanged reports whether a PUT of a comment's body changes nothing
// (putChangesNothing), and answers present, the body as it stands, read through tx: the body sent
// is the stored one, and the blocks sent, where it sends any, are its current blocks at the
// offsets they start at. A PUT that sends none takes ids by the text, which an unchanged body
// leaves where they are. The author is the setter the body records, the one caller
// lockedCommentForCorrection let through.
func commentBodyUnchanged(
	ctx context.Context, tx pgx.Tx, actor model.Actor, comment model.Comment, input editCommentInput,
) (commentBodyV2, bool, error) {
	if input.Body != comment.Body {
		return commentBodyV2{}, false, nil
	}
	present, err := readCommentBody(ctx, tx, comment.ID)
	if err != nil {
		return commentBodyV2{}, false, err
	}
	sent := commentBodyInput{Body: input.Body, Actor: input.Actor, Blocks: input.Blocks}
	current := commentBodyInput{Body: present.Body, Actor: input.Actor}
	if input.Blocks != nil {
		current.Blocks = make([]itemblocks.Carried, len(present.Blocks))
		for index, block := range present.Blocks {
			current.Blocks[index] = itemblocks.Carried{ID: block.ID, From: block.From}
		}
	}
	return present, putChangesNothing(sent, current, setBy(actorIdentity(comment.Author)), actorIdentity(actor)), nil
}
