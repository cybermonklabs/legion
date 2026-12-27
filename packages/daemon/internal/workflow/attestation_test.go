package workflow

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestFailedAttestedInputReturnsOnceToItsLastImplementationAndRejoins(t *testing.T) {
	t.Parallel()
	pool, engine := attestationPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"planner", "implementer"}, agents: []claim.Agent{"planner", "implementer"}, state: record.TaskPassed, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"tester", "reviewer"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)})
	records := record.NewStore()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		if err := records.MarkRunStarted(ctx, tx, root.Key, 1, root.Key, stepClock, true); err != nil {
			return err
		}
		for _, id := range []string{"a", "b", "c"} {
			if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, root.Key, 1, id)); err != nil {
				return err
			}
		}
		stored, err := records.Plan(ctx, tx, root.Key, 1)
		if err != nil {
			return err
		}
		inputs, _ := stored.JoinInputs("c")
		if err := records.SetJoinedHeads(ctx, tx, root.Key, 1, "c", "joined-1", inputs); err != nil {
			return err
		}
		_, err = records.AdvanceJoinAttempt(ctx, tx, root.Key, 1, "c")
		return err
	})
	assertAttestationRun(t, pool, root.Key, root.Generation)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
	})
	seedTaskPRs(t, pool, root.Key, "a", "b", "c")
	pulls := pullRequestsOf(t, pool, root.Key)
	cPull := pulls[46]
	cPull.HeadSHA = "joined-1"
	seedPR(t, pool, cPull)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, root.Key, "implementer"), record.RunEntry{Entry: 1, Task: "the original implementation"}, stepClock, false)
	seedRunAt(t, pool, root.Key, 1, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, root.Key, "implementer-2"), record.RunEntry{Entry: 1, Task: "the original implementation"}, stepClock, false)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, started := range []struct {
			task  string
			role  claim.Role
			place int
		}{{"a", claim.RoleImplementer, 2}, {"b", claim.RoleImplementer, 1}} {
			if err := records.PutPhase(t.Context(), tx, record.PhaseRow{Issue: root.Key, Role: started.role,
				StepTask: started.task, StepPlace: started.place,
				HandoffCommit: "head-" + started.task, HandoffRecord: "original-" + started.task,
				HandoffVersion: 1, CompletedAt: stepClock}); err != nil {
				return err
			}
		}
		return nil
	})
	onTask(t, pool, engine, root.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.start(ctx, tx, s, claim.RoleTester, record.WaitedStart{}, taskPull{})
	})
	deliverStart(t, pool, root.Key, "c", claim.RoleTester)
	apply := applyFactsRaw(t, pool, engine)
	failed := completedBy(t, root.Key, claim.RoleTester, "tester", "c", "fail")
	failed.Commit, failed.FailedTasks = "joined-1", []string{"a"}
	failed.Entry = taskRoleRun(t, pool, engine, root.Key, "c", claim.RoleTester).Entry.Entry
	mustTake(t, "C's failed read", completeRaw(t, pool, engine, "failed-c", failed))
	if !strings.Contains(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")[0].Task, "head-a") {
		t.Fatal("A's return omitted the rejected input head")
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
	assertTask(t, tasks, "b", record.TaskPassed, stepPlace(1))
	if tasks["c"].StepWait != record.StepWaitAttestation || tasks["a"].Counts.Pass != 1 || tasks["a"].PassedHead != "head-a" {
		t.Fatalf("the return lost the pass or wait: %+v", tasks)
	}
	returned := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")
	if len(returned) != 1 || returned[0].FreshSession || startClaim(t, root.Key, returned[0]) != agentClaim(t, root.Key, "implementer") {
		t.Fatalf("A's failed-input return queued %+v, want one start in its implementation agent's session", returned)
	}
	if result := completeRaw(t, pool, engine, "failed-c", failed); !result.Duplicate {
		t.Fatalf("a replay was not deduplicated: %+v", result)
	}
	engine = returnEngine()
	apply = applyFactsRaw(t, pool, engine)
	deliverStart(t, pool, root.Key, "a", claim.RoleImplementer)
	fix := completedBy(t, root.Key, claim.RoleImplementer, "implementer", "a", "")
	fix.Commit, fix.HandoffRecord = "fixed-a", "fixed-a-report"
	fix.Entry = taskRoleRun(t, pool, engine, root.Key, "a", claim.RoleImplementer).Entry.Entry
	aPull := pulls[44]
	mustTake(t, "A's corrected pull request", apply("fixed-a-push", intake.PullRequestSynchronized{
		Repo: aPull.Repo, Number: aPull.Number, Branch: aPull.Branch, Before: aPull.HeadSHA, HeadSHA: fix.Commit}))
	cPull.HeadSHA = "joined-2"
	seedPR(t, pool, cPull)
	mustTake(t, "A's fix", completeRaw(t, pool, engine, "fixed-a", fix))
	tasks = tasksOf(t, pool, engine, root.Key)
	c := tasks["c"]
	wantInputs := map[string]string{"a": "fixed-a", "b": "head-b"}
	if tasks["a"].PassedHead != "fixed-a" || tasks["b"].PassedHead != "head-b" ||
		c.StepWait != record.StepWaitNone || c.JoinAttempt != 2 || c.JoinedHead != "" || !maps.Equal(c.JoinedInputs, wantInputs) {
		t.Fatalf("C did not resume from the fixed input revisions: %+v", c)
	}
	if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
		t.Fatalf("C's restart queued daemon branch preparation: %v", rows)
	}
	if starts := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "c"); len(starts) != 0 {
		t.Fatalf("C's restart started the sequential reviewer before its tester passed: %+v", starts)
	}
	joined := intake.TaskJoined{Issue: root.Key, Generation: 1, Task: "c", Branch: c.BranchOf(root.Key),
		Needs: []string{"a", "b"}, Attempt: 1, Head: "joined-1"}
	mustTake(t, "the obsolete branch result", apply("old-join", joined))
	if got := tasksOf(t, pool, engine, root.Key)["c"]; got.JoinAttempt != 2 || got.JoinedHead != "" || !maps.Equal(got.JoinedInputs, wantInputs) {
		t.Fatalf("the obsolete preparation result replaced the restart's snapshot: %+v", got)
	}
	resumed := startsOfTask(t, pool, root.Key, claim.RoleTester, "c")
	if len(resumed) != 1 || resumed[0].FreshSession || startClaim(t, root.Key, resumed[0]) != agentClaim(t, root.Key, "tester") {
		t.Fatalf("C's tester was not resumed once in its own session: %+v", resumed)
	}
	if run := taskRoleRun(t, pool, engine, root.Key, "c", claim.RoleTester); run.Entry.Entry != failed.Entry+1 {
		t.Fatalf("C's restart entry = %d; want the entry after %d", run.Entry.Entry, failed.Entry)
	}
	deliverStart(t, pool, root.Key, "c", claim.RoleTester)
	var evidence []record.Attestation
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		evidence, err = records.Attestations(t.Context(), tx, root.Key, 1)
		return err
	})
	if b, ok := evidenceOf(evidence, "b", "c", 1); !ok || b.Verdict != "pass" || b.ReadHead != "joined-1" {
		t.Fatalf("B's original pass was erased by the re-entry: %+v", evidence)
	}
	passed := completedBy(t, root.Key, claim.RoleTester, "tester", "c", "pass")
	passed.Commit, passed.HandoffRecord = "joined-2", "fixed-test-report"
	passed.Entry = taskRoleRun(t, pool, engine, root.Key, "c", claim.RoleTester).Entry.Entry
	passed.AttestationRead = &intake.AttestationRead{Task: "c", Position: 1, Entry: passed.Entry, Attempt: c.JoinAttempt - 1,
		Head: passed.Commit, Inputs: wantInputs}
	if stale := completeRaw(t, pool, engine, "passed-c", passed); stale.Refusal == nil || stale.Refusal.Code != "ATTESTATION_STALE_READ" || !stale.Unspent {
		t.Fatalf("C's corrected test with an earlier attempt's ancestry read = %+v; want an unspent stale-read refusal", stale)
	}
	passed.AttestationRead.Attempt = c.JoinAttempt
	mustTake(t, "the corrected test", completeRaw(t, pool, engine, "passed-c", passed))
	if tasksOf(t, pool, engine, root.Key)["c"].Place != stepPlace(2) || len(startsOfTask(t, pool, root.Key, claim.RoleReviewer, "c")) != 1 {
		t.Fatal("the passing test did not start C's sequential reviewer")
	}
	deliverStart(t, pool, root.Key, "c", claim.RoleReviewer)
	if len(startsOfTask(t, pool, root.Key, claim.RoleMerger, "c")) != 0 {
		t.Fatal("merge started before the reviewer attested both inputs")
	}
	reviewed := completedBy(t, root.Key, claim.RoleReviewer, "reviewer", "c", "")
	reviewed.Commit, reviewed.HandoffRecord = "joined-2", "fixed-review-report"
	mustTake(t, "C's completed review", completeRaw(t, pool, engine, "reviewed-c", reviewed))
	onTask(t, pool, engine, root.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		row.Decision = &record.ReviewDecision{State: "approved", Head: "joined-2"}
		if err := records.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		ready, err := engine.approveAttestation(ctx, tx, s, row)
		if err != nil {
			return err
		}
		if !ready {
			t.Fatal("the reviewer could not attest its exact joined head")
		}
		return engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, nil, "")
	})
	for _, id := range []string{"a", "b", "c"} {
		proveTaskHead(t, pool, engine, root.Key, id)
	}
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
	assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
	if len(startsOfTask(t, pool, root.Key, claim.RoleMerger, "c")) != 1 {
		t.Fatal("the fully attested sink did not start its merger")
	}
}

