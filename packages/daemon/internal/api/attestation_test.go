package api

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const attesterJoinedHead = "0123456789abcdef0123456789abcdef01234567"

func attestationHandoffFixture(t *testing.T, role claim.Role) (*harness, *factRecorder, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	return attestationHandoffFixtureForRun(t, role, false)
}

func attestationHandoffFixtureForRun(t *testing.T, role claim.Role, late bool) (*harness, *factRecorder, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	return attestationHandoffFixtureAdjusted(t, role, late, nil)
}

func attestationHandoffFixtureAdjusted(t *testing.T, role claim.Role, late bool, adjust func(*Options)) (*harness, *factRecorder, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	at, stepType, word, verdict := phase.Testing, plan.TypeTesting, "test", "fail"
	if role == claim.RoleReviewer {
		at, stepType, word, verdict = phase.Reviewing, plan.TypeReview, "review", ""
	}
	h, facts := newHandoffHarnessWith(t, newHandoffGitHub(t), nil, nil, func(o *Options) {
		o.Completions = coreRunner(o.Pool, o.Record, handoffEngine())
		if adjust != nil {
			adjust(o)
		}
	})
	const key = "LEGION-211"
	seedIssueAt(t, h, key, at)
	records := record.NewStore()
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: time.Now()}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, id := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: id, PlanVersion: 1, State: record.TaskPassed, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: id, Position: 1, Role: "implementer", Type: "implementation", Agent: claim.Agent("implementer-" + id)})
		}
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, Needs: []string{"a", "b"}, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: string(role), Type: stepType, Agent: claim.Agent(role)})
		if late {
			tasks[len(tasks)-1].Place.Position = 2
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 2,
				Role: string(claim.RoleReviewer), Type: plan.TypeReview, Agent: claim.Agent(claim.RoleReviewer)})
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, key, 1, key, time.Now(), true); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			if err := records.SetPassedHead(ctx, tx, key, 1, id, "source-"+id); err != nil {
				return err
			}
		}
		if role == claim.RoleReviewer {
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, StepTask: "c", StepPlace: 1,
				Decision: &record.ReviewDecision{State: "changes_requested", Head: attesterJoinedHead}}); err != nil {
				return err
			}
		}
		return records.SetJoinedHeads(ctx, tx, key, 1, "c", attesterJoinedHead, map[string]string{"a": "source-a", "b": "source-b"})
	}); err != nil {
		t.Fatal(err)
	}
	tester := newLiveClaim(t, h, key, role)
	var run record.Run
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		seeded, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, open := range seeded {
			if _, _, err := records.EndRun(ctx, tx, open.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.StopTask(ctx, tx, storedTaskID(t, tx, records, key, 1, plan.DefaultTask), "the plan replaced it"); err != nil {
			return err
		}
		if err := records.DeleteTasks(ctx, tx, key, 1, []string{plan.DefaultTask}); err != nil {
			return err
		}
		started := time.Now()
		start := func(id string, role claim.Role, token claim.Token, position int, entry string) (record.Run, error) {
			return records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, id), record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.RunStart{
				Claim: token, StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: entry},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
						Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(role),
						Agent: string(token), Generation: ref.Generation(), StartedAt: &started}
				},
			})
		}
		for _, id := range []string{"a", "b"} {
			if _, err := start(id, claim.RoleImplementer, claim.Token("legion-legion-legion-211-implementer-"+id), 1, "Implement "+id+"."); err != nil {
				return err
			}
		}
		run, err = start("c", role, tester.token, 1, "Attest the work of A and B.")
		if err == nil && late {
			_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: at,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: run.Ref.Task().String()})
	req := HandoffCompleteRequest{Summary: "A failed; B passed", Verdict: verdict, Commit: attesterJoinedHead, Report: tester.report(word, 1)}
	return h, facts, tester, req
}

