package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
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
	run, err := goingrun.Read(ctx, pool, id, login)
	if err != nil {
		return out, err
	}
	if !goingrun.Ended(run.State) {
		return out, errorf(apicode.GoingRunNotEnded, "finish or stop the run before reversing it")
	}
	landings, err := goingplan.Landings(ctx, pool, id)
	if err != nil {
		return out, err
	}
	var items []string
	for i := len(landings) - 1; i >= 0; i-- {
		l := landings[i]
		if l.Effect == nil {
			continue
		}
		line, visible, err := s.undoGoingEffect(ctx, id, person, signIn, l)
		if err != nil {
			return out, err
		}
		if visible {
			out.Lines = append(out.Lines, line)
			items = append(items, l.Effect.Item)
		}
	}
	if err := s.confirmGoingSignIn(ctx, signIn); err != nil {
		return out, err
	}
	if len(items) != 0 {
		// A later row may have blocked while access to an earlier row changed.
		reader, err := s.goingPlanReader(ctx, pool, person)
		if err != nil {
			return out, err
		}
		visible, err := reader.visibleIssues(ctx, items)
		if err != nil {
			return out, err
		}
		lines := out.Lines[:0]
		for i, line := range out.Lines {
			if visible[items[i]] {
				lines = append(lines, line)
			}
		}
		out.Lines = lines
	}
	return out, nil
}

func (s *server) undoGoingEffect(ctx context.Context, id string, person model.Actor, signIn goingGrant, l goingplan.Landing) (goingplan.UndoLine, bool, error) {
	line := goingplan.UndoLine{Plan: l.Plan, Row: l.Row, Fields: []goingplan.UndoField{}}
	pool := s.deps.Store.Pool
	receipt := func(ctx context.Context, q queryer) (*goingplan.UndoLine, error) {
		var saved *goingplan.UndoLine
		err := q.QueryRow(ctx, `select reversal from going_plan_landings where run_id = $1::uuid and plan = $2 and row = $3`,
			id, l.Plan, l.Row).Scan(&saved)
		return saved, err
	}
	// Each caller walks the same newest-first order, and cannot pass a row
	// until its receipt commits or the row is hidden. Take the run's existing
	// write lock on the canonical transaction, not on a second connection.
	prepare := func(ctx context.Context, tx pgx.Tx) error {
		if err := lockGoingWrites(ctx, tx, id); err != nil {
			return err
		}
		saved, err := receipt(ctx, tx)
		if err != nil {
			return err
		}
		if saved != nil {
			return errIssueChanged()
		}
		return nil
	}
	login := model.CanonicalLogin(person.ID)
	for range 2 {
		line.Fields = line.Fields[:0]
		reader, err := s.goingPlanReader(ctx, pool, person)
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
		mutation.beforeIssue = prepare
		mutation.keep = func(ctx context.Context, tx pgx.Tx, _ *goingplan.Effect, _ int) error {
			state, _, err := goingrun.LockOwned(ctx, tx, id, login)
			if err != nil {
				return err
			}
			if !goingrun.Ended(state) {
				return errorf(apicode.GoingRunNotEnded, "the run has not ended")
			}
			if err := goingplan.KeepReversal(ctx, tx, id, l, line); err != nil {
				return err
			}
			// The owner lock, the canonical write and the receipt write can
			// wait. Recheck authority before committing any of them.
			if err := s.confirmGoingSignInOn(ctx, tx, signIn); err != nil {
				return err
			}
			current, err := s.goingPlanReader(ctx, tx, person)
			if err != nil {
				return err
			}
			if err := goingEffectVisible(ctx, current, l.Effect); err != nil {
				return errorf(apicode.GoingPlanChanged, "the reversal target is no longer available")
			}
			if len(targets) != 0 {
				visible, err := current.visibleIssues(ctx, targets)
				if err != nil {
					return err
				}
				for _, target := range targets {
					if !visible[target] {
						return errorf(apicode.GoingPlanChanged, "a reversal link is no longer available")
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
			var apiRefusal *apiError
			if !errors.As(err, &apiRefusal) || apiRefusal.code != apicode.IssueChanged {
				refused = err
			}
		} else {
			answer := s.serveGoingWrite(ctx, goingBarCaller(person, true, id), call, mutation)
			if goingAnswerCode(answer) != apicode.IssueChanged.Name() {
				refused = errorf(apicode.GoingPlanChanged, "the write route refused reversal of row %d (HTTP %d)", l.Row, answer.Status)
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
			current, err := s.goingPlanReader(ctx, pool, person)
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
	return line, false, errorf(apicode.GoingPlanChanged, "the item changed during reversal; try again")
}

func (s *server) keepUnchangedGoingUndo(ctx context.Context, mutation *goingRouteMutation) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := mutation.prepareIssueWrite(ctx, tx); err != nil {
		return err
	}
	if err := lockPatchOwners(ctx, tx, mutation.item); err != nil {
		return err
	}
	issue, err := s.loadIssue(ctx, tx, mutation.item)
	if err != nil {
		return err
	}
	if err := mutation.checkIssue(issue); err != nil {
		return err
	}
	if err := mutation.keep(ctx, tx, nil, 0); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func goingEffectVisible(ctx context.Context, reader *planBackend, effect *goingplan.Effect) error {
	_, err := reader.issue(ctx, effect.Item)
	if err == nil && effect.Kind == "suggestion" {
		_, _, err = reader.document(ctx, effect.Item, effect.Artifact)
	}
	return err
}

func (s *server) prepareGoingUndo(ctx context.Context, reader *planBackend, run string, effect *goingplan.Effect, line *goingplan.UndoLine, targets *[]string) (goingplan.Call, *goingRouteMutation, error) {
	m := &goingRouteMutation{item: effect.Item, fields: effect.Fields}
	if effect.Kind == "suggestion" {
		tool, ok := goingtools.Lookup("dispatch_suggest")
		if !ok || effect.Comment == "" {
			return goingplan.Call{}, nil, errGoingMutation
		}
		for _, route := range tool.Routes {
			if len(route.UndoRoutes) == 0 {
				continue
			}
			method, path, ok := strings.Cut(route.UndoRoutes[0], " ")
			if !ok {
				return goingplan.Call{}, nil, errGoingMutation
			}
			m.reject = effect
			m.keptRejection = func() { line.Fields = []goingplan.UndoField{keptGoingField("suggestion", nil)} }
			line.Fields = append(line.Fields, undoneGoingField("suggestion"))
			return goingplan.Call{Method: method, Path: strings.ReplaceAll(path, "{id}", url.PathEscape(effect.Comment)),
				Body: json.RawMessage(`{"state":"rejected"}`)}, m, nil
		}
		return goingplan.Call{}, nil, errGoingMutation
	}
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
			links := append(slices.Clone(add), remove...)
			allowed, err := reader.visibleIssues(ctx, links)
			if err != nil {
				return goingplan.Call{}, nil, err
			}
			if len(allowed) != len(add)+len(remove) {
				line.Fields = append(line.Fields, keptGoingField(field, nil))
				continue
			}
			*targets = append(*targets, links...)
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
			*targets = append(*targets, parent)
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
		return goingplan.Call{}, m, nil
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
