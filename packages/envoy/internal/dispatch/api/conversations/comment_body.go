package conversations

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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

var (
	ifMatchMissingRefusal   = apicode.Refusal{Condition: apicode.IfMatchMissing, Code: apicode.PreconditionRequired}
	commentBodyMovedRefusal = apicode.Refusal{Condition: apicode.CommentBodyMoved, Code: apicode.PreconditionFailed}
)

type commentBodyV2 struct {
	ID       string                   `json:"id"`
	Body     string                   `json:"body"`
	BodyTree displaymodel.DisplayTree `json:"body_tree,omitempty"`
	Indexed  bool                     `json:"indexed"`
	Blocks   []commentBodyBlockV2     `json:"blocks"`
	revision int
}

type commentBodyBlockV2 struct {
	ID       string                   `json:"id"`
	From     int                      `json:"from"`
	To       int                      `json:"to"`
	Text     string                   `json:"text"`
	TextTree displaymodel.DisplayTree `json:"text_tree,omitempty"`
}

func (answer *commentBodyV2) Shape(reader *texttrees.Reader) {
	reader.Body(&answer.BodyTree, answer.Body)
	for index := range answer.Blocks {
		block := &answer.Blocks[index]
		reader.Body(&block.TextTree, pmdoc.PieceMarkdown(block.Text))
	}
}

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

type commentBodyInput struct {
	Body   string               `json:"body" required:"true"`
	Actor  *model.Actor         `json:"actor"`
	Blocks []itemblocks.Carried `json:"blocks"`
}

type ifMatch []string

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

func (match ifMatch) names(etag string) bool {
	return slices.Contains(match, etag)
}

func readCommentBody(ctx context.Context, q core.Queryer, id string) (commentBodyV2, error) {
	stored, err := scanItemBlockRows(ctx, q.QueryRow(ctx, itemBlockRowsQueries[refs.ItemComment], id), refs.ItemComment, id)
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

func writeCommentBody(w http.ResponseWriter, answer commentBodyV2) {
	w.Header().Set("ETag", answer.etag())
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) getCommentBodyV2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.RequireCommentV2(w, r, id) {
		return
	}
	var answer commentBodyV2
	err := s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		var err error
		answer, err = readCommentBody(r.Context(), tx, id)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := texttrees.Wanted(r)
	if !trees && core.AnswerTagNotModified(w, r, answer.etag()) {
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), trees)
	answer.Shape(reader)
	reader.Resolve()
	writeCommentBody(w, answer)
}

func (s *Server) putCommentBodyV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireReadCommentV2(w, r, r.PathValue("id")) {
		return
	}
	match, named := ifMatchOf(r)
	if !named {
		core.WriteError(w, r, apicode.PreconditionRequired,
			"If-Match is required: name the ETag GET /api/v2/comments/{id}/body answered for the body this edit was made over (* names no body)")
		return
	}
	input := core.V2Body[commentBodyInput](r)
	actor, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	s.editCommentAs(w, r, actor, EditCommentInput{Body: input.Body, Actor: input.Actor, Blocks: input.Blocks}, &match)
}

func commentBodyPrecondition(ctx context.Context, tx pgx.Tx, comment model.Comment, match ifMatch) (commentBodyV2, error) {
	present, err := readCommentBody(ctx, tx, comment.ID)
	if err != nil {
		return commentBodyV2{}, err
	}
	if current := present.etag(); !match.names(current) {
		return commentBodyV2{}, core.Errorf(apicode.PreconditionFailed,
			"If-Match names no ETag of this comment's body: another save or an index of its blocks changed it after it was read, and its ETag is %s now; read GET /api/v2/comments/%s/body again and edit what it says",
			current, comment.ID)
	}
	return present, nil
}

func commentBodyUnchanged(actor model.Actor, comment model.Comment, input EditCommentInput, present commentBodyV2) bool {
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
	return apiform.ChangesNothing(sent, current, apiform.SetBy(apiform.IdentityOf(comment.Author)), apiform.IdentityOf(actor))
}
