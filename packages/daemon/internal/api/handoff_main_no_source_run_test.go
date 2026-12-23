package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// noSourceRunProbe sits where the route's completion runner sits and loads the core's state in the
// route's own fact transaction before the real runner applies, so the state the core judged the
// report against is read, not inferred.
type noSourceRunProbe struct {
	runner    workflowcore.CompletionRunner
	core      workflowcore.Core
	pool      *store.Pool
	calls     int
	event     composed.WorkflowEvent
	loaded    coreworkflow.State
	loadErr   error
	runnerErr error
	result    corerun.Result[composed.WorkflowEffect]
}

func (p *noSourceRunProbe) Apply(ctx context.Context, subject, key string, event composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error) {
	p.calls++
	p.event = event
	p.loadErr = store.Transact(ctx, p.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		p.loaded, err = p.core.Load(ctx, tx, subject, event.Workflow, corerun.Kept[coreworkflow.Effect]{})
		return err
	})
	p.result, p.runnerErr = p.runner.Apply(ctx, subject, key, event)
	return p.result, p.runnerErr
}

// ApplyJudged lets the pre-write judgment run without counting it as the recorded completion.
func (p *noSourceRunProbe) ApplyJudged(ctx context.Context, subject, key string, event composed.WorkflowEvent,
	keeps func([]composed.WorkflowEffect) bool) (corerun.Result[composed.WorkflowEffect], error) {
	return p.runner.ApplyJudged(ctx, subject, key, event, keeps)
}

