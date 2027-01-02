package going

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type goingRunWithPlan struct {
	goingrun.Run
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
	Reply     string                   `json:"reply,omitempty"`
	Plan      *goingplan.Plan          `json:"plan,omitempty"`
	Undoable  bool                     `json:"undoable"`
	NoUndo    string                   `json:"no_undo,omitempty"`
	Reversals []goingplan.UndoLine     `json:"reversals,omitempty"`
}

func (s *Server) getGoingPlan(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return
	}
	answer, ok := s.readGoingRunWithPlan(w, r, id, caller)
	if !ok {
		return
	}
	if answer.Plan == nil {
		core.WriteError(w, r, apicode.GoingPlanNotFound, "this run has proposed no plan")
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer.Plan)
}

func (s *Server) readGoingRunWithPlan(w http.ResponseWriter, r *http.Request, id string, caller model.Actor) (goingRunWithPlan, bool) {
	ctx := r.Context()
	run, replies, err := goingrun.ReadReplied(ctx, s.Deps.Store.Pool, id, caller)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
		return goingRunWithPlan{}, false
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	answer, err := s.goingRunFor(ctx, run, replies, caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return goingRunWithPlan{}, false
	}
	return answer, true
}

func (s *Server) goingRunFor(ctx context.Context, run goingrun.Run, replies []string, caller model.Actor) (goingRunWithPlan, error) {
	pool := s.Deps.Store.Pool
	reader, err := s.GoingPlanReader(ctx, pool, caller)
	if err != nil {
		return goingRunWithPlan{}, err
	}
	plan, err := goingplan.PlanOf(ctx, pool, run.ID, model.CanonicalLogin(caller.ID))
	if err != nil {
		return goingRunWithPlan{}, err
	}
	if plan != nil {
		if plan, err = reader.Released(ctx, plan); err != nil {
			return goingRunWithPlan{}, err
		}
	}
	landings, err := reader.Landings(ctx, run.ID)
	if err != nil {
		return goingRunWithPlan{}, err
	}
	var reversals []goingplan.UndoLine
	undoable, noUndo := false, ""
	if len(landings) != 0 {
		if reversals, undoable, err = goingRunReversals(ctx, reader, landings, goingrun.Ended(run.State)); err != nil {
			return goingRunWithPlan{}, err
		}
	}
	if goingrun.Ended(run.State) && earlierLanding(landings) {
		undoable, noUndo = false, goingNoUndoWords
	}
	if run.StopReason != nil && !goingReasonDispatchWrote(*run.StopReason) {
		unknown := GoingEndUnknown
		run.StopReason = &unknown
	}
	reply, plan, err := s.readableGoingWords(ctx, caller, reader, &run, replies, plan)
	return goingRunWithPlan{Run: run, Reply: reply, Plan: plan, Undoable: undoable, NoUndo: noUndo, Reversals: reversals}, err
}

func (s *Server) readableGoingWords(ctx context.Context, caller model.Actor, reader *PlanBackend, run *goingrun.Run, replies []string,
	plan *goingplan.Plan) (string, *goingplan.Plan, error) {
	if len(replies) == 0 && plan == nil && run.StopReason == nil {
		return "", nil, nil
	}
	sightsOf := s.GoingRunSights
	if reader.HidesNoWords() {
		sightsOf = s.ListedRunSights
	}
	sights, err := sightsOf(ctx, caller, []string{run.ID})
	if err != nil {
		return "", nil, err
	}
	sight, said := sights[run.ID], slices.Clone(replies)
	if reader.HidesNoWords() && !sight.Hidden {
		return strings.Join(replies, "\n\n"), plan, nil
	}
	if run.StopReason != nil {
		said = append(said, *run.StopReason)
	}
	reader.Run = run.ID
	hides, err := reader.NamesHidden(ctx, run.Words, said)
	if err != nil {
		return "", nil, err
	}
	if run.StopReason != nil && hides[len(replies)] {
		run.StopReason = nil
	}
	if sight.Hidden {
		plan = s.planWithoutWords(plan)
	}
	if sight.Listed && sight.Hidden && len(replies) > 0 {
		return GoingWordsHidden, plan, nil
	}
	unread := false
	if len(replies) > 0 {
		if unread, err = reader.InputsHidden(ctx, run.ID); err != nil {
			return "", nil, err
		}
	}
	var told []string
	for at, reply := range replies {
		if !unread && !hides[at] {
			told = append(told, reply)
		}
	}
	return strings.Join(told, "\n\n"), plan, nil
}

