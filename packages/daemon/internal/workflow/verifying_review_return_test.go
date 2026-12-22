package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A request for changes on a reviewer's round returns its failed input through the engine's own
// returnAttested (settleReview, rejectedAttestation, transition, engine_transition.go's
// attesting branch), not the core's. While the issue's merging task m verifies, that return must
// hold the input as the core's does: nothing returns an input while a task verifies. The reviewer
// r of a runs unheld at its review step, the record main's unguarded rejoin left; its round reads
// one input, a, passed at head-a, with a's pull request open, and r's join holds a at head-a. The
// request for changes at r's head fails a: r's fail attestation of a is written at r's run and
// join attempt, and a stays passed, waiting for the verifying, with no implementer start owed, and
// the issue stands in verifying. The control is the same walk with m's pull request still open:
// nothing verifies, and a goes back to its implementation step.
func TestARejectedReviewWhileATaskVerifiesReturnsNoInput(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "m verifies"
		if !merged {
			name = "control: m's pull request still open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := reviewerBesideA(t, merged)
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			if r := tasks["r"]; r.State != record.TaskRunning || r.StepWait != record.StepWaitNone || r.Place != stepPlace(1) {
				t.Fatalf("before the review r = %s at %+v waiting for %q, want running unheld at its review step", r.State, r.Place, r.StepWait)
			}
			if issue := rig.issue(waitRoot); issue.Phase != phase.Reviewing {
				t.Fatalf("before the review the issue stands in %s, want reviewing: r's round is open only at its review step", issue.Phase)
			}
			if a := tasks["a"]; a.State != record.TaskPassed || a.PassedHead != "head-a" {
				t.Fatalf("before the review a = %s at passed head %q, want passed at head-a", a.State, a.PassedHead)
			}
			startsBefore := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))

			rejection := intake.PullRequestReview{Repo: waitRepo, Number: 45, State: "changes_requested", CommitID: "head-r", HeadSHA: "head-r",
				Author: "maintainer", AuthorCanWrite: true, Body: "A fails its review."}
			mustTake(t, "the request for changes on r's round", applyFactsRaw(t, rig.pool, rig.engine)("r-rejects-a", rejection))

			run := taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleReviewer)
			tasks = tasksOf(t, rig.pool, rig.engine, waitRoot)
			var failed bool
			applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				evidence, err := rig.engine.store.Attestations(ctx, tx, waitRoot, tasks["r"].Generation)
				if err != nil {
					return err
				}
				for _, a := range evidence {
					if a.Task == "a" && a.Attester == "r" && a.Verdict == "fail" && a.Entry == run.Entry.Entry && a.Attempt == tasks["r"].JoinAttempt {
						failed = true
					}
				}
				return nil
			})
			if !failed {
				t.Fatalf("the request for changes wrote no fail attestation of a by r at r's entry %d and join attempt %d: the round failed nothing",
					run.Entry.Entry, tasks["r"].JoinAttempt)
			}
			starts := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
			a := tasks["a"]
			if !merged {
				if a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 || starts != startsBefore+1 {
					t.Fatalf("with nothing verifying, a = %s at %+v, pass %d, with %d implementer starts after %d; want it returned to its step 1",
						a.State, a.Place, a.Counts.Pass, starts, startsBefore)
				}
				return
			}
			if a.State != record.TaskPassed || a.StepWait != record.StepWaitVerifying || a.Counts.Pass != 0 || starts != startsBefore {
				t.Fatalf("while m verifies, a = %s at %+v waiting for %q, pass %d, with %d implementer starts after %d; want it held passed, "+
					"waiting for the verifying, with no start owed", a.State, a.Place, a.StepWait, a.Counts.Pass, starts, startsBefore)
			}
			if r := tasks["r"]; r.State != record.TaskRunning || r.StepWait != record.StepWaitVerifying {
				t.Fatalf("after the request for changes r = %s waiting for %q, want running, waiting for the verifying that holds its input", r.State, r.StepWait)
			}
			if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
				t.Fatalf("after the request for changes the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
			}
		})
	}
}

