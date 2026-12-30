package api

import (
	"context"

	"fmt"
	"net/http"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) answerAsk(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input core.AnswerAskInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var people []string
	ask, ok := s.recordAnswer(w, r, actor, input, nil, &people)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.AskMentionResponse{ShapedAsk: core.NewShapedAsk(ask, core.WantsDisplayTrees(r)), People: people})
}

func (s *server) recordAnswer(w http.ResponseWriter, r *http.Request, actor model.Actor, input core.AnswerAskInput, readBack core.AskReadBack, people *[]string) (model.Ask, bool) {
	if s.refusePersonPodDecision(w, r, "an answer") {
		return model.Ask{}, false
	}
	actor, ok := s.ActSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	lined, err := core.AnswerTextOf(input.Text)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	input.Text = lined
	expectedEditedAt, replacesAnswer, err := core.AnswerPreconditions(input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return model.Ask{}, false
	}
	approveOnly := credential.ApproveOnly
	named := core.AnswerPartiesOf(input.Text, approveOnly, s.Deps.Origins)
	transition := core.AnswerTransition(actor, input.Selected, input.Text, core.AnswerOptions{
		Revision:       &core.AnswerRevision{EditedAt: expectedEditedAt},
		ReplacesAnswer: replacesAnswer,
		NamedTargets:   named.Targets,
		WriteBlock: func(ctx context.Context, tx pgx.Tx, ask model.Ask, answer model.AskAnswer) error {
			if ask.BlockID == nil {
				return nil
			}
			if err := s.Deps.Docs.SettleCopiesOf(ctx, ask); err != nil {
				return err
			}
			// kept for one release: stored-ask-state
			ask.State, ask.Answer = asks.StateAnswered, &answer
			// kept for one release: stored-ask-state
			return s.Deps.Docs.KeepAskBlockInStep(ctx, ask, actor)
		},
	})
	applyAnswer := transition.Apply
	transition.Apply = func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
		if err := core.ApproveOnlyAnswerRefusal(approveOnly, ask.Kind); err != nil {
			return model.Ask{}, err
		}
		if err := core.ApprovalAnswerRefusal(ask, actor); err != nil {
			return model.Ask{}, err
		}
		written, err := applyAnswer(ctx, tx, ledger, ask, held)
		if err != nil {
			return model.Ask{}, err
		}
		if err := core.QueuePersonMentions(ctx, tx, ledger, inbox.MentionWrite{
			ThreadID: written.ID, Kind: "ask", ItemKind: "ask", IssueKey: written.IssueKey, ArtifactID: written.ArtifactID,
			ID: written.ID, At: written.Answer.At, Author: actor,
		}, named.People, nil, people); err != nil {
			return model.Ask{}, err
		}
		return written, nil
	}
	transition.After = func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask) ([]*model.Event, error) {
		if ask.Kind != "approval" {
			return nil, nil
		}
		state, reason, err := core.ReviewFromAnswer(input.Selected, input.Text)
		if err != nil {
			return nil, err
		}
		artifact, err := s.LoadArtifact(ctx, tx, ask.Approval.ArtifactID)
		if err != nil {
			return nil, err
		}
		lead := ask.Approval.Document(artifact.ID)
		if lead == nil {
			return nil, fmt.Errorf("the approval request %s names no entry for the document %s it was opened on", ask.ID, artifact.ID)
		}
		_, reviewEvents, err := s.QueueApprovalReviews(ctx, tx, ledger, artifact, ask.Approval, *lead, state, actor, reason, new(ask.ID))
		if err != nil {
			return nil, err
		}
		return reviewEvents, nil
	}
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, transition, readBack)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	return ask, true
}

