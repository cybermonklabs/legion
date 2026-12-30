package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !visible {
		writeGoingRunNotFound(w, r)
		return false
	}
	return true
}

func toldGoingReversal(held json.RawMessage, receipts []goingplan.UndoLine) ([]goingplan.UndoLine, bool) {
	var told []goingplan.UndoLine
	if json.Unmarshal(held, &told) != nil || len(told) != len(receipts) {
		return nil, false
	}
	expected := make([]goingplan.UndoLine, len(receipts))
	for i, receipt := range receipts {
		if len(told[i].Fields) != len(receipt.Fields) {
			return nil, false
		}
		expected[i] = receipt
		expected[i].Fields = slices.Clone(receipt.Fields)
		for j, field := range told[i].Fields {
			if field.Message == core.GoingKeptRefusedWords && strings.HasPrefix(receipt.Fields[j].Message, core.GoingKeptRefusedWords+": ") {
				expected[i].Fields[j].Message = field.Message
			}
		}
	}
	return told, goingplan.SameValue(held, core.GoingValue(expected))
}

func storedGoingReversalVisible(ctx context.Context, reader *core.PlanBackend, run string, held json.RawMessage, plans, rowNumbers []int32) (bool, error) {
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
	told, matches := toldGoingReversal(held, receipts)
	if !matches {
		return false, nil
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
	if effect == nil || effect.Item == "" || receipt == nil || receipt.Plan != l.Plan || receipt.Row != l.Row ||
		len(effect.Fields) == 0 || len(receipt.Fields) != len(effect.Fields) {
		return nil, false
	}
	switch effect.Kind {
	case "create", "claim", "field":
	case "comment":
		if effect.Comment == "" || len(effect.Fields) != 1 || effect.Fields[0] != "comment" {
			return nil, false
		}
	case "suggestion":
		if effect.Artifact == "" || effect.Comment == "" || len(effect.Fields) != 1 || effect.Fields[0] != "suggestion" {
			return nil, false
		}
	case "document", "document_edit":
		if effect.Artifact == "" || len(effect.Fields) != 1 || effect.Fields[0] != "document" {
			return nil, false
		}
	default:
		return nil, false
	}
	if !core.GoingOnProject(effect) {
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
	core.WriteError(w, r, apicode.GoingPlanReviewInput, "reversal does not take a request body")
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
	undone, err := s.undoGoingEffects(r.Context(), id, person, signIn)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		core.WriteJSON(w, http.StatusOK, undone)
	}
}

func (s *server) undoGoingEffects(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant) (goingplan.Undo, error) {
	out := goingplan.Undo{Run: id, Lines: []goingplan.UndoLine{}}
	pool := s.Deps.Store.Pool
	login := model.CanonicalLogin(person.ID)
	run, err := goingrun.Read(ctx, pool, id, login)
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
	if err := s.ConfirmGoingSignInOn(ctx, pool, signIn); err != nil {
		return out, err
	}
	if len(keys) != 0 {
		reader, err := s.GoingPlanReader(ctx, pool, person)
		if err != nil {
			return out, err
		}
		visible, err := reader.VisibleIssues(ctx, keys)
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
					lines = append(lines, line)
				}
			}
			start = end
		}
		if out.Lines, err = reader.ReadableUndo(ctx, lines); err != nil {
			return out, err
		}
	}
	return out, nil
}