// The second route to an unheld reviewer while m verifies is a person's: r's claim fails, which
// holds r at its review step, and with a passed and m verifying no task runs, so the issue stands
// held; a person's todo restarts r at that step and entry (releaseHeldRoot, restart). The restart
// is the person's, so r runs its review again and returns nothing by itself; but its request for
// changes at r's head must still return no input while m verifies: a stays passed, waiting for the
// verifying, with no implementer start owed, and the issue stands in verifying. Its control is
// TestARestartWhereNothingVerifiesWritesNoOwnState. The fault it catches is a todo release that
// clears the own state, or a rejection after the restart that returns a.
func TestAReviewerRestartedAfterItsFailedClaimWhileATaskVerifiesReturnsNoInput(t *testing.T) {
	t.Parallel()
	rig := reviewerBesideA(t, true)
	restartAfterFailedClaim(t, rig, claim.RoleReviewer, "rev-r", 1, true)
	if a := tasksOf(t, rig.pool, rig.engine, waitRoot)["a"]; a.State != record.TaskPassed || a.Counts.Pass != 0 {
		t.Fatalf("after the todo a = %s, pass %d; want it passed: the restart of r returns nothing", a.State, a.Counts.Pass)
	}
	deliverStart(t, rig.pool, waitRoot, "r", claim.RoleReviewer)
	startsBefore := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
	rejection := intake.PullRequestReview{Repo: waitRepo, Number: 45, State: "changes_requested", CommitID: "head-r", HeadSHA: "head-r",
		Author: "maintainer", AuthorCanWrite: true, Body: "A fails its review."}
	mustTake(t, "the request for changes on r's round", applyFactsRaw(t, rig.pool, rig.engine)("r-rejects-a", rejection))
	a := tasksOf(t, rig.pool, rig.engine, waitRoot)["a"]
	starts := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
	if a.State != record.TaskPassed || a.StepWait != record.StepWaitVerifying || a.Counts.Pass != 0 || starts != startsBefore {
		t.Fatalf("while m verifies, a = %s at %+v waiting for %q, pass %d, with %d implementer starts after %d; want it held passed, "+
			"waiting for the verifying, with no start owed", a.State, a.Place, a.StepWait, a.Counts.Pass, starts, startsBefore)
	}
	if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after the request for changes the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
	}
}

// A person's todo restarts a but cannot start r before a passes again: keeping r at no act must not
// end the verifying, and the start r gets when a passes must not end it either (startReady). No
// route of today's release puts a back at its implementation step while m verifies (nothing returns
// a passed input while a task verifies), so the state the todo releases is seeded: a held at its
// step 1 on an open run of entry 2, the failed claim's hold, and r waiting at no act, its first
// step never gone out. The control is the same with m's pull request still open, nothing verifying,
// and m held at its merge as well, so the root stands held. The earlier release's case of r
// stopped after its first step is gone: a todo now restarts a held step at its own place and entry
// (restart), so nothing puts a started r back at no act.
func TestARestartWaitingForItsNeedDoesNotEndVerifying(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want record.IssueState
	}{
		{name: "m verifies", want: record.IssueVerifying},
		{name: "control: nothing verifies", want: record.IssueStateNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			verifies := tc.want == record.IssueVerifying
			rig, gen := walkedReviewerBesideA(t, verifies)
			apply := applyFactsRaw(t, rig.pool, rig.engine)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				ctx, store := t.Context(), record.NewStore()
				a := storedTaskID(t, tx, store, waitRoot, gen, "a")
				if err := store.MoveTask(ctx, tx, a, stepPlace(1), record.TaskRunning); err != nil {
					return err
				}
				if err := store.HoldTask(ctx, tx, a, ""); err != nil {
					return err
				}
				if err := store.MoveTask(ctx, tx, storedTaskID(t, tx, store, waitRoot, gen, "r"), record.TaskPlace{}, record.TaskWaiting); err != nil {
					return err
				}
				if verifies {
					return nil
				}
				return store.HoldTask(ctx, tx, storedTaskID(t, tx, store, waitRoot, gen, "m"), "")
			})
			seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
				agentClaim(t, waitRoot, "impl-a"), record.RunEntry{Entry: 2}, stepClock, true)
			standAsRows(t, rig.pool, waitRoot)
			held := rig.issue(waitRoot)
			if held.Phase != phase.Held || held.OwnState != tc.want {
				t.Fatalf("before the todo the issue stands in %s with own state %q, want held with own state %q", held.Phase, held.OwnState, tc.want)
			}
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertHeld(t, tasks, "a", stepPlace(1), "")
			assertTask(t, tasks, "r", record.TaskWaiting, record.TaskPlace{})

			todo := personsTodo(waitRoot)
			todo.Seq = held.LastDispatchSeq + 1
			mustTake(t, "a person's todo on the held root", apply("todo", todo))
			tasks = tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
			assertTask(t, tasks, "r", record.TaskWaiting, record.TaskPlace{})
			if issue := rig.issue(waitRoot); issue.OwnState != tc.want {
				t.Errorf("after the todo, with r waiting at no act, the issue's own state = %q, want %q", issue.OwnState, tc.want)
			}

			joinsEnd(t, rig.pool, rig.engine, waitRoot)
			deliverStart(t, rig.pool, waitRoot, "a", claim.RoleImplementer)
			again := completedBy(t, waitRoot, claim.RoleImplementer, "impl-a", "a", "")
			again.Generation, again.Commit, again.HandoffRecord = gen, "head-a", "a-again"
			again.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "a", claim.RoleImplementer).Entry.Entry
			mustTake(t, "a's implementation again at head-a", apply("a-again", again))
			tasks = tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "a", record.TaskPassed, stepPlace(1))
			assertTask(t, tasks, "r", record.TaskRunning, stepPlace(1))
			if issue := rig.issue(waitRoot); issue.OwnState != tc.want {
				t.Errorf("after a passed and r started, the issue's own state = %q, want %q", issue.OwnState, tc.want)
			}
		})
	}
}