func (s *Server) planWithoutWords(plan *goingplan.Plan) *goingplan.Plan {
	if plan == nil {
		return nil
	}
	return PlanWithoutWords(s.GoingAPI, plan)
}

func (a *AgentListener) planCall(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	if request.Proposal == nil || request.Step < 1 || request.Row != nil {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "a plan call needs a proposal and a positive step, not an approved row")
	}
	defer store.ReportDeadline(ctx, a.S.Log(), GoingCallTime, "the plan of a command run")
	body, err := a.storePlan(ctx, request)
	if err != nil {
		return agentwire.CallAnswer{}, a.planCallRefusal(request.Run, err)
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body, ContentType: "application/json"}, nil
}

func (a *AgentListener) planCallRefusal(run string, err error) *apirefusal.AgentRefusal {
	if refused, ok := errors.AsType[*apirefusal.AgentRefusal](err); ok {
		return refused
	}
	words, failed := a.planWords(run, err)
	if failed != nil {
		return failed
	}
	return GoingAgentRefusal(apicode.AgentCallRefused, "%s", words)
}

// planWords is err's text where a plan wrote the whole of it, else the worker error in its place.
func (a *AgentListener) planWords(run string, err error) (string, *apirefusal.AgentRefusal) {
	if words, own := goingplan.RefusalText(err); own {
		return words, nil
	}
	return "", Of(a.S).GoingWorkerError(agentwire.CallCall, run, err)
}

func (a *AgentListener) storePlan(ctx context.Context, request agentwire.CallRequest) ([]byte, error) {
	var (
		body  []byte
		plan  *goingplan.Plan
		held  bool
		asker model.Actor
	)
	err := goingrun.WithLeasedPlan(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken, func(tx pgx.Tx) (int, error) {
		if err := store.AllowIdle(ctx, tx, GoingCallTime); err != nil {
			return 0, err
		}
		caller, refused := a.authorizeCallOn(ctx, tx, request, true)
		if refused != nil {
			return 0, refused
		}
		asker = caller.Actor
		login := model.CanonicalLogin(caller.Actor.ID)
		run, err := goingrun.ReadLeased(ctx, tx, request.Run, login)
		if err != nil {
			return 0, err
		}
		backend, err := Of(a.S).GoingPlanBackend(ctx, tx, caller.Actor)
		if err != nil {
			return 0, err
		}
		filing, err := goingFilingRun(ctx, tx, run.ID)
		if err != nil {
			return 0, err
		}
		proposal := *request.Proposal
		atOnce := false
		if filing {
			if atOnce, err = goingFiledAtOnce(ctx, tx, run.ID, request.Step, proposal); err != nil {
				return 0, err
			}
		}
		held, proposal.Filed = filing && !atOnce, atOnce
		if atOnce {
			set, err := a.S.ConfiguredNewIssue(ctx)
			if err != nil {
				return 0, err
			}
			if proposal, err = goingNewIssueLabel(proposal, set.Label); err != nil {
				return 0, err
			}
		}
		carry, err := goingCarryOf(ctx, tx, run.Continues, run.Words, caller.Actor, backend.hidesWordsOf)
		if err != nil {
			return 0, err
		}
		var inserted bool
		plan, inserted, err = goingplan.KeepPlan(ctx, tx, run.ID, login, request.Step, proposal, func() (goingplan.Plan, error) {
			built, err := goingplan.Build(ctx, run, proposal, backend)
			if err == nil && !filing && carry.carries(proposal) {
				var calls map[int]goingplan.CarriedCall
				if calls, err = Of(a.S).goingCarriedCalls(ctx, tx, core.RequestKeyLogin(caller.Actor, caller.Human), carry); err == nil {
					err = goingplan.MarkCarried(backend.Lookups.Catalogue, &built, carry.plan, carry.from, carry.landings, calls)
				}
			}
			return built, err
		})
		if err != nil {
			return 0, err
		}
		if inserted && atOnce {
			if plan, err = a.approveFiledPlan(ctx, tx, run.ID, *plan, backend); err != nil {
				return 0, err
			}
		}
		if inserted {
			return plan.Number, nil
		}
		return 0, nil
	}, func(tx pgx.Tx) error {
		caller, refused := a.authorizeCallOn(ctx, tx, request, true)
		if refused != nil {
			return refused
		}
		reader, err := Of(a.S).GoingPlanReader(ctx, tx, caller.Actor)
		if err != nil {
			return err
		}
		if err := reader.ReleaseForAPI(ctx, plan); err != nil {
			return err
		}
		if body, err = json.Marshal(goingPlanCallAnswer(plan)); err != nil {
			return err
		}
		rows, err := json.Marshal(plan.Rows)
		if err != nil {
			return err
		}
		return goingrun.NoteSources(ctx, tx, request.Run, request.LeaseToken, caller.Actor, reader.viewer, sourcesShownIn(rows))
	})
	if err != nil {
		return nil, err
	}
	if held {
		return body, nil
	}
	reviewed, err := a.autoReview(ctx, request, asker, plan)
	if err != nil {
		return nil, err
	}
	if reviewed != nil {
		return json.Marshal(goingPlanCallAnswer(reviewed))
	}
	return body, nil
}

