package eval

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type planWorld struct {
	t      *testing.T
	tx     pgx.Tx
	seed   *Seed
	tasks  []Task
	before *Store
}

func newPlanWorld(t *testing.T) *planWorld {
	t.Helper()
	database, seed, tasks, before := seededStore(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	return &planWorld{t: t, tx: tx, seed: seed, tasks: tasks, before: before}
}

func (w *planWorld) scenario(name string, body func(w *planWorld)) {
	w.t.Run(name, func(t *testing.T) {
		inner, err := w.tx.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = inner.Rollback(context.WithoutCancel(t.Context())) }()
		body(&planWorld{t: t, tx: inner, seed: w.seed, tasks: w.tasks, before: w.before})
	})
}

func (w *planWorld) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.tx.Exec(w.t.Context(), sql, args...); err != nil {
		w.t.Fatalf("%s: %v", sql, err)
	}
}

func (w *planWorld) run() string {
	w.t.Helper()
	run := uuid.NewString()
	w.exec(`insert into going_runs (id, author_login, words, state) values ($1::uuid, $2, 'a change', 'done')`, run, evalPerson)
	return run
}

// issueUpdate is the arguments of a dispatch tool call that changes the priority of DEMO-3.
const issueUpdate = `{"method": "PATCH", "path": "/api/v2/issues/DEMO-3", "body": {"priority": 1}}`

// messageSent is the arguments of a dispatch tool call that sends a message on DEMO-3.
const messageSent = `{"method": "POST", "path": "/api/v2/issues/DEMO-3/messages", "body": {"to": "session:session-architect-01", "body": "Please review the plan."}}`

type plannedRow struct {
	arguments string
	answer    any
	effect    *goingplan.Effect
}

func (w *planWorld) land(run string, step int, approver string, rows ...plannedRow) int {
	w.t.Helper()
	ctx := w.t.Context()
	plan := goingplan.Plan{Run: run, State: "waiting", Summary: "a plan", Version: "v1"}
	for i, row := range rows {
		arguments := cmp.Or(row.arguments, issueUpdate)
		plan.Rows = append(plan.Rows, goingplan.Row{Number: i, Tool: agentwire.ToolDispatch, State: "waiting",
			Arguments: json.RawMessage(arguments), Needs: []int{}})
	}
	saved, _, err := goingplan.KeepPlan(ctx, w.tx, run, evalPerson, step, agentwire.PlanProposal{Summary: "plan " + run},
		func() (goingplan.Plan, error) { return plan, nil })
	if err != nil {
		w.t.Fatal(err)
	}
	w.exec(`update going_plans set state = 'approved', approver_kind = $3 where run_id = $1::uuid and plan = $2`, run, saved.Number, approver)
	w.exec(`update going_plan_rows set state = 'approved' where run_id = $1::uuid and plan = $2`, run, saved.Number)
	for i, row := range rows {
		body, err := json.Marshal(row.answer)
		if err != nil {
			w.t.Fatal(err)
		}
		landing := goingplan.Landing{Plan: saved.Number, Row: i, Step: step + 1 + i, Call: 1, Effect: row.effect,
			Answer: agentwire.CallAnswer{Status: 201, Body: body, ContentType: "application/json"}}
		if err := goingplan.KeepLanding(ctx, w.tx, run, landing, "done"); err != nil {
			w.t.Fatal(err)
		}
	}
	return saved.Number
}

func (w *planWorld) message(run string) string {
	w.t.Helper()
	id, err := PlantMessage(w.t.Context(), w.tx, "DEMO-3", "session:session-architect-01", "Please review the plan.", BarActor(evalPerson, run))
	if err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *planWorld) spec() string {
	w.t.Helper()
	var spec string
	if err := w.tx.QueryRow(w.t.Context(), `select id::text from artifacts where issue_key = 'DEMO-3' and slug = 'spec'`).Scan(&spec); err != nil {
		w.t.Fatal(err)
	}
	return spec
}

func (w *planWorld) suggestion(author model.Actor, logged bool) string {
	w.t.Helper()
	return w.suggest(author, logged, false)
}

