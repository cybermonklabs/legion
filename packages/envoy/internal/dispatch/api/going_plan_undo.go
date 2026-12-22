package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) reverseGoingRun(w http.ResponseWriter, r *http.Request) {
	id, person, signIn, ok := s.signedGoingPerson(w, r)
	if !ok {
		return
	}
	if r.Body != nil && r.Body != http.NoBody {
		writeError(w, r, apicode.GoingPlanReviewInput, "reversal does not take a request body")
		return
	}
	undone, err := s.undoGoingEffects(r.Context(), id, person, signIn)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
	case err != nil:
		s.writeHandlerError(w, r, err)
	default:
		WriteJSON(w, http.StatusOK, undone)
	}
}

func (s *server) undoGoingEffects(ctx context.Context, id string, person model.Actor, signIn goingGrant) (goingplan.Undo, error) {
	out := goingplan.Undo{Run: id, Lines: []goingplan.UndoLine{}}
	pool := s.deps.Store.Pool
	login := model.CanonicalLogin(person.ID)
	if _, err := goingrun.Read(ctx, pool, id, login); err != nil {
		return out, err
	}
	guard, err := s.serializeGoingWrites(ctx, id)
	if err != nil {
		return out, err
	}
	defer guard.Rollback(ctx)
	run, err := goingrun.Read(ctx, guard, id, login)
	if err != nil {
		return out, err
	}
	if !goingrun.Ended(run.State) {
		return out, errorf(apicode.GoingRunNotEnded, "finish or stop the run before reversing it")
	}
	landings, err := goingplan.Landings(ctx, guard, id)
	if err != nil {
		return out, err
	}
	for i := len(landings) - 1; i >= 0; i-- {
		l := landings[i]
		if l.Effect == nil {
			continue
		}
		line, visible, err := s.undoGoingEffect(ctx, guard, id, person, signIn, l)
		if err != nil {
			return out, err
		}
		if visible {
			out.Lines = append(out.Lines, line)
		}
	}
	if err := s.confirmGoingSignIn(ctx, signIn); err != nil {
		return out, err
	}
	return out, nil
}

func (s *server) undoGoingEffect(ctx context.Context, q queryer, id string, person model.Actor, signIn goingGrant, l goingplan.Landing) (goingplan.UndoLine, bool, error) {
	line := goingplan.UndoLine{Plan: l.Plan, Row: l.Row, Fields: []goingplan.UndoField{}}
	login := model.CanonicalLogin(person.ID)
	keep := func(ctx context.Context, tx pgx.Tx, _ *goingplan.Effect, _ int) error {
		state, _, err := goingrun.LockOwned(ctx, tx, id, login)
		if err != nil {
			return err
		}
		if !goingrun.Ended(state) {
			return errorf(apicode.GoingRunNotEnded, "the run has not ended")
		}
		if err := s.confirmGoingSignIn(ctx, signIn); err != nil {
			return err
		}
		current, err := s.goingPlanReader(ctx, tx, person)
		if err != nil {
			return err
		}
		if err := goingEffectVisible(ctx, current, l.Effect); err != nil {
			return err
		}
		return goingplan.KeepReversal(ctx, tx, id, l, line)
	}
	for range 2 {
		line.Fields = line.Fields[:0]
		reader, err := s.goingPlanReader(ctx, q, person)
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
		call, mutation, err := s.prepareGoingUndo(ctx, reader, id, l.Effect, &line)
		if err != nil {
			return line, false, err
		}
		if call.Method == "" {
			tx, err := s.begin(ctx)
			if err != nil {
				return line, false, err
			}
			defer tx.Rollback(ctx)
			if err := keep(ctx, tx, nil, 0); err != nil {
				return line, false, err
			}
			return line, true, tx.Commit(ctx)
		}
		mutation.keep = keep
		answer := s.serveGoingWrite(ctx, goingBarCaller(person, true, id), call, mutation)
		var reversal *goingplan.UndoLine
		err = q.QueryRow(ctx, `select reversal from going_plan_landings where run_id = $1::uuid and plan = $2 and row = $3`, id, l.Plan, l.Row).Scan(&reversal)
		if err != nil {
			return line, false, err
		}
		if reversal != nil {
			return *reversal, true, nil
		}
		if goingAnswerCode(answer) != apicode.IssueChanged.Name() {
			return line, false, errorf(apicode.GoingPlanChanged, "the write route refused reversal of row %d (HTTP %d)", l.Row, answer.Status)
		}
	}
	return line, false, errorf(apicode.GoingPlanChanged, "the item changed during reversal; try again")
}

