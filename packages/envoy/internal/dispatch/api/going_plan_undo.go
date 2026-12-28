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

func (s *server) authorizeGoingReversalKey(w http.ResponseWriter, r *http.Request) bool {
	return s.authorizeGoingPlanKey(w, r) && requireAbsentReversalBody(w, r)
}

func (s *server) authorizeStoredGoingReversal(w http.ResponseWriter, r *http.Request, body []byte) bool {
	id, reader, ok := s.goingReplayReader(w, r)
	if !ok {
		return false
	}
	var held map[string]json.RawMessage
	var heldRun string
	var lines []struct{ Plan, Row int32 }
	if json.Unmarshal(body, &held) != nil || json.Unmarshal(held["run"], &heldRun) != nil || heldRun != id ||
		json.Unmarshal(held["lines"], &lines) != nil || lines == nil {
		writeGoingRunNotFound(w, r)
		return false
	}
	for key := range held {
		switch key {
		case "run", "lines", "write_recipients":
		default:
			writeGoingRunNotFound(w, r)
			return false
		}
	}
	if len(lines) == 0 {
		return true
	}
	plans, rowNumbers := make([]int32, len(lines)), make([]int32, len(lines))
	for i, line := range lines {
		plans[i], rowNumbers[i] = line.Plan, line.Row
	}
	visible, err := storedGoingReversalVisible(r.Context(), reader, id, held["lines"], plans, rowNumbers)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if !visible {
		writeGoingRunNotFound(w, r)
		return false
	}
	return true
}

