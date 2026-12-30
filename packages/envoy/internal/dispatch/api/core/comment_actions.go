package core

import (
	"net/http"

	"context"
	"errors"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"strings"
)

func (s *Server) CorrectionActor(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	if CorrectionActsAsPerson(caller, supplied) {
		return s.ActingPerson(w, r)
	}
	return s.RequireActor(w, r, supplied)
}

func CorrectionActsAsPerson(caller model.Actor, supplied *model.Actor) bool {
	return !CredentialProvesSession(caller) && !ActorNamesWriter(supplied) && caller.Credential.Holds(model.ScopePerson)
}

type AcceptedComment struct {
	ShapedComment `dispatch:"private"`
	Lost          *bool `json:"lost"`
}

func CorrectionActorOf(ctx context.Context, q Queryer, caller model.Actor, human bool, supplied *model.Actor, sent string) (model.Actor, error) {
	if CorrectionActsAsPerson(caller, supplied) {
		return ActingPersonOf(ctx, q, caller, sent)
	}
	if human {
		return caller.Recorded(), nil
	}
	actor, err := SessionActorOf(ctx, q, caller, supplied)
	if err != nil {
		return model.Actor{}, err
	}
	return actor.Recorded(), nil
}

func CommentCorrectionRefusal(comment model.Comment, writer model.Actor, verb string) error {
	if err := NotTheAuthorRefusal("comment", verb, comment.Author, writer); err != nil {
		return err
	}
	if comment.DeletedAt != nil {
		return DeletedPostError(refs.ItemComment)
	}
	return nil
}

func NotTheAuthorRefusal(kind, verb string, author, writer model.Actor) error {
	if author.SameAs(writer) {
		return nil
	}
	return Errorf(apicode.NotAuthor,
		"only the %s author may %s it: Dispatch records %s as its author, and this request writes as %s",
		kind, verb, writerNamed(author), writerNamed(writer))
}

func writerNamed(actor model.Actor) string {
	switch actor.Kind {
	case "user":
		return "person " + model.CanonicalLogin(actor.ID)
	case "session":
		return "session " + actor.ID
	}
	return actor.Kind + " " + actor.ID
}

type EditCommentInput struct {
	Body         string               `json:"body" required:"true"`
	Actor        *model.Actor         `json:"actor"`
	BaseRevision *int                 `json:"base_revision"`
	Blocks       []itemblocks.Carried `json:"blocks"`
}

func (input EditCommentInput) CarriedEdit() *refs.CarriedEdit {
	if input.Blocks == nil {
		return nil
	}
	return &refs.CarriedEdit{BaseRevision: *input.BaseRevision, Blocks: input.Blocks}
}

func EditCommentRefusal(input EditCommentInput, preconditioned bool) error {
	if strings.TrimSpace(input.Body) == "" {
		return Errorf(apicode.InvalidComment, "comment body is required")
	}
	if err := BlockBoundError(itemblocks.Check("body", input.Body)); err != nil {
		return err
	}
	if input.Blocks != nil && input.BaseRevision == nil && !preconditioned {
		return Errorf(apicode.InvalidComment, "blocks: requires base_revision, the comment's revision the blocks were read at")
	}
	return nil
}

func CarriedBlocksRefusal(err error) error {
	if carriedErr := (*itemblocks.CarriedError)(nil); errors.As(err, &carriedErr) {
		return Errorf(apicode.InvalidComment, "%s", carriedErr.Error())
	}
	return err
}