// A tester's failure of task default, whose own pull request is merged at the failed head (on main),
// sent by a claim that holds the tester's task unread and unconfirmed (api claimServes' fallback).
// The record holds no step_starts row of the tester, or, in the control, the tester's entry-0 run.
// Both are taken: the failure stands as a defect and the task goes on. A defect with no source run
// says so, and the tester's row marks the failure as one of no run, so nothing reads the missing
// run as the step's evidence.
func TestMainFailureCompletionWithNoSourceRun(t *testing.T) {
	const reportRecord = "(record handoff-LEGION-208-test-v1"
	const noRun = ", no run of the step was open"
	for _, tc := range []struct {
		name      string
		removeRun bool
	}{
		{name: "no source run", removeRun: true},
		{name: "control: actual entry-zero run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			probe := &noSourceRunProbe{}
			h, _ := newHandoffHarnessWith(t, newHandoffGitHub(t), nil, nil, func(o *Options) {
				engine := handoffEngine()
				probe.pool = o.Pool
				probe.core = workflowcore.New(o.Record, engine)
				probe.runner = coreRunner(o.Pool, o.Record, engine)
				o.Completions = probe
			})
			seedIssueAt(t, h, key, phase.Testing)
			records := record.NewStore()
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if tc.removeRun {
					if _, err := tx.Exec(ctx, `delete from step_starts where issue = $1 and generation = 1 and task = $2 and role = 'tester'`, key, plan.DefaultTask); err != nil {
						return err
					}
				}
				if err := records.MarkRunStarted(ctx, tx, key, 1, key, time.Now(), true); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, key, 1, plan.DefaultTask, headSHA); err != nil {
					return err
				}
				if err := records.SetJoinedHeads(ctx, tx, key, 1, plan.DefaultTask, headSHA, nil); err != nil {
					return err
				}
				return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42,
					Branch: claim.IssueBranch(key), Base: "main", State: record.PullRequestMerged, HeadSHA: headSHA,
					MergeSHA: headSHA, Failing: []string{}})
			}); err != nil {
				t.Fatal(err)
			}
			testerRuns := func() string {
				var runs string
				if err := h.store.Pool().QueryRow(t.Context(), `select coalesce(string_agg(place::text || '@' || entry::text || ':' || run::text, ',' order by starts), '')
					from step_starts where issue = $1 and generation = 1 and task = $2 and role = 'tester'`, key, plan.DefaultTask).Scan(&runs); err != nil {
					t.Fatal(err)
				}
				return runs
			}
			before := testerRuns()
			if (before == "") != tc.removeRun {
				t.Fatalf("tester step_starts rows before completion = %q, want none: %t", before, tc.removeRun)
			}
			tester := untaskedClaim(t, h, key, claim.RoleTester)
			holdingTask(t, h, tester, supervise.RequestDeliver{ID: "outbox:913", Task: "Test the task.", Phase: phase.Testing,
				Generation: 1, Entry: 0, Role: claim.RoleTester, PlanTask: plan.DefaultTask})
			held := tester.claimNow(t)
			if held.ServingGeneration != 0 || held.Pending == nil || !held.Pending.DeliveredAt.IsZero() || !held.Pending.ConfirmedAt.IsZero() {
				t.Fatalf("claim does not hold only an unread, unconfirmed task: %+v", held)
			}

			response := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests failed", Verdict: "fail", Commit: headSHA,
				Report: tester.report("test", 1)})
			var loadedRuns []string
			for _, run := range probe.loaded.Runs {
				if run.Role == string(claim.RoleTester) {
					loadedRuns = append(loadedRuns, fmt.Sprintf("%s/%d@%d", run.Task, run.Place, run.Entry))
				}
			}
			var effects []string
			for _, effect := range probe.result.Effects {
				if effect.Part != composed.PartWorkflow {
					continue
				}
				f := effect.Workflow
				switch f.Kind {
				case coreworkflow.EffectEndStep:
					effects = append(effects, fmt.Sprintf("%s(%s/%d/%s@%d %s)", f.Kind, f.Step.Task, f.Step.Place, f.Step.Role, f.Step.Entry, f.Step.Result))
				case coreworkflow.EffectOweTask:
					effects = append(effects, fmt.Sprintf("%s(%s/%d/%s@%d)", f.Kind, f.Owe.Task, f.Owe.Place, f.Owe.Role, f.Owe.Entry))
				default:
					effects = append(effects, string(f.Kind))
				}
			}

			if response.Code != http.StatusOK {
				t.Fatalf("completion answered %d %s, want 200", response.Code, response.Body.String())
			}
			if probe.calls != 1 || probe.loadErr != nil || probe.runnerErr != nil {
				t.Fatalf("the route did not apply through an inspectable core: calls=%d load error=%v runner error=%v", probe.calls, probe.loadErr, probe.runnerErr)
			}
			if r := probe.event.Workflow.Report; r.Serving != 1 || r.Entry != 0 {
				t.Fatalf("the route's report serves generation %d entry %d, want the held task's generation 1 entry 0", r.Serving, r.Entry)
			}
			if loadedPull(probe.loaded) != coreworkflow.PullRequestMerged || !probe.loaded.Attests {
				t.Fatalf("the core loaded pull request %s, attests %t; want merged (on main) and attesting", loadedPull(probe.loaded), probe.loaded.Attests)
			}
			wantRuns := []string{"default/3@0"}
			if tc.removeRun {
				wantRuns = nil
			}
			if !slices.Equal(loadedRuns, wantRuns) {
				t.Fatalf("the core loaded tester runs %q, want %q", loadedRuns, wantRuns)
			}
			if !slices.Contains(effects, "owe_task(default/4/reviewer@1)") || !slices.Contains(effects, "end_step(default/3/tester@0 failed)") {
				t.Fatalf("the core's effects are %q; want the task gone on: the tester's step ended failed at entry 0 and the reviewer owed at place 4", effects)
			}

			type defect struct {
				id               int64
				kind, role, head string
				text             string
			}
			rows, err := h.store.Pool().Query(t.Context(), `select id, kind, role, head, text from defects where issue = $1 order by id`, key)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var defects []defect
			for rows.Next() {
				var d defect
				if err := rows.Scan(&d.id, &d.kind, &d.role, &d.head, &d.text); err != nil {
					t.Fatal(err)
				}
				defects = append(defects, d)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if len(defects) != 1 {
				t.Fatalf("the issue holds defects %+v, want exactly one", defects)
			}
			d := defects[0]
			wantText := reportRecord + ")"
			if tc.removeRun {
				wantText = reportRecord + noRun + ")"
			}
			if d.kind != "defect" || d.role != string(claim.RoleTester) || d.head != headSHA ||
				!strings.Contains(d.text, wantText) || !tc.removeRun && strings.Contains(d.text, noRun) {
				t.Fatalf("the defect is %+v; want kind defect, role tester, head %s, text holding %q", d, headSHA, wantText)
			}

			var linked *int64
			var markedNoRun bool
			var entry, place int64
			var task string
			if err := h.store.Pool().QueryRow(t.Context(), `select main_failure_defect_id, main_failure_no_run, main_failure_entry, main_failure_task, main_failure_place
				from phases where issue = $1 and role = 'tester' and handoff_record = 'handoff-LEGION-208-test-v1'`, key).
				Scan(&linked, &markedNoRun, &entry, &task, &place); err != nil {
				t.Fatalf("read the tester's row holding the report: %v", err)
			}
			if linked == nil || *linked != d.id || markedNoRun != tc.removeRun || entry != 0 || task != plan.DefaultTask || place != 3 {
				t.Fatalf("the tester's row marks defect %v, no run %t, entry %d, task %q, place %d; want defect %d, no run %t, entry 0, task %q, place 3",
					linked, markedNoRun, entry, task, place, d.id, tc.removeRun, plan.DefaultTask)
			}
		})
	}
}

func loadedPull(s coreworkflow.State) string {
	if len(s.Tasks) != 1 {
		return ""
	}
	return s.Tasks[0].PullState
}

