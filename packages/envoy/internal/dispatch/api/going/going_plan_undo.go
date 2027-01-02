package going

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) authorizeGoingReversal(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := s.SignedRunGrant(w, r, routing.Caller{Kind: routing.CallerSignInPerson}); !ok {
		return false
	}
	if _, ok := parseGoingRunID(w, r); !ok {
		return false
	}
	return requireAbsentReversalBody(w, r)
}

func (s *Server) authorizeStoredGoingReversal(w http.ResponseWriter, r *http.Request, body []byte) ([]byte, bool) {
	id, person, signIn, ok := s.signedGoingPerson(w, r)
	if !ok {
		return nil, false
	}
	if err := s.keptGoingReversal(r.Context(), id, person, signIn, body); err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	return body, true
}

func (s *Server) keptGoingReversal(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant, body []byte) error {
	reader, err := s.goingReplayReader(ctx, id, person, signIn)
	if err != nil {
		return err
	}
	var held map[string]json.RawMessage
	var heldRun string
	var lines []struct{ Plan, Row int32 }
	if json.Unmarshal(body, &held) != nil || json.Unmarshal(held["run"], &heldRun) != nil || heldRun != id ||
		json.Unmarshal(held["lines"], &lines) != nil || lines == nil {
		return goingRunNotFound()
	}
	for key := range held {
		switch key {
		case "run", "lines", "write_recipients":
		default:
			return goingRunNotFound()
		}
	}
	if len(lines) == 0 {
		return nil
	}
	plans, rowNumbers := make([]int32, len(lines)), make([]int32, len(lines))
	for i, line := range lines {
		plans[i], rowNumbers[i] = line.Plan, line.Row
	}
	visible, err := storedGoingReversalVisible(ctx, reader, id, held["lines"], plans, rowNumbers)
	if err == nil && !visible {
		err = goingRunNotFound()
	}
	return err
}

func storedGoingReversalVisible(ctx context.Context, reader *PlanBackend, run string, held json.RawMessage, plans, rowNumbers []int32) (bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := reader.Q.Query(ctx, `select plan, row, effect, reversal
		from going_plan_landings where run_id = $1::uuid and (plan, row) in
		(select held.plan, held.row from unnest($2::integer[], $3::integer[]) as held(plan, row))
		order by plan desc, row desc`, run, plans, rowNumbers)
	if err != nil {
		return false, err
	}
	landings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (goingplan.Landing, error) {
		var l goingplan.Landing
		err := row.Scan(&l.Plan, &l.Row, &l.Effect, &l.Reversal)
		return l, err
	})
	if err != nil || len(landings) != len(plans) {
		return false, err
	}
	receipts := make([]goingplan.UndoLine, 0, len(landings))
	keys := make([]string, 0, len(landings))
	for _, l := range landings {
		var ok bool
		keys, ok = appendGoingReversalTargets(keys, l, l.Reversal)
		if !ok {
			return false, nil
		}
		receipts = append(receipts, *l.Reversal)
	}
	if !goingplan.SameValue(held, core.GoingValue(receipts)) {
		return false, nil
	}
	visible, err := reader.VisibleIssues(ctx, keys)
	if err != nil {
		return false, err
	}
	if !goingReversalTargetsVisible(visible, keys) {
		return false, nil
	}
	for _, l := range landings {
		visible, err := goingReversalArtifactVisible(ctx, reader, l.Effect)
		if err != nil || !visible {
			return false, err
		}
	}
	return true, nil
}