type resolveAskInput struct {
	Kind   string       `json:"kind" required:"true"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

func (s *server) resolveAsk(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input resolveAskInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if core.AskCloserActsAsPerson(actor, actsAsPerson(r)) && !s.requireAskReads(w, r) {
		return
	}
	if actor, ok = s.askCloser(w, r, actor, input.Actor, func() (model.Actor, error) {
		ask, err := s.LoadAsk(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
		return ask.Author, err
	}); !ok {
		return
	}
	ask, ok := s.recordResolution(w, r, actor, input.Kind, input.Reason, nil)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewShapedAsk(ask, core.WantsDisplayTrees(r)))
}

func (s *server) askCloser(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor, author func() (model.Actor, error)) (model.Actor, bool) {
	if !apiMoveCore.AskCloserActsAsPerson(actor, actsAsPerson(r)) {
		return actor, true
	}
	asker, err := author()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false
	}
	if asker.SameAs(actor) {
		return actor, true
	}
	return s.personWithAgent(w, r, supplied)
}

func (s *server) recordResolution(w http.ResponseWriter, r *http.Request, actor model.Actor, kind, reason string, readBack core.AskReadBack) (model.Ask, bool) {
	kind, reason = core.ResolutionInput(kind, reason)
	if err := core.ResolutionInputRefusal(kind, reason); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return model.Ask{}, false
	}
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, core.AskTransition{
		EventType: "ask.resolved",
		Apply: func(ctx context.Context, tx pgx.Tx, _ *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
			if err := core.ApprovalCloseRefusal(ask, actor, credential.PersonPod); err != nil {
				return model.Ask{}, err
			}
			if err := s.writeClosedBlockState(ctx, ask, actor); err != nil {
				return model.Ask{}, err
			}
			return docs.WriteAskResolution(ctx, tx, ask, kind, reason, actor, held)
		},
	}, readBack)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	return ask, true
}

func (s *server) writeClosedBlockState(ctx context.Context, ask model.Ask, actor model.Actor) error {
	if ask.BlockID == nil {
		return nil
	}
	if err := s.Deps.Docs.SettleCopiesOf(ctx, ask); err != nil {
		return err
	}
	// kept for one release: stored-ask-state
	ask.State = asks.StateResolved
	// kept for one release: stored-ask-state
	return s.Deps.Docs.KeepAskBlockInStep(ctx, ask, actor)
}

type declineAskInput struct {
	Note  *string      `json:"note"`
	Actor *model.Actor `json:"actor"`
}

func (s *server) declineAsk(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input declineAskInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ask, ok := s.recordDecline(w, r, actor, input, nil)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewShapedAsk(ask, core.WantsDisplayTrees(r)))
}

func (s *server) recordDecline(w http.ResponseWriter, r *http.Request, actor model.Actor, input declineAskInput, readBack core.AskReadBack) (model.Ask, bool) {
	if s.refusePersonPodDecision(w, r, "a decline") {
		return model.Ask{}, false
	}
	actor, ok := s.ActSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return model.Ask{}, false
	}
	note := core.DeclineNote(input.Note)
	if err := core.AskEventBodyRefusal("note", note); err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if !s.requireAskReads(w, r) {
		return model.Ask{}, false
	}
	ask, err := s.closeAsk(r.Context(), r.PathValue("id"), actor, core.AskTransition{
		EventType: "ask.resolved",
		Apply: func(ctx context.Context, tx pgx.Tx, _ *docs.Ledger, ask model.Ask, held *graphstore.Uncaused) (model.Ask, error) {
			if err := core.DeclineKindRefusal(ask); err != nil {
				return model.Ask{}, err
			}
			if err := s.writeClosedBlockState(ctx, ask, actor); err != nil {
				return model.Ask{}, err
			}
			var declinedAt time.Time
			if err := tx.QueryRow(ctx, `select now()`).Scan(&declinedAt); err != nil {
				return model.Ask{}, err
			}
			return docs.WriteAskResolutionAt(ctx, tx, ask, model.AskResolutionDeclined, note, actor, declinedAt.UTC(), held)
		},
	}, readBack)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Ask{}, false
	}
	return ask, true
}

func (s *server) closeAsk(ctx context.Context, id string, actor model.Actor, transition core.AskTransition, readBack core.AskReadBack) (model.Ask, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return model.Ask{}, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	ask, events, err := s.CloseAskTx(documentCtx, tx, ledger, id, actor, transition)
	if err != nil {
		return model.Ask{}, err
	}
	if err := readBack.Commit(ctx, ledger, ask.ID); err != nil {
		return model.Ask{}, err
	}
	s.Publish(ctx, core.AppendedEvents(events...)...)
	return ask, nil
}