func goingPlanCallAnswer(plan *goingplan.Plan) agentwire.PlanAnswer {
	answer := agentwire.PlanAnswer{Plan: plan.Number, Rows: make([]agentwire.PlanRowRead, 0, len(plan.Rows))}
	for _, row := range plan.Rows {
		read := agentwire.PlanRowRead{
			Row: row.Number, Tool: row.Tool, Arguments: row.Arguments, Item: row.Item, Fields: row.Fields, Now: row.Before,
		}
		if row.Review != nil && row.Review.Outcome == goingplan.ReviewWaits {
			read.Waits = []string{row.Review.Reason}
		}
		answer.Rows = append(answer.Rows, read)
		if row.State == "approved" {
			answer.Run = append(answer.Run, agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: row.Number},
				Tool: row.Tool, Arguments: row.Arguments})
		}
	}
	answer.RowsWait = goingRowsWait(plan)
	return answer
}

// goingRowsWait says that a row of the plan waits for the person, so that the plan waits for them
// once its approved rows are written, as goingplan.KeepLanding decides.
func goingRowsWait(plan *goingplan.Plan) bool {
	for _, row := range plan.Rows {
		if row.State == agentwire.StateWaiting {
			return true
		}
	}
	return false
}

const (
	goingPartShape  = "shape"
	goingPartWords  = "words"
	goingPartPlaced = "placed"
)