func (s *server) undoGoingEffect(ctx context.Context, id string, person model.Actor, signIn core.GoingGrant, l goingplan.Landing) (goingplan.UndoLine, bool, error) {
	line := goingplan.UndoLine{Plan: l.Plan, Row: l.Row, Fields: []goingplan.UndoField{}}
	pool := s.Deps.Store.Pool
	receipt := func(ctx context.Context, q core.Queryer) (*goingplan.UndoLine, error) {
		var saved *goingplan.UndoLine
		err := q.QueryRow(ctx, `select reversal from going_plan_landings where run_id = $1::uuid and plan = $2 and row = $3`,
			id, l.Plan, l.Row).Scan(&saved)
		return saved, err
	}
	prepare := func(ctx context.Context, tx pgx.Tx) error {
		if err := core.LockGoingWrites(ctx, tx, id); err != nil {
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
	login := model.CanonicalLogin(person.ID)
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
		mutation.Keep = func(ctx context.Context, tx pgx.Tx, _ *goingplan.Effect, _ int) error {
			state, _, err := goingrun.LockOwned(ctx, tx, id, login)
			if err != nil {
				return err
			}
			if !goingrun.Ended(state) {
				return core.Errorf(apicode.GoingRunNotEnded, "the run has not ended")
			}
			if err := goingplan.KeepReversal(ctx, tx, id, l, line, keptGoingReason(line)); err != nil {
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
		lasting, reason := "", ""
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
			answer := s.ServeGoingWrite(ctx, core.GoingBarCaller(person, true, id), call, mutation)
			code := core.GoingAnswerCode(answer)
			switch {
			case answer.Status < http.StatusBadRequest || httpoutage.Is(answer.Status) || answer.Cut:
				refused = fmt.Errorf("the write route failed to reverse row %d (HTTP %d)", l.Row, answer.Status)
			case code == apicode.KeyInFlight.Name():
				refused = core.ErrRequestKeyTakenOver
			case code == apicode.IssueChanged.Name():
			case core.GoingPassingCodes[code]:
				refused = fmt.Errorf("the write route refused reversal of row %d for now (HTTP %d %s)", l.Row, answer.Status, code)
			case goingUndoRefusalPasses(answer.Status, code):
				refused = core.Errorf(apicode.GoingPlanChanged, "the write route refused reversal of row %d (HTTP %d)", l.Row, answer.Status)
			default:
				lasting, reason = goingKeptUndoWords(code, core.GoingAnswerMessage(answer))
			}
		}
		l.Reversal, err = receipt(ctx, pool)
		if err != nil {
			return line, false, err
		}
		if l.Reversal != nil {
			return *l.Reversal, true, nil
		}
		if refused != nil || lasting != "" {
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
			if lasting != "" {
				kept := keptGoingLine(line, lasting)
				if err := s.keepRefusedGoingUndo(ctx, id, login, l, kept, reason); err != nil {
					return line, false, err
				}
				return kept, true, nil
			}
			return line, false, refused
		}
	}
	return line, false, core.Errorf(apicode.GoingPlanChanged, "the item changed during reversal; try again")
}

func (s *server) keepUnchangedGoingUndo(ctx context.Context, mutation *core.GoingRouteMutation) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := mutation.PrepareIssueWrite(ctx, tx); err != nil {
		return err
	}
	if mutation.MadeDocument != nil || mutation.Restores != nil {
		if err := mutation.Keep(ctx, tx, nil, 0); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if err := core.LockPatchOwners(ctx, tx, mutation.Item); err != nil {
		return err
	}
	issue, err := s.LoadIssue(ctx, tx, mutation.Item)
	if err != nil {
		return err
	}
	if err := mutation.CheckIssue(issue); err != nil {
		return err
	}
	if err := mutation.Keep(ctx, tx, nil, 0); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func goingUndoRefusalPasses(status int, code string) bool {
	return status == http.StatusUnauthorized || code == apicode.GoingPlanChanged.Name() || code == apicode.GoingRunNotEnded.Name()
}

func goingKeptUndoWords(code, told string) (lasting, reason string) {
	if code == apicode.DependencyCycle.Name() {
		return goingKeptLoopWords, goingKeptLoopWords
	}
	return core.GoingKeptRefusedWords + ": " + told, core.GoingKeptRefusedWords
}

func keptGoingReason(line goingplan.UndoLine) string {
	for _, field := range line.Fields {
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

func (s *server) keepRefusedGoingUndo(ctx context.Context, id, login string, l goingplan.Landing, kept goingplan.UndoLine, reason string) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, _, err := goingrun.LockOwned(ctx, tx, id, login); err != nil {
		return err
	}
	if err := goingplan.KeepReversal(ctx, tx, id, l, kept, reason); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func goingEffectVisible(ctx context.Context, reader *core.PlanBackend, effect *goingplan.Effect) error {
	if effect.Kind == "suggestion" || effect.Kind == "document_edit" {
		if effect.Artifact == "" {
			return core.PlanTargetRefusal()
		}
		issue := effect.Item
		if core.GoingOnProject(effect) {
			issue = ""
		}
		_, artifact, err := reader.Document(ctx, issue, effect.Artifact)
		if err == nil && core.GoingOnProject(effect) && artifact.Project != effect.Item {
			return core.PlanTargetRefusal()
		}
		if err == nil && artifact.ID != effect.Artifact {
			return core.PlanTargetRefusal()
		}
		return err
	}
	if core.GoingOnProject(effect) {
		_, err := reader.ProjectForAPI(ctx, effect.Item)
		return err
	}
	_, err := reader.IssueForAPI(ctx, effect.Item)
	return err
}

func goingReversalArtifactVisible(ctx context.Context, reader *core.PlanBackend, effect *goingplan.Effect) (bool, error) {
	if effect.Kind != "suggestion" && effect.Kind != "document_edit" && !core.GoingOnProject(effect) {
		return true, nil
	}
	err := goingEffectVisible(ctx, reader, effect)
	var hidden goingplan.Refusal
	if errors.As(err, &hidden) {
		return false, nil
	}
	return err == nil, err
}

func (s *server) prepareGoingUndo(ctx context.Context, reader *core.PlanBackend, run string, effect *goingplan.Effect, line *goingplan.UndoLine, targets *[]string) (goingplan.Call, *core.GoingRouteMutation, error) {
	if effect.Kind == "document" {
		return s.prepareGoingDocumentUndo(ctx, reader, effect, line)
	}
	if effect.Kind == "document_edit" {
		return s.prepareGoingEditUndo(ctx, reader, effect, line)
	}
	m := &core.GoingRouteMutation{Item: effect.Item, Fields: effect.Fields}
	if effect.Kind == "comment" {
		issue, err := reader.IssueForAPI(ctx, effect.Item)
		if err != nil {
			return goingplan.Call{}, nil, err
		}
		m.Sequence, m.Deletes = &issue.LastSeq, effect.Comment
		comment, err := s.LoadComment(ctx, reader.Q, effect.Comment)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			line.Fields = append(line.Fields, goingplan.UndoField{Field: "comment", Message: "the comment no longer exists"})
			return goingplan.Call{}, m, nil
		case err != nil:
			return goingplan.Call{}, nil, err
		case comment.DeletedAt != nil:
			line.Fields = append(line.Fields, goingplan.UndoField{Field: "comment", Message: "the comment was already deleted"})
			return goingplan.Call{}, m, nil
		case comment.EditedAt != nil:
			line.Fields = append(line.Fields, goingplan.UndoField{Field: "comment", Message: "kept; the comment was edited after the run"})
			return goingplan.Call{}, m, nil
		}
		call, ok := goingPostUndo(effect, line)
		if !ok {
			return goingplan.Call{}, nil, core.ErrGoingMutation
		}
		return call, m, nil
	}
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
			m.KeptRejection = func(reason string) { line.Fields = []goingplan.UndoField{{Field: "suggestion", Message: reason}} }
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
		writer, newer, err := goingLaterWriter(ctx, reader.Q, issue.Key, run, field, effect.Sequence, effect.Kind == "create")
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