// Approval ends the restarted review, not the verification of m's merge. Only the check's pass and
// the next read can close the merged issue. r runs its review again on entry 2, restarted after its
// claim failed (restartAfterFailedClaim: a person's todo where m verifies, the architect's retry
// where it does not), reports at head-r, and its round is approved: r passes, and where m verifies
// the issue stays in verifying with its checks pending, until the checks close it. The control is
// the same with m's pull request still open: the approval writes no own state and closes nothing.
func TestAnApprovedRestartedReviewerDoesNotCloseTheVerifying(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merged bool
	}{
		{name: "m verifies", merged: true},
		{name: "control: m's pull request still open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, gen := walkedReviewerBesideA(t, tc.merged)
			apply := applyFactsRaw(t, rig.pool, rig.engine)
			if tc.merged {
				mustTake(t, "the read of m's checks", apply("read-checks", passingRead(waitRoot, gen)))
				if check := productionCheck(t, rig.pool, waitRoot); check == nil || !check.Open() {
					t.Fatalf("production check before restarting r = %+v, want open", check)
				}
			}
			rejoinReviewer(t, rig, gen)
			restartAfterFailedClaim(t, rig, claim.RoleReviewer, "rev-r", 1, tc.merged)
			deliverStart(t, rig.pool, waitRoot, "r", claim.RoleReviewer)
			report := completedBy(t, waitRoot, claim.RoleReviewer, "rev-r", "r", "")
			report.Generation, report.Commit, report.HandoffRecord = gen, "head-r", "r-reviewed"
			report.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleReviewer).Entry.Entry
			mustTake(t, "r's review of head-r", apply("r-reviewed", report))
			mustTake(t, "the approval of r's round", apply("r-approved", intake.PullRequestReview{
				Repo: waitRepo, Number: 45, State: "approved", CommitID: "head-r", HeadSHA: "head-r",
				Author: "maintainer", AuthorCanWrite: true,
			}))
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "r", record.TaskPassed, stepPlace(1))
			issue := rig.issue(waitRoot)
			if !tc.merged {
				if issue.OwnState != record.IssueStateNone || issue.ClosedOnChecksAt != nil {
					t.Fatalf("the approval without a merge left own state %q and closed on checks at %v; want neither",
						issue.OwnState, issue.ClosedOnChecksAt)
				}
				return
			}
			if issue.OwnState != record.IssueVerifying || issue.Phase != phase.Verifying || issue.ClosedOnChecksAt != nil {
				t.Fatalf("the approval left the issue in %s with own state %q and closed on checks at %v; want verifying with its checks pending",
					issue.Phase, issue.OwnState, issue.ClosedOnChecksAt)
			}
			closeFromVerifying(t, rig, gen)
		})
	}
}