func TestAttestationFormAndReplayAreDecidedBeforeGitHub(t *testing.T) {
	t.Parallel()
	var completeLegacy ReportCompleter
	h, facts, tester, req := attestationHandoffFixtureAdjusted(t, claim.RoleTester, false, func(o *Options) {
		engine := handoffEngineWithStepAgent(func(ctx context.Context, tx pgx.Tx, token claim.Token) workflow.StepAgent {
			held, err := store.ClaimTx(ctx, tx, token)
			if err != nil {
				return workflow.StepAgent{}
			}
			return workflow.StepAgent{Session: held.Session}
		})
		o.Completions = coreRunner(o.Pool, o.Record, engine)
		completeLegacy = NewReportCompleter(*o)
	})
	req.Commit, req.Verdict, req.FailedTasks = headSHA, "pass", nil
	invalid := req
	invalid.PlanRating, invalid.PlanReason, invalid.GrantID = new(0), new("invalid"), tester.grant(t)
	refused(t, h.complete(invalid), http.StatusBadRequest, "PLAN_RATING_INPUT")
	if len(facts.recorded()) != 0 {
		t.Fatal("invalid plan-rating form recorded a fact")
	}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{
			Issue: tester.issue, Role: claim.RoleTester, StepTask: "c", StepPlace: 1,
		})
	}); err != nil {
		t.Fatalf("record the tester's phase before the positional writer takes its report: %v", err)
	}
	run := entryRunOf(t, h, tester.issue, claim.RoleTester)
	launch := giveLegacyHandoffLaunch(t, h, tester, run)
	receipt := report.Receipt{
		ID: "44c3fc5e-8c2e-49bf-b809-7f2552fb63b9", Issue: launch.Issue, Run: launch.Run,
		Launch: launch.Launch, Session: launch.Session, Status: report.Accepted, Facts: req.reportFacts(),
		HandoffID: "3de5ddd9-6b2f-43e0-8d58-015c6ee65542", HandoffVersion: 1,
	}
	if status, reason, err := completeLegacy(t.Context(), launch, receipt); status != report.Applied || reason != "" || err != nil {
		t.Fatalf("the positional writer applied the first attestation: %q, %q, %v; want applied", status, reason, err)
	}
	if fact := lastCompletion(t, facts); fact.HandoffRecord != receipt.HandoffID || fact.Session != launch.Session ||
		fact.Task != "c" || fact.Entry != run.Entry.Entry {
		t.Fatalf("the first completion did not record the tester's attestation of its original run: %+v", fact)
	}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().SetJoinedHeads(ctx, tx, tester.issue, 1, "c", "another-joined-head", nil)
	}); err != nil {
		t.Fatal(err)
	}
	recaptureLegacyHandoff(t, h, launch, receipt.HandoffID)
	req.GrantID = tester.grant(t)
	refused(t, h.complete(req), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	changed := req
	changed.GrantID, changed.Summary = tester.grant(t), "a different attestation"
	refused(t, h.complete(changed), http.StatusConflict, retryChangedCode)
	if len(facts.recorded()) != 1 {
		t.Fatal("a replay applied another completion")
	}
	// A phase row with identical facts but another handoff ID is not
	// the terminal report that the archived run links to.
	tag, err := h.store.Pool().Exec(t.Context(), `update task_workflow_imports
		set legacy = jsonb_set(legacy, '{phases}', (select jsonb_agg(
			case when body->>'handoff_record' = $2 then jsonb_set(body, '{handoff_record}', to_jsonb($3::text))
				else body end order by pos)
			from jsonb_array_elements(legacy->'phases') with ordinality as p(body, pos)))
		where issue = $1 and exists (select from jsonb_array_elements(legacy->'phases') p
			where p->>'handoff_record' = $2)`, tester.issue, receipt.HandoffID, "62b0f7c3-d6b8-4d60-95dc-2626220db40f")
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change only the archived phase's handoff identity: %s (%v)", tag, err)
	}
	if scoped, err := store.StageLegacyTaskWorkflowReport(t.Context(), h.store.Pool(), tester.issue,
		tester.token, launch.Session, launch.Launch, req.reportFacts()); err != nil || scoped {
		t.Fatalf("the mismatched archive consumed the report: scoped=%t, error=%v", scoped, err)
	}
	assertNoStagedHandoff(t, h, tester.issue)
}

