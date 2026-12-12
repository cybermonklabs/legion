package api

// comment_body.go is a comment's body as a singleton under the comment, the one place the
// dashboard's editor reads and saves it: GET /api/v2/comments/{id}/body answers the body and the
// place of each of its blocks from one snapshot, under a strong ETag of that whole answer and the
// comment's revision it was read at, and is its own validator, and PUT
// /api/v2/comments/{id}/body replaces the body only where If-Match names that ETag. The guard is
// a route of its own, never a member of PATCH /api/v1/comments/{id} or PATCH
// /api/v2/comments/{id}: a build that does not know a member or a header ignores it and makes the
// edit without it (cmd/dispatch/README.md, "Request bodies"), and those two keep the answer the
// clients already deployed rely on.
// Both routes require a visible comment on the request store before inspecting a conditional
// header. A hidden comment therefore answers as missing, not 304 or a precondition refusal.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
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
// it (commentBodyBlockV2), all read in one statement (readCommentBody). Its ETag (etag) covers all
// of it and the comment's revision it was read at, so the tag is a strong validator of its bytes.
// The revision alone is not: an edit or a delete that changes the body moves it, and so does an
// index that moves the blocks (refs.IndexItem), but indexed and blocks also move while it stands.
// They are false and empty while the comment is owed a block index (indexedBlocks), which
// rebuild-refs marks without moving the revision (refs.RebuildAll), and the index that settles the
// debt keeps the revision where the body has not changed. A block's embedding state, its graph
// node and its reference, which can move while the answer stands, are GET
// /api/v2/comments/{id}?include=blocks's to answer. ID is the comment's own id, by which the keyed
// layer finds that a kept answer of a PUT holds the text of a comment deleted since
// (answerEndedByDelete), and answers its repeat ANSWER_NOT_KEPT rather than that text.
type commentBodyV2 struct {
	ID      string               `json:"id"`
	Body    string               `json:"body"`
	Indexed bool                 `json:"indexed"`
	Blocks  []commentBodyBlockV2 `json:"blocks"`
	// revision is the comment's revision the body and the blocks were read at, which the answer
	// carries in its ETag and not as a member.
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

// etag is the answer's strong ETag, "<revision>-<digest>": the comment's revision it was read at,
// then the SHA-256, in hex, of everything it answers - its id, whether it is indexed, its body,
// and each block's id, from and to in body order, each string after its length, so no body reads
// as another answer's fields. A block's text is the body's from to to, so its place covers it.
// One answer has one tag in every content coding, and two answers that differ in any member have
// two, so a 304 never hands the editor an answer whose block ids are not the comment's now. GET
// /api/v2/comments/{id}/body answers under it and compares If-None-Match with it, and a PUT holds
// the edit to it (commentBodyPrecondition).
func (answer commentBodyV2) etag() string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%d %s %t %d %d\n", len(answer.ID), answer.ID, answer.Indexed, len(answer.Blocks), len(answer.Body))
	_, _ = io.WriteString(hash, answer.Body)
	for _, block := range answer.Blocks {
		_, _ = fmt.Fprintf(hash, "\n%d %s %d %d", len(block.ID), block.ID, block.From, block.To)
	}
	var sum [sha256.Size]byte
	return `"` + strconv.Itoa(answer.revision) + "-" + hex.EncodeToString(hash.Sum(sum[:0])) + `"`
}

// commentBodyInput is PUT /api/v2/comments/{id}/body's body: the body that replaces the
// comment's, actor as an edit names it (editCommentInput), and blocks, the ids the editor carried
// through the edit, each block's id and where its span starts in body, in UTF-16 code units, in
// body order. The revision the blocks were read at is the one the ETag the request's If-Match
// names was read at, so the body carries no base_revision.
type commentBodyInput struct {
	Body   string               `json:"body" required:"true"`
	Actor  *model.Actor         `json:"actor"`
	Blocks []itemblocks.Carried `json:"blocks"`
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
// tag, W/ before the quoted tag, names no body.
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
// whatever the request names, since its ETag is computed from what it reads (etag), and a request
// whose If-None-Match names the answer's ETag is answered 304 with no body (answerNotModified),
// which the conditional-read layer passes through with that tag (tagAnswers). The tag is one for
// every content coding.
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
// (lockedCommentForCorrection), to match, the ETags the PUT's If-Match names. It reads the body
// as GET /api/v2/comments/{id}/body reads it (readCommentBody), in a statement after that lock,
// which every writer of the comment and of its block index takes, so it reads the answer that GET
// would give now. One tag of match is that answer's ETag (etag), or the edit is refused 409
// PRECONDITION_FAILED, naming that ETag, and writes nothing. So of two saves made at one ETag,
// the one that takes the lock second reads the body the first one wrote and is refused, and so is
// a save made over a read whose block index moved since, though the body and the revision stand:
// a read made while the comment was owed its index carried no block ids. It answers that read,
// whose revision is the base of the blocks the edit carries.
func commentBodyPrecondition(ctx context.Context, tx pgx.Tx, comment model.Comment, match ifMatch) (commentBodyV2, error) {
	present, err := readCommentBody(ctx, tx, comment.ID)
	if err != nil {
		return commentBodyV2{}, err
	}
	if current := present.etag(); !match.names(current) {
		return commentBodyV2{}, errorf(apicode.PreconditionFailed,
			"If-Match names no ETag of this comment's body: another save or an index of its blocks changed it after it was read, and its ETag is %s now; read GET /api/v2/comments/%s/body again and edit what it says",
			current, comment.ID)
	}
	return present, nil
}

// commentBodyUnchanged reports whether a PUT of a comment's body changes nothing
// (putChangesNothing) over present, the body as it stands, read under the comment's owner lock
// (commentBodyPrecondition): the body sent is the stored one, and the blocks sent, where it sends
// any, are its current blocks at the offsets they start at. A PUT that sends none takes ids by the
// text, which an unchanged body leaves where they are. The author is the setter the body records,
// the one caller lockedCommentForCorrection let through.
func commentBodyUnchanged(actor model.Actor, comment model.Comment, input editCommentInput, present commentBodyV2) bool {
	if input.Body != present.Body {
		return false
	}
	sent := commentBodyInput{Body: input.Body, Actor: input.Actor, Blocks: input.Blocks}
	current := commentBodyInput{Body: present.Body, Actor: input.Actor}
	if input.Blocks != nil {
		current.Blocks = make([]itemblocks.Carried, len(present.Blocks))
		for index, block := range present.Blocks {
			current.Blocks[index] = itemblocks.Carried{ID: block.ID, From: block.From}
		}
	}
	return putChangesNothing(sent, current, setBy(actorIdentity(comment.Author)), actorIdentity(actor))
}