func goingEffectVisible(ctx context.Context, reader *planBackend, effect *goingplan.Effect) error {
	_, err := reader.issue(ctx, effect.Item)
	return err
}

func (s *server) prepareGoingUndo(ctx context.Context, reader *planBackend, run string, effect *goingplan.Effect, line *goingplan.UndoLine) (goingplan.Call, *goingRouteMutation, error) {
	m := &goingRouteMutation{item: effect.Item, fields: effect.Fields}
	issue, err := reader.issue(ctx, effect.Item)
	if err != nil {
		return goingplan.Call{}, nil, err
	}
	m.sequence = &issue.LastSeq
	path := "/api/v2/issues/" + url.PathEscape(issue.Key)
	values := goingIssueValues(issue, effect.Fields)
	if effect.Kind == "claim" {
		values["claim"] = goingClaimValue(issue)
	}
	body := map[string]json.RawMessage{}
	for _, field := range effect.Fields {
		writer, newer, err := goingLaterWriter(ctx, reader.q, issue.Key, run, field, effect.Sequence, effect.Kind == "create")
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
				if holder.Kind != "user" || model.CanonicalLogin(holder.ID) != model.CanonicalLogin(reader.lookups.Person.ID) {
					line.Fields = append(line.Fields, goingplan.UndoField{Field: field, Message: "cannot restore another person's claim"})
					continue
				}
				method = http.MethodPut
			}
			line.Fields = append(line.Fields, undoneGoingField(field))
			return goingplan.Call{Method: method, Path: path + "/claim", Body: json.RawMessage(`{}`)}, m, nil
		case field == "blocked_by":
			var before, after []string
			if err := json.Unmarshal(value, &before); err != nil {
				return goingplan.Call{}, nil, err
			}
			if err := json.Unmarshal(effect.After[field], &after); err != nil {
				return goingplan.Call{}, nil, err
			}
			add, remove := goingSetDifference(before, after), goingSetDifference(after, before)
			allowed, err := reader.visibleIssues(ctx, append(slices.Clone(add), remove...))
			if err != nil {
				return goingplan.Call{}, nil, err
			}
			if len(allowed) != len(add)+len(remove) {
				line.Fields = append(line.Fields, keptGoingField(field, nil))
				continue
			}
			body["needs_add"], body["needs_remove"] = goingValue(add), goingValue(remove)
		case field == "parent" && string(value) != "null":
			var parent string
			if err := json.Unmarshal(value, &parent); err != nil {
				return goingplan.Call{}, nil, err
			}
			allowed, err := reader.visibleIssues(ctx, []string{parent})
			if err != nil {
				return goingplan.Call{}, nil, err
			}
			if !allowed[parent] {
				line.Fields = append(line.Fields, keptGoingField(field, nil))
				continue
			}
			body[field] = value
		case field == "rank":
			var rank string
			if err := json.Unmarshal(value, &rank); err != nil {
				return goingplan.Call{}, nil, err
			}
			m.rank = &rank
		case field == "advances":
			body["advances_revision"] = json.RawMessage(strconv.FormatInt(issue.AdvancesRevision, 10))
			body[field] = value
		default:
			body[field] = value
		}
		line.Fields = append(line.Fields, undoneGoingField(field))
	}
	if len(body) == 0 && m.rank == nil {
		return goingplan.Call{}, nil, nil
	}
	return goingplan.Call{Method: http.MethodPatch, Path: path, Body: goingValue(body)}, m, nil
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

func goingLaterWriter(ctx context.Context, q queryer, issue, run, field string, after int, created bool) (*goingplan.UndoWriter, bool, error) {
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