func storedGoingReversalVisible(ctx context.Context, reader *planBackend, run string, held json.RawMessage, plans, rowNumbers []int32) (bool, error) {
	rows, err := reader.q.Query(ctx, `select plan, row, effect, reversal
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
	if !goingplan.SameValue(held, goingValue(receipts)) {
		return false, nil
	}
	visible, err := reader.visibleIssues(ctx, keys)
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
		protectGoingEffect(ctx, l.Effect)
	}
	protectGoingReversal(ctx, keys)
	return true, nil
}

func appendGoingReversalTargets(keys []string, l goingplan.Landing, receipt *goingplan.UndoLine) ([]string, bool) {
	effect := l.Effect
	if effect == nil || effect.Item == "" || receipt == nil || receipt.Plan != l.Plan || receipt.Row != l.Row ||
		len(effect.Fields) == 0 || len(receipt.Fields) != len(effect.Fields) {
		return nil, false
	}
	switch effect.Kind {
	case "create", "claim", "field", "message":
	case "answer", "review":
		if len(effect.Fields) != 1 || effect.Fields[0] != effect.Kind || (effect.Kind == "review" && effect.Artifact == "") {
			return nil, false
		}
	case "document":
		if effect.Artifact == "" || len(effect.Fields) != 1 || effect.Fields[0] != "document" {
			return nil, false
		}
	case "suggestion":
		if effect.Artifact == "" || effect.Comment == "" || len(effect.Fields) != 1 || effect.Fields[0] != "suggestion" {
			return nil, false
		}
	default:
		return nil, false
	}
	if effect.Kind != "answer" {
		keys = append(keys, effect.Item)
	}
	for i, field := range effect.Fields {
		if receipt.Fields[i].Field != field {
			return nil, false
		}
		switch field {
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
	writeError(w, r, apicode.GoingPlanReviewInput, "reversal does not take a request body")
	return false
}

func (s *server) reverseGoingRun(w http.ResponseWriter, r *http.Request) {
	id, person, signIn, ok := s.signedGoingPerson(w, r)
	if !ok {
		return
	}
	if !requireAbsentReversalBody(w, r) {
		return
	}
	if err := s.checkGoingReplay(r, person, id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeGoingRunNotFound(w, r)
		} else {
			s.writeHandlerError(w, r, err)
		}
		return
	}
	undone, err := s.undoGoingEffects(s.withGoingSignIn(r.Context(), signIn), id, person, signIn)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
	case err != nil:
		s.writeHandlerError(w, r, err)
	default:
		if err := s.releaseGoingReplay(r, person, id, func() error {
			WriteJSON(w, http.StatusOK, undone)
			return nil
		}); err != nil {
			s.writeGoingReadError(w, r, err)
		}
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
	var keys []string
	type reversalTargets struct {
		end    int
		effect *goingplan.Effect
	}
	var targets []reversalTargets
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
			next, ok := appendGoingReversalTargets(keys, l, &line)
			if ok {
				keys = next
				targets = append(targets, reversalTargets{end: len(keys), effect: l.Effect})
				out.Lines = append(out.Lines, line)
			}
		}
	}
	if err := s.confirmGoingSignInOn(ctx, pool, signIn); err != nil {
		return out, err
	}
	if len(targets) != 0 {
		reader, err := s.goingPlanReader(ctx, pool, person)
		if err != nil {
			return out, err
		}
		visible, err := reader.visibleIssues(ctx, keys)
		if err != nil {
			return out, err
		}
		lines := out.Lines[:0]
		start := 0
		for i, line := range out.Lines {
			end := targets[i].end
			if goingReversalTargetsVisible(visible, keys[start:end]) {
				stillVisible, err := goingReversalArtifactVisible(ctx, reader, targets[i].effect)
				if err != nil {
					return out, err
				}
				if stillVisible {
					protectGoingEffect(ctx, targets[i].effect)
					protectGoingReversal(ctx, keys[start:end])
					lines = append(lines, line)
				}
			}
			start = end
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
	prepare := func(ctx context.Context, tx pgx.Tx) error {
		if err := lockGoingWrites(ctx, tx, id); err != nil {
			return err
		}
		state, _, err := goingrun.LockOwned(ctx, tx, id, model.CanonicalLogin(person.ID))
		if err != nil {
			return err
		}
		if !goingrun.Ended(state) {
			return errorf(apicode.GoingRunNotEnded, "the run has not ended")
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
			if err := goingplan.KeepReversal(ctx, tx, id, l, line); err != nil {
				return err
			}
			if err := s.holdGoingAuthority(ctx, tx, id, person, signIn); err != nil {
				return err
			}
			current, err := s.goingPlanReader(ctx, tx, person)
			if err != nil {
				return err
			}
			if err := goingEffectVisible(ctx, current, l.Effect); err != nil {
				var hidden goingplan.Refusal
				if errors.As(err, &hidden) {
					return errorf(apicode.GoingPlanChanged, "the reversal target is no longer available")
				}
				return err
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
	if mutation.sequence == nil {
		if err := mutation.keep(ctx, tx, nil, 0); err != nil {
			return err
		}
		return tx.Commit(ctx)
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
	if effect.Kind == "answer" {
		_, err := reader.ask(ctx, effect.Item)
		return err
	}
	if effect.Kind == "suggestion" || effect.Kind == "document" || effect.Kind == "review" {
		if effect.Artifact == "" {
			return planTargetRefusal()
		}
		_, artifact, err := reader.document(ctx, effect.Item, effect.Artifact)
		if err == nil && artifact.ID != effect.Artifact {
			return planTargetRefusal()
		}
		return err
	}
	_, err := reader.issue(ctx, effect.Item)
	return err
}

func goingReversalArtifactVisible(ctx context.Context, reader *planBackend, effect *goingplan.Effect) (bool, error) {
	if effect.Kind != "suggestion" && effect.Kind != "document" && effect.Kind != "answer" && effect.Kind != "review" {
		return true, nil
	}
	err := goingEffectVisible(ctx, reader, effect)
	var hidden goingplan.Refusal
	if errors.As(err, &hidden) {
		return false, nil
	}
	return err == nil, err
}

func (s *server) prepareGoingUndo(ctx context.Context, reader *planBackend, run string, effect *goingplan.Effect, line *goingplan.UndoLine, targets *[]string) (goingplan.Call, *goingRouteMutation, error) {
	m := &goingRouteMutation{item: effect.Item, fields: effect.Fields}
	if effect.Kind == "answer" || effect.Kind == "review" {
		line.Fields = []goingplan.UndoField{{Field: effect.Kind, Message: effect.Kind + " recorded, not undone"}}
		return goingplan.Call{}, m, nil
	}
	if effect.Kind == "document" {
		return s.prepareDocumentUndo(ctx, reader, effect, line, m)
	}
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
	if effect.Kind == "message" {
		line.Fields = []goingplan.UndoField{{Field: "message", Message: "sent, not undone"}}
		return goingplan.Call{}, m, nil
	}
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

func (m *goingRouteMutation) keepDocument(ctx context.Context, tx pgx.Tx, before string, version int, token string) error {
	if m.restoreDocument != nil {
		return m.keep(ctx, tx, nil, http.StatusOK)
	}
	if version <= 0 || token == "" {
		return errGoingMutation
	}
	return m.keep(ctx, tx, &goingplan.Effect{
		Kind: "document", Item: m.documentIssue, Artifact: m.item, Fields: []string{"document"},
		Before: map[string]json.RawMessage{"document": goingValue(before)},
		After:  map[string]json.RawMessage{"document": goingValue(goingDocumentBase{Token: token, Version: version})},
	}, http.StatusOK)
}

func (s *server) prepareDocumentUndo(ctx context.Context, reader *planBackend, effect *goingplan.Effect, line *goingplan.UndoLine, m *goingRouteMutation) (goingplan.Call, *goingRouteMutation, error) {
	var before string
	var after goingDocumentBase
	if json.Unmarshal(effect.Before["document"], &before) != nil ||
		json.Unmarshal(effect.After["document"], &after) != nil || after.Version <= 0 || after.Token == "" {
		return goingplan.Call{}, nil, errGoingMutation
	}
	issue, artifact, err := reader.document(ctx, effect.Item, effect.Artifact)
	if err != nil {
		return goingplan.Call{}, nil, err
	}
	var version int
	var writer *goingplan.UndoWriter
	// The version's author array is a set, not a chronology. Settlement
	// records the latest sender on the event; live writes use the pending row.
	if err := reader.q.QueryRow(ctx, `select v.number,
			case when pending.artifact_id is not null then pending.last_actor else (
				select actor from events where issue_key=$2 and type='artifact.version'
				and payload->>'artifact_id'=$1::text and payload->'version'->>'number'=v.number::text
				and v.number > $3 order by seq desc limit 1
			) end
		from artifact_versions v left join doc_settlements_pending pending on pending.artifact_id=v.artifact_id
		where v.artifact_id=$1::uuid order by v.number desc limit 1`,
		artifact.ID, issue.Key, after.Version).Scan(&version, &writer); err != nil {
		return goingplan.Call{}, nil, err
	}
	_, token, err := s.deps.Docs.TextWithToken(ctx, artifact.ID)
	if err != nil {
		return goingplan.Call{}, nil, err
	}
	if version != after.Version || token != after.Token {
		field := keptGoingField("document", writer)
		if writer == nil || writer.Kind == "system" && writer.ID == "document-settlement" {
			field.By = nil
			field.Message = "kept; the document changed and the latest editor is unknown"
		}
		line.Fields = []goingplan.UndoField{field}
		m.sequence = &issue.LastSeq
		return goingplan.Call{}, m, nil
	}
	tool, ok := goingtools.Lookup("dispatch_doc_edit")
	if !ok || len(tool.Routes) != 1 || len(tool.Routes[0].UndoRoutes) != 1 {
		return goingplan.Call{}, nil, errGoingMutation
	}
	method, path, ok := strings.Cut(tool.Routes[0].UndoRoutes[0], " ")
	if !ok {
		return goingplan.Call{}, nil, errGoingMutation
	}
	m.item, m.documentIssue, m.document, m.restoreDocument = artifact.ID, issue.Key, &after, &before
	line.Fields = []goingplan.UndoField{undoneGoingField("document")}
	return goingplan.Call{Method: method, Path: strings.ReplaceAll(path, "{id}", url.PathEscape(artifact.ID)),
		Body: goingValue(editArtifactInput{Summary: "Undo the command's document edit", Precondition: &model.EditPrecondition{Document: after.Token}})}, m, nil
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