func TestCompletedNamedReviewerDecidesOnlyItsOwnTaskAndEntry(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "runner", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-runner", "reviewer-5"},
			doesNotMerge: true, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "difftests", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-diff", "reviewer-2"},
			doesNotMerge: true, state: record.TaskRunning, place: stepPlace(2)})
	const task, report = "runner", "runner-reviewed"
	pr := f.pulls[task]
	pr.HeadSHA = headOne
	seedPR(t, f.pool, pr)
	prior := seedRunAt(t, f.pool, f.issue.Key, f.issue.Generation, record.StepPlace{Task: task, Kind: record.PlaceStep, Place: 2},
		agentClaim(t, f.issue.Key, "reviewer-5"), record.RunEntry{Entry: 6, Task: "the earlier review"}, stepClock.Add(-4*time.Minute), false)
	f.completionHead = headOne
	deliverStart(t, f.pool, f.issue.Key, task, claim.RoleImplementer)
	mustTake(t, "the implementation at the reviewed head", f.complete(task, claim.RoleImplementer, "impl-runner", "", "runner-implemented"))
	deliverStart(t, f.pool, f.issue.Key, task, claim.RoleReviewer)
	mustTake(t, "the reviewer's report", f.complete(task, claim.RoleReviewer, "reviewer-5", "", report))
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, task, claim.RoleReviewer)
	if run.Entry.Entry <= prior.Entry.Entry {
		t.Fatalf("runner's accepted handoff is on entry %d, want one after the earlier entry %d", run.Entry.Entry, prior.Entry.Entry)
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		_, _, err := f.engine.store.EndRun(t.Context(), tx, run.Ref, headOne)
		return err
	})
	if ended := taskRoleRun(t, f.pool, f.engine, f.issue.Key, task, claim.RoleReviewer); ended.Mark == record.RunOpen {
		t.Fatalf("runner still has an open reviewer run after its handoff and run end: %+v", ended)
	}
	apply := applyFactsRaw(t, f.pool, f.engine)
	for _, tc := range []struct {
		name   string
		id     int64
		claim  claim.Token
		entry  int64
		number int
		head   string
		delay  time.Duration
	}{
		{"earlier entry at the same head", 1, run.Claim, prior.Entry.Entry, pr.Number, headOne, -3 * time.Minute},
		{"sibling reviewer", 2, agentClaim(t, f.issue.Key, "reviewer-2"), run.Entry.Entry, pr.Number, headOne, time.Second},
		{"wrong entry within clock skew", 3, run.Claim, run.Entry.Entry + 1, pr.Number, headOne, 2 * time.Second},
		{"sibling pull request receipt", 4, run.Claim, run.Entry.Entry, f.pulls["difftests"].Number, headOne, 3 * time.Second},
		{"old head", 5, run.Claim, run.Entry.Entry, pr.Number, headTwo, 4 * time.Second},
		{"the exact completed entry", 6, run.Claim, run.Entry.Entry, pr.Number, headOne, 5 * time.Second},
	} {
		at := run.StartedAt.Add(tc.delay)
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			return f.engine.store.PutSubmittedReview(t.Context(), tx, record.SubmittedReview{
				Request: fmt.Sprintf("%064x", tc.id), Issue: f.issue.Key,
				Repo: pr.Repo, Number: tc.number, Head: tc.head, Event: record.ReviewApprove,
				Claim: tc.claim, Session: "review-session", Entry: tc.entry, ReviewID: tc.id, SubmittedAt: at, RecordedAt: at,
			})
		})
		fact := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: tc.id, State: "approved",
			Author: testReviewApp, CommitID: headOne, HeadSHA: headOne, SubmittedAt: at}
		mustTake(t, tc.name, apply(tc.name, fact))
		row := taskRoleRow(t, f.pool, f.engine, f.issue.Key, task, claim.RoleReviewer)
		if tc.id != 6 {
			if row.Decision != nil && row.Decision.State == "approved" {
				t.Fatalf("%s installed an approval: %+v", tc.name, row.Decision)
			}
			assertTask(t, tasksOf(t, f.pool, f.engine, f.issue.Key), task, record.TaskRunning, stepPlace(2))
			continue
		}
		if row.Decision == nil || row.Decision.ReviewID != tc.id || row.Decision.Head != headOne || row.HandoffRecord != report {
			t.Fatalf("the exact receipt did not decide the completed review: %+v", row)
		}
		if result := apply(tc.name, fact); !result.Duplicate {
			t.Fatalf("replaying the receipt returned %+v, want a duplicate", result)
		}
	}
	if row := taskRoleRow(t, f.pool, f.engine, f.issue.Key, "difftests", claim.RoleReviewer); row.Decision != nil {
		t.Fatalf("runner's approval reached the sibling's reviewer: %+v", row.Decision)
	}
}

func TestTwoReviewedComponentsReleaseTheirSoleJoinedDelivery(t *testing.T) {
	t.Parallel()
	t.Run("missing_runner", func(t *testing.T) {
		reviewedComponentsReleaseDaily(t, false)
	})
	t.Run("sole_protected_delivery", func(t *testing.T) {
		reviewedComponentsReleaseDaily(t, true)
	})
}

func reviewedComponentsReleaseDaily(t *testing.T, deliver bool) {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "difftests", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-diff", "reviewer-2"},
			doesNotMerge: true, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "runner", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-runner", "reviewer-5"},
			doesNotMerge: true, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "daily", steps: []string{"implementer", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"impl-daily", "reviewer-daily", "owner"},
			merges: true, needs: []string{"difftests", "runner"}, state: record.TaskWaiting})
	dailyPull := f.pulls["daily"]
	if deliver {
		dailyPull.HeadSHA, dailyPull.Base = headThree, f.issue.DefaultBranch
		f.pulls["daily"] = dailyPull
		seedPR(t, f.pool, dailyPull)
	}
	apply := applyFactsRaw(t, f.pool, f.engine)
	readState := func(task, key string, requests int, checks record.HeadChecks, at time.Time) {
		t.Helper()
		pr := f.pulls[task]
		mustTake(t, key, apply(key, intake.PullRequestMergeability{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA,
			MergeState: record.MergeStateBlocked, Mergeable: record.MergeabilityMergeable, ReviewsRequested: &requests, HeadChecks: checks, ReadAt: at}))
	}
	approve := func(task string) {
		t.Helper()
		pr := f.pulls[task]
		mustTake(t, "approval of "+task, apply("approve-"+task, intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
			State: "approved", Author: "maintainer", AuthorCanWrite: true, CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA}))
	}
	for _, component := range []struct {
		task           string
		implementer    claim.Agent
		reviewer       claim.Agent
		approvalBefore bool
	}{{"difftests", "impl-diff", "reviewer-2", true}, {"runner", "impl-runner", "reviewer-5", false}} {
		task := component.task
		deliverStart(t, f.pool, f.issue.Key, task, claim.RoleImplementer)
		mustTake(t, "implementation of "+task, f.complete(task, claim.RoleImplementer, component.implementer, "", "implemented-"+task))
		deliverStart(t, f.pool, f.issue.Key, task, claim.RoleReviewer)
		readState(task, "blocked-"+task, 4, record.HeadChecksConcluded, stepClock)
		if component.approvalBefore {
			approve(task)
		}
		assertTask(t, tasksOf(t, f.pool, f.engine, f.issue.Key), task, record.TaskRunning, stepPlace(2))
		mustTake(t, "handoff of "+task, f.complete(task, claim.RoleReviewer, component.reviewer, "", "reviewed-"+task))
		if !component.approvalBefore {
			assertTask(t, tasksOf(t, f.pool, f.engine, f.issue.Key), task, record.TaskRunning, stepPlace(2))
			approve(task)
		}
		read, queued := f.queuedRead(task)
		if !queued {
			t.Errorf("%s's exact review with pending merge requests queued no task head read", task)
			continue
		}
		head := f.pulls[task].HeadSHA
		f.answerRead(read, head, nil, map[string]string{"head:" + task: head})
		if task == "difftests" && len(taskStarts(t, f.pool, f.issue.Key, "daily")) != 0 {
			t.Fatal("daily started with only one component reviewed")
		}
	}
	daily := tasksOf(t, f.pool, f.engine, f.issue.Key)["daily"]
	wantInputs := map[string]string{"difftests": "head-difftests", "runner": "head-runner"}
	if daily.State != record.TaskRunning || daily.Place != stepPlace(1) || !maps.Equal(daily.JoinedInputs, wantInputs) {
		t.Fatalf("daily did not start with both reviewed component heads: %+v", daily)
	}
	readState("runner", "read-runner-again", 4, record.HeadChecksConcluded, stepClock.Add(time.Minute))
	if starts := taskStarts(t, f.pool, f.issue.Key, "daily"); len(starts) != 1 || starts[0].Role != claim.RoleImplementer {
		t.Fatalf("the component reviews and an additional read queued %+v for daily, want one implementation start", starts)
	}
	deliverStart(t, f.pool, f.issue.Key, "daily", claim.RoleImplementer)
	implemented := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-daily", "daily", "")
	implemented.Commit, implemented.HandoffRecord = dailyPull.HeadSHA, "daily-implemented"
	implemented.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "daily", claim.RoleImplementer).Entry.Entry
	implemented.AttestationRead = &intake.AttestationRead{Task: "daily", Position: 1, Entry: implemented.Entry,
		Attempt: daily.JoinAttempt, Head: implemented.Commit, Inputs: wantInputs}
	mustTake(t, "daily's implementation", completeRaw(t, f.pool, f.engine, "daily-implemented", implemented))
	deliverStart(t, f.pool, f.issue.Key, "daily", claim.RoleReviewer)
	readState("daily", "daily-checks-running", 4, record.HeadChecksRunning, stepClock)
	approve("daily")
	f.completionHead = dailyPull.HeadSHA
	mustTake(t, "daily's review", f.complete("daily", claim.RoleReviewer, "reviewer-daily", "", "daily-reviewed"))
	assertTask(t, tasksOf(t, f.pool, f.engine, f.issue.Key), "daily", record.TaskRunning, stepPlace(2))
	readState("daily", "daily-checks-concluded", 4, record.HeadChecksConcluded, stepClock.Add(time.Minute))
	assertTask(t, tasksOf(t, f.pool, f.engine, f.issue.Key), "daily", record.TaskRunning, stepPlace(2))
	readState("daily", "daily-requests-fulfilled", 0, record.HeadChecksConcluded, stepClock.Add(2*time.Minute))
	assertTask(t, tasksOf(t, f.pool, f.engine, f.issue.Key), "daily", record.TaskRunning, stepPlace(3))
	if starts := superviseRowsOf(t, f.pool, f.issue.Key, "start"); slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool {
		return start.Role == claim.RoleMerger
	}) {
		t.Fatalf("a merger started before the sole merging task received owner approval: %+v", starts)
	}
	signOff := rootsSignOff(t, f.pool, f.engine, f.issue.Key)
	signOff.Task = "daily"
	mustTake(t, "owner approval of the joined task", apply("sign-off-daily", signOff))
	read, queued := f.queuedRead("daily")
	if !queued || len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "daily")) != 0 {
		t.Fatal("daily did not wait for the head read at its merge gate")
	}
	sources := map[string]string{
		"difftests": "head-difftests", "runner": "head-runner",
		"attestation:difftests:difftests:2": "head-difftests",
		"attestation:runner:runner:2":       "head-runner",
	}
	if deliver {
		found := maps.Clone(sources)
		found[record.HeadReadKey("daily")] = dailyPull.HeadSHA
		f.answerRead(read, dailyPull.HeadSHA, sources, found)
		assertDailyProtectedDelivery(t, f, dailyPull, apply)
		return
	}
	f.answerRead(read, "head-daily", sources, map[string]string{
		"head:daily": "head-daily", "difftests": "head-difftests",
		"attestation:difftests:difftests:2": "head-difftests",
	})
	assertTask(t, tasksOf(t, f.pool, f.engine, f.issue.Key), "daily", record.TaskRunning, stepPlace(1))
	if starts := superviseRowsOf(t, f.pool, f.issue.Key, "start"); slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool {
		return start.Role == claim.RoleMerger
	}) {
		t.Fatalf("a merger started although daily's head lacks runner's approved revision: %+v", starts)
	}
}