// The tester's pass enters the restarted attester's second step without ending m's verifying. A
// request for changes at that step must still hold the passed input instead of returning it. r is
// a tester then a reviewer of a, running again at its tester's step on entry 2 and restarted after
// that claim failed (restartAfterFailedClaim); its tester passes at head-r, which moves r to its
// review, and the review's request for changes fails a. Where m verifies, a stays passed, waiting
// for the verifying, with no new start; the control, m's pull request still open, returns a to its
// step 1, pass 1, with one implementer start.
func TestARejectionAfterARestartedAttesterAdvancesStillHoldsItsInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merged bool
	}{
		{name: "m verifies", merged: true},
		{name: "control: m's pull request still open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, gen := walkedAttesterBesideA(t, tc.merged, []string{"tester", "reviewer"}, []claim.Agent{"test-r", "rev-r"})
			apply := applyFactsRaw(t, rig.pool, rig.engine)
			if tc.merged {
				mustTake(t, "the read of m's checks", apply("read-checks", passingRead(waitRoot, gen)))
				if check := productionCheck(t, rig.pool, waitRoot); check == nil || !check.Open() {
					t.Fatalf("production check before restarting r = %+v, want open", check)
				}
			}
			runningAgainAt(t, rig, gen, 1, "test-r")
			restartAfterFailedClaim(t, rig, claim.RoleTester, "test-r", 1, tc.merged)
			deliverStart(t, rig.pool, waitRoot, "r", claim.RoleTester)
			test := completedBy(t, waitRoot, claim.RoleTester, "test-r", "r", "pass")
			test.Generation, test.Commit, test.HandoffRecord = gen, "head-r", "r-tested"
			test.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleTester).Entry.Entry
			mustTake(t, "r's passing test at its first step", apply("r-tested", test))
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "r", record.TaskRunning, stepPlace(2))
			assertTask(t, tasks, "a", record.TaskPassed, stepPlace(1))
			if tc.merged && rig.issue(waitRoot).OwnState != record.IssueVerifying {
				t.Error("the move from r's testing to its review ended m's verifying")
			}
			deliverStart(t, rig.pool, waitRoot, "r", claim.RoleReviewer)
			before := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
			mustTake(t, "the request for changes at r's second step", apply("r-rejected", intake.PullRequestReview{
				Repo: waitRepo, Number: 45, State: "changes_requested", CommitID: "head-r", HeadSHA: "head-r",
				Author: "maintainer", AuthorCanWrite: true, Body: "A fails its review.",
			}))
			tasks = tasksOf(t, rig.pool, rig.engine, waitRoot)
			a := tasks["a"]
			starts := len(startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a"))
			if !tc.merged {
				if a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 || starts != before+1 {
					t.Fatalf("with nothing verifying, a is %s at %+v, pass %d, with %d starts after %d; want it returned to step 1",
						a.State, a.Place, a.Counts.Pass, starts, before)
				}
				return
			}
			if a.State != record.TaskPassed || a.StepWait != record.StepWaitVerifying || a.Counts.Pass != 0 || starts != before {
				t.Fatalf("while m verifies, a is %s waiting for %q, pass %d, with %d starts after %d; want it held passed with no new start",
					a.State, a.StepWait, a.Counts.Pass, starts, before)
			}
		})
	}
}

