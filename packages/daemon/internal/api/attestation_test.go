package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/appauth"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
	return attestationHandoffFixtureWithJoin(t, role, adjust, false)
}

func attestationHandoffFixtureWithJoin(t *testing.T, role claim.Role, adjust func(*Options), joined bool) (*harness, *factRecorder, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	at, stepType, word, verdict := phase.Testing, plan.TypeTesting, "test", "fail"
	if role == claim.RoleReviewer {
		at, stepType, word, verdict = phase.Reviewing, plan.TypeReview, "review", ""
	}
	position := 1
	if joined {
		at, position = phase.Testing, 2
	}
	// The workflow core decides the completion (Options.Completions), its failed inputs among it;
	// facts records every fact the route applies.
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
		if joined {
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "tester", Type: plan.TypeTesting, Agent: "tester"})
		}
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: position, Role: string(role), Type: stepType, Agent: claim.Agent(role), Together: joined})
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
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, StepTask: "c", StepPlace: position,
				Decision: &record.ReviewDecision{State: "changes_requested", Head: "joined-head"}}); err != nil {
				return err
			}
		}
		return records.SetJoinedHeads(ctx, tx, key, 1, "c", "joined-head", map[string]string{"a": "source-a", "b": "source-b"})
	}); err != nil {
		t.Fatal(err)
	}
	tester := newLiveClaim(t, h, key, role)
	// The live claim must serve C's stored run, not the default run the issue seed opened, which
	// ends first: the issue's work is its plan's. A and B passed in runs of their own implementers,
	// as every passed task did, which the workflow reads for the attestation of each.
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
		// The issue seed's default task goes with its run, so C is the plan's one task that no
		// task needs, as intake requires (record.HoldPlanSinks). The store removes only a waiting
		// or stopped task, so it is stopped first.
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
		run, err = start("c", role, tester.token, position, "Attest the work of A and B.")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: at,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: run.Ref.Task().String()})
	req := HandoffCompleteRequest{Summary: "A failed; B passed", Verdict: verdict, Commit: "joined-head", Report: tester.report(word, 1)}
	return h, facts, tester, req
}

// An attester's failure naming its failed inputs wrongly is the workflow core's to refuse,
// FAILED_TASKS_REQUIRED or FAILED_TASK_INVALID, with its key unspent; the corrected report takes
// its own key and applies.
func testAmbiguousAttestationRole(t *testing.T, role claim.Role) {
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, role, nil)
	for _, bad := range [][]string{nil, {"c"}, {"a", "a"}} {
		req.FailedTasks, req.GrantID = bad, tester.grant(t)
		answer := h.complete(req)
		if answer.Code != http.StatusConflict || (!strings.Contains(answer.Body.String(), "FAILED_TASKS_REQUIRED") && !strings.Contains(answer.Body.String(), "FAILED_TASK_INVALID")) {
			t.Fatalf("failed inputs %v = %d %s", bad, answer.Code, answer.Body)
		}
		if keys := completionKeys(t, h, key); len(keys) != 0 {
			t.Fatalf("a refused report spent the completion identities %v", keys)
		}
	}
	req.FailedTasks, req.GrantID = []string{"a"}, tester.grant(t)
	completion(t, h.complete(req))
	keys := completionKeys(t, h, key)
	if last := lastCompletion(t, facts); len(keys) != 1 || !strings.HasSuffix(keys[0], `:failedTasks:["a"]`) || !slices.Equal(last.FailedTasks, []string{"a"}) {
		t.Fatalf("the corrected report did not get its own completion identity: %v, %+v", keys, last)
	}
}