func assertDailyProtectedDelivery(t *testing.T, f *attestationFixture, dailyPull record.PullRequest, apply func(string, intake.Fact) intake.Result) {
	t.Helper()
	key := f.issue.Key
	mergePlace := record.TaskPlace{Kind: record.PlaceMerge}
	assertTask(t, tasksOf(t, f.pool, f.engine, key), "daily", record.TaskRunning, mergePlace)
	starts := slices.DeleteFunc(superviseRowsOf(t, f.pool, key, "start"), func(start record.SuperviseRequest) bool {
		return start.Role != claim.RoleMerger
	})
	if len(starts) != 1 || starts[0].PlanTask != "daily" {
		t.Fatalf("merger starts = %+v, want one for daily alone", starts)
	}
	run := taskRoleRun(t, f.pool, f.engine, key, "daily", claim.RoleMerger)
	if run.PullRequest == nil || !run.PullRequest.Names(dailyPull.Repo, dailyPull.Number) || run.StartCommit != dailyPull.HeadSHA {
		t.Fatalf("daily's merge run holds pull request %+v at %s, want %s#%d at %s",
			run.PullRequest, run.StartCommit, dailyPull.Repo, dailyPull.Number, dailyPull.HeadSHA)
	}
	merge := intake.PullRequestMerged{Repo: dailyPull.Repo, Number: dailyPull.Number, HeadSHA: dailyPull.HeadSHA,
		Base: f.issue.DefaultBranch, MergeSHA: headTwo, MergedAt: stepClock.Add(3 * time.Minute)}
	mustTake(t, "daily's protected merge", apply("daily-merged", merge))

	issue := issueOf(t, f.pool, f.engine, key)
	if want := (recordMerge{merge.Number, merge.HeadSHA, merge.MergeSHA, merge.Base, merge.Repo}); recordMergeOf(issue) != want || !issue.Merge.HeadConfirmed {
		t.Fatalf("the issue recorded merge %+v, want daily's confirmed merge %+v", issue.Merge, want)
	}
	pulls := pullRequestsOf(t, f.pool, key)
	if pr := pulls[merge.Number]; pr.Task != "daily" || !pr.MergedAsOwn || !pr.MergedIntoDefaultBranch(issue, f.engine.sameRepository) {
		t.Fatalf("daily's pull request after the merge = %+v, want its own protected-branch delivery", pr)
	}
	var stored *record.StoredPlan
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		var err error
		stored, err = f.engine.store.Plan(t.Context(), tx, key, f.issue.Generation)
		return err
	})
	if stored == nil {
		t.Fatal("the issue lost its task plan during the merge")
	}
	var delivered []string
	for _, task := range stored.Tasks {
		if stored.TaskDelivered(task) {
			delivered = append(delivered, task.Task)
		}
	}
	if !slices.Equal(stored.MergingTasks(), []string{"daily"}) || !slices.Equal(delivered, []string{"daily"}) {
		t.Fatalf("merging tasks = %v, delivered tasks = %v; want daily alone in both", stored.MergingTasks(), delivered)
	}
	for _, id := range []string{"difftests", "runner"} {
		pr := pulls[f.pulls[id].Number]
		if task, found := stored.TaskOf(id); !found || task.State != record.TaskDone || task.Place != stepPlace(2) ||
			pr.State != record.PullRequestOpen || pr.HeadSHA != f.pulls[id].HeadSHA || pr.MergeSHA != "" {
			t.Fatalf("%s after daily merged = %+v with pull request %+v, want its review finished and its pull request still open", id, task, pr)
		}
	}
	if task, ok := stored.VerifyingTask(); issue.Phase != phase.Verifying || !ok || task != "daily" {
		t.Fatalf("the issue stands in %s with verifying task %q, want verifying over daily", issue.Phase, task)
	}
	const verification = "joined-delivery-verification"
	answer := answerOf(key, nil, noResult(verification, merge.MergeSHA))
	mustTake(t, "the read of daily's outstanding verification", apply("daily-verification", intake.CloseChecksRead{
		Issue: key, Generation: f.issue.Generation, ReadAt: merge.MergedAt.Add(time.Second), Answer: &answer,
	}))
	issue = issueOf(t, f.pool, f.engine, key)
	wait, err := storedWaitOf(issue)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Phase != phase.Verifying || wait.Closed != nil || len(wait.Checks) != 1 ||
		wait.Checks[0].ID != verification || wait.Checks[0].Reason != dispatch.PassStandsReasonNoResult {
		t.Fatalf("after checking daily's protected merge the issue stands in %s with wait %+v, want it held by %s", issue.Phase, wait, verification)
	}
}

func TestStoredComponentApprovalResumesOnASameHeadMergeStateRead(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "difftests", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-diff", "reviewer-2"},
			doesNotMerge: true, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "daily", steps: []string{"implementer"}, agents: []claim.Agent{"impl-daily"},
			merges: true, needs: []string{"difftests"}, state: record.TaskWaiting})
	const task = "difftests"
	pr := f.pulls[task]
	requests := 4
	read := intake.PullRequestMergeability{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA,
		MergeState: record.MergeStateBlocked, Mergeable: record.MergeabilityMergeable,
		ReviewsRequested: &requests, HeadChecks: record.HeadChecksConcluded, ReadAt: stepClock}
	deliverStart(t, f.pool, f.issue.Key, task, claim.RoleImplementer)
	mustTake(t, "the implementation", f.complete(task, claim.RoleImplementer, "impl-diff", "", "difftests-implemented"))
	deliverStart(t, f.pool, f.issue.Key, task, claim.RoleReviewer)
	mustTake(t, "the original merge-state read", applyFactsRaw(t, f.pool, f.engine)("original-read", read))
	mustTake(t, "the original review handoff", f.complete(task, claim.RoleReviewer, "reviewer-2", "", "difftests-reviewed"))
	row := taskRoleRow(t, f.pool, f.engine, f.issue.Key, task, claim.RoleReviewer)
	row.Decision = &record.ReviewDecision{State: "approved", Head: pr.HeadSHA, ReviewID: 37,
		PullRequest: &record.StepPullRequest{Repo: pr.Repo, Number: pr.Number}}
	seedPhase(t, f.pool, row)
	assertTask(t, tasksOf(t, f.pool, f.engine, f.issue.Key), task, record.TaskRunning, stepPlace(2))

	f.engine = returnEngine()
	apply := applyFactsRaw(t, f.pool, f.engine)
	saved := pullRequestsOf(t, f.pool, f.issue.Key)[pr.Number]
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		owed, err := f.engine.MergeStateReadOwed(ctx, tx, saved)
		if err == nil && !owed {
			t.Error("the restarted workflow owes no read for the stored exact-head approval")
		}
		return err
	})
	read.ReadAt = stepClock.Add(time.Minute)
	mustTake(t, "the new same-head read", apply("new-read", read))
	attestation, queued := f.queuedRead(task)
	if !queued {
		t.Fatal("the stored approval and same-head refresh did not advance the component to its head read")
	}
	f.answerRead(attestation, pr.HeadSHA, nil, map[string]string{"head:" + task: pr.HeadSHA})
	read.ReadAt = read.ReadAt.Add(time.Minute)
	mustTake(t, "another same-head read", apply("another-read", read))
	assertTask(t, tasksOf(t, f.pool, f.engine, f.issue.Key), task, record.TaskDone, stepPlace(2))
	if starts := taskStarts(t, f.pool, f.issue.Key, "daily"); len(starts) != 1 || starts[0].Role != claim.RoleImplementer {
		t.Fatalf("the refreshed approval and the repeated read queued %+v for daily, want one implementation start", starts)
	}
}

func TestJoinedReviewUsesItsOwnRunAfterAnEarlierReviewStep(t *testing.T) {
	t.Parallel()
	steps := []record.PlanStep{
		{Task: "c", Position: 1, Role: "reviewer", Type: plan.TypeReview},
		{Task: "c", Position: 2, Role: "tester", Type: plan.TypeTesting},
		{Task: "c", Position: 3, Role: "reviewer", Type: plan.TypeReview, Together: true},
	}
	w := Walk{Stored: true, Task: "c", State: record.TaskRunning, Place: stepPlace(2), Steps: steps,
		Line: record.Line(steps, false)}
	place, ok := w.runPlace(claim.RoleReviewer)
	if !ok || place.Place != 3 || place.Task != "c" {
		t.Fatalf("joined review run = %+v, %t; want c step 3", place, ok)
	}
	rows := []record.PhaseRow{
		{Role: claim.RoleReviewer, StepTask: "c", StepPlace: 1, HandoffRecord: "old"},
		{Role: claim.RoleReviewer, StepTask: "c", StepPlace: 3, HandoffRecord: "joined"},
	}
	row, position, _ := roleRowIn(rows, w, claim.RoleReviewer)
	if position != 3 || row.HandoffRecord != "joined" {
		t.Fatalf("joined review row = %+v at %d, want step 3", row, position)
	}
}
func TestEveryAttesterAndEveryCoReadInputMustPassBeforeDone(t *testing.T) {
	t.Parallel()
	stored := &record.StoredPlan{TaskAttestations: true, Tasks: []record.PlanTask{
		{Task: "a", State: record.TaskPassed, PassedHead: "a"},
		{Task: "b", State: record.TaskPassed, PassedHead: "b"},
		{Task: "c", Needs: []string{"a", "b"}},
		{Task: "d", Needs: []string{"a"}},
	}, Steps: map[string][]record.PlanStep{
		"a": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"b": {{Position: 1, Role: "implementer", Type: "implementation"}},
		"c": {{Position: 1, Role: "tester", Type: "testing"}, {Position: 2, Role: "reviewer", Type: "review"}},
		"d": {{Position: 1, Role: "reviewer", Type: "review"}},
	}}
	var evidence []record.Attestation
	for _, id := range []string{"a", "b"} {
		for _, position := range []int{1, 2} {
			evidence = append(evidence, record.Attestation{Task: id, Attester: "c", Position: position, SourceHead: id, ReadHead: "joined-c", Verdict: "pass"})
		}
	}
	if taskAttested(stored, "b", evidence, nil) {
		t.Fatal("B became final while D could still return A and require C to re-read both inputs")
	}
	evidence = append(evidence, record.Attestation{Task: "a", Attester: "d", Position: 1, SourceHead: "a", ReadHead: "joined-d", Verdict: "pass"})
	if !taskAttested(stored, "a", evidence, nil) || !taskAttested(stored, "b", evidence, nil) {
		t.Fatal("complete per-step coverage did not satisfy attestation")
	}
	for missing := range evidence {
		without := append([]record.Attestation{}, evidence[:missing]...)
		without = append(without, evidence[missing+1:]...)
		if taskAttested(stored, "b", without, nil) {
			t.Fatalf("omitting required evidence %+v still released B", evidence[missing])
		}
	}
	stored.Tasks[0].PassedHead = "fixed-a"
	if taskAttested(stored, "a", evidence, nil) || taskAttested(stored, "b", evidence, nil) {
		t.Fatal("an old-head pass attested a later implementation commit")
	}
}

func taskRoleRow(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, role claim.Role) record.PhaseRow {
	t.Helper()
	var row record.PhaseRow
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		var err error
		row, err = engine.phaseRowOn(ctx, tx, s.issue, s.walk, role)
		return err
	})
	return row
}

func taskRoleRun(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, role claim.Role) record.Run {
	t.Helper()
	var run record.Run
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		var err error
		run, err = engine.entryRunOn(ctx, tx, s.issue, s.walk, role)
		return err
	})
	return run
}

func proveTaskHead(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, id string) {
	t.Helper()
	var fact intake.TaskJoined
	onTask(t, pool, engine, key, id, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		task, _ := s.plan.TaskOf(id)
		inputs, ready := s.plan.JoinInputs(id)
		if !ready {
			t.Fatalf("task %s has no ready input snapshot", id)
		}
		evidence, err := engine.store.Attestations(ctx, tx, key, s.issue.Generation)
		if err != nil {
			return err
		}
		maps.Copy(inputs, s.plan.NeededAttestationHeads(id, evidence))
		run, err := engine.entryRunOn(ctx, tx, s.issue, s.walk, record.StepRoleAt(s.walk.Steps, task.Place))
		if err != nil {
			return err
		}
		fact = intake.TaskJoined{Issue: key, Generation: s.issue.Generation, Task: id, Branch: task.BranchOf(key),
			Needs: task.Needs, Attempt: task.JoinAttempt, Head: task.JoinedHead, Inputs: maps.Clone(inputs), SourceHeads: inputs,
			ReadAttestations: true, AttestationPosition: task.Place.Position, AttestationEntry: run.Entry.Entry}
		fact.Inputs["head:"+id] = task.JoinedHead
		return nil
	})
	mustTake(t, "verified final head of "+id, applyFactsRaw(t, pool, engine)("verified-head-"+id, fact))
}

type attestationFixture struct {
	t              *testing.T
	pool           *pgxpool.Pool
	engine         *Engine
	issue          record.Issue
	pulls          map[string]record.PullRequest
	completionHead string
}