// The control of TestAReviewerRestartedAfterItsFailedClaimWhileATaskVerifiesReturnsNoInput: a
// person's todo on a root of one task that a failed claim holds from testing, where nothing
// verifies. The restart runs the task again at its testing step, the step its hold kept (restart),
// and leaves the own state the move writes, none; a restart that kept or wrote a verifying where
// none was would fail here.
func TestARestartWhereNothingVerifiesWritesNoOwnState(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	root := stepRoot(t, pool, phase.Held)
	root.Hold = &record.Hold{From: phase.Testing}
	seedAt(t, pool, root, phase.Held)
	held := taskOf(t, pool, engine, root.Key)
	if before := issueOf(t, pool, engine, root.Key); before.OwnState == record.IssueVerifying || before.Phase != phase.Held || held.State != record.TaskHeld {
		t.Fatalf("before the todo %s stands in %s with own state %q and its task %s, want held with no verifying and its task held",
			root.Key, before.Phase, before.OwnState, held.State)
	}
	mustTake(t, "a person's todo on the held root", applyFactsRaw(t, pool, engine)("todo", personsTodo(root.Key)))
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != held.Place {
		t.Fatalf("after the todo the task is %s at %+v, want running again at its testing step %+v", task.State, task.Place, held.Place)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.OwnState != record.IssueStateNone || issue.Phase != phase.Testing {
		t.Fatalf("after the todo %s stands in %s with own state %q, want testing with no own state", root.Key, issue.Phase, issue.OwnState)
	}
}

// Closing a member on its checks ends the whole verification, whether its merging task
// sorts first or last in the plan's bulk close.
func TestALingeringMemberEndsVerificationInEitherTaskOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		other string
	}{
		{name: "m sorts first", other: "z"},
		{name: "m sorts last", other: "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, retro, gen := walkedMergeBesideTasks(t, []planTask{
				{id: tc.other, steps: []string{"implementer"}, agents: []claim.Agent{"impl-side"}, state: record.TaskPassed, place: stepPlace(1)},
			}, []string{tc.other})
			mergeOwnPullRequest(rig)
			mustTake(t, "m's retro report", reportRetro(rig, retro, gen))
			member := rig.issue(waitRoot)
			if member.OwnState != record.IssueVerifying || member.Phase != phase.Verifying {
				t.Fatalf("before the checks read the issue stands in %s with own state %q, want verifying", member.Phase, member.OwnState)
			}

			tree := "LEGION-207"
			until := rig.now.Add(time.Hour)
			seedAt(t, rig.pool, record.Issue{Key: tree, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: tree,
				Project: member.Project, Title: "root", Generation: gen, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
				Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
			member.Tree, member.Parent = tree, &tree
			seedIssue(t, rig.pool, member)
			rig.engine.cfg.ProductionCheckRole = ""
			mustTake(t, "the member's checks read", applyFactsRaw(t, rig.pool, rig.engine)("member-checks", passingRead(waitRoot, gen)))
			closedOnChecks(t, rig, waitRoot)
			if issue := rig.issue(waitRoot); issue.OwnState != record.IssueDone {
				t.Fatalf("after the checks close the member's own state = %q, want done", issue.OwnState)
			}
			tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasks, "m", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
			assertTask(t, tasks, tc.other, record.TaskDone, stepPlace(1))
			if got := noticesOfKind(t, rig.pool, waitRoot, "child-closed"); len(got) != 1 {
				t.Fatalf("the close queued %d child-closed notices, want one from the lingering close", len(got))
			}
		})
	}
}

