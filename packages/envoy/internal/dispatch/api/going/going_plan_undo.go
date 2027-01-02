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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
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
	id, reader, err := s.goingReplayReader(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	var held map[string]json.RawMessage
	var heldRun string
	var lines []struct{ Plan, Row int32 }
	if json.Unmarshal(body, &held) != nil || json.Unmarshal(held["run"], &heldRun) != nil || heldRun != id ||
		json.Unmarshal(held["lines"], &lines) != nil || lines == nil {
		writeGoingRunNotFound(w, r)
		return nil, false
	}
	for key := range held {
		switch key {
		case "run", "lines", "write_recipients":
		default:
			writeGoingRunNotFound(w, r)
			return nil, false
		}
	}
	if len(lines) == 0 {
		return body, true
	}
	visible, err := storedGoingReversalVisible(r.Context(), reader, id, held["lines"])
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if !visible {
		writeGoingRunNotFound(w, r)
		return nil, false
	}
	return body, true
}

func toldGoingReversal(held json.RawMessage, landings []goingplan.Landing) ([]goingplan.UndoLine, bool) {
	var told []goingplan.UndoLine
	if json.Unmarshal(held, &told) != nil || len(told) != len(landings) {
		return nil, false
	}
	for i, l := range landings {
		if (l.Reversal == nil || !sameGoingReceipt(told[i], *l.Reversal)) && !refusedGoingUndo(told[i]) {
			return nil, false
		}
	}
	return told, goingplan.SameValue(held, core.GoingValue(told))
}

func sameGoingReceipt(told, receipt goingplan.UndoLine) bool {
	if len(told.Fields) != len(receipt.Fields) {
		return false
	}
	expected := receipt
	expected.Fields = slices.Clone(receipt.Fields)
	for j, field := range told.Fields {
		if field.Message == GoingKeptRefusedWords && strings.HasPrefix(receipt.Fields[j].Message, GoingKeptRefusedWords+": ") {
			expected.Fields[j].Message = field.Message
		}
	}
	return goingplan.SameValue(core.GoingValue(told), core.GoingValue(expected))
}

func refusedGoingUndo(line goingplan.UndoLine) bool {
	refused := false
	for _, field := range line.Fields {
		if field.OK {
			return false
		}
		refused = refused || field.Message == GoingKeptRefusedWords || strings.HasPrefix(field.Message, GoingKeptRefusedWords+": ")
	}
	return refused
}