func newAttestationFixture(t *testing.T, tasks ...planTask) *attestationFixture {
	t.Helper()
	f := &attestationFixture{t: t, pool: attestationPool(t), engine: returnEngine(), pulls: map[string]record.PullRequest{}}
	f.issue = stepRoot(t, f.pool, phase.Testing)
	seedTasks(t, f.pool, f.issue.Key, 1, tasks...)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
	})
	ids := make([]string, len(tasks))
	for i, task := range tasks {
		ids[i] = task.id
	}
	seedTaskPRs(t, f.pool, f.issue.Key, ids...)
	pulls := pullRequestsOf(t, f.pool, f.issue.Key)
	for i, id := range ids {
		f.pulls[id] = pulls[44+i]
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.MarkRunStarted(ctx, tx, f.issue.Key, 1, f.issue.Key, stepClock, true); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		for _, task := range tasks {
			inputs, _ := stored.JoinInputs(task.id)
			if err := records.SetJoinedHeads(ctx, tx, f.issue.Key, 1, task.id, "head-"+task.id, inputs); err != nil {
				return err
			}
			if task.state == record.TaskPassed {
				for _, step := range stored.Steps[task.id] {
					if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.Role(step.Role),
						StepTask: task.id, StepPlace: step.Position,
						HandoffCommit: "head-" + task.id, HandoffRecord: "original-" + task.id + "-" + step.Role,
						HandoffVersion: 1, CompletedAt: stepClock}); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	for _, task := range tasks {
		if task.state != record.TaskPassed {
			continue
		}
		for i, word := range task.steps {
			role, _, _ := strings.Cut(word, ":")
			seedRunAt(t, f.pool, f.issue.Key, 1, record.StepPlace{Task: task.id, Kind: record.PlaceStep, Place: i + 1},
				agentClaim(t, f.issue.Key, task.agents[i]), record.RunEntry{Entry: 1, Task: "the completed own " + role + " step"}, stepClock, false)
		}
	}
	assertAttestationRun(t, f.pool, f.issue.Key, 1)
	for _, task := range tasks {
		if task.state == record.TaskRunning {
			onTask(t, f.pool, f.engine, f.issue.Key, task.id, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				return f.engine.start(ctx, tx, s, s.walk.endingRole(s.workPhase()), record.WaitedStart{}, taskPull{})
			})
		}
	}
	return f
}

const mergedFailureHead = "0123456789abcdef0123456789abcdef01234567"

func (f *attestationFixture) useMergedFailureHead() {
	f.t.Helper()
	f.completionHead = mergedFailureHead
	pr := f.pulls["c"]
	pr.HeadSHA = mergedFailureHead
	f.pulls["c"] = pr
	seedPR(f.t, f.pool, pr)
	seedRecord(f.t, f.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		stored, err := records.Plan(f.t.Context(), tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		inputs, _ := stored.JoinInputs("c")
		return records.SetJoinedHeads(f.t.Context(), tx, f.issue.Key, 1, "c", mergedFailureHead, inputs)
	})
}

func assertAttestationRun(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	var run *record.RunRetro
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		run, err = record.NewStore().RunRetro(t.Context(), tx, key, generation)
		return err
	})
	if run == nil || !run.TaskAttestations {
		t.Fatalf("run %d of %s is a legacy-mode run (%+v), want one that selects task attestation", generation, key, run)
	}
}

func (f *attestationFixture) complete(id string, role claim.Role, agent claim.Agent, verdict, report string, failed ...string) intake.Result {
	f.t.Helper()
	fact := completedBy(f.t, f.issue.Key, role, agent, id, verdict)
	if f.completionHead != "" {
		fact.Commit = f.completionHead
	}
	fact.HandoffRecord, fact.FailedTasks = report, failed
	fact.Entry = taskRoleRun(f.t, f.pool, f.engine, f.issue.Key, id, role).Entry.Entry
	key := report
	if len(failed) > 0 {
		ordered := slices.Clone(failed)
		slices.Sort(ordered)
		key += ":failed:" + strings.Join(ordered, ",")
	}
	return completeRaw(f.t, f.pool, f.engine, key, fact)
}

func attestationMessages(t *testing.T, pool *pgxpool.Pool, issue string) []record.CapPrompt {
	t.Helper()
	var messages []record.CapPrompt
	for _, row := range issueOutboxOf(t, pool, issue, string(record.OutboxKindCapPrompt)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindCapPrompt, Issue: issue, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, payload.(record.CapPrompt))
	}
	return messages
}

type mergedDefect struct {
	kind record.DefectKind
	role claim.Role
	head string
	text string
}

func wantDefects(t *testing.T, pool *pgxpool.Pool, key string, want ...mergedDefect) {
	t.Helper()
	var stored []record.Defect
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		stored, err = record.NewStore().Defects(t.Context(), tx, key)
		return err
	})
	got := make([]mergedDefect, 0, len(stored))
	for _, d := range stored {
		if d.Generation != 1 || !d.Open() {
			t.Errorf("defect %d of %s is of generation %d, open %t; want generation 1, open", d.ID, key, d.Generation, d.Open())
		}
		got = append(got, mergedDefect{kind: d.Kind, role: d.Role, head: d.Head, text: d.Text})
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the defects of %s are %+v, want %+v", key, got, want)
	}
	notices := noticesOf(t, pool, key, "defect-reported")
	if len(notices) != len(want) {
		t.Fatalf("the defect-reported notices of %s are %+v, want one for each of %d defects", key, notices, len(want))
	}
	for i, notice := range notices {
		if notice.Role != claim.RoleArchitect || !strings.Contains(notice.Reason, want[i].text) {
			t.Errorf("defect-reported notice %d of %s is %+v, want one to the architect naming %q", i, key, notice, want[i].text)
		}
	}
}

func deliverStart(t *testing.T, pool *pgxpool.Pool, key, task string, role claim.Role) record.SuperviseRequest {
	t.Helper()
	var delivered []record.SuperviseRequest
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindSupervise)) {
		start := decodeSupervise(t, row)
		if start.Op != "start" || start.PlanTask != task || start.Role != role {
			continue
		}
		if _, err := pool.Exec(t.Context(), `delete from outbox where id = $1`, row.id); err != nil {
			t.Fatalf("deliver the start of task %s's %s: %v", task, role, err)
		}
		delivered = append(delivered, start)
	}
	if len(delivered) != 1 {
		t.Fatalf("task %s's %s had %d queued starts to take, want one: %+v", task, role, len(delivered), delivered)
	}
	return delivered[0]
}

func taskStarts(t *testing.T, pool *pgxpool.Pool, key, task string) []record.SuperviseRequest {
	t.Helper()
	return slices.DeleteFunc(superviseRowsOf(t, pool, key, "start"), func(start record.SuperviseRequest) bool { return start.PlanTask != task })
}

func TestAnImplementingDependentContinuesItsOwnStepsDuringAnInputRepair(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-d", "test-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"c", "d"}, state: record.TaskWaiting})
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
	deliverStart(t, f.pool, f.issue.Key, "d", claim.RoleImplementer)
	before := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	mustTake(t, "C failing A", f.complete("c", claim.RoleTester, "test-c", "fail", "failed-a", "a"))
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	after := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	if d.State != record.TaskRunning || d.Place != stepPlace(1) || d.Counts.Pass != 0 || after.Ref != before.Ref || after.Entry != before.Entry ||
		len(taskStarts(t, f.pool, f.issue.Key, "d")) != 0 {
		t.Fatal("the failure message restarted D or changed its active entry")
	}
	messages := attestationMessages(t, f.pool, f.issue.Key)
	if len(messages) != 1 || messages[0].Claim != agentClaim(t, f.issue.Key, "impl-d") ||
		!strings.Contains(messages[0].Body, "head-a") || !strings.Contains(messages[0].Body, "head-c") {
		t.Fatalf("D did not receive the exact failed input/read heads: %+v", messages)
	}
	mustTake(t, "D completing its own implementation during A's repair", f.complete("d", claim.RoleImplementer, "impl-d", "", "d-implemented"))
	if starts := taskStarts(t, f.pool, f.issue.Key, "d"); len(starts) != 1 || starts[0].Role != claim.RoleTester ||
		starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "test-d") {
		t.Fatalf("D's own implementation did not start only its own next step: %+v", starts)
	}
	deliverStart(t, f.pool, f.issue.Key, "d", claim.RoleTester)
	mustTake(t, "D testing its own work during A's repair", f.complete("d", claim.RoleTester, "test-d", "pass", "d-tested"))
	d = tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskPassed || d.Counts.Pass != 0 || d.JoinedHead != "head-d" ||
		len(taskStarts(t, f.pool, f.issue.Key, "d")) != 0 {
		t.Fatalf("D's own work was blocked or restarted during A's repair: %+v", d)
	}
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	fixed := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
	fixed.Commit, fixed.HandoffRecord = "fixed-a", "a-repaired"
	fixed.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
	pr := f.pulls["a"]
	pr.HeadSHA = fixed.Commit
	seedPR(t, f.pool, pr)
	mustTake(t, "A's repaired implementation", completeRaw(t, f.pool, f.engine, "a-repaired", fixed))
	d = tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskPassed || d.Counts.Pass != 0 || len(taskStarts(t, f.pool, f.issue.Key, "d")) != 0 {
		t.Fatalf("A's pass automatically returned D: %+v", d)
	}
}

func TestReviewRejectionAndCompletionKeepTheReportInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"rejection", "completion"} {
		t.Run(first+" first", func(t *testing.T) {
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			pr := f.pulls["c"]
			rejection := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
				CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true,
				Body: "Full rejection body.\nKeep the second paragraph."}
			apply := applyFactsRaw(t, f.pool, f.engine)
			if first == "completion" {
				mustTake(t, "the report before the event", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report", "a"))
			}
			mustTake(t, "the rejection event", apply("rejection", rejection))
			if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].Counts.Pass != 1 || tasks["c"].StepWait != record.StepWaitAttestation {
				t.Fatalf("the rejection did not return A once and preserve C's wait: %+v", tasks)
			}
			start := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a")[0]
			if !strings.Contains(start.Task, rejection.Body) || !strings.Contains(start.Task, "head-c") {
				t.Fatalf("the return dropped the rejection body or its head: %s", start.Task)
			}
			if first == "rejection" {
				wrong := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-c", "c", "")
				wrong.Commit, wrong.HandoffRecord = "another-head", "wrong-report"
				if result := completeRaw(t, f.pool, f.engine, "wrong-late-report", wrong); result.Refusal == nil || taskRoleRow(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Completed() {
					t.Fatal("a report of another head changed the rejected review")
				}
				mustTake(t, "the first valid late report", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report"))
				messages := attestationMessages(t, f.pool, f.issue.Key)
				if len(messages) != 1 || messages[0].Claim != agentClaim(t, f.issue.Key, "impl-a") ||
					!strings.Contains(messages[0].Body, rejection.Body) || !strings.Contains(messages[0].Body, "review version 1") {
					t.Fatalf("the implementation lost the late handoff record or rejection: %+v", messages)
				}
			}
			row := taskRoleRow(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer)
			if row.HandoffRecord != "review-report" || row.HandoffVersion != 1 || row.HandoffCommit != "head-c" {
				t.Fatalf("the first valid report was not preserved: %+v", row)
			}
			writtenReport := false
			for _, write := range stepWrites(t, f.pool, f.issue.Key) {
				if write.Report != nil && *write.Report == "review-report" {
					writtenReport = true
				}
			}
			if !writtenReport {
				t.Fatal("the review's ended step lost its handoff report")
			}
			var failed []string
			if first == "completion" {
				failed = []string{"a"}
			}
			if result := f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report", failed...); !result.Duplicate {
				t.Fatalf("replay did not preserve the report's recorded outcome: %+v", result)
			}
			if tasksOf(t, f.pool, f.engine, f.issue.Key)["a"].Counts.Pass != 1 {
				t.Fatal("the late report or replay returned A twice")
			}
		})
	}
}

