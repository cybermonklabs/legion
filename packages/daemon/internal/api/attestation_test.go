package api

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/appauth"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAmbiguousAttestationFailureRecordsNothingAndCorrectedReportApplies(t *testing.T) {
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) { testAmbiguousAttestationRole(t, role) })
	}
}

func attestationHandoffFixture(t *testing.T, role claim.Role, adjust func(*Options)) (*harness, *factRecorder, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	at, stepType, word, verdict := phase.Testing, plan.TypeTesting, "test", "fail"
	if role == claim.RoleReviewer {
		at, stepType, word, verdict = phase.Reviewing, plan.TypeReview, "review", ""
	}
	h, facts := newHandoffHarnessWith(t, newHandoffGitHub(t), nil, nil, adjust)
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
				Decision: &record.ReviewDecision{State: "changes_requested", Head: "joined-head"}}); err != nil {
				return err
			}
		}
		return records.SetJoinedHeads(ctx, tx, key, 1, "c", "joined-head", map[string]string{"a": "source-a", "b": "source-b"})
	}); err != nil {
		t.Fatal(err)
	}
	tester := newLiveClaim(t, h, key, role)
	// The live claim must serve C's stored run, not the default run the issue seed opened.
	var run record.Run
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		task := storedTaskID(t, tx, records, key, 1, "c")
		started := time.Now()
		var err error
		run, err = records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{
			Claim: tester.token, StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: "Attest the work of A and B."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
					Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(role),
					Agent: string(tester.token), Generation: ref.Generation(), StartedAt: &started}
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: at,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: run.Ref.Task().String()})
	req := HandoffCompleteRequest{Summary: "A failed; B passed", Verdict: verdict, Commit: "joined-head", HandoffID: tester.writeHandoff(word, 1), HandoffVersion: 1}
	return h, facts, tester, req
}

func testAmbiguousAttestationRole(t *testing.T, role claim.Role) {
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, role, nil)
	before := len(facts.recorded())
	for _, bad := range [][]string{nil, {"c"}, {"a", "a"}} {
		req.FailedTasks, req.GrantID = bad, tester.grant(t)
		answer := h.complete(req)
		if answer.Code != http.StatusConflict || !(strings.Contains(answer.Body.String(), "FAILED_TASKS_REQUIRED") || strings.Contains(answer.Body.String(), "FAILED_TASK_INVALID")) {
			t.Fatalf("failed inputs %v = %d %s", bad, answer.Code, answer.Body)
		}
		if len(facts.recorded()) != before || len(completionKeys(t, h, key)) != 0 {
			t.Fatal("a refused report spent a fact or completion identity")
		}
	}
	req.FailedTasks, req.GrantID = []string{"a"}, tester.grant(t)
	completion(t, h.complete(req))
	keys := completionKeys(t, h, key)
	if len(facts.recorded()) != before+1 || len(keys) != 1 || !strings.HasSuffix(keys[0], `:failedTasks:["a"]`) {
		t.Fatalf("the corrected report did not get its own completion identity: %v, %v", keys, facts.recorded())
	}
}

type attestationTokenCalls struct {
	handoffTokens
	mints atomic.Int64
}

func (c *attestationTokenCalls) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	c.mints.Add(1)
	return c.handoffTokens.Token(ctx, role, owner)
}

func TestAttestationFormAndReplayAreDecidedBeforeGitHub(t *testing.T) {
	tokens := &attestationTokenCalls{}
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester, func(o *Options) { o.Tokens = tokens })
	req.Verdict, req.FailedTasks = "pass", nil
	invalid := req
	invalid.Commit, invalid.PlanRating, invalid.PlanReason, invalid.GrantID = "a-head-that-needs-compare", new(0), new("invalid"), tester.grant(t)
	refused(t, h.complete(invalid), http.StatusBadRequest, "PLAN_RATING_INPUT")
	if tokens.mints.Load() != 0 || len(facts.recorded()) != 0 {
		t.Fatal("invalid plan-rating form minted a GitHub token or recorded a fact")
	}
	req.GrantID = tester.grant(t)
	completion(t, h.complete(req))
	before := tokens.mints.Load()
	// The same recorded completion must not be rejudged against a wait or an unavailable
	// comparison. The first accepted identity, not today's input state, answers its replay.
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		since := time.Now()
		if err := record.NewStore().SetStepWait(ctx, tx, tester.issue, 1, "c", record.StepWaitAttestation, &since); err != nil {
			return err
		}
		return record.NewStore().SetJoinedHeads(ctx, tx, tester.issue, 1, "c", "another-joined-head", nil)
	}); err != nil {
		t.Fatal(err)
	}
	req.GrantID = tester.grant(t)
	refused(t, h.complete(req), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	if tokens.mints.Load() != before || len(facts.recorded()) != 1 {
		t.Fatal("a replay minted a token or reapplied the completion")
	}
}