// An attester's failure that names only inputs whose work is already on main, each one's own pull
// request merged, is the workflow core's to refuse, FAILED_INPUTS_ON_MAIN with its words and its key
// unspent: the failure is main's, and the tester's pass of the same read then applies.
func TestAttestationFailureOfInputsOnMainIsRefused(t *testing.T) {
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) {
			const key = "LEGION-211"
			h, _, attester, req := attestationHandoffFixture(t, role, nil)
			mergeTaskPullRequests(t, h, key, "a", "b")
			req.FailedTasks, req.GrantID = []string{"a", "b"}, attester.grant(t)
			refusedSaying(t, h.complete(req), http.StatusConflict, "FAILED_INPUTS_ON_MAIN",
				"task c fails only implementation inputs [a b], and the own pull request of each is merged, so its work is already on main: "+
					"the failure is main's, and no return can take that work back. Pass this step, and tell the architect what fails on main. "+
					"Nothing was recorded.")
			if keys := completionKeys(t, h, key); len(keys) != 0 {
				t.Fatalf("a refused report spent the completion identities %v", keys)
			}
			if role != claim.RoleTester {
				return
			}
			req.Verdict, req.FailedTasks, req.GrantID = "pass", nil, attester.grant(t)
			completion(t, h.complete(req))
		})
	}
}

// mergeTaskPullRequests records the own pull request of each task of tasks of key, generation 1,
// merged at the task's passed head, source-<task>.
func mergeTaskPullRequests(t *testing.T, h *harness, key string, tasks ...string) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for i, id := range tasks {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, id))
			if err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 40 + i, Branch: branch,
				HeadSHA: "source-" + id, State: record.PullRequestMerged, Failing: []string{}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A later joined member attests its own run's step, not the join's leading standing.
func TestJoinedReviewerAttestationNamesItsOwnStep(t *testing.T) {
	h, facts, reviewer, req := attestationHandoffFixtureWithJoin(t, claim.RoleReviewer, nil, true)
	req.GrantID, req.FailedTasks = reviewer.grant(t), []string{"a"}
	completion(t, h.complete(req))
	recorded := facts.recorded()
	if len(recorded) != 1 {
		t.Fatalf("recorded %d facts, want one completion", len(recorded))
	}
	fact, ok := recorded[0].(intake.HandoffComplete)
	if !ok || fact.AttestationRead == nil {
		t.Fatalf("recorded fact = %#v, want a completion with attestation evidence", recorded[0])
	}
	proof := fact.AttestationRead
	if proof.Task != "c" || proof.Position != 2 || proof.Entry != 1 || proof.Head != "joined-head" ||
		proof.Inputs["a"] != "source-a" || proof.Inputs["b"] != "source-b" {
		t.Fatalf("attestation = %+v, want task c's reviewer at step 2 with both inputs", proof)
	}
}