func TestAMultiInputReviewCompletedBeforeItsRejectionRequestsAndAcceptsClarification(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)})
	mustTake(t, "the undecided completed read", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report"))
	pr := f.pulls["c"]
	event := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested", CommitID: "head-c", HeadSHA: "head-c",
		Author: "maintainer", AuthorCanWrite: true, Body: "A failed. B passed."}
	mustTake(t, "the later multi-input rejection", applyFactsRaw(t, f.pool, f.engine)("rejected", event))
	messages := attestationMessages(t, f.pool, f.issue.Key)
	if len(messages) != 1 || messages[0].Claim != agentClaim(t, f.issue.Key, "rev-c") || !strings.Contains(messages[0].Body, "failed_tasks") {
		t.Fatalf("the reviewer received no actionable durable clarification: %+v", messages)
	}
	if tasks := tasksOf(t, f.pool, f.engine, f.issue.Key); tasks["a"].State != record.TaskPassed || tasks["b"].State != record.TaskPassed {
		t.Fatal("an ambiguous review guessed a failed input")
	}
	refused := f.complete("c", claim.RoleReviewer, "rev-c", "", "invalid-correction", "c")
	if refused.Refusal == nil || refused.Refusal.Code != "FAILED_TASK_INVALID" {
		t.Fatalf("an invalid correction was accepted: %+v", refused)
	}
	mustTake(t, "the structured correction reusing the report", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report", "a"))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if tasks["a"].Counts.Pass != 1 || tasks["a"].State != record.TaskRunning || tasks["b"].State != record.TaskPassed {
		t.Fatalf("the correction did not return only A once: %+v", tasks)
	}
}

func TestAnUnboundOpenChildHoldsNoAttestationReturnOrReread(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"return", "reread"} {
		t.Run(boundary, func(t *testing.T) {
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
			if boundary == "return" {
				mirrorChild(t, f.pool, cwChild, f.issue.Key, "todo", 1)
			}
			mustTake(t, "the failed attestation", f.complete("c", claim.RoleTester, "test-c", "fail", "failed-a", "a"))
			started, role, agent := "a", claim.RoleImplementer, claim.Agent("impl-a")
			if boundary == "reread" {
				mirrorChild(t, f.pool, cwChild, f.issue.Key, "todo", 1)
				deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
				pr := f.pulls["a"]
				pr.HeadSHA = "fixed-a"
				seedPR(t, f.pool, pr)
				fact := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
				fact.Commit, fact.HandoffRecord = "fixed-a", "fixed-a-report"
				fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
				mustTake(t, "the already-running fix", completeRaw(t, f.pool, f.engine, "fixed-a", fact))
				c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
				cPull := f.pulls["c"]
				cPull.HeadSHA = "rejoined-c"
				seedPR(t, f.pool, cPull)
				joined := intake.TaskJoined{Issue: f.issue.Key, Generation: 1, Task: "c", Branch: c.BranchOf(f.issue.Key), Needs: c.Needs,
					Attempt: c.JoinAttempt, Head: "rejoined-c", SourceHeads: map[string]string{"a": "fixed-a"}, Inputs: map[string]string{"a": "fixed-a"}}
				mustTake(t, "the join while the child is open", applyFactsRaw(t, f.pool, f.engine)("open-child-join", joined))
				started, role, agent = "c", claim.RoleTester, "test-c"
			}
			startedOnce := func(when string) {
				t.Helper()
				tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
				starts := startsOfTask(t, f.pool, f.issue.Key, role, started)
				if tasks[started].Counts.Pass != 1 || len(starts) != 1 || starts[0].FreshSession ||
					startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, agent) {
					t.Fatalf("%s, the %s of %s stands %+v with the starts %+v, want one start in its agent's own session",
						when, boundary, started, tasks[started], starts)
				}
			}
			onTask(t, f.pool, f.engine, f.issue.Key, started, func(_ context.Context, _ pgx.Tx, s TaskScope) error {
				if record.StartHeldByChildren(s.issue, s.plan, started, s.walk.placePhase()) {
					t.Fatalf("the %s of %s is held by the unbound open child: issue %+v", boundary, started, s.issue.ChildrenWait)
				}
				return nil
			})
			startedOnce("while the child is open")
			mirrorChild(t, f.pool, cwChild, f.issue.Key, "done", 2)
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := f.engine.store.Issue(ctx, tx, f.issue.Key)
				if err != nil {
					return err
				}
				return f.engine.ReturnFromChildren(ctx, tx, *issue)
			})
			startedOnce("after the child's close")
			if waiting := issueOf(t, f.pool, f.engine, f.issue.Key); waiting.ChildrenWait != nil {
				t.Fatalf("%s after the child's close holds the wait %+v, want none", f.issue.Key, waiting.ChildrenWait)
			}
		})
	}
}

func TestANonImplementingChainWaitsForItsResolvedImplementationInputs(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "e", record.StepWaitAttestation, &since)
	})
	f.engine = returnEngine()
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	e := tasksOf(t, f.pool, f.engine, f.issue.Key)["e"]
	if e.StepWait != record.StepWaitAttestation || e.JoinAttempt != 0 ||
		len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "e")) != 1 {
		t.Fatalf("E joined through passed C while the resolved A was still being fixed: %+v", e)
	}
}

func TestOwnerCanStopPassedWorkWithoutStoppingItsReusedAgent(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer:shared"}, agents: []claim.Agent{"shared"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer:shared"}, agents: []claim.Agent{"shared"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"a", "d"}, state: record.TaskWaiting})
	before := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	mustTake(t, "the owner's stop of passed A", applyFactsRaw(t, f.pool, f.engine)("stop-a", ownersStop(t, f.issue, "a")))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	after := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "d", claim.RoleImplementer)
	if tasks["a"].State != record.TaskStopped || tasks["a"].Place != stepPlace(1) ||
		tasks["d"].State != record.TaskRunning || before.Ref != after.Ref || before.Entry != after.Entry {
		t.Fatalf("the stop lost A's place or changed D's active shared agent: %+v", tasks)
	}
	if len(superviseRowsOf(t, f.pool, f.issue.Key, "step_stop")) != 0 {
		t.Fatal("stopping passed work stopped the agent now serving D")
	}
}

func TestPassedWorkKeepsTheRunningTasksTextOnlyPlanRule(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester:c"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)})
	apply := applyFactsRaw(t, f.pool, f.engine)
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts := len(superviseRowsOf(t, f.pool, f.issue.Key, "start"))
	mustTake(t, "a text-only version of passed work", apply("text-version", laterVersion(t, f.issue.Key, 1, 2,
		keyed(t, "a", "Describe the existing implementation more clearly.", []string{"implementer:a"}),
		keyed(t, "b", "Do b.", []string{"implementer:b"}),
		keyed(t, "c", "Do c.", []string{"tester:c"}, "a", "b"))))
	after := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if after.State != record.TaskPassed || after.Place != before.Place || after.PassedHead != before.PassedHead ||
		after.JoinedHead != before.JoinedHead || after.Counts.Pass != before.Counts.Pass ||
		len(superviseRowsOf(t, f.pool, f.issue.Key, "start")) != starts {
		t.Fatal("the text-only version changed passed work's lifecycle or evidence")
	}
	for _, mutation := range []struct {
		name  string
		tasks []plan.Task
	}{
		{"steps", []plan.Task{keyed(t, "a", after.BlockText, []string{"implementer:a", "reviewer:r"}), keyed(t, "b", "Do b.", []string{"implementer:b"}), keyed(t, "c", "Do c.", []string{"tester:c"}, "a", "b")}},
		{"deletion", []plan.Task{keyed(t, "b", "Do b.", []string{"implementer:b"}), keyed(t, "c", "Do c.", []string{"tester:c"}, "b")}},
	} {
		result := apply("changed-"+mutation.name, laterVersion(t, f.issue.Key, 1, 3, mutation.tasks...))
		if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" ||
			!slices.ContainsFunc(result.Refusal.Reasons, func(reason plan.Refusal) bool { return reason.Task == "a" }) {
			t.Fatalf("a version changing passed work's %s was accepted: %+v", mutation.name, result)
		}
		if tasksOf(t, f.pool, f.engine, f.issue.Key)["a"].State != record.TaskPassed {
			t.Fatal("the refused version changed passed work")
		}
	}
}

func TestStartedDependentsReceiveEachHeadOnceAcrossReplayAndRestart(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "f", steps: []string{"implementer"}, agents: []claim.Agent{"impl-f"}, needs: []string{"d"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"tester"}, agents: []claim.Agent{"test-z"}, needs: []string{"c", "f"}, state: record.TaskWaiting})
	mustTake(t, "the failed input", f.complete("c", claim.RoleTester, "test-c", "fail", "failed-a", "a"))
	if len(attestationMessages(t, f.pool, f.issue.Key)) != 2 {
		t.Fatal("the direct and transitive started dependents did not each receive the failed head")
	}
	pr := f.pulls["a"]
	pr.HeadSHA = "fixed-a"
	seedPR(t, f.pool, pr)
	fix := completedBy(t, f.issue.Key, claim.RoleImplementer, "impl-a", "a", "")
	fix.Commit, fix.HandoffRecord = "fixed-a", "a-fixed"
	mustTake(t, "the input's fix", completeRaw(t, f.pool, f.engine, "a-fixed", fix))
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.JoinAttempt == 0 || c.JoinedHead != "" || !maps.Equal(c.JoinedInputs, map[string]string{"a": "fixed-a"}) {
		t.Fatalf("C's restart = %+v, want a new attempt with the repaired input pinned and no proved head", c)
	}
	pr = f.pulls["c"]
	pr.HeadSHA = "corrected-c"
	seedPR(t, f.pool, pr)
	passed := completedBy(t, f.issue.Key, claim.RoleTester, "test-c", "c", "pass")
	passed.Commit, passed.HandoffRecord = "corrected-c", "c-passed"
	passed.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleTester).Entry.Entry
	if got := completeRaw(t, f.pool, f.engine, "c-passed", passed); got.Refusal == nil || got.Refusal.Code != "ATTESTATION_OLD_HEAD" || !got.Unspent {
		t.Fatalf("the corrected completion without ancestry proof = %+v; want an unspent ATTESTATION_OLD_HEAD refusal", got)
	}
	passed.AttestationRead = &intake.AttestationRead{Task: "c", Position: 1, Entry: passed.Entry, Attempt: c.JoinAttempt,
		Head: "corrected-c", Inputs: map[string]string{"a": "fixed-a"}}
	mustTake(t, "the first attestation of the corrected input", completeRaw(t, f.pool, f.engine, "c-passed", passed))
	messages := attestationMessages(t, f.pool, f.issue.Key)
	for _, agent := range []claim.Agent{"impl-d", "impl-f"} {
		claim := agentClaim(t, f.issue.Key, agent)
		failed, passed := 0, 0
		for _, message := range messages {
			if message.Claim != claim {
				continue
			}
			if strings.Contains(message.Body, "failed attestation at head head-c") {
				failed++
			}
			if strings.Contains(message.Body, "passed attestation at head corrected-c") {
				passed++
			}
		}
		if failed != 1 || passed != 1 {
			t.Fatalf("%s did not receive each exact input-head notification once: %+v", agent, messages)
		}
	}
	for _, id := range []string{"d", "f"} {
		task := tasksOf(t, f.pool, f.engine, f.issue.Key)[id]
		if task.State != record.TaskPassed || task.Counts.Pass != 0 || task.JoinedHead != "head-"+id {
			t.Fatalf("notification restarted passed dependent %s: %+v", id, task)
		}
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `delete from outbox where issue = $1 and kind = 'cap_prompt'`, f.issue.Key)
		return err
	})
	f.engine = returnEngine()
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if len(attestationMessages(t, f.pool, f.issue.Key)) != 0 {
		t.Fatal("restart recreated notifications whose durable delivery rows already finished")
	}
}

