package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type goingConversation struct {
	ID            string              `json:"id"`
	Title         string              `json:"title"`
	At            time.Time           `json:"at"`
	KeptUntil     time.Time           `json:"kept_until"`
	Context       *goingrun.Context   `json:"context"`
	State         string              `json:"state" enum:"working,waiting,done,failed,stopped"`
	Level         string              `json:"level" enum:"fast,standard,deep"`
	Mode          string              `json:"mode" enum:"ask,auto_review"`
	Latest        string              `json:"latest"`
	LatestTitle   string              `json:"latest_title"`
	LatestContext *goingrun.Context   `json:"latest_context"`
	TurnCount     int                 `json:"turn_count"`
	StopReason    *string             `json:"stop_reason"`
	Offers        []string            `json:"offers"`
	Plan          *goingrun.PlanCount `json:"plan"`
}

type goingConversationRead struct {
	goingConversation
	Turns []goingConversationTurn `json:"turns"`
}

type goingConversationTurn struct {
	goingrun.Run
	Context  *goingrun.Context        `json:"context"`
	Steps    []goingrun.TurnStep      `json:"steps"`
	Frames   []goingConversationFrame `json:"frames"`
	Plan     *goingplan.Plan          `json:"plan"`
	Undoable bool                     `json:"undoable"`
}

type goingConversationFrame struct {
	Sequence int64           `json:"sequence"`
	Name     string          `json:"name"`
	Data     json.RawMessage `json:"data"`
}

type goingConversationsQuery struct {
	core.PageQuery `dispatch:"private"`
	State          string `query:"state" enum:"waiting"`
}

func (s *server) goingConversationOf(c goingrun.Conversation) goingConversation {
	title, _ := refs.FirstLine(c.Words, s.Deps.Origins)
	latestTitle, _ := refs.FirstLine(c.Latest.Words, s.Deps.Origins)
	state := c.Latest.State
	if state == "queued" {
		state = "working"
	}
	return goingConversation{ID: c.ID, Title: title, At: c.At, KeptUntil: c.KeptUntil, Context: c.Context, State: state,
		Level: c.Latest.Level, Mode: c.Latest.Mode, Latest: c.Latest.ID, LatestTitle: latestTitle, LatestContext: c.LatestContext,
		TurnCount: c.Turns, StopReason: c.Latest.StopReason, Offers: c.Offers, Plan: c.Plan}
}

func (s *server) listGoingConversations(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[goingConversationsQuery](r)
	listed, total, err := goingrun.ConversationsOf(r.Context(), s.Deps.Store.Pool, model.CanonicalLogin(caller.ID),
		query.State == "waiting", query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items := make([]goingConversation, len(listed))
	for index, c := range listed {
		items[index] = s.goingConversationOf(c)
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query.PageQuery))
}

func (s *server) getGoingConversation(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return
	}
	ctx, pool := r.Context(), s.Deps.Store.Pool
	login := model.CanonicalLogin(caller.ID)
	conversation, turns, err := goingrun.ConversationOf(ctx, pool, id, login)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
		return
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	}
	reader, err := s.GoingPlanReader(ctx, pool, caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read := goingConversationRead{goingConversation: s.goingConversationOf(conversation), Turns: make([]goingConversationTurn, len(turns))}
	for index, turn := range turns {
		shown := goingConversationTurn{Run: turn.Run, Context: turn.Context, Steps: turn.Steps,
			Frames: make([]goingConversationFrame, len(turn.Frames))}
		for at, frame := range turn.Frames {
			shown.Frames[at] = goingConversationFrame{Sequence: frame.Sequence, Name: frame.Name, Data: frame.Data}
		}
		if shown.Plan, err = goingplan.PlanOf(ctx, pool, turn.ID, login); err == nil && shown.Plan != nil {
			if err = reader.ReleaseForAPI(ctx, shown.Plan); err == nil {
				err = reader.TellForAPI(ctx, shown.Plan)
			}
			var refused goingplan.Refusal
			if errors.As(err, &refused) {
				shown.Plan, err = nil, nil
			}
		}
		if err == nil && shown.Plan != nil && goingrun.Ended(turn.State) {
			shown.Undoable, err = goingplan.UndoOf(ctx, pool, turn.ID)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		read.Turns[index] = shown
	}
	core.WriteJSON(w, http.StatusOK, read)
}