func TestAnArchivedTesterReplayIsJudgedByTheRecordThatKeepsEachFact(t *testing.T) {
	t.Parallel()
	var completeLegacy ReportCompleter
	h, _, tester, req := attestationHandoffFixtureAdjusted(t, claim.RoleTester, false, func(o *Options) {
		engine := handoffEngineWithStepAgent(func(ctx context.Context, tx pgx.Tx, token claim.Token) workflow.StepAgent {
			held, err := store.ClaimTx(ctx, tx, token)
			if err != nil {
				return workflow.StepAgent{}
			}
			return workflow.StepAgent{Session: held.Session}
		})
		o.Completions = coreRunner(o.Pool, o.Record, engine)
		completeLegacy = NewReportCompleter(*o)
	})
	req.Commit, req.Verdict, req.FailedTasks = headSHA, "pass", nil
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{
			Issue: tester.issue, Role: claim.RoleTester, StepTask: "c", StepPlace: 1,
		})
	}); err != nil {
		t.Fatalf("record the tester's phase before the positional writer takes its report: %v", err)
	}
	launch := giveLegacyHandoffLaunch(t, h, tester, entryRunOf(t, h, tester.issue, claim.RoleTester))
	receipt := report.Receipt{
		ID: "8a3f0c52-6d1e-4b7a-9f20-3c5e7d9b1a64", Issue: launch.Issue, Run: launch.Run,
		Launch: launch.Launch, Session: launch.Session, Status: report.Accepted, Facts: req.reportFacts(),
		HandoffID: "b41e9d07-2c6a-4f83-8e15-7a0d3f6c2b98", HandoffVersion: 1,
	}
	if status, reason, err := completeLegacy(t.Context(), launch, receipt); status != report.Applied || reason != "" || err != nil {
		t.Fatalf("the positional writer applied the first attestation: %q, %q, %v; want applied", status, reason, err)
	}
	recaptureLegacyHandoff(t, h, launch, receipt.HandoffID)
	refusedAs := func(base HandoffCompleteRequest, code string, change func(*HandoffCompleteRequest)) {
		t.Helper()
		again := base
		again.GrantID, again.FailedTasks = tester.grant(t), slices.Clone(base.FailedTasks)
		if change != nil {
			change(&again)
		}
		refused(t, h.complete(again), http.StatusConflict, code)
	}
	failing := func(r *HandoffCompleteRequest) { r.FailedTasks = []string{"a"} }

	refusedAs(req, "HANDOFF_ALREADY_RECORDED", nil)
	// The archived receipt keeps neither returnTo nor failedTasks, and the
	// earlier writer took no completion that names them.
	refusedAs(req, "HANDOFF_NO_RUN", failing)
	refusedAs(req, "HANDOFF_NO_RUN", func(r *HandoffCompleteRequest) { r.ReturnTo = new(1) })
	refusedAs(req, retryChangedCode, func(r *HandoffCompleteRequest) { failing(r); r.Summary = "a different attestation" })
	refusedAs(req, retryChangedCode, func(r *HandoffCompleteRequest) { r.Verdict = "fail" })

	earlier := req
	failing(&earlier)
	seedPositionalHandoff(t, h, tester, claim.RoleTester, earlier)
	refusedAs(earlier, "HANDOFF_ALREADY_RECORDED", nil)
	refusedAs(earlier, retryChangedCode, func(r *HandoffCompleteRequest) { r.FailedTasks = []string{"b"} })
	refusedAs(earlier, retryChangedCode, func(r *HandoffCompleteRequest) { r.FailedTasks = nil })
	refusedAs(earlier, retryChangedCode, func(r *HandoffCompleteRequest) { r.Summary = "a different attestation" })

	// A request from a process the claim no longer names is not the archived launch.
	for _, move := range []string{
		`update claims set generation = generation + 1 where token = $1 and generation = $2`,
		`update claims set session = 'ses_another_process' where token = $1 and generation = $2`,
	} {
		moved := earlier
		moved.GrantID = tester.grant(t)
		tag, err := h.store.Pool().Exec(t.Context(), move, tester.token, launch.Launch)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move the claim's persisted process: %s (%v)", tag, err)
		}
		refused(t, h.complete(moved), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
		if _, err := h.store.Pool().Exec(t.Context(), `update claims set generation = $2, session = $3 where token = $1`,
			tester.token, launch.Launch, launch.Session); err != nil {
			t.Fatalf("restore the claim's persisted process: %v", err)
		}
	}
	assertNoStagedHandoff(t, h, tester.issue)
}
