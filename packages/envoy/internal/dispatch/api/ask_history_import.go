package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// historicalAskDecision is a recorded decision copied by a scratch replay rig.
type historicalAskDecision struct {
	Answer     *model.AskAnswer     `json:"answer,omitempty"`
	Resolution *model.AskResolution `json:"resolution,omitempty"`
}

func (s *server) copyHistoricalAskDecision(w http.ResponseWriter, r *http.Request) {
	if !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input historicalAskDecision
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.importHistoricalDecision(r.Context(), r.PathValue("id"), input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) importHistoricalDecision(ctx context.Context, id string, input historicalAskDecision) error {
	if (input.Answer == nil) == (input.Resolution == nil) {
		return errorf(apicode.InvalidBody, "historical ask decision must contain one answer or decline")
	}
	if input.Answer != nil {
		return s.importHistoricalAnswer(ctx, id, *input.Answer)
	}
	resolution := *input.Resolution
	if resolution.At.IsZero() || resolution.Kind != model.AskResolutionDeclined || resolution.Actor.Kind != "user" || resolution.Actor.ID == "" {
		return errorf(apicode.InvalidBody, "historical decline must name its recorded person and time")
	}
	// Use Dispatch's words for a decline when the old record held none.
	if resolution.DispatchWords == "" {
		resolution.DispatchWords = model.DeclineDispatchWords
	}
	resolution.At = resolution.At.UTC()
	actor := resolution.Actor
	_, err := s.closeAsk(ctx, id, actor, askTransition{
		EventType: "ask.resolved",
		Apply: func(ctx context.Context, _ pgx.Tx, ledger *docs.Ledger, ask model.Ask, _ string, held *graphstore.Uncaused) (model.Ask, error) {
			if ask.Kind == "approval" {
				return model.Ask{}, errorf(apicode.AskNotDeclinable, "an approval request has no historical decline")
			}
			if err := s.writeClosedBlockState(ctx, ask, actor); err != nil {
				return model.Ask{}, err
			}
			change := asks.Resolved(resolution)
			change.Who, change.At, change.Held = actor, resolution.At, held
			settled, err := ledger.PlanSettle(ctx, ask.ID, change)
			if err != nil {
				return model.Ask{}, err
			}
			if err := ledger.Queue(settled.Queue); err != nil {
				return model.Ask{}, err
			}
			ask.State, ask.Answer, ask.Resolution = settled.Ask.State, settled.Ask.Answer, settled.Ask.Resolution
			return ask, nil
		},
	}, nil)
	return err
}

func (s *server) importHistoricalAnswer(ctx context.Context, id string, answer model.AskAnswer) error {
	if answer.At.IsZero() || model.CanonicalLogin(answer.User) != answer.User || answer.User == "" {
		return errorf(apicode.InvalidBody, "historical answer must name its recorded person and time")
	}
	actor := model.Actor{Kind: "user", ID: answer.User, Act: answer.Act}
	current, err := s.loadAsk(ctx, s.deps.Store.Pool, id)
	if err != nil {
		return fmt.Errorf("read destination ask: %w", err)
	}
	opts := answerOptions{historicalAt: &answer.At, WriteBlock: s.answerBlockWriter(actor)}
	if current.State == "answered" && current.Answer != nil {
		opts.ReplacesAnswer = &current.Answer.At
	}
	transition := answerTransition(actor, answer.Selected, answer.Text, opts)
	transition.After = s.approvalAnswerReviews(actor)
	_, err = s.closeAsk(ctx, id, actor, transition, nil)
	return err
}