func appendGoingReversalTargets(keys []string, l goingplan.Landing, receipt *goingplan.UndoLine) ([]string, bool) {
	effect := l.Effect
	if effect == nil || effect.Item == "" || receipt == nil || receipt.Plan != l.Plan || receipt.Row != l.Row ||
		len(effect.Fields) == 0 || len(receipt.Fields) != len(effect.Fields) {
		return nil, false
	}
	switch effect.Kind {
	case "create", "claim", "field":
	case "suggestion":
		if effect.Artifact == "" || effect.Comment == "" || len(effect.Fields) != 1 || effect.Fields[0] != "suggestion" {
			return nil, false
		}
	default:
		return nil, false
	}
	keys = append(keys, effect.Item)
	for i, field := range effect.Fields {
		if receipt.Fields[i].Field != field {
			return nil, false
		}
		switch goingplan.IssueField(field) {
		case "parent":
			for _, value := range [...]json.RawMessage{effect.Before[field], effect.After[field]} {
				var parent string
				if json.Unmarshal(value, &parent) != nil {
					return nil, false
				}
				if parent != "" {
					keys = append(keys, parent)
				}
			}
		case "blocked_by":
			var before, after []string
			if json.Unmarshal(effect.Before[field], &before) != nil || json.Unmarshal(effect.After[field], &after) != nil {
				return nil, false
			}
			keys = append(keys, goingSetDifference(before, after)...)
			keys = append(keys, goingSetDifference(after, before)...)
		}
	}
	return keys, true
}

func goingReversalTargetsVisible(visible map[string]bool, keys []string) bool {
	for _, key := range keys {
		if !visible[key] {
			return false
		}
	}
	return true
}

func requireAbsentReversalBody(w http.ResponseWriter, r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	refused := reversalTakesNoBody()
	core.WriteError(w, r, refused.Code, refused.Message)
	return false
}

func reversalTakesNoBody() *apicode.Refused {
	return core.Errorf(apicode.GoingPlanReviewInput, "reversal does not take a request body")
}

const reversalMetAnother = "another write was in the way of this reversal; the same request goes on with the rest"

type reversalConflict struct {
	refusal *apicode.Refused
	ended   error
}

func (e *reversalConflict) Error() string { return e.refusal.Error() }

func (e *reversalConflict) Unwrap() error { return e.refusal }

func conflictAfterARow(ctx context.Context, err error) error {
	attempt := store.AttemptFrom(ctx)
	if !attempt.RefusedWith(err) || len(attempt.Durable()) == 0 {
		return err
	}
	return &reversalConflict{refusal: core.WriteConflictRefusal(reversalMetAnother), ended: err}
}

func (s *Server) reverseGoingRun(w http.ResponseWriter, r *http.Request) {
	id, person, signIn, ok := s.signedGoingPerson(w, r)
	if !ok {
		return
	}
	if !requireAbsentReversalBody(w, r) {
		return
	}
	undone, err := s.reverseGoingRunOf(r.Context(), w.Header(), id, person, signIn)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, undone)
}

// reverseGoingRunOf undoes what run id changed. A conflict that stopped it after some of the rows is an answer that a
// repeat changes, so it tells headers that no cache may keep it.
func (s *Server) reverseGoingRunOf(ctx context.Context, headers http.Header, id string, person model.Actor, signIn core.GoingGrant) (goingplan.Undo, error) {
	undone, err := s.undoGoingEffects(ctx, id, person, signIn)
	if errors.Is(err, pgx.ErrNoRows) {
		return goingplan.Undo{}, goingRunNotFound()
	}
	conflict, met := errors.AsType[*reversalConflict](err)
	if !met {
		return undone, err
	}
	if conflict.ended != nil {
		s.LogHandlerError(new(http.Request).WithContext(ctx), slog.LevelError, "dispatch: a reversal's row ended in a conflict", conflict.ended, "code", apicode.WriteConflict.Name(), "cause", core.ConflictCause(conflict.ended))
	}
	if route, ok := core.MountedRoute(ctx); ok {
		s.WriteConflicts.Inc([2]string{"route", route.Method + " " + route.Pattern})
	}
	headers.Set("Cache-Control", "no-store")
	return goingplan.Undo{}, conflict.refusal
}

type goingReversal struct {
	line   goingplan.UndoLine
	keys   []string
	effect *goingplan.Effect
}