func TestAnAttestationWaitKeepsTheHeadOfItsLastOwnStepPass(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	pr.HeadSHA = "a-newer-unpassed-tip"
	seedPR(t, f.pool, pr)
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.JoinedHead != "head-d" || d.PassedHead != "head-d" || d.State == record.TaskDone ||
		len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "d")) != 0 {
		t.Fatalf("a gate recheck manufactured an own-step pass at the branch tip: %+v", d)
	}
}

func TestTheArchitectCanReturnAnAcceptanceWaitingForAttestation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		sibling   bool
		merged    bool
		otherTree bool
		want      string
	}{
		{name: "only the waiting task"},
		{name: "an open sibling run", sibling: true},
		{name: "already merged", merged: true, want: "BACKWARD_REFUSED"},
		{name: "architect outside the tree", otherTree: true, want: "ISSUE_OUTSIDE_TREE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := planTask{id: "d", steps: []string{"implementer", "tester", "reviewer", "acceptance:owner"},
				agents: []claim.Agent{"impl-d", "test-d", "review-d", "owner"}, state: record.TaskRunning, place: stepPlace(4)}
			tasks := []planTask{target}
			if tc.sibling {
				tasks[0].needs = []string{"a"}
				tasks = append(tasks, planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"},
					state: record.TaskRunning, place: stepPlace(1)})
			}
			f := newAttestationFixture(t, tasks...)
			key, generation := f.issue.Key, f.issue.Generation
			accepting := record.StepPlace{Task: "d", Kind: record.PlaceStep, Place: 4}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), f.engine.store
				run, found, err := records.LatestRun(ctx, tx, key, accepting)
				if err != nil {
					return err
				}
				if !found || run.Mark != record.RunOpen {
					t.Fatalf("fixture has no open acceptance to close: %+v", run)
				}
				if _, _, err := records.EndRun(ctx, tx, run.Ref, "head-d"); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, key, generation, "d", "head-d"); err != nil {
					return err
				}
				since := stepClock
				return records.SetStepWait(ctx, tx, key, generation, "d", record.StepWaitAttestation, &since)
			})
			const movedHead = "a-newer-unpassed-tip"
			pr := f.pulls["d"]
			pr.HeadSHA = movedHead
			if tc.merged {
				pr.State = record.PullRequestMerged
			}
			seedPR(t, f.pool, pr)
			before := tasksOf(t, f.pool, f.engine, key)
			openStep := func(task string) record.StepEntry {
				var entry record.StepEntry
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					var err error
					entry, err = f.engine.store.OpenStep(t.Context(), tx, key, generation, task)
					return err
				})
				return entry
			}
			entry, sibling := openStep("d"), openStep("a")
			if entry != (record.StepEntry{}) || tc.sibling && sibling.Place.Task != "a" {
				t.Fatalf("fixture open runs = target %+v, sibling %+v; want only the sibling run when present", entry, sibling)
			}
			var siblingStarts []record.SuperviseRequest
			if tc.sibling {
				siblingStarts = startsOfTask(t, f.pool, key, claim.RoleImplementer, "a")
			}
			tree := f.issue.Tree
			if tc.otherTree {
				tree = otherRoot(t, f.pool).Key
			}
			move := intake.BackwardMove{Issue: key, Task: "d", Requester: claim.RoleArchitect, To: phase.Testing,
				Reason: "Test the new pull request head.", By: claim.Token(treeRoleToken(t, tree, claim.RoleArchitect)),
				Generation: generation, Entry: entry}
			result := applyFactsRaw(t, f.pool, f.engine)("return-to-testing", move)
			starts := startsOfTask(t, f.pool, key, claim.RoleTester, "d")
			after := tasksOf(t, f.pool, f.engine, key)
			if tc.want != "" {
				if result.Refusal == nil || result.Refusal.Code != tc.want ||
					tc.merged && !strings.Contains(result.Refusal.Message, "its pull request has merged") {
					t.Fatalf("backward move = %+v, want %s for %s", result.Refusal, tc.want, tc.name)
				}
				if len(starts) != 0 || after["d"].Place != stepPlace(4) || after["d"].StepWait != record.StepWaitAttestation {
					t.Fatalf("refused move changed the waiting task: %+v, starts: %+v", after["d"], starts)
				}
				return
			}
			if result.Refusal != nil {
				t.Fatalf("backward move = %s: %s, want testing", result.Refusal.Code, result.Refusal.Message)
			}
			if d := after["d"]; d.Place != stepPlace(2) || d.StepWait != record.StepWaitNone || d.State != record.TaskRunning ||
				d.BranchOf(key) != before["d"].BranchOf(key) || d.PlanVersion != before["d"].PlanVersion {
				t.Fatalf("return left the task at %+v; want testing with no wait, same branch and plan", d)
			}
			run := taskRoleRun(t, f.pool, f.engine, key, "d", claim.RoleTester)
			if len(starts) != 1 || run.Mark != record.RunOpen || run.StartCommit != movedHead ||
				run.PullRequest == nil || !run.PullRequest.Names(pr.Repo, pr.Number) {
				t.Fatalf("tester starts = %d, run = %+v; want one open run on pull request %d at %s",
					len(starts), run, pr.Number, movedHead)
			}
			if len(startsOfTask(t, f.pool, key, claim.RoleMerger, "d")) != 0 {
				t.Fatal("the old evidence started a merger")
			}
			if tc.sibling && (openStep("a") != sibling || !reflect.DeepEqual(after["a"], before["a"]) ||
				!reflect.DeepEqual(startsOfTask(t, f.pool, key, claim.RoleImplementer, "a"), siblingStarts)) {
				t.Fatal("return changed the sibling's task, open run, or queued starts")
			}
		})
	}
}

func TestAPassedHeadCountsOnlyTheInputsItsOwnReadFound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		contains bool
	}{
		{name: "the head lacks the input"},
		{name: "the head contains the input", contains: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
			pr := f.pulls["c"]
			pr.State = record.PullRequestMerged
			seedPR(t, f.pool, pr)
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
			})
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if c.State != record.TaskPassed {
				t.Fatalf("C was finalized at its merged head on coverage no read of that head found: %+v", c)
			}
			read, queued := f.queuedRead("c")
			if !queued {
				t.Fatal("no ancestry read of C's merged head was queued")
			}
			found := map[string]string{"head:c": "head-c"}
			if tc.contains {
				found["a"] = "head-a"
			}
			f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, found)
			want := record.TaskPassed
			if tc.contains {
				want = record.TaskDone
			}
			kept := maps.Clone(found)
			kept[record.ReadInputsKey("c")] = record.ReadInputsDigest(map[string]string{"a": "head-a"})
			kept[record.ReadComparedKey("c")] = record.ReadComparedValue(map[string]string{"a": "head-a"})
			if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != want || !maps.Equal(c.JoinedInputs, kept) {
				t.Fatalf("C after its read = %+v, want state %s and the read's coverage %v", c, want, kept)
			}
		})
	}
}

func TestAPassFinishesNoTaskBeforeTheReadOfItsHead(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleImplementer)
	mustTake(t, "C's implementation", f.complete("c", claim.RoleImplementer, "impl-c", "", "c-implemented"))
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.State != record.TaskPassed || c.PassedHead != "head-c" || c.JoinedHead != "head-c" {
		t.Fatalf("C after its implementer's pass = %+v, want it passed at head-c and not done", c)
	}
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("C's pass queued no ancestry read of its head")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:c": "head-c"})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskDone {
		t.Fatalf("C after its read found its input at head-c = %+v, want done", c)
	}
}

func TestAPassedTaskWhoseReadLacksAnInputReturnsToItsImplementation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []string
		agent []claim.Agent
		place record.TaskPlace
		moves map[string]int
	}{
		{name: "from its tester", steps: []string{"implementer", "tester"}, agent: []claim.Agent{"impl-c", "test-c"}, place: stepPlace(2),
			moves: map[string]int{phase.Pair(phase.Testing, phase.Implementing): 1}},
		{name: "from its one implementation step", steps: []string{"implementer"}, agent: []claim.Agent{"impl-c"}, place: stepPlace(1),
			moves: map[string]int{phase.Pair(phase.Implementing, phase.Implementing): 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "c", steps: tc.steps, agents: tc.agent, needs: []string{"a"}, state: record.TaskPassed, place: tc.place},
				planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
			applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
				return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
			})
			read, queued := f.queuedRead("c")
			if !queued {
				t.Fatal("no ancestry read of C's passed head was queued")
			}
			f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"head:c": "head-c"})
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			if c.State != record.TaskRunning || c.Place != stepPlace(1) || c.Counts.Pass != 1 || !maps.Equal(c.Counts.BackwardMoves, tc.moves) {
				t.Fatalf("C after its read lacked A = %+v, want it running at its implementation step, one pass counted under the moves %v",
					c, tc.moves)
			}
			if starts := taskStarts(t, f.pool, f.issue.Key, "c"); len(starts) != 1 || starts[0].Role != claim.RoleImplementer ||
				!strings.Contains(starts[0].Task, "a=head-a") || !strings.Contains(starts[0].Task, "head-c") {
				t.Fatalf("C's starts after its return = %+v, want one implementer start naming head-c and the input it lacks", starts)
			}
		})
	}
}

func TestATaskThatMergesWhoseReadLacksAnInputLeavesTheGateForItsImplementation(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	read, queued := f.queuedRead("d")
	if !queued {
		t.Fatal("no ancestry read of D's head was queued at the merge's gate")
	}
	f.answerRead(read, "head-d", map[string]string{"a": "head-a"}, map[string]string{"head:d": "head-d"})
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskRunning || d.Place != stepPlace(1) || d.StepWait != record.StepWaitNone || d.Counts.Pass != 1 {
		t.Fatalf("D after its read lacked A = %+v, want it running at its implementation step, one pass counted", d)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "d"); len(starts) != 1 ||
		!strings.Contains(starts[0].Task, "a=head-a") || !strings.Contains(starts[0].Task, "head-d") {
		t.Fatalf("D's implementer starts after its return = %+v, want one naming head-d and the input it lacks", starts)
	}
}

func TestTheMergeGateReadsOnlyAttestationsNamedByTheReplan(t *testing.T) {
	t.Parallel()
	t.Run("keeps the attesting step", func(t *testing.T) {
		readMergeGateAfterAttesterReplan(t, true, true)
	})
	t.Run("drops the attesting step", func(t *testing.T) {
		readMergeGateAfterAttesterReplan(t, false, true)
	})
}

func TestTheMergeGateAfterAReplanDropsTheLastAttester(t *testing.T) {
	t.Parallel()
	readMergeGateAfterAttesterReplan(t, false, false)
}