// A person's review of the pull request of a reviewer held for the verifying decides nothing. After
// the request for changes of TestARejectedReviewWhileATaskVerifiesReturnsNoInput, r runs at its
// review step waiting for the verifying, and a stays passed waiting for it. A second request for
// changes at r's head stands where r stands, at reviewing, so before the guard it was taken as the
// round's decision and settled again: the engine's return wrote r's attestation wait over its
// verifying wait before the hold wrote it back. Now nothing re-attests while a task verifies: the
// review is no decision of r's round (its row keeps the first decision), and both waits stay. The
// control is the same two reviews with m's pull request still open: the second is the round's
// decision, which the probe reads on r's row.
func TestAPersonsReviewOfAReviewerHeldForTheVerifyingDecidesNothing(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{true, false} {
		name := "m verifies"
		if !merged {
			name = "control: m's pull request still open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := reviewerBesideA(t, merged)
			rig.engine.cfg.Clock = func() time.Time { return rig.now }
			review := func(id string, n int64, body string) {
				mustTake(t, "the request for changes "+id, applyFactsRaw(t, rig.pool, rig.engine)(id, intake.PullRequestReview{Repo: waitRepo,
					Number: 45, ID: n, SubmittedAt: stepClock.Add(time.Duration(n) * time.Second), State: "changes_requested",
					CommitID: "head-r", HeadSHA: "head-r", Author: "maintainer", AuthorCanWrite: true, Body: body}))
			}
			decided := func() string {
				var body string
				applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
					phases, err := rig.engine.store.Phases(ctx, tx, waitRoot)
					if err != nil {
						return err
					}
					for _, row := range phases {
						if row.Role == claim.RoleReviewer && row.StepTask == "r" && row.StepPlace == 1 && row.Decision != nil {
							body = row.Decision.Body
						}
					}
					return nil
				})
				return body
			}
			review("r-rejects-a", 1, "A fails its review.")
			before := tasksOf(t, rig.pool, rig.engine, waitRoot)
			if merged && (before["r"].StepWait != record.StepWaitVerifying || before["a"].StepWait != record.StepWaitVerifying) {
				t.Fatalf("after the first request for changes r waits for %q and a for %q, want each held for the verifying",
					before["r"].StepWait, before["a"].StepWait)
			}
			if got := decided(); got != "A fails its review." {
				t.Fatalf("after the first request for changes r's row holds the decision %q, want the first review's", got)
			}

			rig.now = rig.now.Add(time.Second)
			review("r-rejects-a-again", 2, "A fails its review again.")
			after := tasksOf(t, rig.pool, rig.engine, waitRoot)
			got := decided()
			if !merged {
				if got != "A fails its review again." {
					t.Fatalf("with nothing verifying r's row holds the decision %q after the second review, want the second review's", got)
				}
				return
			}
			if got != "A fails its review." {
				t.Fatalf("while m verifies the second review was taken as r's round's decision (%q): a review of a reviewer held for the verifying decides nothing", got)
			}
			for _, id := range []string{"a", "r"} {
				b, a := before[id], after[id]
				sameSince := a.StepWaitSince != nil && b.StepWaitSince != nil && a.StepWaitSince.Equal(*b.StepWaitSince)
				if a.State != b.State || a.StepWait != record.StepWaitVerifying || !sameSince {
					t.Errorf("task %s after the second review is %s waiting for %q since %v, want it as it was: %s waiting for the verifying since %v",
						id, a.State, a.StepWait, a.StepWaitSince, b.State, b.StepWaitSince)
				}
			}
			if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
				t.Fatalf("after the second review the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
			}
		})
	}
}