func (s *Server) visibleGoingReversals(ctx context.Context, person model.Actor, signIn core.GoingGrant, landed []goingReversal) ([]goingReversal, error) {
	pool := s.Deps.Store.Pool
	if err := s.ConfirmGoingSignInOn(ctx, pool, signIn); err != nil {
		return nil, err
	}
	if len(landed) == 0 {
		return nil, nil
	}
	reader, err := s.GoingPlanReader(ctx, pool, person)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, reversal := range landed {
		keys = append(keys, reversal.keys...)
	}
	visible, err := reader.VisibleIssues(ctx, keys)
	if err != nil {
		return nil, err
	}
	var seen []goingReversal
	for _, reversal := range landed {
		if !goingReversalTargetsVisible(visible, reversal.keys) {
			continue
		}
		stillVisible, err := goingReversalArtifactVisible(ctx, reader, reversal.effect)
		if err != nil {
			return nil, err
		}
		if stillVisible {
			seen = append(seen, reversal)
		}
	}
	return seen, nil
}

func (s *Server) nameReversedIssues(ctx context.Context, err error, person model.Actor, signIn core.GoingGrant, landed []goingReversal) error {
	refused, ok := errors.AsType[*apicode.Refused](err)
	if !ok || refused.Code != apicode.WriteConflict {
		return err
	}
	seen, readErr := s.visibleGoingReversals(ctx, person, signIn, landed)
	if readErr != nil {
		return readErr
	}
	var reversed []string
	for _, reversal := range seen {
		putBack := slices.ContainsFunc(reversal.line.Fields, func(field goingplan.UndoField) bool { return field.OK })
		if putBack && !slices.Contains(reversed, reversal.effect.Item) {
			reversed = append(reversed, reversal.effect.Item)
		}
	}
	refused.Message = reversalMetAnother
	if len(reversed) != 0 {
		refused.Message = fmt.Sprintf("another write was in the way of this reversal; what it reversed before on %s stays reversed, and the same request goes on with the rest",
			strings.Join(reversed, ", "))
	}
	return err
}

func (s *Server) undoGoingEffects(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant) (goingplan.Undo, error) {
	out := goingplan.Undo{Run: id, Lines: []goingplan.UndoLine{}}
	pool := s.Deps.Store.Pool
	run, err := goingrun.Read(ctx, pool, id, person)
	if err != nil {
		return out, err
	}
	if !goingrun.Ended(run.State) {
		return out, core.Errorf(apicode.GoingRunNotEnded, "finish or stop the run before reversing it")
	}
	landings, err := goingplan.Landings(ctx, pool, id)
	if err != nil {
		return out, err
	}
	var landed []goingReversal
	for i := len(landings) - 1; i >= 0; i-- {
		l := landings[i]
		if l.Effect == nil {
			continue
		}
		line, visible, err := s.undoGoingEffect(ctx, id, person, signIn, l)
		if err != nil {
			return out, s.nameReversedIssues(ctx, conflictAfterARow(ctx, err), person, signIn, landed)
		}
		if visible {
			if keys, ok := appendGoingReversalTargets(nil, l, &line); ok {
				landed = append(landed, goingReversal{line: line, keys: keys, effect: l.Effect})
			}
		}
	}
	seen, err := s.visibleGoingReversals(ctx, person, signIn, landed)
	if err != nil {
		return out, conflictAfterARow(ctx, err)
	}
	for _, reversal := range seen {
		out.Lines = append(out.Lines, reversal.line)
	}
	return out, nil
}