func readMergeGateAfterAttesterReplan(t *testing.T, keep, second bool) {
	t.Helper()
	needs := []string{"c"}
	tasks := []planTask{
		{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		{id: "c", steps: []string{"tester:c"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
	}
	if second {
		tasks = append(tasks, planTask{id: "k", steps: []string{"tester:k"}, agents: []claim.Agent{"test-k"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
		needs = append(needs, "k")
	}
	bSteps := []string{"implementer:b", "tester:b"}
	mSteps := []string{"implementer:m", "tester:m", "acceptance:owner"}
	tasks = append(tasks,
		planTask{id: "b", steps: bSteps, agents: []claim.Agent{"impl-b", "test-b"}, needs: needs, state: record.TaskDone, place: stepPlace(2)},
		planTask{id: "m", steps: mSteps, agents: []claim.Agent{"impl-m", "test-m", "owner"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(3)},
	)
	f := newAttestationFixture(t, tasks...)
	apply := applyFactsRaw(t, f.pool, f.engine)
	key := f.issue.Key
	mustTake(t, "C's attestation pass", f.complete("c", claim.RoleTester, "test-c", "pass", "c-passed-a"))
	if second {
		mustTake(t, "K's attestation pass", f.complete("k", claim.RoleTester, "test-k", "pass", "k-passed-a"))
	}
	assertTask(t, tasksOf(t, f.pool, f.engine, key), "c", record.TaskPassed, stepPlace(1))
	mustTake(t, "the owner's stop of C", apply("stop-c", ownersStop(t, f.issue, "c")))
	assertTask(t, tasksOf(t, f.pool, f.engine, key), "c", record.TaskStopped, stepPlace(1))

	c := keyed(t, "c", " Again.", []string{"implementer:c", "tester:check-c"}, "a")
	merge := keyed(t, "m", "", mSteps, "a", "b")
	if keep {
		c = keyed(t, "c", "", []string{"tester:c"}, "a")
		merge.Text += " Recheck the accepted inputs before merging."
	}
	replanned := []plan.Task{
		block("a", ""),
		c,
		keyed(t, "b", "", bSteps, needs...),
		merge,
	}
	if second {
		replanned = append(replanned, keyed(t, "k", "", []string{"tester:k"}, "a"))
	}
	result := apply("plan-2", laterVersion(t, key, 1, 2, replanned...))
	if !second && result.Refusal != nil && result.Refusal.Code == "PLAN_REFUSED" &&
		slices.ContainsFunc(result.Refusal.Reasons, func(r plan.Refusal) bool {
			return r.Task == "a" && strings.Contains(r.Reason, "no step that attests")
		}) {
		t.Log("the plan route refused dropping A's last attester")
		return
	}
	mustTake(t, "the owner's replan of C", result)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		evidence, err := f.engine.store.Attestations(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		if a, ok := evidenceOf(evidence, "a", "c", 1); !ok || a.Verdict != "pass" || a.SourceHead != "head-a" || a.ReadHead != "head-c" {
			t.Fatalf("replan did not preserve C's pass of A: %+v", evidence)
		}
		if err := f.engine.store.SetPassedHead(ctx, tx, key, 1, "m", "head-m"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(ctx, tx, key, 1, "m", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["m"]
	onTask(t, f.pool, f.engine, key, "m", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	read, queued := f.queuedRead("m")
	if !queued {
		t.Fatal("the merge gate did not queue M's head read")
	}
	m := tasksOf(t, f.pool, f.engine, key)["m"]
	sources := map[string]string{"a": "head-a", "b": "head-b"}
	if second {
		sources["attestation:a:k:1"] = "head-k"
	}
	answer := intake.TaskJoined{Issue: key, Generation: read.Generation, Task: "m", Branch: m.BranchOf(key), Needs: m.Needs,
		Attempt: read.Attempt, Head: "head-m", SourceHeads: sources, Inputs: map[string]string{"head:m": "head-m", "a": "head-a", "b": "head-b"},
		ReadAttestations: true, AttestationPosition: read.AttestationPosition, AttestationEntry: read.AttestationEntry}
	if second {
		answer.Inputs["attestation:a:k:1"] = "head-k"
	}
	result = apply("gate-read-without-c", answer)
	if keep {
		if result.Refusal == nil || result.Refusal.Code != "ATTESTATION_STALE_READ" {
			t.Fatalf("the gate accepted a read that did not compare the still-required head-c: %+v", result)
		}
		sources["attestation:a:c:1"] = "head-c"
		answer.Inputs["attestation:a:c:1"] = "head-c"
		result = apply("gate-read-with-c", answer)
	}
	mustTake(t, "the gate's ancestry read comparing only the heads named by version 2", result)
	if m := tasksOf(t, f.pool, f.engine, key)["m"]; m.JoinedInputs["head:m"] != "head-m" {
		t.Fatalf("the accepted read did not record the coverage of head-m: %+v", m.JoinedInputs)
	}
	t.Logf("the merge gate accepted the read of head-m with sources %v", sources)
}

func TestTheTaskThatMergesHasItsHeadReadAtTheGateWhileAnotherTaskRuns(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "y", steps: []string{"implementer"}, agents: []claim.Agent{"impl-y"}, needs: []string{"x"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-m", "owner"}, needs: []string{"y"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "m", "head-m"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["m"]
	onTask(t, f.pool, f.engine, f.issue.Key, "m", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	if _, queued := f.queuedRead("m"); !queued {
		t.Fatal("no ancestry read of M's head was queued at the merge's gate while X runs")
	}
	if m := tasksOf(t, f.pool, f.engine, f.issue.Key)["m"]; m.State != record.TaskRunning || m.StepWait != record.StepWaitAttestation {
		t.Fatalf("M at the gate while X runs = %+v, want it waiting for attestation", m)
	}
}

func TestATaskWhoseOwnPullRequestMergedStandsAndHoldsNoDependent(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"e"}, state: record.TaskWaiting})
	pr := f.pulls["c"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	settle := func() {
		t.Helper()
		applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
		})
	}
	settle()
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("no ancestry read of C's merged head was queued")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"head:c": "head-c"})
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.State != record.TaskPassed || c.Place != stepPlace(1) || c.Counts.Pass != 0 || len(taskStarts(t, f.pool, f.issue.Key, "c")) != 0 {
		t.Fatalf("C, merged at a head that lacks A, = %+v, want it standing passed and not returned", c)
	}
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, f.issue.Key, string(record.OutboxKindTaskAttestationRead)); err != nil {
		t.Fatal(err)
	}
	settle()
	if again, queued := f.queuedRead("c"); queued {
		t.Fatalf("C's head was asked a second read after the one that stands: %+v", again)
	}
	readE, queued := f.queuedRead("e")
	if !queued {
		t.Fatal("no ancestry read of E's head was queued: C, which stands as merged, holds E")
	}
	f.answerRead(readE, "head-e", map[string]string{"c": "head-c"}, map[string]string{"c": "head-c", "head:e": "head-e"})
	if e := tasksOf(t, f.pool, f.engine, f.issue.Key)["e"]; e.State != record.TaskDone {
		t.Fatalf("E after its read found C at head-e = %+v, want done though C is not", e)
	}
}

func TestATaskThatMergesWhoseOwnPullRequestMergedStandsAtTheGateAndGoesOn(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	if d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]; d.Place == stepPlace(2) && d.StepWait == record.StepWaitAttestation {
		if read, queued := f.queuedRead("d"); queued {
			f.answerRead(read, "head-d", map[string]string{"a": "head-a"}, map[string]string{"head:d": "head-d"})
		}
	}
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.Place == stepPlace(2) || d.Place == stepPlace(1) || d.Counts.Pass != 0 {
		t.Fatalf("D, whose own pull request merged at head-d, = %+v, want it past the merge's gate, not returned", d)
	}
	issueStandsIn(t, f.pool, f.issue.Key, phase.Verifying)
}

func TestTheGateOfATaskThatMergesMergedStaysShutWhileAnotherTaskRuns(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a", "x"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	pr := f.pulls["d"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	onTask(t, f.pool, f.engine, f.issue.Key, "d", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
	if d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]; d.Place != stepPlace(2) || d.StepWait != record.StepWaitAttestation {
		t.Fatalf("D, merged, while X runs = %+v, want it waiting at the merge's gate", d)
	}
	if at := issueAt(t, f.pool, f.issue.Key); at == phase.Verifying {
		t.Fatalf("%s stands in verifying while X runs", f.issue.Key)
	}
}

func TestAnOwnTestersFailureOfMergedWorkStandsAndRecordsADefect(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "c", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-c", "test-c"}, state: record.TaskRunning, place: stepPlace(2)})
	f.useMergedFailureHead()
	pr := f.pulls["c"]
	pr.State = record.PullRequestMerged
	seedPR(t, f.pool, pr)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", mergedFailureHead)
	})
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
	mustTake(t, "C's own tester's failure of merged C", f.complete("c", claim.RoleTester, "test-c", "fail", "c-failed"))
	wantDefects(t, f.pool, f.issue.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleTester, head: mergedFailureHead,
		text: "Step 2 (tester) of task c of LEGION-208 failed task c, whose work is already on main, so no return can take it back. " +
			"Its report (record c-failed): done"})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskDone || c.Place != (record.TaskPlace{Kind: record.PlaceMerge}) || c.Counts.Pass != 0 {
		t.Fatalf("C after its own tester's failure = %+v, want it done at its merge, as a pass leaves it, not returned", c)
	}
}

func TestAFailureOfMergedWorkSendsNothingBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		failed []string
		defect string
	}{
		{name: "it names only merged work", failed: []string{"a"},
			defect: "Step 1 (tester) of task c of LEGION-208 failed task a, whose work is already on main, so no return can take it back. " +
				"Its report (record failed-a): done"},
		{name: "it names merged work and other work", failed: []string{"a", "b"},
			defect: "Step 1 (tester) of task c of LEGION-208 failed task a, whose work is already on main, so no return can take it back. " +
				"Its report (record failed-a-b): done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c", "d"}, state: record.TaskWaiting})
			f.useMergedFailureHead()
			pr := f.pulls["a"]
			pr.State = record.PullRequestMerged
			seedPR(t, f.pool, pr)
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
			result := f.complete("c", claim.RoleTester, "test-c", "fail", "failed-"+strings.Join(tc.failed, "-"), tc.failed...)
			mustTake(t, "a failure naming merged work", result)
			wantDefects(t, f.pool, f.issue.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleTester, head: mergedFailureHead, text: tc.defect})
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
				t.Fatalf("A, whose own pull request merged, after a failure naming it = %+v, want it passed and not returned", a)
			}
			if len(tc.failed) == 1 {
				if c := tasks["c"]; c.State != record.TaskPassed || c.Counts.Pass != 0 {
					t.Fatalf("C after a failure naming only merged A = %+v, want it passed past its tester step", c)
				}
				if b := tasks["b"]; b.State != record.TaskPassed || b.Counts.Pass != 0 {
					t.Fatalf("B after a failure that did not name it = %+v, want it passed and not returned", b)
				}
				return
			}
			if b := tasks["b"]; b.State != record.TaskRunning || b.Counts.Pass != 1 {
				t.Fatalf("B after a failure naming it beside merged A = %+v, want it returned once", b)
			}
			for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
				if message.Claim == agentClaim(t, f.issue.Key, "impl-d") {
					t.Fatalf("D, which builds on merged A, was told of A's failure: %+v", message)
				}
			}
		})
	}
}