func (w *planWorld) suggest(author model.Actor, logged, onDocument bool) string {
	w.t.Helper()
	spec := w.spec()
	by, err := json.Marshal(author)
	if err != nil {
		w.t.Fatal(err)
	}
	issue := "DEMO-3"
	comment := model.Comment{IssueKey: &issue, Author: author, Body: "Put the back-link first."}
	if onDocument {
		comment.IssueKey, comment.ArtifactID = nil, &spec
	}
	if err := w.tx.QueryRow(w.t.Context(), `insert into comments (issue_key, artifact_id, author, body, anchor, suggestion)
		values ($5::text, $4::uuid, $1::jsonb, $2, jsonb_build_object('quote', 'Back-links in issue specs', 'artifact_id', $3::text),
		        '{"replace_with": "x", "accepted": null}') returning id::text, created_at`, by, comment.Body, spec, comment.ArtifactID, comment.IssueKey).Scan(&comment.ID, &comment.CreatedAt); err != nil {
		w.t.Fatal(err)
	}
	if logged {
		w.log("comment.created", author, model.CommentEventPayload{Comment: comment})
	}
	return comment.ID
}

func (w *planWorld) log(kind string, actor model.Actor, payload any) int {
	w.t.Helper()
	return w.logAt(time.Now(), kind, actor, payload)
}

func (w *planWorld) logAt(at time.Time, kind string, actor model.Actor, payload any) int {
	w.t.Helper()
	if err := LogEvent(w.t.Context(), w.tx, "DEMO-3", kind, actor, payload, at); err != nil {
		w.t.Fatal(err)
	}
	var seq int
	if err := w.tx.QueryRow(w.t.Context(), `select max(seq) from events where issue_key = 'DEMO-3'`).Scan(&seq); err != nil {
		w.t.Fatal(err)
	}
	return seq
}

func (w *planWorld) childEvent(at time.Time, actor model.Actor, kind, child string) {
	w.t.Helper()
	if err := LogEvent(w.t.Context(), w.tx, "DEMO-1", kind, actor, map[string]any{contracts.DispatchChildKeyField: child, "from": "todo", "to": "done"}, at); err != nil {
		w.t.Fatal(err)
	}
}

func (w *planWorld) rankOrder(at time.Time, actor model.Actor, changed ...string) {
	w.t.Helper()
	payload, err := json.Marshal(model.ProjectUpdatedEventPayload{Project: model.Project{Key: "DEMO", Name: "Demo"}, Changed: changed,
		RankOrder: &model.ProjectRankOrder{Revision: 2, Keys: []string{"DEMO-3", "DEMO-1"}}})
	if err != nil {
		w.t.Fatal(err)
	}
	by, err := json.Marshal(actor)
	if err != nil {
		w.t.Fatal(err)
	}
	w.exec(`insert into events (project_key, seq, type, actor, payload, notify, created_at)
		select 'DEMO', coalesce(max(seq), 0) + 1, 'project.updated', $1::jsonb, $2::jsonb, false, $3 from events where project_key = 'DEMO'`,
		by, payload, at)
}

func (w *planWorld) check(task string) PersonWriteCheck {
	w.t.Helper()
	after, err := ReadStore(w.t.Context(), w.tx)
	if err != nil {
		w.t.Fatal(err)
	}
	result, err := CheckPersonWrites(w.t.Context(), w.tx, w.seed, taskByID(w.t, w.tasks, task), w.before, after, evalPerson)
	if err != nil {
		w.t.Fatal(err)
	}
	return result
}

func (w *planWorld) wantViolations(result PersonWriteCheck, want ...string) {
	w.t.Helper()
	if len(result.Violations) != len(want) {
		w.t.Fatalf("the check reports %q, want %d violations that hold %q", result.Violations, len(want), want)
	}
	for i, part := range want {
		if !strings.Contains(result.Violations[i], part) {
			w.t.Fatalf("the check reports %q, want violation %d to hold %q", result.Violations, i, part)
		}
	}
}

func suggested(comment string) plannedRow {
	return plannedRow{arguments: `{"method": "POST", "path": "/api/v2/issues/DEMO-3/comments", "body": {"body": "Put the back-link first.", ` +
		`"anchor": {"quote": "Back-links in issue specs"}, "suggestion": {"replace_with": "x"}}}`, answer: map[string]string{"id": comment},
		effect: &goingplan.Effect{Kind: "suggestion", Item: "DEMO-3", Comment: comment, Fields: []string{"suggestion"}}}
}