func (s *Server) undoGoingEffect(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant, l goingplan.Landing) (goingplan.UndoLine, bool, error) {
	line := goingplan.UndoLine{Plan: l.Plan, Row: l.Row, Fields: []goingplan.UndoField{}}
	pool := s.Deps.Store.Pool
	receipt := func(ctx context.Context, q core.Queryer) (*goingplan.UndoLine, error) {
		var saved *goingplan.UndoLine
		err := q.QueryRow(ctx, `select reversal from going_plan_landings where run_id = $1::uuid and plan = $2 and row = $3`,
			id, l.Plan, l.Row).Scan(&saved)
		return saved, err
	}
	prepare := func(ctx context.Context, tx pgx.Tx) error {
		if err := LockGoingWrites(ctx, tx, id); err != nil {
			return err
		}
		saved, err := receipt(ctx, tx)
		if err != nil {
			return err
		}
		if saved != nil {
			return core.ErrIssueChanged()
		}
		return nil
	}
	for range 2 {
		line.Fields = line.Fields[:0]
		reader, err := s.GoingPlanReader(ctx, pool, person)
		if err != nil {
			return line, false, err
		}
		var hidden goingplan.Refusal
		if err := goingEffectVisible(ctx, reader, l.Effect); err != nil {
			if errors.As(err, &hidden) {
				return line, false, nil
			}
			return line, false, err
		}
		if l.Reversal != nil {
			return *l.Reversal, true, nil
		}
		var targets []string
		call, mutation, err := s.prepareGoingUndo(ctx, reader, id, l.Effect, &line, &targets)
		if err != nil {
			return line, false, err
		}
		mutation.BeforeIssue = prepare
		mutation.Keep = func(ctx context.Context, tx pgx.Tx, kept core.GoingKept) error {
			state, _, err := goingrun.LockOwned(ctx, tx, id, person)
			if err != nil {
				return err
			}
			if !goingrun.Ended(state) {
				return core.Errorf(apicode.GoingRunNotEnded, "the run has not ended")
			}
			reversal := line
			if kept.SuggestionKept {
				reversal.Fields = []goingplan.UndoField{keptGoingField("suggestion", nil)}
			}
			if err := goingplan.KeepReversal(ctx, tx, id, l, reversal); err != nil {
				return err
			}
			if err := s.ConfirmGoingSignInOn(ctx, tx, signIn); err != nil {
				return err
			}
			current, err := s.GoingPlanReader(ctx, tx, person)
			if err != nil {
				return err
			}
			if err := goingEffectVisible(ctx, current, l.Effect); err != nil {
				var hidden goingplan.Refusal
				if errors.As(err, &hidden) {
					return core.Errorf(apicode.GoingPlanChanged, "the reversal target is no longer available")
				}
				return err
			}
			if len(targets) != 0 {
				visible, err := current.VisibleIssues(ctx, targets)
				if err != nil {
					return err
				}
				for _, target := range targets {
					if !visible[target] {
						return core.Errorf(apicode.GoingPlanChanged, "a reversal link is no longer available")
					}
				}
			}
			return nil
		}
		var refused error
		if call.Method == "" {
			err := s.keepUnchangedGoingUndo(ctx, mutation)
			if err == nil {
				return line, true, nil
			}
			var apiRefusal *apicode.Refused
			if !errors.As(err, &apiRefusal) || apiRefusal.Code != apicode.IssueChanged {
				refused = err
			}
		} else {
			answer, code, err := s.ServeGoingReversal(ctx, GoingBarCaller(person, true, id), call, mutation)
			if err != nil {
				return line, false, err
			}
			switch {
			case code == apicode.DocServiceUnavailable:
				refused = core.Errorf(apicode.DocServiceUnavailable, "%s", GoingAnswerMessage(code, answer))
			case code == apicode.WriteConflict:
				refused = &reversalConflict{refusal: core.WriteConflictRefusal(reversalMetAnother)}
			case code == apicode.IssueChecksChanged:
				refused = s.WriteConflict(ctx, "the checks of an issue that it reverses changed at each attempt", "row", l.Row)
			case answer.Status < http.StatusBadRequest || httpoutage.Is(answer.Status) || answer.Cut:
				refused = fmt.Errorf("the write route failed to reverse row %d (HTTP %d)", l.Row, answer.Status)
			case code == apicode.KeyInFlight:
				refused = core.ErrRequestKeyTakenOver
			case code != apicode.IssueChanged:
				refused = core.Errorf(apicode.GoingPlanChanged, "the write route refused reversal of row %d (HTTP %d)", l.Row, answer.Status)
			}
		}
		l.Reversal, err = receipt(ctx, pool)
		if err != nil {
			return line, false, err
		}
		if l.Reversal != nil {
			return *l.Reversal, true, nil
		}
		if refused != nil {
			current, err := s.GoingPlanReader(ctx, pool, person)
			if err != nil {
				return line, false, err
			}
			if err := goingEffectVisible(ctx, current, l.Effect); err != nil {
				if errors.As(err, &hidden) {
					return line, false, nil
				}
				return line, false, err
			}
			return line, false, refused
		}
	}
	return line, false, core.Errorf(apicode.GoingPlanChanged, "the item changed during reversal; try again")
}