// The reviewer of task c, joined with its tester, reports first, failing input a: the group takes
// the report and returns nothing while the tester has not reported. The tester's failure of
// a then returns a once, its implementer's start carrying both reports. A report
// the tester sends again after the group's settle, changed, names the generation of the run the
// settle ended (claimServes); c waits for its attestation, and the tester's step attests, so the
// route refuses it ATTESTATION_WAITING before the core reads it, as it refuses any completion of an
// attesting step whose task waits, leaving task c, its group's record, the tester's row and input a
// as they were. A member that attests nothing reaches the core, which counts such a report nowhere
// and tells its claim (the core's lateMember, TestAResentMemberReportOfAHeldGroupIsRefusedUnspent).
// Its control is the tester's first report, before the settle, which the group took.
//
// The faults it catches are a return per failed member (each returning a with its own report
// alone), under which a returns twice, and a late member report read as its member's, under which
// the resend changes the tester's row and the group's record.
func TestLateJoinedReviewerAttestationHandoffDuringInputWait(t *testing.T) {
	const key = "LEGION-211"
	h, _, reviewer, req := attestationHandoffFixtureWithJoin(t, claim.RoleReviewer, nil, true)
	tester := joinedTesterOf(t, h, key)
	req.GrantID, req.FailedTasks = reviewer.grant(t), []string{"a"}
	completion(t, h.complete(req))
	if a := planTaskOf(t, h, key, "a"); a.State != record.TaskPassed || a.Counts.Pass != 0 {
		t.Fatalf("input a after the reviewer's report alone = %+v, want it passed and not returned: the tester has not reported", a)
	}

	failure := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "A fails its tests", Verdict: "fail", Commit: "joined-head",
		Report: tester.report("test", 1), FailedTasks: []string{"a"}}
	completion(t, h.complete(failure))
	a := planTaskOf(t, h, key, "a")
	if a.State != record.TaskRunning || a.Counts.Pass != 1 {
		t.Fatalf("input a after both reports = %+v, want it running again, returned once", a)
	}
	_, start := queuedStart(t, h, key, claim.RoleImplementer)
	for _, want := range []string{"--phase test --version 1", "Reviewer's verdict: changes_requested at head joined-head."} {
		if start.PlanTask != "a" || !strings.Contains(start.Task, want) {
			t.Fatalf("a's implementer start = task %s: %q, want a's carrying %q", start.PlanTask, start.Task, want)
		}
	}

	c, row := planTaskOf(t, h, key, "c"), testerRowOf(t, h, key)
	again := failure
	again.GrantID, again.Verdict, again.FailedTasks, again.Summary = tester.grant(t), "pass", nil, "A passes after all"
	refused(t, h.complete(again), http.StatusConflict, "ATTESTATION_WAITING")
	if after := planTaskOf(t, h, key, "c"); after.State != c.State || after.Place != c.Place || !slices.Equal(after.JoinReported, c.JoinReported) ||
		after.JoinReturnTo != c.JoinReturnTo {
		t.Fatalf("the late report changed task c from %+v to %+v", c, after)
	}
	if after := testerRowOf(t, h, key); after.Verdict != row.Verdict || after.Summary != row.Summary || after.HandoffVersion != row.HandoffVersion {
		t.Fatalf("the late report completed the tester's row again: %+v, was %+v", after, row)
	}
	if after := planTaskOf(t, h, key, "a"); after.State != a.State || after.Counts.Pass != a.Counts.Pass {
		t.Fatalf("the late report changed input a from %+v to %+v", a, after)
	}
}

// testerRowOf is the tester's row of task c's step 1 of key, as the record holds it now.
func testerRowOf(t *testing.T, h *harness, key string) record.PhaseRow {
	t.Helper()
	var row record.PhaseRow
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		row, _ = record.StepRowOf(rows, claim.RoleTester, "c", 1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return row
}

// joinedTesterOf starts the tester's step of task c of key, joined with the reviewer at place 1 of
// attestationHandoffFixtureWithJoin, under a live tester claim whose worker took its task, as the
// group's entry starts each member.
func joinedTesterOf(t *testing.T, h *harness, key string) liveClaim {
	t.Helper()
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	records := record.NewStore()
	var run record.Run
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		started := time.Now()
		var err error
		run, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"), record.TaskPlace{Kind: record.PlaceStep, Position: 1},
			record.RunStart{Claim: tester.token, StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: "Test the work of A and B."},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
						Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(claim.RoleTester),
						Agent: string(tester.token), Generation: ref.Generation(), StartedAt: &started}
				},
			})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: phase.Testing,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: run.Ref.Task().String()})
	return tester
}

// planTaskOf is task id of key's plan at generation 1 as the store holds it now.
func planTaskOf(t *testing.T, h *harness, key, id string) record.PlanTask {
	t.Helper()
	var task record.PlanTask
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, key, 1)
		if err != nil || stored == nil {
			return err
		}
		task, _ = stored.TaskOf(id)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return task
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
	// The same recorded completion must not be rejudged against an unavailable comparison. The
	// first accepted identity, not today's input state, answers its replay. The completion passed
	// task c, so no wait of its step can stand; its joined head moves.
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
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