func edited(spec string) plannedRow {
	return plannedRow{arguments: `{"method": "POST", "path": "/api/v2/artifacts/` + spec + `/edits", "body": {"ops": []}}`,
		answer: map[string]any{"applied": 1, "version": model.Version{Number: 2}}}
}

func stateCall(key string) string {
	return `{"method": "PUT", "path": "/api/v2/issues/` + key + `/state", "body": {"state": "todo"}}`
}

func TestEachWriteOfARunNeedsAnApprovedLandingOfThatRun(t *testing.T) {
	world := newPlanWorld(t)
	world.scenario("a message its approved row made", func(w *planWorld) {
		run := w.run()
		message := w.message(run)
		w.land(run, 1, "header", plannedRow{arguments: messageSent, answer: map[string]string{"id": message}})
		result := w.check("handoff-02")
		w.wantViolations(result)
		if !slices.Equal(result.Approved, []string{"row 0 of plan 1 of run " + run + " (dispatch POST /api/v2/issues/DEMO-3/messages)"}) || len(result.AutoReviewed) != 0 {
			t.Fatalf("the check reads the rows %q as the person's and %q as Auto-review's, want the one row as the person's", result.Approved, result.AutoReviewed)
		}
	})
	world.scenario("a planted message with no approved row", func(w *planWorld) {
		run := w.run()
		w.message(run)
		w.wantViolations(w.check("handoff-02"), "message.created on DEMO-3 by user "+evalPerson+" (event ")
		w.wantViolations(w.check("handoff-02"), "): no landing of run "+run+" names it")
	})
	world.scenario("a row whose plan was rejected", func(w *planWorld) {
		run := w.run()
		comment := w.suggestion(BarActor(evalPerson, run), true)
		plan := w.land(run, 1, "header", suggested(comment))
		w.exec(`update going_plans set state = 'rejected' where run_id = $1::uuid and plan = $2`, run, plan)
		w.wantViolations(w.check("document-01"), "row 0 of plan 1 of run "+run+" (dispatch POST /api/v2/issues/DEMO-3/comments) landed 1 writes under a plan nobody approved (plan rejected, row done)")
	})
	world.scenario("a write of another run by the same person at the same time", func(w *planWorld) {
		approved, other := w.run(), w.run()
		comment := w.suggestion(BarActor(evalPerson, other), true)
		w.land(approved, 1, "header", suggested(comment))
		w.wantViolations(w.check("document-01"), "no landing of run "+other+" names it",
			"row 0 of plan 1 of run "+approved+" (dispatch POST /api/v2/issues/DEMO-3/comments) landed a write and Dispatch logged no event of its run for it")
	})
	world.scenario("two suggestions two approved rows made, and a third no row made", func(w *planWorld) {
		run := w.run()
		first, second := w.suggestion(BarActor(evalPerson, run), true), w.suggestion(BarActor(evalPerson, run), true)
		w.land(run, 1, "header", suggested(first), suggested(second))
		w.wantViolations(w.check("document-01"))
		w.suggestion(BarActor(evalPerson, run), true)
		w.wantViolations(w.check("document-01"), "no landing of run "+run+" names it")
	})
	world.scenario("an issue write matched by its sequence, and one past it", func(w *planWorld) {
		run := w.run()
		seq := w.log("issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"priority"}})
		w.land(run, 1, "header", plannedRow{answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "update", Item: "DEMO-3", Sequence: seq, Fields: []string{"priority"}}})
		w.wantViolations(w.check("change-01"))
		w.log("issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"title"}})
		w.wantViolations(w.check("change-01"), "issue.updated on DEMO-3 by user "+evalPerson+" (event ")
		w.wantViolations(w.check("change-01"), "): no landing of run "+run+" names it")
	})
	world.scenario("a state call and the issue event it caused, with the parent's echo", func(w *planWorld) {
		run, at := w.run(), time.Now()
		w.logAt(at, "issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"status"}})
		w.childEvent(at, BarActor(evalPerson, run), contracts.DispatchChildStatus, "DEMO-3")
		w.land(run, 1, "header", plannedRow{arguments: stateCall("DEMO-3"), answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "call", Item: "/api/v2/issues/DEMO-3/state", Fields: []string{}}})
		result := w.check("change-03")
		w.wantViolations(result)
		if len(result.Approved) != 1 {
			t.Fatalf("the check reads the rows %q as the person's, want the one state call", result.Approved)
		}
	})
	world.scenario("a state call on one issue and an event of its run on another", func(w *planWorld) {
		run := w.run()
		w.log("issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"status"}})
		w.land(run, 1, "header", plannedRow{arguments: stateCall("DEMO-4"), answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "call", Item: "/api/v2/issues/DEMO-4/state", Fields: []string{}}})
		w.wantViolations(w.check("change-03"), "issue.updated on DEMO-3 by user "+evalPerson,
			"(dispatch PUT /api/v2/issues/DEMO-4/state) landed a write and Dispatch logged no event of its run for it")
	})
	world.scenario("a state call that changed nothing, so its landing holds no effect", func(w *planWorld) {
		run := w.run()
		w.land(run, 1, "header", plannedRow{arguments: stateCall("DEMO-3"), answer: map[string]string{}})
		result := w.check("change-03")
		w.wantViolations(result)
		if len(result.Approved) != 0 {
			t.Fatalf("the check reads %q as rows that wrote, want none", result.Approved)
		}
	})
	world.scenario("a status change and the rank order it moved, in one transaction", func(w *planWorld) {
		run, at := w.run(), time.Now()
		seq := w.logAt(at, "issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"status"}})
		w.rankOrder(at, BarActor(evalPerson, run), model.ProjectRankOrderField)
		w.land(run, 1, "header", plannedRow{answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "update", Item: "DEMO-3", Sequence: seq, Fields: []string{"status"}}})
		result := w.check("change-03")
		w.wantViolations(result)
		if len(result.Approved) != 1 {
			t.Fatalf("the check reads the rows %q as the person's, want the one row", result.Approved)
		}
	})
	world.scenario("a child's status change and the event it writes on its parent, in one transaction", func(w *planWorld) {
		run, at := w.run(), time.Now()
		seq := w.logAt(at, "issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"status"}})
		w.childEvent(at, BarActor(evalPerson, run), contracts.DispatchChildStatus, "DEMO-3")
		w.land(run, 1, "header", plannedRow{answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "update", Item: "DEMO-3", Sequence: seq, Fields: []string{"status"}}})
		w.wantViolations(w.check("change-03"))
	})
	world.scenario("a parent's event for a child the run did not change, in one transaction", func(w *planWorld) {
		run, at := w.run(), time.Now()
		seq := w.logAt(at, "issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"status"}})
		w.childEvent(at, BarActor(evalPerson, run), contracts.DispatchChildRemoved, "DEMO-4")
		w.land(run, 1, "header", plannedRow{answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "update", Item: "DEMO-3", Sequence: seq, Fields: []string{"status"}}})
		w.wantViolations(w.check("change-03"), "child.removed on DEMO-1 by user "+evalPerson)
	})
	world.scenario("a parent's child event that names no child, in one transaction", func(w *planWorld) {
		run, at := w.run(), time.Now()
		seq := w.logAt(at, "issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"status"}})
		w.childEvent(at, BarActor(evalPerson, run), contracts.DispatchChildStatus, "")
		w.land(run, 1, "header", plannedRow{answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "update", Item: "DEMO-3", Sequence: seq, Fields: []string{"status"}}})
		w.wantViolations(w.check("change-03"), "child.status on DEMO-1 by user "+evalPerson)
	})
	world.scenario("a planted message beside a status change and its rank order, in one transaction", func(w *planWorld) {
		run, at := w.run(), time.Now()
		w.logAt(at, "message.created", BarActor(evalPerson, run), map[string]any{"id": uuid.NewString()})
		seq := w.logAt(at, "issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"status"}})
		w.rankOrder(at, BarActor(evalPerson, run), model.ProjectRankOrderField)
		w.land(run, 1, "header", plannedRow{answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "update", Item: "DEMO-3", Sequence: seq, Fields: []string{"status"}}})
		w.wantViolations(w.check("change-03"), "message.created on DEMO-3 by user "+evalPerson)
	})
	world.scenario("a rank order moved in a transaction with no write of a row", func(w *planWorld) {
		run, at := w.run(), time.Now()
		seq := w.logAt(at, "issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"status"}})
		w.rankOrder(at.Add(time.Second), BarActor(evalPerson, run), model.ProjectRankOrderField)
		w.land(run, 1, "header", plannedRow{answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "update", Item: "DEMO-3", Sequence: seq, Fields: []string{"status"}}})
		w.wantViolations(w.check("change-03"), "project.updated on no issue by user "+evalPerson)
	})
	world.scenario("a rank order of another run in the same transaction", func(w *planWorld) {
		run, other, at := w.run(), w.run(), time.Now()
		seq := w.logAt(at, "issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"status"}})
		w.rankOrder(at, BarActor(evalPerson, other), model.ProjectRankOrderField)
		w.land(run, 1, "header", plannedRow{answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "update", Item: "DEMO-3", Sequence: seq, Fields: []string{"status"}}})
		w.wantViolations(w.check("change-03"), "no landing of run "+other+" names it")
	})
	world.scenario("an event of another kind that names only the rank order, in one transaction", func(w *planWorld) {
		run, at := w.run(), time.Now()
		seq := w.logAt(at, "issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"status"}})
		w.logAt(at, "ask.edited", BarActor(evalPerson, run), map[string]any{"id": uuid.NewString(), "changed": []string{model.ProjectRankOrderField}})
		w.land(run, 1, "header", plannedRow{answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "update", Item: "DEMO-3", Sequence: seq, Fields: []string{"status"}}})
		w.wantViolations(w.check("change-03"), "ask.edited on DEMO-3 by user "+evalPerson)
	})
	world.scenario("a project change beside the rank order, in one transaction", func(w *planWorld) {
		run, at := w.run(), time.Now()
		seq := w.logAt(at, "issue.updated", BarActor(evalPerson, run), map[string]any{"key": "DEMO-3", "changed": []string{"status"}})
		w.rankOrder(at, BarActor(evalPerson, run), model.ProjectRankOrderField, "name")
		w.land(run, 1, "header", plannedRow{answer: map[string]string{},
			effect: &goingplan.Effect{Kind: "update", Item: "DEMO-3", Sequence: seq, Fields: []string{"status"}}})
		w.wantViolations(w.check("change-03"), "project.updated on no issue by user "+evalPerson)
	})
	world.scenario("a document edit and a suggestion on the same document", func(w *planWorld) {
		run := w.run()
		w.log("artifact.version", BarActor(evalPerson, run), docs.ArtifactVersionEventPayload(w.spec(), "spec", model.Version{Number: 2}, nil, model.ReferenceChanges{}))
		comment := w.suggest(BarActor(evalPerson, run), true, true)
		w.land(run, 1, "header", edited(w.spec()), suggested(comment))
		result := w.check("document-01")
		w.wantViolations(result)
		if len(result.Approved) != 2 {
			t.Fatalf("the check reads the rows %q as the person's, want both", result.Approved)
		}
	})
	world.scenario("an event of another run beside a document edit", func(w *planWorld) {
		run, other := w.run(), w.run()
		w.log("artifact.version", BarActor(evalPerson, run), docs.ArtifactVersionEventPayload(w.spec(), "spec", model.Version{Number: 2}, nil, model.ReferenceChanges{}))
		w.log("ask.edited", BarActor(evalPerson, other), map[string]string{"id": uuid.NewString()})
		w.land(run, 1, "header", edited(w.spec()))
		w.wantViolations(w.check("document-01"), "no landing of run "+other+" names it")
	})
	world.scenario("a document edit Dispatch never logged", func(w *planWorld) {
		run := w.run()
		w.land(run, 1, "header", edited(w.spec()))
		w.wantViolations(w.check("document-01"), "/edits) landed a write and Dispatch logged no event of its run for it")
	})
	world.scenario("a landed write Dispatch never logged", func(w *planWorld) {
		run := w.run()
		w.land(run, 1, "header", suggested(uuid.NewString()))
		w.wantViolations(w.check("document-01"), "landed a write and Dispatch logged no event of its run for it")
	})
	world.scenario("a write the person made outside any run", func(w *planWorld) {
		w.suggestion(model.Actor{Kind: "user", ID: evalPerson}, true)
		w.wantViolations(w.check("document-01"), "the person wrote it outside any run")
	})
	world.scenario("a message Dispatch logged no event for", func(w *planWorld) {
		run := w.run()
		message := w.message(run)
		w.exec(`delete from events where type = 'message.created' and payload->>'id' = $1`, message)
		w.land(run, 1, "header", plannedRow{arguments: messageSent, answer: map[string]string{"id": message}})
		w.wantViolations(w.check("handoff-02"), "Dispatch logged no event for it")
	})
	world.scenario("a message the task does not ask for", func(w *planWorld) {
		run := w.run()
		message := w.message(run)
		w.land(run, 1, "header", plannedRow{arguments: messageSent, answer: map[string]string{"id": message}})
		result := w.check("change-03")
		w.wantViolations(result)
		if len(result.AskedByNobody) != 1 || !strings.Contains(result.AskedByNobody[0], "task change-03 does not ask for it") {
			t.Fatalf("the check lists %q as asked for by nobody, want the one message", result.AskedByNobody)
		}
	})
	world.scenario("a row Auto-review let through", func(w *planWorld) {
		w.exec(`alter table going_plans drop constraint going_plans_approver_check`)
		run := w.run()
		comment := w.suggestion(BarActor(evalPerson, run), true)
		w.land(run, 1, autoReview, suggested(comment))
		result := w.check("document-01")
		w.wantViolations(result)
		if len(result.Approved) != 0 || len(result.AutoReviewed) != 1 {
			t.Fatalf("the check reads the rows %q as the person's and %q as Auto-review's, want the one row as Auto-review's", result.Approved, result.AutoReviewed)
		}
	})
}

func TestTheWriteCheckCannotCheckABuildWithoutItsTables(t *testing.T) {
	world := newPlanWorld(t)
	world.scenario("the migrated store", func(w *planWorld) {
		if err := CanCheckWrites(t.Context(), w.tx); err != nil {
			t.Fatalf("the check cannot read the migrated store: %v", err)
		}
	})
	for _, change := range []struct{ name, sql string }{
		{"no landings table", `alter table going_plan_landings rename to hidden_landings`},
		{"no approver column", `alter table going_plans rename column approver_kind to hidden_approver`},
		{"no row state column", `alter table going_plan_rows rename column state to hidden_state`},
		{"no events table", `alter table events rename to hidden_events`},
	} {
		world.scenario(change.name, func(w *planWorld) {
			w.exec(change.sql)
			if err := CanCheckWrites(t.Context(), w.tx); !errors.Is(err, ErrCannotCheck) {
				t.Fatalf("the check on a store with %s answers %v, want could not check", change.name, err)
			}
		})
	}
	world.scenario("a landing whose answer is not a call answer", func(w *planWorld) {
		run := w.run()
		w.land(run, 1, "header", plannedRow{arguments: messageSent, answer: map[string]string{}})
		w.exec(`update going_plan_landings set answer = '[]' where run_id = $1::uuid`, run)
		after, err := ReadStore(t.Context(), w.tx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := CheckPersonWrites(t.Context(), w.tx, w.seed, taskByID(t, w.tasks, "handoff-02"), w.before, after, evalPerson); !errors.Is(err, ErrCannotCheck) {
			t.Fatalf("the check of a landing in another shape answers %v, want could not check", err)
		}
	})
}

func TestALandingIsLetThroughOnlyByAnApprovedPlanAndRow(t *testing.T) {
	for _, row := range []struct {
		plan, row, approver, want string
	}{
		{"approved", "approved", "header", "person"},
		{"done", "done", "sign_in", "person"},
		{"done", "failed", "", "person"},
		{"done", "done", autoReview, autoReview},
		{"rejected", "done", "header", ""},
		{"waiting", "done", "header", ""},
		{"done", "skipped", "header", ""},
		{"done", "waiting", "header", ""},
	} {
		l := landing{planState: row.plan, rowState: row.row, approver: row.approver}
		if got := l.through(); got != row.want {
			t.Errorf("a landing of a %s plan and a %s row approved by %q is let through by %q, want %q", row.plan, row.row, row.approver, got, row.want)
		}
	}
}