func (s *Server) keepUnchangedGoingUndo(ctx context.Context, mutation *core.GoingRouteMutation) error {
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := mutation.PrepareIssueWrite(ctx, tx); err != nil {
			return err
		}
		return issuekit.LockPatchOwners(ctx, tx, mutation.Item)
	})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	issue, err := issuekit.Of(s.Server).LoadIssue(ctx, tx, mutation.Item)
	if err != nil {
		return err
	}
	if err := mutation.CheckIssue(issue); err != nil {
		return err
	}
	if err := mutation.Keep(ctx, tx, core.GoingKept{}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func goingEffectVisible(ctx context.Context, reader *PlanBackend, effect *goingplan.Effect) error {
	defer core.AuthTimeOf(ctx).Span()()
	if effect.Kind == "suggestion" {
		if effect.Artifact == "" {
			return PlanTargetRefusal()
		}
		_, artifact, err := reader.Document(ctx, effect.Item, effect.Artifact)
		if err == nil && artifact.ID != effect.Artifact {
			return PlanTargetRefusal()
		}
		return err
	}
	_, err := reader.IssueForAPI(ctx, effect.Item)
	return err
}

func goingReversalArtifactVisible(ctx context.Context, reader *PlanBackend, effect *goingplan.Effect) (bool, error) {
	if effect.Kind != "suggestion" {
		return true, nil
	}
	err := goingEffectVisible(ctx, reader, effect)
	var hidden goingplan.Refusal
	if errors.As(err, &hidden) {
		return false, nil
	}
	return err == nil, err
}

func (s *Server) prepareGoingUndo(ctx context.Context, reader *PlanBackend, run string, effect *goingplan.Effect, line *goingplan.UndoLine, targets *[]string) (goingplan.Call, *core.GoingRouteMutation, error) {
	m := &core.GoingRouteMutation{Item: effect.Item, Fields: effect.Fields}
	if effect.Kind == "suggestion" {
		tool, ok := goingtools.Lookup("dispatch_suggest")
		if !ok || effect.Comment == "" {
			return goingplan.Call{}, nil, core.ErrGoingMutation
		}
		for _, route := range tool.Routes {
			if len(route.UndoRoutes) == 0 {
				continue
			}
			method, path, ok := strings.Cut(route.UndoRoutes[0], " ")
			if !ok {
				return goingplan.Call{}, nil, core.ErrGoingMutation
			}
			m.Reject = effect
			line.Fields = append(line.Fields, undoneGoingField("suggestion"))
			return goingplan.Call{Method: method, Path: strings.ReplaceAll(path, "{id}", url.PathEscape(effect.Comment)),
				Body: json.RawMessage(`{"state":"rejected"}`)}, m, nil
		}
		return goingplan.Call{}, nil, core.ErrGoingMutation
	}
	issue, err := reader.IssueForAPI(ctx, effect.Item)
	if err != nil {
		return goingplan.Call{}, nil, err
	}
	m.Sequence = &issue.LastSeq
	path := "/api/v2/issues/" + url.PathEscape(issue.Key)
	values := core.GoingIssueValues(issue, effect.Fields)
	if effect.Kind == "claim" {
		values["claim"] = core.GoingClaimValue(issue)
	}
	body := map[string]json.RawMessage{}
	for _, field := range effect.Fields {
		if field == "advances" && !reader.viewer.Open {
			line.Fields = append(line.Fields, keptGoingField(field, nil))
			continue
		}
		writer, newer, err := goingLaterWriter(ctx, reader.Q, issue.Key, run, goingplan.IssueField(field), effect.Sequence, effect.Kind == "create")
		if err != nil {
			return goingplan.Call{}, nil, err
		}
		if newer || !goingplan.SameValue(values[field], effect.After[field]) || (effect.Kind == "create" && issue.ClosedAt != nil) {
			line.Fields = append(line.Fields, keptGoingField(field, writer))
			continue
		}
		value := effect.Before[field]
		switch {
		case effect.Kind == "create":
			body["status"] = json.RawMessage(`"done"`)
		case field == "claim":
			var holder *goingplan.Holder
			if err := json.Unmarshal(value, &holder); err != nil {
				return goingplan.Call{}, nil, err
			}
			method := http.MethodDelete
			if holder != nil {
				if holder.Kind != "user" || model.CanonicalLogin(holder.ID) != model.CanonicalLogin(reader.Lookups.Person.ID) {
					line.Fields = append(line.Fields, goingplan.UndoField{Field: field, Message: "cannot restore another person's claim"})
					continue
				}
				method = http.MethodPut
			}
			line.Fields = append(line.Fields, undoneGoingField(field))
			return goingplan.Call{Method: method, Path: path + "/claim", Body: json.RawMessage(`{}`)}, m, nil
		case goingplan.IssueField(field) == "blocked_by":
			var before, after []string
			if err := json.Unmarshal(value, &before); err != nil {
				return goingplan.Call{}, nil, err
			}
			if err := json.Unmarshal(effect.After[field], &after); err != nil {
				return goingplan.Call{}, nil, err
			}
			add, remove := goingSetDifference(before, after), goingSetDifference(after, before)
			links := append(slices.Clone(add), remove...)
			allowed, err := reader.VisibleIssues(ctx, links)
			if err != nil {
				return goingplan.Call{}, nil, err
			}
			if len(allowed) != len(add)+len(remove) {
				line.Fields = append(line.Fields, keptGoingField(field, nil))
				continue
			}
			*targets = append(*targets, links...)
			body["needs_add"], body["needs_remove"] = core.GoingValue(add), core.GoingValue(remove)
		case field == "parent" && string(value) != "null":
			var parent string
			if err := json.Unmarshal(value, &parent); err != nil {
				return goingplan.Call{}, nil, err
			}
			allowed, err := reader.VisibleIssues(ctx, []string{parent})
			if err != nil {
				return goingplan.Call{}, nil, err
			}
			if !allowed[parent] {
				line.Fields = append(line.Fields, keptGoingField(field, nil))
				continue
			}
			*targets = append(*targets, parent)
			body[field] = value
		case field == "rank":
			var rank string
			if err := json.Unmarshal(value, &rank); err != nil {
				return goingplan.Call{}, nil, err
			}
			m.Rank = &rank
		case field == "advances":
			body["advances_revision"] = json.RawMessage(strconv.FormatInt(issue.AdvancesRevision, 10))
			body[field] = value
		default:
			body[field] = value
		}
		line.Fields = append(line.Fields, undoneGoingField(field))
	}
	if len(body) == 0 && m.Rank == nil {
		return goingplan.Call{}, m, nil
	}
	return goingplan.Call{Method: http.MethodPatch, Path: path, Body: core.GoingValue(body)}, m, nil
}

func goingSetDifference(a, b []string) []string {
	out := []string{}
	for _, item := range a {
		if !slices.Contains(b, item) {
			out = append(out, item)
		}
	}
	return out
}

func keptGoingField(field string, by *goingplan.UndoWriter) goingplan.UndoField {
	return goingplan.UndoField{Field: field, By: by, Message: "kept; the field is no longer the run's change"}
}

func undoneGoingField(field string) goingplan.UndoField {
	return goingplan.UndoField{Field: field, OK: true, Message: "reversed"}
}

func goingLaterWriter(ctx context.Context, q core.Queryer, issue, run, field string, after int, created bool) (*goingplan.UndoWriter, bool, error) {
	var who goingplan.UndoWriter
	err := q.QueryRow(ctx, `select coalesce(actor->>'kind', ''), coalesce(actor->>'id', '') from events
		where issue_key = $1 and seq > $2 and actor->'act'->>'run' is distinct from $3
		and ((type in ('issue.updated', 'issue.closed', 'issue.created') and coalesce(payload->'changed', '[]'::jsonb) ? $4)
		or ($4 = 'claim' and type in ('issue.claimed', 'issue.released'))
		or ($5 and actor->>'kind' in ('user', 'session') and
		  (type like 'ask.%' or type like 'message.%' or type like 'comment.%'
		    or type in ('issue.updated', 'issue.closed', 'issue.claimed', 'issue.released'))))
		order by seq desc limit 1`, issue, after, run, field, created).Scan(&who.Kind, &who.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if who.ID == "" {
		return nil, true, nil
	}
	return &who, true, nil
}