// Review 11141's deep probe P4, on the attestation fixture (TestARejectionOfAnAttesterWhoseOwnWorkIsOnMainReturnsNothing's,
// its own pull request open): a passed, c a reviewer of a running at its step with its reviewer's row completed with a
// pass, and m, which needs c and merges, done at its merge while the issue's own state is verifying, so m verifies. A
// maintainer's request for changes on c's own pull request at c's head drives the engine's return (returnAttested,
// past the skip of an input that is not passed): while m verifies, a is not returned, its pass is not counted, and the
// issue's own state stays verifying. The control is the same rejection with the own state not verifying: a returns.
// Before the hold (Job daemon-go-87hp2) the rejection returned a and cleared the own state.
func TestARejectionOnTheAttestationFixtureReturnsNoInputWhileATaskVerifies(t *testing.T) {
	t.Parallel()
	for _, verifying := range []bool{true, false} {
		name := "m verifies"
		if !verifying {
			name = "control: nothing verifies"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "m", steps: []string{"implementer"}, agents: []claim.Agent{"impl-m"}, needs: []string{"c"}, state: record.TaskDone,
					place: record.TaskPlace{Kind: record.PlaceMerge}})
			pr := f.pulls["c"]
			seeded := reviewerRowOf(t, f.pool, f.issue.Key, "c")
			seeded.CompletedAt, seeded.Verdict = stepClock, "pass"
			seedPhase(t, f.pool, seeded)
			if verifying {
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), `update issues set issue_state = 'verifying' where key = $1`, f.issue.Key)
					return err
				})
			}
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)
			if a, c, m := before["a"], before["c"], before["m"]; a.State != record.TaskPassed || c.State != record.TaskRunning || c.StepWait != record.StepWaitNone ||
				m.State != record.TaskDone {
				t.Fatalf("premise: a = %s, c = %s waiting %q, m = %s; want a passed, c running with no wait, m done", a.State, c.State, c.StepWait, m.State)
			}
			if verifying && issueRecord(t, f.pool, f.issue.Key).OwnState != record.IssueVerifying {
				t.Fatalf("premise: the issue's own state = %q, want verifying", issueRecord(t, f.pool, f.issue.Key).OwnState)
			}
			mustTake(t, "the rejection of A", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
				State: "changes_requested", CommitID: "head-c", HeadSHA: "head-c", Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
			tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
			a, c := tasks["a"], tasks["c"]
			issue := issueRecord(t, f.pool, f.issue.Key)
			returned := a.State == record.TaskRunning || a.Counts.Pass != before["a"].Counts.Pass
			if !verifying {
				if !returned {
					t.Fatalf("control: with nothing verifying, the rejection did not return a: a = %s at %+v, pass %d", a.State, a.Place, a.Counts.Pass)
				}
				return
			}
			if returned || a.StepWait != record.StepWaitVerifying {
				t.Fatalf("while m verifies, after the rejection a = %s at %+v, pass %d (was %d), waiting for %q; want it held passed, waiting for the verifying",
					a.State, a.Place, a.Counts.Pass, before["a"].Counts.Pass, a.StepWait)
			}
			if c.StepWait != record.StepWaitVerifying || issue.OwnState != record.IssueVerifying {
				t.Fatalf("while m verifies, after the rejection c waits for %q and the issue's own state is %q; want c waiting for the verifying and the own state verifying",
					c.StepWait, issue.OwnState)
			}
		})
	}
}

// walkedReviewerBesideA walks m into its merge beside a, passed at head-a with its pull request #44
// open, and r, a reviewer of a with its own pull request #45 open at head-r, passed with its join
// holding a at head-a and its pass of a at head-a (walkedMergeBesideTasks). Where merged, m's own
// pull request merges and its retro reports, so m verifies.
func walkedReviewerBesideA(t *testing.T, merged bool) (*waitRig, uint64) {
	return walkedAttesterBesideA(t, merged, []string{"reviewer"}, []claim.Agent{"rev-r"})
}

func walkedAttesterBesideA(t *testing.T, merged bool, steps []string, agents []claim.Agent) (*waitRig, uint64) {
	t.Helper()
	rig, retroClaim, gen := walkedMergeBesideTasks(t, []planTask{
		{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		{id: "r", steps: steps, agents: agents, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(len(steps))},
	}, []string{"r"},
		record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44,
			Branch: claim.IssueBranch(waitRoot) + ".a", Base: "main", HeadSHA: "head-a", Failing: []string{}},
		record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 45,
			Branch: claim.IssueBranch(waitRoot) + ".r", Base: "main", HeadSHA: "head-r", Failing: []string{}})
	for pos := 2; pos <= len(steps); pos++ {
		seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "r", Kind: record.PlaceStep, Place: pos},
			agentClaim(t, waitRoot, agents[pos-1]), record.RunEntry{Entry: 1}, stepClock.Add(-time.Hour), false)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		if err := store.SetJoinedHeads(ctx, tx, waitRoot, gen, "r", "head-r", map[string]string{"a": "head-a"}); err != nil {
			return err
		}
		return store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: gen, Task: "a", Attester: "r",
			Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-r", Verdict: "pass"})
	})
	if merged {
		mergeOwnPullRequest(rig)
		mustTake(t, "m's retro report", reportRetro(rig, retroClaim, gen))
		if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying {
			t.Fatalf("after m's merge and its retro the issue's own state is %q, want verifying", issue.OwnState)
		}
	}
	return rig, gen
}

// reviewerBesideA is walkedReviewerBesideA with the record main's unguarded rejoin of r seeded:
// r running again at its review step, its start taken, no wait (rejoinReviewer).
func reviewerBesideA(t *testing.T, merged bool) *waitRig {
	t.Helper()
	rig, gen := walkedReviewerBesideA(t, merged)
	rejoinReviewer(t, rig, gen)
	return rig
}

