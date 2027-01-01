package going

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
	Context   *goingrun.Context        `json:"context"`
	Steps     []goingrun.TurnStep      `json:"steps"`
	Frames    []goingConversationFrame `json:"frames"`
	Plan      *goingplan.Plan          `json:"plan"`
	Undoable  bool                     `json:"undoable"`
	NoUndo    string                   `json:"no_undo,omitempty"`
	// Reversals is what Undo did to each change of the turn, as the read of its run gives it.
	Reversals []goingplan.UndoLine `json:"reversals,omitempty"`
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

func (s *Server) goingConversationOf(c goingrun.Conversation) goingConversation {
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

func (s *Server) listGoingConversations(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPersonWithCredential(w, r)
	if !ok {
		return
	}
	query := core.V2Query[goingConversationsQuery](r)
	listed, total, err := goingrun.ConversationsOf(r.Context(), s.Deps.Store.Pool, caller,
		query.State == "waiting", query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.readableGoingStops(r.Context(), caller, listed); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.readableGoingPlanCounts(r.Context(), caller, listed); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.hideLostConversationPlaces(r.Context(), caller, listed, nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	items := make([]goingConversation, len(listed))
	for index, c := range listed {
		items[index] = s.goingConversationOf(c)
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, query.PageQuery))
}

func (s *Server) getGoingConversation(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	conversation, turns, err := goingrun.ConversationOf(ctx, s.Deps.Store.Pool, id, caller)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
		return
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	}
	listed := []goingrun.Conversation{conversation}
	if err := s.readableGoingStops(ctx, caller, listed); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.readableGoingPlanCounts(ctx, caller, listed); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.hideLostConversationPlaces(ctx, caller, listed, turns); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read := goingConversationRead{goingConversation: s.goingConversationOf(listed[0]), Turns: make([]goingConversationTurn, len(turns))}
	for index, turn := range turns {
		if read.Turns[index], err = s.goingTurnFor(ctx, caller, turn); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	for index := range read.Turns {
		reader.Text(&read.Turns[index].WordsTree, read.Turns[index].Words)
	}
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, read)
}

func (s *Server) goingTurnFor(ctx context.Context, caller model.Actor, turn goingrun.Turn) (goingConversationTurn, error) {
	replies, err := goingrun.Replies(ctx, s.Deps.Store.Pool, turn.ID)
	if err != nil {
		return goingConversationTurn{}, err
	}
	answer, err := s.goingRunFor(ctx, turn.Run, replies, caller)
	if err != nil {
		return goingConversationTurn{}, err
	}
	reader, err := s.GoingPlanReader(ctx, s.Deps.Store.Pool, caller)
	if err != nil {
		return goingConversationTurn{}, err
	}
	frames, lost, err := s.goingFramesFor(ctx, caller, turn.Run, turn.Frames, !reader.HidesNoWords())
	if err != nil {
		return goingConversationTurn{}, err
	}
	shown := goingConversationTurn{Run: answer.Run, Context: turn.Context, Steps: slices.Clone(turn.Steps), Plan: answer.Plan,
		Undoable: answer.Undoable, NoUndo: answer.NoUndo, Reversals: answer.Reversals, Frames: make([]goingConversationFrame, 0, len(frames)+1)}
	if lost {
		data, err := json.Marshal(map[string]string{"text": GoingWordsHidden})
		if err != nil {
			return goingConversationTurn{}, err
		}
		shown.Frames = append(shown.Frames, goingConversationFrame{Name: GoingReplyFrame, Data: data})
	}
	for _, frame := range frames {
		shown.Frames = append(shown.Frames, goingConversationFrame{Sequence: frame.Sequence, Name: frame.Name, Data: frame.Data})
	}
	notes := make([]string, len(shown.Steps))
	for at, step := range shown.Steps {
		notes[at] = step.Note
	}
	hides := make([]bool, len(notes))
	if !reader.HidesNoWords() {
		reader.Run = turn.ID
		if hides, err = reader.NamesHidden(ctx, turn.Words, notes); err != nil {
			return goingConversationTurn{}, err
		}
	}
	for at := range shown.Steps {
		if lost || hides[at] {
			shown.Steps[at].Note = ""
		}
	}
	return shown, nil
}

func (s *Server) hideLostConversationPlaces(ctx context.Context, caller model.Actor, listed []goingrun.Conversation, turns []goingrun.Turn) error {
	places := make([]**goingrun.Context, 0, 2*len(listed)+len(turns))
	for index := range listed {
		places = append(places, &listed[index].Context, &listed[index].LatestContext)
	}
	for index := range turns {
		places = append(places, &turns[index].Context)
	}
	return s.HideLostPlaces(ctx, caller, places...)
}

func (s *Server) readableGoingPlanCounts(ctx context.Context, caller model.Actor, listed []goingrun.Conversation) error {
	var runs []string
	for _, c := range listed {
		if c.Plan != nil {
			runs = append(runs, c.Plan.Run)
		}
	}
	if len(runs) == 0 {
		return nil
	}
	refused, err := s.RefusedGoingPlans(ctx, caller, runs)
	if err != nil {
		return err
	}
	for index := range listed {
		if plan := listed[index].Plan; plan != nil && refused[plan.Run] {
			listed[index].Plan = nil
		}
	}
	return nil
}

func (s *Server) readableGoingStops(ctx context.Context, caller model.Actor, listed []goingrun.Conversation) error {
	var at []int
	var reasons []string
	for index := range listed {
		if stop := listed[index].Latest.StopReason; stop != nil {
			reason := *stop
			if !goingReasonDispatchWrote(reason) {
				reason = GoingEndUnknown
			}
			listed[index].Latest.StopReason = &reason
			at, reasons = append(at, index), append(reasons, reason)
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	reader, err := s.GoingPlanReader(ctx, s.Deps.Store.Pool, caller)
	if err != nil {
		return err
	}
	hides, err := reader.NamesHidden(ctx, "", reasons)
	if err != nil {
		return err
	}
	for index, hidden := range hides {
		if hidden {
			listed[at[index]].Latest.StopReason = nil
		}
	}
	return nil
}