// A reviewer can still be in its turn after its own move back sends its task to the implementer's
// step, and in a project that requires approval that step's start waits for the approval seed's
// read (record.StepWaitApproval). The reviewer's completion of the review it finished is of a phase
// its task has left, so it attests nothing at the step the task stands at now: it reaches the
// workflow, which records it on the reviewer's row (workflow's leftItsPhase). The implementer's
// completion at the waiting step is current, and is still refused ATTESTATION_WAITING.
func TestALeftReviewersCompletionIsRecordedWhileTheImplementersStartWaitsForApproval(t *testing.T) {
	const key = "LEGION-208"
	h, _, facts := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3})
	records := record.NewStore()
	ctx := context.Background()
	// The plan's rows first, so the issue is seeded standing over them (recordtest.SeedAt), with
	// the implementer's run of step 1 ended and the reviewer's run of step 2 open on the entry its
	// start raised, whose task is what makes it a started step the workflow records a report of.
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: time.Now()}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: plan.TypeImplementation, Agent: claim.Agent(claim.RoleImplementer)},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleReviewer), Type: plan.TypeReview, Agent: claim.Agent(claim.RoleReviewer)},
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		return records.MarkRunStarted(ctx, tx, key, 1, key, time.Now(), true)
	}); err != nil {
		t.Fatal(err)
	}
	seedIssueAt(t, h, key, phase.Reviewing)
	seedPullRequest(t, h, key, headSHA)
	seedEntry(t, h, key, claim.RoleReviewer, 1)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)

	movesBack(t, h, reviewer, phase.Implementing)
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		if task, _ := stored.TaskOf("a"); task.Place.Position != 1 || task.StepWait != record.StepWaitApproval {
			t.Fatalf("task a after the reviewer's move back stands at step %d waiting %q, want step 1 waiting for approval: the case's own premise", task.Place.Position, task.StepWait)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	before := len(facts.recorded())
	completion(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)))
	if got := facts.recorded()[before:]; len(got) != 1 {
		t.Fatalf("facts after the reviewer's completion = %#v, want its one completion", got)
	} else if done, ok := got[0].(intake.HandoffComplete); !ok || done.Role != claim.RoleReviewer {
		t.Fatalf("the fact after the reviewer's completion = %#v, want the reviewer's completion", got[0])
	}
	if row := phaseRowOf(t, h, key, claim.RoleReviewer); row == nil || !row.Completed() {
		t.Fatalf("the reviewer's row after its completion = %+v, want its completion recorded", row)
	}

	before = len(facts.recorded())
	if message := refused(t, h.complete(completionOf(t, implementer, "implement", headSHA, 2)), http.StatusConflict, "ATTESTATION_WAITING"); !strings.Contains(message, "waits (approval)") {
		t.Fatalf("the implementer's completion at its waiting step is refused %q, want the route's refusal naming the approval wait", message)
	}
	if got := facts.recorded()[before:]; len(got) != 0 {
		t.Fatalf("facts after the implementer's completion at its waiting step = %#v, want none", got)
	}
}

// Task c reads implementation tasks a and b, and its line is `reviewer tester`: its review step
// attests both. Its tester's turn can outlast a move of c back to the review step, so the tester's
// failing report of the testing it finished comes in while c stands at a step that attests two
// inputs. That report is of a step c has left, which attests nothing (workflow's
// completionAttestations): it names no failed input of the review step, and is recorded on the
// tester's row as the workflow records a role that left its phase (workflow's leftItsPhase). The
// same report naming failed inputs is refused FAILED_TASKS_UNEXPECTED, as the workflow refuses any
// completion that is not current and names them, and nothing of it is recorded.
func TestALeftTestersFailingReportNamesNoInputOfTheStepItsTaskMovedBackTo(t *testing.T) {
	const key = "LEGION-208"
	h, _, facts := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateOff.Steps(), ReviewRoundCap: 3})
	records := record.NewStore()
	ctx := context.Background()
	step := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	// The plan's rows first: a plan of several tasks stands where the test puts it, and the issue is
	// seeded at c's review over them (recordtest.SeedAt).
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: time.Now()}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, id := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: id, PlanVersion: 1, State: record.TaskPassed, Place: step})
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: id, Position: 1, Role: string(claim.RoleImplementer), Type: plan.TypeImplementation, Agent: claim.Agent("implementer-" + id)})
		}
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, Needs: []string{"a", "b"}, State: record.TaskRunning, Place: step})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: string(claim.RoleReviewer), Type: plan.TypeReview, Agent: claim.Agent(claim.RoleReviewer)},
			record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 2, Role: string(claim.RoleTester), Type: plan.TypeTesting, Agent: claim.Agent(claim.RoleTester)})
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
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seedIssueAt(t, h, key, phase.Reviewing)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	// The tester's run of c's testing step, on the entry its start raised, which c's move back to
	// the review step ended.
	var run record.Run
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		started := time.Now()
		var err error
		run, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.RunStart{
			Claim: tester.token, StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: "Test the work of A and B."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
					Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(claim.RoleTester),
					Agent: string(tester.token), Generation: ref.Generation(), StartedAt: &started}
			},
		})
		if err != nil {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: phase.Testing,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: run.Ref.Task().String()})
	report := HandoffCompleteRequest{Summary: "A fails its case", Verdict: "fail", Commit: "joined-head", HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1}

	naming := report
	naming.FailedTasks, naming.GrantID = []string{"a"}, tester.grant(t)
	refused(t, h.complete(naming), http.StatusConflict, "FAILED_TASKS_UNEXPECTED")
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("the left report naming failed inputs spent completion keys %v, want none", keys)
	}
	if row := phaseRowOf(t, h, key, claim.RoleTester); row != nil && row.Completed() {
		t.Fatalf("the tester's row after the refused report = %+v, want no completion recorded", *row)
	}

	before := len(facts.recorded())
	report.GrantID = tester.grant(t)
	completion(t, h.complete(report))
	got := facts.recorded()[before:]
	if len(got) != 1 {
		t.Fatalf("facts after the tester's left report = %#v, want its one completion", got)
	}
	if done, ok := got[0].(intake.HandoffComplete); !ok || done.Role != claim.RoleTester || len(done.FailedTasks) != 0 {
		t.Fatalf("the fact after the tester's left report = %#v, want the tester's completion naming no failed input", got[0])
	}
	if row := phaseRowOf(t, h, key, claim.RoleTester); row == nil || !row.Completed() {
		t.Fatalf("the tester's row after its left report = %+v, want its completion recorded", row)
	}
}