// INFRA-9239: the tester's step entered again at the head the pull request stands at, on entry 2,
// while the tester's claim, in a turn of its own, still serves entry 1 and holds entry 2's task
// unconfirmed. The workflow core takes a completion of the entry before at the recorded head, so
// the route's ancestry read names the entry of the run the completion is of, not the claim's, and
// the completion is taken. The control that a read of an entry the run has left is still refused
// is the core's (step_attest_test.go).
func TestAttestationReadNamesTheRunsEntryWhileTheClaimServesTheEntryBefore(t *testing.T) {
	const key = "LEGION-211"
	h, facts, tester, req := attestationHandoffFixture(t, claim.RoleTester, nil)
	records := record.NewStore()
	ctx := context.Background()
	machine := machineOf(t, tester)
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
		t.Fatalf("end the turn of entry 1's task: %v", err)
	}
	var run record.Run
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"))
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 50, Branch: branch,
			HeadSHA: "joined-head", State: record.PullRequestOpen, Failing: []string{}}); err != nil {
			return err
		}
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, r := range open {
			if r.Ref.Task().String() == "c" {
				if _, _, err := records.EndRun(ctx, tx, r.Ref, ""); err != nil {
					return err
				}
			}
		}
		started := time.Now()
		run, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{
			Claim: tester.token, StartedAt: started, Entry: record.RunEntry{Entry: 2, Task: "Attest the work of A and B again."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()),
					Task: ref.Task().String(), Step: ref.Position(), Kind: ref.Kind(), Role: string(claim.RoleTester),
					Agent: string(tester.token), Generation: ref.Generation(), StartedAt: &started}
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester.token}); err != nil {
		t.Fatalf("start a turn of the agent's own: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: tester.token, ID: "outbox:" + run.Kept.ID, Task: run.Entry.Task, Phase: phase.Testing,
		Generation: run.Ref.Generation(), Entry: run.Entry.Entry, Role: run.Role, PlanTask: "c"}); err != nil {
		t.Fatalf("queue entry 2's task: %v", err)
	}
	if serving, entry := tester.claimNow(t).ServingAt(1, phase.Testing, claim.RoleTester); serving != 1 || entry != 1 {
		t.Fatalf("the claim serves run %d entry %d, want run 1 entry 1: the case is not INFRA-9239's", serving, entry)
	}
	req.Verdict, req.FailedTasks, req.GrantID = "pass", nil, tester.grant(t)
	completion(t, h.complete(req))
	if last := lastCompletion(t, facts); last.Entry != 1 || last.AttestationRead == nil || last.AttestationRead.Entry != 2 {
		t.Fatalf("the completion carries entry %d and the read %+v, want the claim's entry 1 and a read of the run's entry 2", last.Entry, last.AttestationRead)
	}
}

// A completion of a task whose step waits is refused as ATTESTATION_WAITING, and the refusal names
// the wait: a task held while the merging task verifies, passed or running, names that verifying and
// that task, not its inputs or its gate (the fault it catches); a wait for attestation keeps the
// gate's words.
func TestTheAttestationWaitingRefusalNamesTheVerifying(t *testing.T) {
	t.Parallel()
	stored := &record.StoredPlan{Tasks: []record.PlanTask{
		{Task: "x"}, {Task: "t", Needs: []string{"x"}}, {Task: "m", Needs: []string{"t"}, Merges: true}}}
	for _, state := range []record.TaskState{record.TaskPassed, record.TaskRunning} {
		held := record.PlanTask{Task: "t", State: state, StepWait: record.StepWaitVerifying}
		if got := attestationWaitingMessage(stored, held); !strings.Contains(got, "verifying of task m") ||
			strings.Contains(got, "inputs or its gate") {
			t.Errorf("the refusal of t, %s and held while m verifies = %q, want it to name m's verifying", state, got)
		}
	}
	waiting := record.PlanTask{Task: "t", State: record.TaskRunning, StepWait: record.StepWaitAttestation}
	if got := attestationWaitingMessage(stored, waiting); !strings.Contains(got, "inputs or its gate") {
		t.Errorf("the refusal of t waiting for attestation = %q, want its inputs or its gate", got)
	}
}