// rejoinReviewer seeds r of walkedReviewerBesideA running again at its review step, its start
// taken, no wait: the record main's unguarded rejoin left, on a run of entry 2.
func rejoinReviewer(t *testing.T, rig *waitRig, gen uint64) {
	t.Helper()
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update plan_tasks set state = 'running', step_wait = '', step_wait_since = null
			where issue = $1 and generation = $2 and task = 'r'`, waitRoot, int64(gen))
		return err
	})
	seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "r", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, waitRoot, "rev-r"), record.RunEntry{Entry: 2}, stepClock, true)
	standAsRows(t, rig.pool, waitRoot)
}

// runningAgainAt seeds r of walkedAttesterBesideA running again at its step place, no wait, on an
// open run of entry 2 of agent, as rejoinReviewer seeds a reviewer at its one step.
func runningAgainAt(t *testing.T, rig *waitRig, gen uint64, place int, agent claim.Agent) {
	t.Helper()
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		if err := store.MoveTask(ctx, tx, storedTaskID(t, tx, store, waitRoot, gen, "r"), stepPlace(place), record.TaskRunning); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update plan_tasks set step_wait = '', step_wait_since = null
			where issue = $1 and generation = $2 and task = 'r'`, waitRoot, int64(gen))
		return err
	})
	seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "r", Kind: record.PlaceStep, Place: place},
		agentClaim(t, waitRoot, agent), record.RunEntry{Entry: 2}, stepClock, true)
	standAsRows(t, rig.pool, waitRoot)
}

// restartAfterFailedClaim fails the claim of r's agent of role, running at place, which holds r
// there, and restarts r at that place and entry: where m verifies, no task runs, so the issue
// stands held from r's step, and a person's todo releases it (releaseHeldRoot, restart); where m's
// pull request is still open, m runs, so the issue is not held, and the architect's retry releases
// r (retryOrEscalate, restart). It fails the test unless each of those holds and r then runs
// again at place on the same entry.
func restartAfterFailedClaim(t *testing.T, rig *waitRig, role claim.Role, agent claim.Agent, place int, merged bool) {
	t.Helper()
	apply := applyFactsRaw(t, rig.pool, rig.engine)
	entry := taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", role).Entry.Entry
	mustTake(t, "the failure of r's "+string(role), apply(string(agent)+"-failed", failedClaimOf(t, waitRoot, role, agent)))
	assertHeld(t, tasksOf(t, rig.pool, rig.engine, waitRoot), "r", stepPlace(place), "")
	held := rig.issue(waitRoot)
	if merged {
		if held.Phase != phase.Held || held.OwnState != record.IssueVerifying {
			t.Fatalf("after the failure of r's %s the issue stands in %s with own state %q, want held with own state verifying: m's merge still verifies",
				role, held.Phase, held.OwnState)
		}
		todo := personsTodo(waitRoot)
		todo.Seq = held.LastDispatchSeq + 1
		mustTake(t, "a person's todo on the held root", apply("todo", todo))
		if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying {
			t.Fatalf("after the todo the issue stands in %s with own state %q, want own state verifying: a person's restart of r ends no verifying",
				issue.Phase, issue.OwnState)
		}
	} else {
		if held.Phase == phase.Held {
			t.Fatalf("after the failure of r's %s the issue stands held, want it not held: m still runs", role)
		}
		mustTake(t, "the architect's retry of r", apply("retry-r", intake.RetryOrEscalate{Issue: waitRoot, Decision: intake.RetryDecision, Reason: "try r again"}))
	}
	if r := tasksOf(t, rig.pool, rig.engine, waitRoot)["r"]; r.State != record.TaskRunning || r.Place != stepPlace(place) {
		t.Fatalf("after its restart r = %s at %+v, want running again at step %d", r.State, r.Place, place)
	}
	if again := taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", role).Entry.Entry; again != entry {
		t.Fatalf("after its restart r's %s runs entry %d, want the entry %d it ran: a restart keeps the step's place and entry", role, again, entry)
	}
}