var goingRowParts = map[string]string{
	"run": goingPartShape, "plan": goingPartShape, "mode": goingPartShape, "state": goingPartShape, "version": goingPartShape,
	"summary": goingPartWords, "titles": goingPartWords,
	"rows.row": goingPartShape, "rows.tool": goingPartShape, "rows.class": goingPartShape, "rows.state": goingPartShape,
	"rows.needs": goingPartShape, "rows.created": goingPartShape, "rows.item": goingPartShape, "rows.issue": goingPartShape,
	"rows.fields": goingPartShape, "rows.undoable": goingPartShape, "rows.editable": goingPartShape, "rows.also": goingPartShape,
	"rows.unchanged": goingPartShape, "rows.leaves": goingPartShape, "rows.delivered.outcome": goingPartShape, "rows.delivered.count": goingPartShape, "rows.retry": goingPartShape, "rows.outcome_unknown": goingPartShape, "rows.changed_since_approval": goingPartShape, "rows.tries": goingPartShape,
	"rows.review.outcome": goingPartShape, "rows.review.reason": goingPartShape, "rows.review.needs_row": goingPartShape,
	"rows.claim.kind": goingPartShape, "rows.claim.id": goingPartShape,
	"rows.values.in": goingPartShape, "rows.values.name": goingPartShape, "rows.values.label": goingPartShape, "rows.values.type": goingPartShape,
	"rows.values.allowed": goingPartShape, "rows.values.editable": goingPartShape, "rows.values.head": goingPartShape, "rows.source.field": goingPartShape,
	"rows.arguments": goingPartPlaced, "rows.before": goingPartPlaced, "rows.after": goingPartPlaced, "rows.values.value": goingPartPlaced, "rows.was": goingPartPlaced,
	"rows.reason": goingPartWords, "rows.says": goingPartWords, "rows.values.shown": goingPartWords, "rows.source.record": goingPartWords, "rows.source.words": goingPartWords,
}

// PlanWithoutWords is the plan as a reader who lost a source of its run reads it: the summary is
// Dispatch's own, it names no title, and each row is as RowWithoutWords gives it.
func PlanWithoutWords(catalogue goingapi.Catalogue, plan *goingplan.Plan) *goingplan.Plan {
	without := *plan
	without.Summary, without.Titles = GoingPlanSummaryWords, nil
	without.Rows = make([]goingplan.Row, len(plan.Rows))
	for at, row := range plan.Rows {
		without.Rows[at] = RowWithoutWords(catalogue, row)
	}
	return &without
}

// RowWithoutWords is the row without a part that can hold words of a source: its reason and its
// source's record and words are hidden whole, and its call, its values and what it shows before,
// after and as its target was keep only the strings its route's schema makes a key, an id or one
// of a fixed set (goingapi.Catalogue.Bare). The row says its change again in the values left; a
// row whose call the catalogue does not hold says only that something is hidden.
func RowWithoutWords(catalogue goingapi.Catalogue, row goingplan.Row) goingplan.Row {
	var operation goingapi.Operation
	call, err := goingapi.ParseCall(row.Arguments)
	if err == nil {
		operation, _, _ = catalogue.Match(call.Method, call.Path, call.Body)
		if row.Arguments, err = catalogue.Bare(call, GoingWordsHidden).Raw(); err != nil {
			row.Arguments = nil
		}
	} else {
		row.Arguments = catalogue.BareObject(goingapi.Operation{}, row.Arguments, GoingWordsHidden)
	}
	row.Before = catalogue.BareObject(operation, row.Before, GoingWordsHidden)
	row.After = catalogue.BareObject(operation, row.After, GoingWordsHidden)
	row.Was = catalogue.BareObject(operation, row.Was, GoingWordsHidden)
	if row.Reason != "" {
		row.Reason = GoingWordsHidden
	}
	if row.Values != nil {
		values := make([]goingapi.Value, len(row.Values))
		for at, value := range row.Values {
			values[at] = catalogue.BareValue(operation, value, GoingWordsHidden)
		}
		row.Values = values
	}
	switch {
	case row.Says == "":
	case operation.Name != "":
		row.Says = goingapi.Said(operation, row.Values)
	default:
		row.Says = GoingWordsHidden
	}
	if row.Source != nil {
		source := *row.Source
		for _, part := range []*string{&source.Record, &source.Words} {
			if *part != "" {
				*part = GoingWordsHidden
			}
		}
		row.Source = &source
	}
	return row
}

func goingRowWorded(catalogue goingapi.Catalogue, arguments json.RawMessage) bool {
	call, err := goingapi.ParseCall(arguments)
	if err != nil {
		return true
	}
	held, err := call.Raw()
	if err != nil {
		return true
	}
	bare, err := catalogue.Bare(call, GoingWordsHidden).Raw()
	return err != nil || !goingplan.SameValue(held, bare)
}