func TestARejectedReviewOfMergedWorkStandsAndRecordsADefect(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	f.useMergedFailureHead()
	merged := f.pulls["a"]
	merged.State = record.PullRequestMerged
	seedPR(t, f.pool, merged)
	reviewers := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c"))
	pr := f.pulls["c"]
	rejection := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
		CommitID: mergedFailureHead, HeadSHA: mergedFailureHead, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
	mustTake(t, "the rejection of merged work", applyFactsRaw(t, f.pool, f.engine)("rejection", rejection))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
		t.Fatalf("A, whose own pull request merged, after the rejection = %+v, want it passed and not returned", a)
	}
	if c := tasks["c"]; c.StepWait == record.StepWaitAttestation {
		t.Fatalf("C after the rejection of merged work = %+v, want no wait for an attestation no return will bring", c)
	}
	told := func(when string) {
		t.Helper()
		messages := attestationMessages(t, f.pool, f.issue.Key)
		if len(messages) != 1 || messages[0].Claim != agentClaim(t, f.issue.Key, "rev-c") || !strings.Contains(messages[0].Body, "counts as merged") || strings.Contains(messages[0].Body, "on main") ||
			!strings.Contains(messages[0].Body, "Complete this step with its failure, naming those tasks") ||
			strings.Contains(messages[0].Body, "then pass this step") {
			t.Fatalf("the messages %s = %+v, want one to C's reviewer that the work counts as merged, telling it to complete with the failure", when, messages)
		}
	}
	told("after the rejection")
	mustTake(t, "the reviewer's report of the failure of merged A", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report"))
	wantDefects(t, f.pool, f.issue.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleReviewer, head: mergedFailureHead,
		text: "Step 1 (reviewer) of task c of LEGION-208 failed task a, whose work is already on main, so no return can take it back. " +
			"Its report (record review-report): done"})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) ||
		c.StepWait != record.StepWaitAttestation || c.Counts.Pass != 0 {
		t.Fatalf("C after its reviewer's report of the failure of merged A = %+v, want it held at the merge's gate at its review step, as a pass holds it", c)
	}
	if _, asked := f.queuedRead("c"); !asked {
		t.Fatal("the merge's gate holds C with no read of its head asked")
	}
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	told("after the report and a settle")
	if again := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c")); again != reviewers {
		t.Fatalf("C's reviewer starts went from %d to %d: the reviewer was started again on the failure of main", reviewers, again)
	}
}

func TestATaskIsReadAgainWhenTheInputsItNeedsChangeAfterItsRead(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"test-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	settle := func() {
		t.Helper()
		applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
		})
	}
	settle()
	read, queued := f.queuedRead("c")
	if !queued {
		t.Fatal("no ancestry read of C's head was queued")
	}
	f.answerRead(read, "head-c", map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:c": "head-c"})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "head-a2")
	})
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`, f.issue.Key, string(record.OutboxKindTaskAttestationRead)); err != nil {
		t.Fatal(err)
	}
	settle()
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskPassed || c.Counts.Pass != 0 {
		t.Fatalf("C after the input it needs moved to head-a2 = %+v, want it passed and not returned", c)
	}
	if _, queued := f.queuedRead("c"); !queued {
		t.Fatal("C's head was not read again for the input it now needs, A at head-a2")
	}
}

func TestAPassedTaskWithNoStoredRunReturnsToItsImplementation(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if _, queued := f.queuedRead("c"); queued {
		t.Fatal("a read of C's head was queued with no run to fence it")
	}
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskRunning || c.Place != stepPlace(1) || c.Counts.Pass != 1 {
		t.Fatalf("C with no stored run = %+v, want it running at its implementation step, one pass counted", c)
	}
	if starts := taskStarts(t, f.pool, f.issue.Key, "c"); len(starts) != 1 || starts[0].Role != claim.RoleImplementer ||
		!strings.Contains(starts[0].Task, "head-c") || !strings.Contains(starts[0].Task, "no run") {
		t.Fatalf("C's starts after its return = %+v, want one implementer start naming head-c and its missing run", starts)
	}
}

func TestATaskThatMergesWithNoStoredRunLeavesTheGateForItsImplementation(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-d", "owner"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "d", "head-d"); err != nil {
			return err
		}
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "d", record.StepWaitAttestation, &since)
	})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'd'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]
	if d.State != record.TaskRunning || d.Place != stepPlace(1) || d.StepWait != record.StepWaitNone || d.Counts.Pass != 1 {
		t.Fatalf("D at its gate with no stored run = %+v, want it running at its implementation step, one pass counted", d)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "d"); len(starts) != 1 ||
		!strings.Contains(starts[0].Task, "head-d") || !strings.Contains(starts[0].Task, "no run") {
		t.Fatalf("D's implementer starts after its return = %+v, want one naming head-d and its missing run", starts)
	}
}

func TestATaskThatMergesWithNoImplementationAndNoStoredRunJoinsAgain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, merges: true, state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		since := stepClock
		return f.engine.store.SetStepWait(t.Context(), tx, f.issue.Key, 1, "c", record.StepWaitAttestation, &since)
	})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"].JoinAttempt
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.StepWait == record.StepWaitAttestation || c.Place != stepPlace(1) ||
		c.Counts.Pass != 1 || c.JoinAttempt <= before {
		t.Fatalf("C, a task that merges and implements nothing, at its gate with no stored run, after a settle = %+v, want it joined again at its step, one pass counted", c)
	}
}

func TestAPassedAttesterWithNoStoredRunJoinsAgain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "e", steps: []string{"implementer"}, agents: []claim.Agent{"impl-e"}, needs: []string{"c"}, state: record.TaskWaiting})
	if _, err := f.pool.Exec(t.Context(), `delete from step_starts where issue = $1 and task = 'c'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"].JoinAttempt
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State == record.TaskPassed || c.State == record.TaskDone ||
		c.Place != stepPlace(1) || c.Counts.Pass != 1 || c.JoinAttempt <= before {
		t.Fatalf("C, an attester with no stored run, after a settle = %+v, want it joined again at its step, one pass counted", c)
	}
}

func (f *attestationFixture) queuedRead(id string) (record.TaskAttestationRead, bool) {
	f.t.Helper()
	for _, row := range issueOutboxOf(f.t, f.pool, f.issue.Key, string(record.OutboxKindTaskAttestationRead)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTaskAttestationRead, Issue: f.issue.Key, Payload: row.payload})
		if err != nil {
			f.t.Fatal(err)
		}
		if read := payload.(record.TaskAttestationRead); read.Task == id {
			return read, true
		}
	}
	return record.TaskAttestationRead{}, false
}

func (f *attestationFixture) answerRead(read record.TaskAttestationRead, head string, sources, found map[string]string) {
	f.t.Helper()
	task := tasksOf(f.t, f.pool, f.engine, f.issue.Key)[read.Task]
	fact := intake.TaskJoined{Issue: f.issue.Key, Generation: read.Generation, Task: read.Task, Branch: task.BranchOf(f.issue.Key), Needs: task.Needs,
		Attempt: read.Attempt, Head: head, Inputs: found, SourceHeads: sources,
		ReadAttestations: true, AttestationPosition: read.AttestationPosition, AttestationEntry: read.AttestationEntry}
	mustTake(f.t, "the ancestry read of "+read.Task, applyFactsRaw(f.t, f.pool, f.engine)("read-"+read.Task, fact))
}

func TestAnImplementationTypeStepBeforeTheImplementerPassesWithNoCommit(t *testing.T) {
	t.Parallel()
	pool := attestationPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Step, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"coder": string(plan.TypeImplementation)}, "coder", "implementer")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, stepClock, true)
	})
	assertAttestationRun(t, pool, root.Key, root.Generation)

	coded := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "coder", Claim: wakeTokenOf(t, root.Key, "coder"),
		Summary: "The parts are in place.", Verdict: "pass", HandoffVersion: 1}
	mustTake(t, "the coder's pass with no commit", complete(t, pool, engine, "coder-pass", coded))
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(2))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("the implementer's starts = %+v, want one", starts)
	}
	if passed := taskOf(t, pool, engine, root.Key).PassedHead; passed != "" {
		t.Fatalf("the coder's pass recorded the passed head %q, want none", passed)
	}

	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: stepHead, Failing: []string{}})
	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
	if passed := taskOf(t, pool, engine, root.Key).PassedHead; passed != stepHead {
		t.Fatalf("the implementer's pass recorded the passed head %q, want its commit %s", passed, stepHead)
	}
}

func TestARejectedJoinedReviewOfMergedWorkIsTheFailureOfMain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester", plan.JoinMark + "reviewer"}, agents: []claim.Agent{"test-c", "rev-c"}, needs: []string{"a"},
			state: record.TaskRunning, place: stepPlace(1)})
	merged := f.pulls["a"]
	merged.State = record.PullRequestMerged
	seedPR(t, f.pool, merged)
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	pr := f.pulls["c"]
	rejection := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
		CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}
	mustTake(t, "the joined rejection of merged work", applyFactsRaw(t, f.pool, f.engine)("rejection", rejection))
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
		return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
	})
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if a := tasks["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
		t.Fatalf("A, whose own pull request merged, after the joined rejection = %+v, want it passed and not returned", a)
	}
	if c := tasks["c"]; c.StepWait == record.StepWaitAttestation || c.JoinAttempt != before.JoinAttempt || c.Counts.Pass != 0 {
		t.Fatalf("C after the joined rejection of merged work = %+v, want no attestation wait and no join again", c)
	}
	told := 0
	for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
		if message.Claim == agentClaim(t, f.issue.Key, "rev-c") && strings.Contains(message.Body, "counts as merged") && !strings.Contains(message.Body, "on main") {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("C's reviewer was told %d times that the work counts as merged, want once: %+v", told, attestationMessages(t, f.pool, f.issue.Key))
	}
}

func TestAnOwnReviewRejectionOfMergedWorkStandsAndRecordsADefect(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		name := "its pull request open"
		if merged {
			name = "its pull request merged"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "c", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-c", "rev-c"}, state: record.TaskRunning, place: stepPlace(2)})
			if merged {
				f.useMergedFailureHead()
			}
			pr := f.pulls["c"]
			if merged {
				pr.State = record.PullRequestMerged
				seedPR(t, f.pool, pr)
			}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", pr.HeadSHA)
			})
			deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
			rejection := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, State: "changes_requested",
				CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA, Author: "maintainer", AuthorCanWrite: true, Body: "C fails."}
			mustTake(t, "the rejection of C's own review", applyFactsRaw(t, f.pool, f.engine)("rejection", rejection))
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			returned := c.Place == stepPlace(1) || c.Counts.Pass > 0
			told := 0
			for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
				if message.Claim == agentClaim(t, f.issue.Key, "rev-c") && strings.Contains(message.Body, "counts as merged") && !strings.Contains(message.Body, "on main") {
					told++
				}
			}
			if !merged && (!returned || told != 0) {
				t.Fatalf("C, its pull request open, after its own review's rejection = %+v, told %d times; want it returned, told nothing", c, told)
			}
			if merged && (returned || told != 1) {
				t.Fatalf("C, its own pull request merged, after its own review's rejection = %+v, told %d times; want it not sent back, told once", c, told)
			}
			if merged {
				mustTake(t, "C's own reviewer's report of the failure of merged C", f.complete("c", claim.RoleReviewer, "rev-c", "", "review-report"))
				wantDefects(t, f.pool, f.issue.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleReviewer, head: mergedFailureHead,
					text: "Step 2 (reviewer) of task c of LEGION-208 failed task c, whose work is already on main, so no return can take it back. " +
						"Its report (record review-report): done"})
				applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
					return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, "settle:"+f.issue.Key)
				})
				again := 0
				for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
					if message.Claim == agentClaim(t, f.issue.Key, "rev-c") && strings.Contains(message.Body, "counts as merged") && !strings.Contains(message.Body, "on main") {
						again++
					}
				}
				if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; again != 1 || c.State != record.TaskDone ||
					c.Place != (record.TaskPlace{Kind: record.PlaceMerge}) || c.Counts.Pass != 0 {
					t.Fatalf("after the report and a settle, C = %+v, its reviewer told %d times; want C done at its merge, as a pass leaves it, not sent back, told once", c, again)
				}
			}
		})
	}
}