func storedGoingReversalVisible(ctx context.Context, reader *PlanBackend, run string, held json.RawMessage) (bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	var all []goingplan.UndoLine
	if json.Unmarshal(held, &all) != nil || !goingplan.SameValue(held, core.GoingValue(all)) {
		return false, nil
	}
	reversed := all
	for len(reversed) != 0 && goingUnknownLine(reversed[len(reversed)-1]) {
		reversed = reversed[:len(reversed)-1]
	}
	if len(reversed) != len(all) {
		unknown, err := goingUnknownLines(ctx, reader, run)
		if err != nil {
			return false, err
		}
		for _, line := range all[len(reversed):] {
			if !slices.ContainsFunc(unknown, func(now goingplan.UndoLine) bool { return now.Plan == line.Plan && now.Row == line.Row }) {
				return false, nil
			}
		}
	}
	if len(reversed) == 0 {
		return true, nil
	}
	plans, rowNumbers := make([]int, len(reversed)), make([]int, len(reversed))
	for i, line := range reversed {
		plans[i], rowNumbers[i] = line.Plan, line.Row
	}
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
	held = core.GoingValue(reversed)
	told, matches := toldGoingReversal(held, landings)
	if !matches {
		return false, nil
	}
	keys := make([]string, 0, len(landings))
	for i, l := range landings {
		var ok bool
		if keys, ok = appendGoingReversalTargets(keys, l, &told[i]); !ok {
			return false, nil
		}
	}
	readable, err := reader.ReadableUndo(ctx, told)
	if err != nil || !goingplan.SameValue(held, core.GoingValue(readable)) {
		return false, err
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
	if goingCallEffect(effect) {
		if receipt == nil || receipt.Plan != l.Plan || receipt.Row != l.Row || !goingplan.BesideReceipt(receipt.Fields, len(effect.Fields)) {
			return nil, false
		}
		for i, field := range effect.Fields {
			if receipt.Fields[i].Field != field {
				return nil, false
			}
		}
		return keys, true
	}
	if effect == nil || effect.Item == "" || receipt == nil || receipt.Plan != l.Plan || receipt.Row != l.Row ||
		len(effect.Fields) == 0 || !goingplan.BesideReceipt(receipt.Fields, len(effect.Fields)) {
		return nil, false
	}
	switch effect.Kind {
	case "create", "claim", "field":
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
	core.WriteError(w, r, apicode.GoingPlanReviewInput, "reversal does not take a request body")
	return false
}

const reversalMetAnother = "another write was in the way of this reversal; the same request goes on with the rest"

const goingTriesEndedInConflict = "dispatch: a command-bar write's tries ended in a conflict"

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

func (s *Server) undoInTries(ctx context.Context, run string, row int, undo func() (goingplan.UndoLine, bool, error)) (goingplan.UndoLine, bool, error) {
	client := core.RequestClientOf(ctx)
	for try := 1; ; try++ {
		line, visible, err := undo()
		if _, met := errors.AsType[*reversalConflict](err); !met {
			return line, visible, err
		}
		if try == core.MaxWriteAttempts || !s.AwaitNextWriteAttempt(ctx, client, s.Clock().Now().Add(GoingCallTime), store.AttemptFrom(ctx)) {
			if client.Err() == nil {
				s.Log().Error(goingTriesEndedInConflict, "run", run, "row", row)
			}
			return line, visible, err
		}
	}
}

func (s *Server) reverseGoingRun(w http.ResponseWriter, r *http.Request) {
	id, person, signIn, ok := s.signedGoingPerson(w, r)
	if !ok {
		return
	}
	if !requireAbsentReversalBody(w, r) {
		return
	}
	undone, err := s.undoGoingEffects(r.Context(), id, person, signIn, func(ctx context.Context, tx pgx.Tx) error {
		return s.CredentialStandsOn(ctx, tx, r)
	})
	var conflict *reversalConflict
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
	case errors.As(err, &conflict):
		if conflict.ended != nil {
			s.LogHandlerError(r, slog.LevelError, "dispatch: a reversal's row ended in a conflict", conflict.ended, "code", apicode.WriteConflict.Name(), "cause", core.ConflictCause(conflict.ended))
		}
		if route, ok := core.MountedRoute(r.Context()); ok {
			s.WriteConflicts.Inc([2]string{"route", route.Method + " " + route.Pattern})
		}
		w.Header().Set("Cache-Control", "no-store")
		s.WriteHandlerError(w, r, conflict.refusal)
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		routing.WriteJSON(w, http.StatusOK, undone)
	}
}

func (s *Server) undoGoingEffects(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant, atCommit store.BeforeCommit) (goingplan.Undo, error) {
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
	if earlierLanding(landings) {
		return out, goingRunFromEarlier()
	}
	var found []goingReversal
	for i := len(landings) - 1; i >= 0; i-- {
		l := landings[i]
		if l.Effect == nil {
			continue
		}
		if goingCallEffect(l.Effect) {
			line, visible, err := s.undoInTries(ctx, id, l.Row, func() (goingplan.UndoLine, bool, error) { return s.undoGoingCall(ctx, id, person, signIn, l, atCommit) })
			if err != nil {
				return out, s.nameReversedIssues(ctx, conflictAfterARow(ctx, err), person, signIn, found)
			}
			if visible {
				found = append(found, goingReversal{landing: l, line: line})
			}
			continue
		}
		line, visible, err := s.undoInTries(ctx, id, l.Row, func() (goingplan.UndoLine, bool, error) { return s.undoGoingEffect(ctx, id, person, signIn, l) })
		if err != nil {
			return out, s.nameReversedIssues(ctx, conflictAfterARow(ctx, err), person, signIn, found)
		}
		if visible {
			found = append(found, goingReversal{landing: l, line: line})
		}
	}
	if err := s.ConfirmGoingSignInOn(ctx, pool, signIn); err != nil {
		return out, conflictAfterARow(ctx, err)
	}
	reader, err := s.GoingPlanReader(ctx, pool, person)
	if err != nil {
		return out, conflictAfterARow(ctx, err)
	}
	reader.Lookups.Lists = &goingplan.ListReads{}
	if len(found) != 0 {
		if out.Lines, err = readableGoingReversals(ctx, reader, found); err != nil {
			return out, conflictAfterARow(ctx, err)
		}
	}
	unknown, err := goingUnknownLines(ctx, reader, id)
	if err != nil {
		return out, conflictAfterARow(ctx, err)
	}
	out.Lines = append(out.Lines, unknown...)
	return out, nil
}

func goingUnknownLines(ctx context.Context, reader *PlanBackend, run string) ([]goingplan.UndoLine, error) {
	rows, err := goingplan.UnknownRows(ctx, reader.Q, run)
	if err != nil {
		return nil, err
	}
	var lines []goingplan.UndoLine
	for _, unknown := range rows {
		err := goingplan.CheckVisibility(ctx, reader.Lookups, unknown.Row)
		var hidden goingplan.Refusal
		if errors.As(err, &hidden) {
			continue
		}
		if err != nil {
			return nil, err
		}
		lines = append(lines, goingplan.UndoLine{Plan: unknown.Plan, Row: unknown.Row.Number,
			Fields: []goingplan.UndoField{{Field: "change", Message: goingRowUnknownUndoWords}}})
	}
	return lines, nil
}

func goingUnknownLine(line goingplan.UndoLine) bool {
	return len(line.Fields) == 1 && line.Fields[0] == goingplan.UndoField{Field: "change", Message: goingRowUnknownUndoWords}
}

type goingReversal struct {
	landing goingplan.Landing
	line    goingplan.UndoLine
}

func (s *Server) nameReversedIssues(ctx context.Context, err error, person model.Actor, signIn core.GoingGrant, found []goingReversal) error {
	refused, ok := errors.AsType[*apicode.Refused](err)
	if !ok || refused.Code != apicode.WriteConflict {
		return err
	}
	pool := s.Deps.Store.Pool
	if err := s.ConfirmGoingSignInOn(ctx, pool, signIn); err != nil {
		return err
	}
	var lines []goingplan.UndoLine
	if len(found) != 0 {
		reader, err := s.GoingPlanReader(ctx, pool, person)
		if err != nil {
			return err
		}
		if lines, err = readableGoingReversals(ctx, reader, found); err != nil {
			return err
		}
	}
	var reversed []string
	for _, line := range lines {
		at := slices.IndexFunc(found, func(reversal goingReversal) bool {
			return reversal.landing.Plan == line.Plan && reversal.landing.Row == line.Row
		})
		if at < 0 {
			continue
		}
		switch effect := found[at].landing.Effect; effect.Kind {
		case "create", "claim", "field":
			putBack := slices.ContainsFunc(goingplan.Own(line.Fields), func(field goingplan.UndoField) bool { return field.OK })
			if putBack && !slices.Contains(reversed, effect.Item) {
				reversed = append(reversed, effect.Item)
			}
		}
	}
	refused.Message = reversalMetAnother
	if len(reversed) != 0 {
		refused.Message = fmt.Sprintf("another write was in the way of this reversal; what it reversed before on %s stays reversed, and the same request goes on with the rest",
			strings.Join(reversed, ", "))
	}
	return err
}

func readableGoingReversals(ctx context.Context, reader *PlanBackend, found []goingReversal) ([]goingplan.UndoLine, error) {
	lines := []goingplan.UndoLine{}
	var keys []string
	var ends []int
	var named []goingReversal
	for _, reversal := range found {
		next, ok := appendGoingReversalTargets(keys, reversal.landing, &reversal.line)
		if ok {
			keys = next
			ends = append(ends, len(keys))
			named = append(named, reversal)
		}
	}
	if len(named) == 0 {
		return lines, nil
	}
	visible := map[string]bool{}
	if len(keys) != 0 {
		var err error
		if visible, err = reader.VisibleIssues(ctx, keys); err != nil {
			return nil, err
		}
	}
	start := 0
	for i, reversal := range named {
		if goingReversalTargetsVisible(visible, keys[start:ends[i]]) {
			stillVisible := goingUnchecked(reversal.line)
			if !stillVisible {
				var err error
				if stillVisible, err = goingReversalArtifactVisible(ctx, reader, reversal.landing.Effect); err != nil {
					return nil, err
				}
			}
			if stillVisible {
				lines = append(lines, reversal.line)
			}
		}
		start = ends[i]
	}
	if len(lines) == 0 {
		return lines, nil
	}
	return reader.ReadableUndo(ctx, lines)
}

func goingRunReversals(ctx context.Context, reader *PlanBackend, run string, landings []goingplan.Landing, ended bool) ([]goingplan.UndoLine, bool, error) {
	var found []goingReversal
	undoable := false
	for i := len(landings) - 1; i >= 0; i-- {
		l := landings[i]
		switch {
		case l.Effect == nil:
		case l.Reversal != nil:
			found = append(found, goingReversal{landing: l, line: *l.Reversal})
		case ended && !undoable && goingCallEffect(l.Effect):
			if l.Effect.Undo == nil {
				continue
			}
			visible, err := goingReversalArtifactVisible(ctx, reader, l.Effect)
			var hidden goingplan.Refusal
			if err != nil && !errors.As(err, &hidden) {
				return nil, false, err
			}
			undoable = err == nil && visible
		case ended && !undoable:
			if l.Effect.Kind == "claim" {
				var held *goingplan.Holder
				if err := json.Unmarshal(l.Effect.Before["claim"], &held); err != nil {
					return nil, false, err
				}
				if !goingplan.ClaimRestorable(held, reader.Lookups.Person) {
					continue
				}
			}
			err := goingEffectVisible(ctx, reader, l.Effect)
			var hidden goingplan.Refusal
			if err != nil && !errors.As(err, &hidden) {
				return nil, false, err
			}
			undoable = err == nil
		}
	}
	if len(found) == 0 {
		return nil, undoable, nil
	}
	lines, err := readableGoingReversals(ctx, reader, found)
	if err != nil {
		return nil, false, err
	}
	unknown, err := goingUnknownLines(ctx, reader, run)
	if lines = append(lines, unknown...); len(lines) == 0 {
		lines = nil
	}
	return lines, undoable, err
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
		mutation.Keep = func(ctx context.Context, tx pgx.Tx, _ core.GoingKept) error {
			state, err := goingrun.LockOwned(ctx, tx, id, person)
			if err != nil {
				return err
			}
			if !goingrun.Ended(state) {
				return core.Errorf(apicode.GoingRunNotEnded, "the run has not ended")
			}
			current, err := s.GoingPlanReader(ctx, tx, person)
			if err != nil {
				return err
			}
			left, err := s.goingBesideLeft(ctx, tx, current, l.Effect, line)
			if err != nil {
				return err
			}
			told := goingplan.UndoLine{Plan: line.Plan, Row: line.Row, Fields: append(slices.Clone(line.Fields), left...)}
			if err := goingplan.KeepReversal(ctx, tx, id, l, told, keptGoingReason(line)); err != nil {
				return err
			}
			if err := s.ConfirmGoingSignInOn(ctx, tx, signIn); err != nil {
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
		why := ""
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
			case code == apicode.IssueChanged:
			case goingPassingCodes[code]:
				refused = fmt.Errorf("the write route refused reversal of row %d for now (HTTP %d %s)", l.Row, answer.Status, code.Name())
			case goingUndoRefusalPasses(answer.Status, code):
				refused = core.Errorf(apicode.GoingPlanChanged, "the write route refused reversal of row %d (HTTP %d)", l.Row, answer.Status)
			default:
				why = GoingKeptRefusedWords + ": " + GoingAnswerMessage(code, answer)
			}
		}
		l.Reversal, err = receipt(ctx, pool)
		if err != nil {
			return line, false, err
		}
		if l.Reversal != nil {
			return *l.Reversal, true, nil
		}
		if refused != nil || why != "" {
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
			if why != "" {
				return keptGoingLine(line, why), true, nil
			}
			if err := s.ConfirmGoingSignInOn(ctx, pool, signIn); err != nil {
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

func keptGoingReason(line goingplan.UndoLine) string {
	for _, field := range goingplan.Own(line.Fields) {
		if !field.OK {
			return field.Message
		}
	}
	return ""
}

func keptGoingLine(line goingplan.UndoLine, reason string) goingplan.UndoLine {
	kept := goingplan.UndoLine{Plan: line.Plan, Row: line.Row, Fields: slices.Clone(line.Fields)}
	for i := range kept.Fields {
		if kept.Fields[i].OK {
			kept.Fields[i] = goingplan.UndoField{Field: kept.Fields[i].Field, Message: reason}
		}
	}
	return kept
}

func goingEffectVisible(ctx context.Context, reader *PlanBackend, effect *goingplan.Effect) error {
	defer core.AuthTimeOf(ctx).Span()()
	_, err := reader.IssueForAPI(ctx, effect.Item)
	return err
}

func goingReversalArtifactVisible(ctx context.Context, reader *PlanBackend, effect *goingplan.Effect) (bool, error) {
	if goingCallEffect(effect) {
		if effect.Read == "" {
			return true, nil
		}
		status, body, _, err := reader.Get(ctx, effect.Read)
		var read struct {
			Anchor *struct {
				ArtifactID string `json:"artifact_id"`
			} `json:"anchor"`
		}
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &read) != nil || read.Anchor == nil || read.Anchor.ArtifactID == "" {
			return err == nil && status == http.StatusOK, err
		}
		document, err := core.LoadArtifactRowByID(ctx, reader.Q, read.Anchor.ArtifactID)
		if _, refused := errors.AsType[*apicode.Refused](err); refused {
			return false, nil
		}
		return err == nil && document.DeletedAt == nil && !document.Retired, err
	}
	return true, nil
}

func (s *Server) prepareGoingUndo(ctx context.Context, reader *PlanBackend, run string, effect *goingplan.Effect, line *goingplan.UndoLine, targets *[]string) (goingplan.Call, *core.GoingRouteMutation, error) {
	m := &core.GoingRouteMutation{Item: effect.Item, Fields: effect.Fields}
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
		writer, newer, err := goingLaterWriter(ctx, reader.Q, reader.viewer, issue.Key, run, goingplan.IssueField(field), effect.Sequence, effect.Kind == "create")
		if err != nil {
			return goingplan.Call{}, nil, err
		}
		now, wrote := values[field], effect.After[field]
		if field == "components" {
			now, wrote = goingOwnComponents(now), goingOwnComponents(wrote)
		}
		if newer || !goingplan.SameValue(now, wrote) || (effect.Kind == "create" && issue.ClosedAt != nil) {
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
			if !goingplan.ClaimRestorable(holder, reader.Lookups.Person) {
				line.Fields = append(line.Fields, goingplan.UndoField{Field: field, Message: "cannot restore another person's claim"})
				continue
			}
			method := http.MethodDelete
			if holder != nil {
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
		case field == "components":
			body[field] = goingOwnComponents(value)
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

func goingOwnComponents(value json.RawMessage) json.RawMessage {
	var components model.IssueComponents
	if json.Unmarshal(value, &components) != nil || (components.InheritedFrom == nil && components.Mode != "inherit") {
		return value
	}
	return json.RawMessage(`{"mode":"inherit"}`)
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

var goingUnwrittenKinds = []string{
	"architecture.sync_failed", "architecture.synced",
	"artifact.human_edited",
	"ask.anchor_refreshed", "ask.follower_added", "ask.follower_removed", "ask.rewrite_failed",
	"block.invalid", "block.repaired",
	"check.state_changed",
	"comment.anchor_refreshed", "comment.delivery",
	"controller.feed",
	"deploy.recorded", "deploy.written",
	"github_repository.invalidated",
	"issue.deployed", "issue.eligibility_changed", "issue.pull_request_closed",
	"issue.stopped",
	"merge_bot.group_recorded", "merge_window.stack_lending_changed",
	"message.accepted", "message.delivery", "message.withdrawn",
	"pull_request.finalized",
	"references.published",
	"role.undelivered",
	"subscription.remove_requested", "subscription.removed",
	"thread.follower_added", "thread.follower_removed",
	"user_agent_state.updated", "user_state.updated", "user_thread_state.updated",
	"workflow.task.github_readiness.changed", "workflow.wait.acknowledged",
}

func goingLaterWriter(ctx context.Context, q core.Queryer, viewer model.Viewer, issue, run, field string, after int, created bool) (*goingplan.UndoWriter, bool, error) {
	return goingLaterWriterAmong(ctx, q, viewer, issue, run, field, after, created, goingUnwrittenKinds)
}

func goingLaterWriterAmong(ctx context.Context, q core.Queryer, viewer model.Viewer, issue, run, field string, after int, created bool, unwritten []string) (*goingplan.UndoWriter, bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	var actor model.Actor
	var kind, project string
	var seen bool
	sight := `coalesce(` + core.EventLogSightSQL("$7", "false") + `, false)`
	err := q.QueryRow(ctx, `select actor, type, project, seen from (
			select e.id, e.actor, e.type, coalesce(e.project_key, `+access.KeyProjectSQL("e.issue_key")+`) as project, `+sight+` as seen from events e
			where e.issue_key = $1 and e.seq > $2 and e.actor->'act'->>'run' is distinct from $3
			and ((e.type in ('issue.updated', 'issue.closed', 'issue.created') and coalesce(e.payload->'changed', '[]'::jsonb) ? $4)
			or ($4 = 'claim' and e.type in ('issue.claimed', 'issue.released'))
			or ($5 and e.type <> all($6::text[])))
			union all
			select e.id, e.actor, e.type, coalesce(e.project_key, c.project_key), `+sight+` from issues c join events e on e.issue_key = c.key and e.type = 'issue.created'
			where $5 and c.parent_key = $1 and e.actor->'act'->>'run' is distinct from $3
		) later
		order by id desc limit 1`, issue, after, run, field, created, unwritten, access.VisibilityArgument(viewer)).Scan(&actor, &kind, &project, &seen)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	sees := func(project string) bool { return slices.Contains(viewer.Sees, project) }
	if !seen || actor.ID == "" ||
		!access.SeesEveryRow(viewer) && contracts.DispatchWorkflowActorScoped(kind) && core.HidesDispatchActor(actor, project, sees) {
		return nil, true, nil
	}
	return &goingplan.UndoWriter{Kind: actor.Kind, ID: actor.ID}, true, nil
}