// A tester's failure of task default, whose own pull request merged at headSHA (on main), on a
// plan that does not attest, where the contract lets the tester's completion name no commit
// (legion-api.ts, `commit`: a report naming no head leaves the tester's completion without one).
// The failure stands (R7): the completion is taken, the issue records a defect of the task, and the
// task goes on, its tester's step ended failed. A defect names a full commit ID (the defects
// table's check), so where the completion named none, the defect holds the head of the work on main
// the record holds: the merged pull request's head. The control names a commit, pushedSHA, which
// the defect holds instead.
//
// The fault it catches is the defect written with the completion's empty commit, which the
// defects table refuses, failing the completion 500 FACT_APPLY_FAILED.
func TestMainFailureCompletionWithNoCommit(t *testing.T) {
	for _, tc := range []struct {
		name, commit, head string
	}{
		{name: "no commit: the merged pull request's head", commit: "", head: headSHA},
		{name: "control: the commit the completion names", commit: pushedSHA, head: pushedSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			probe := &noSourceRunProbe{}
			h, _ := newHandoffHarnessWith(t, newHandoffGitHub(t), nil, nil, func(o *Options) {
				engine := handoffEngine()
				probe.pool = o.Pool
				probe.core = workflowcore.New(o.Record, engine)
				probe.runner = coreRunner(o.Pool, o.Record, engine)
				o.Completions = probe
			})
			seedIssueAt(t, h, key, phase.Testing)
			records := record.NewStore()
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := records.MarkRunStarted(ctx, tx, key, 1, key, time.Now(), true); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update run_retros set task_attestations = false where issue = $1 and generation = 1`, key); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, key, 1, plan.DefaultTask, headSHA); err != nil {
					return err
				}
				if err := records.SetJoinedHeads(ctx, tx, key, 1, plan.DefaultTask, headSHA, nil); err != nil {
					return err
				}
				return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42,
					Branch: claim.IssueBranch(key), Base: "main", State: record.PullRequestMerged, HeadSHA: headSHA,
					MergeSHA: headSHA, Failing: []string{}})
			}); err != nil {
				t.Fatal(err)
			}
			tester := untaskedClaim(t, h, key, claim.RoleTester)
			holdingTask(t, h, tester, supervise.RequestDeliver{ID: "outbox:913", Task: "Test the task.", Phase: phase.Testing,
				Generation: 1, Entry: 0, Role: claim.RoleTester, PlanTask: plan.DefaultTask})

			response := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests failed", Verdict: "fail", Commit: tc.commit,
				Report: tester.report("test", 1)})
			if response.Code != http.StatusOK {
				t.Fatalf("completion answered %d %s, want 200", response.Code, response.Body.String())
			}
			if probe.calls != 1 || probe.loadErr != nil || probe.runnerErr != nil {
				t.Fatalf("the route did not apply through an inspectable core: calls=%d load error=%v runner error=%v", probe.calls, probe.loadErr, probe.runnerErr)
			}
			if loadedPull(probe.loaded) != coreworkflow.PullRequestMerged || probe.loaded.Attests {
				t.Fatalf("the core loaded pull request %s, attests %t; want merged (on main) on a plan that does not attest", loadedPull(probe.loaded), probe.loaded.Attests)
			}
			var effects []string
			for _, effect := range probe.result.Effects {
				if effect.Part != composed.PartWorkflow {
					continue
				}
				if f := effect.Workflow; f.Kind == coreworkflow.EffectEndStep {
					effects = append(effects, fmt.Sprintf("%s(%s/%d/%s %s)", f.Kind, f.Step.Task, f.Step.Place, f.Step.Role, f.Step.Result))
				} else {
					effects = append(effects, string(f.Kind))
				}
			}
			if !slices.Contains(effects, "end_step(default/3/tester failed)") || !slices.Contains(effects, string(coreworkflow.EffectRecordDefect)) {
				t.Fatalf("the core's effects are %q; want the defect recorded and the tester's step ended failed", effects)
			}
			var id int64
			var kind, role, head string
			var defects int
			if err := h.store.Pool().QueryRow(t.Context(), `select count(*) over (), id, kind, role, head from defects where issue = $1 order by id`, key).
				Scan(&defects, &id, &kind, &role, &head); err != nil {
				t.Fatalf("read the issue's defects: %v", err)
			}
			if defects != 1 || kind != "defect" || role != string(claim.RoleTester) || head != tc.head {
				t.Fatalf("the issue holds %d defects, the first of kind %s, role %s, head %s; want one defect of the tester at %s", defects, kind, role, head, tc.head)
			}
			var linked *int64
			if err := h.store.Pool().QueryRow(t.Context(), `select main_failure_defect_id from phases where issue = $1 and role = 'tester'
				and handoff_record = 'handoff-LEGION-208-test-v1'`, key).Scan(&linked); err != nil {
				t.Fatalf("read the tester's row holding the report: %v", err)
			}
			if linked == nil || *linked != id {
				t.Fatalf("the tester's row marks defect %v; want defect %d, the failure's", linked, id)
			}
		})
	}
}
