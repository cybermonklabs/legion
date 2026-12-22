package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestConfirmedConflictTellsTheCurrentRoleOncePerHead(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		phase phase.Phase
		role  claim.Role
	}{
		{phase.Admitted, claim.RoleArchitect},
		{phase.Implementing, claim.RoleImplementer},
		{phase.Planning, claim.RolePlanner},
		{phase.Testing, claim.RoleTester},
		{phase.Reviewing, claim.RoleReviewer},
		{phase.Accepting, claim.RoleArchitect},
		{phase.Retro, claim.RoleImplementer},
	} {
		t.Run(string(tc.phase), func(t *testing.T) {
			status := PhaseStatus(tc.phase)
			if tc.phase == phase.Admitted {
				status = "in_progress"
			}
			pool := seedConflictIssue(t, tc.phase, status, settledGreen("ci"))
			var reads []string
			applyRefusingNothing(t, pool, readingEngine(&reads), basePushOntoMain)
			if !reflect.DeepEqual(reads, []string{"sjawhar/legion#42"}) {
				t.Errorf("base push in %s queued reads for %v, want [sjawhar/legion#42]", tc.phase, reads)
			}
			rules := &record.BaseRules{Required: []string{"ci"}}
			applyRefusingNothing(t, pool, readsAfter(0), conflictingRead(rules))
			assertRoleMessages(t, pool, key, nil)
			applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), conflictingRead(rules))
			pr := recordedPR(t, pool, key)
			if pr.MergeState != record.MergeStateDirty || pr.ConflictingHead != conflictHead || pr.MergeForward != nil {
				t.Fatalf("after confirmation, merge state = %s, conflict = %q, ask = %+v; want a confirmed conflict with no ask", pr.MergeState, pr.ConflictingHead, pr.MergeForward)
			}
			notice := func(head string) record.RoleMessage {
				return record.RoleMessage{Role: treeRoleToken(t, key, tc.role),
					Body: record.ConflictNotice(&record.PullRequest{Repo: pr.Repo, Number: pr.Number, HeadSHA: head, Base: pr.Base})}
			}
			assertRoleMessages(t, pool, key, []record.RoleMessage{notice(conflictHead)})

			// A repeated read and a clean answer followed by another conflict on the same head
			// do not tell the role again, even though the latter needs its own two reads.
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), conflictingRead(rules))
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.PullRequestMergeability{
				Repo: pr.Repo, Number: pr.Number, Base: pr.Base, HeadSHA: conflictHead,
				Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			push := basePushOntoMain
			push.After = "base-3"
			applyRefusingNothing(t, pool, readsAfter(4*time.Minute), push, conflictingRead(rules))
			applyRefusingNothing(t, pool, readsAfter(4*time.Minute+conflictConfirmWait), conflictingRead(rules))
			assertRoleMessages(t, pool, key, []record.RoleMessage{notice(conflictHead)})

			// With no required checks on this base, the new head also needs no merge forward.
			applyRefusingNothing(t, pool, readsAfter(6*time.Minute), intake.PullRequestSynchronized{
				Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: pr.Base, HeadSHA: forwardHead})
			next := conflictingRead(&record.BaseRules{})
			next.HeadSHA = forwardHead
			applyRefusingNothing(t, pool, readsAfter(6*time.Minute), next)
			applyRefusingNothing(t, pool, readsAfter(6*time.Minute+conflictConfirmWait), next)
			assertRoleMessages(t, pool, key, []record.RoleMessage{notice(conflictHead), notice(forwardHead)})
			if got := issuePhase(t, pool); got != tc.phase {
				t.Fatalf("after both conflicting heads, phase = %s, want %s", got, tc.phase)
			}
		})
	}
	t.Run("a merge request already covers the conflict", func(t *testing.T) {
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
		confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
		askedOnce(t, pool, phase.Implementing, "in_progress", record.ConflictCheckNotGreen, "", "ci")
		assertRoleMessages(t, pool, key, nil)
	})
	t.Run("a held tester is told on the tester topic", func(t *testing.T) {
		pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
		holdFrom(t, pool, key, phase.Testing)
		confirmsConflict(t, pool, &record.BaseRules{Strict: true})
		pr := recordedPR(t, pool, key)
		assertRoleMessages(t, pool, key, []record.RoleMessage{{
			Role: treeRoleToken(t, key, claim.RoleTester), Body: record.ConflictNotice(&pr),
		}})
	})
}

func TestDroppingAMergeRequestTellsTheImplementerOfTheConflict(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{})
	rules := &record.BaseRules{Required: []string{"ci"}}
	applyRefusingNothing(t, pool, readsAfter(0), conflictingRead(rules))
	applyRefusingNothing(t, pool, readsAfter(30*time.Second), intake.HandoffComplete{
		Generation: 1, Issue: key, Role: claim.RoleReviewer, Claim: wakeTokenOf(t, key, claim.RoleReviewer),
		Commit: conflictHead, Summary: "technical review finished", HandoffRecord: "review-1", HandoffVersion: 1,
	})
	applyRefusingNothing(t, pool, readsAfter(time.Minute), conflictingRead(rules))
	pr := recordedPR(t, pool, key)
	if ask, owed := record.OwedMergeForward(pr, storedIssue(t, pool, key), nil, phase.Reviewing); !owed || ask.Asked() != claim.RoleImplementer {
		t.Fatalf("merge request = %+v, owed = %t; want a request that covers the conflict", ask, owed)
	}
	assertRoleMessages(t, pool, key, nil)

	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.PullRequestReview{
		Repo: pr.Repo, Number: pr.Number, ID: 1, State: "changes_requested", CommitID: conflictHead,
		Author: testReviewApp, Body: "fix the defect in the change", Submitted: reviewerSubmitted(conflictHead),
		SubmittedAt: firstConflictRead.Add(2 * time.Minute),
	})
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("phase after requesting changes = %s, want implementing", got)
	}
	pr = recordedPR(t, pool, key)
	if pr.MergeForward != nil || pr.ConflictingHead != conflictHead {
		t.Fatalf("after the move back, merge request = %+v, conflict = %q; want a conflict with no request", pr.MergeForward, pr.ConflictingHead)
	}
	want := []record.RoleMessage{{Role: treeRoleToken(t, key, claim.RoleImplementer), Body: record.ConflictNotice(&pr)}}
	assertRoleMessages(t, pool, key, want)
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), conflictingRead(&record.BaseRules{}))
	assertRoleMessages(t, pool, key, want)
}

// A delivered notice is of its head alone (record.PullRequest.ConflictNotice): a head that moves
// away and comes back finds no delivery standing, so a conflict confirmed at it again tells the
// tester again. A delivery that survived the return would leave that conflict told to nobody.
func TestAHeadThatReturnsIsToldOfItsConflictAgain(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	rules := &record.BaseRules{Strict: true}
	confirmsConflict(t, pool, rules)
	pr := recordedPR(t, pool, key)
	notice := []record.RoleMessage{{Role: treeRoleToken(t, key, claim.RoleTester), Body: record.ConflictNotice(&pr)}}
	assertRoleMessages(t, pool, key, notice)
	conflictNoticeRowDelivered(t, pool, readsAfter(2*time.Minute))
	if got := recordedPR(t, pool, key).ConflictNotice; got == nil || !got.Delivered || got.Head != conflictHead {
		t.Fatalf("after its delivery the record's notice is %+v, want it delivered at %s", got, conflictHead)
	}

	for i, move := range []struct{ from, to string }{{conflictHead, forwardHead}, {forwardHead, conflictHead}} {
		applyRefusingNothing(t, pool, readsAfter(time.Duration(3+i)*time.Minute), intake.PullRequestSynchronized{
			Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: pr.Base, HeadSHA: move.to, Before: move.from})
		if got := recordedPR(t, pool, key); got.HeadSHA != move.to || got.ConflictNotice != nil {
			t.Fatalf("after the move from %s to %s the record stands at %s with notice %+v, want no notice",
				move.from, move.to, got.HeadSHA, got.ConflictNotice)
		}
	}
	applyRefusingNothing(t, pool, readsAfter(5*time.Minute), conflictingRead(rules))
	applyRefusingNothing(t, pool, readsAfter(5*time.Minute+conflictConfirmWait), conflictingRead(rules))
	assertRoleMessages(t, pool, key, notice)
}

// A merge GitHub made while the task works outside merging (merged) leaves the record no notice of a
// confirmed conflict (record.PullRequest.ConflictNotice), as it leaves no conflict: a merged pull
// request merges nothing more, so the notice tells of evidence the merge discarded. The merge names
// the conflicting head, so no move of the head clears the notice (putPullRequest), and the issue
// stays in testing, so no move out of the phase clears the record.
func TestAMergeOutsideMergingKeepsNoConflictNotice(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("ci"))
	rules := &record.BaseRules{Required: []string{"ci"}}
	applyRefusingNothing(t, pool, readsAfter(0), conflictingRead(rules))
	applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), conflictingRead(rules))
	told := recordedPR(t, pool, key)
	if told.ConflictingHead != conflictHead || told.ConflictNotice == nil || told.ConflictNotice.Head != conflictHead {
		t.Fatalf("UNKNOWN: before the merge the record holds conflicting head %q and notice %+v, want the conflict of %s confirmed and told: the test's premise",
			told.ConflictingHead, told.ConflictNotice, conflictHead)
	}
	engine := readsAfter(2 * time.Minute)
	applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: told.Repo, Number: told.Number,
		HeadSHA: conflictHead, MergeSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", MergedAt: engine.now()})
	pr := recordedPR(t, pool, key)
	if pr.State != record.PullRequestMerged || pr.HeadSHA != conflictHead {
		t.Fatalf("UNKNOWN: the record after the merge is %s at %s, want merged at %s: the test's premise", pr.State, pr.HeadSHA, conflictHead)
	}
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("UNKNOWN: after the merge the issue is in %s, want testing, a merge outside merging: the test's premise", got)
	}
	if pr.ConflictNotice != nil {
		t.Errorf("the merged record keeps the conflict notice %+v, want none", pr.ConflictNotice)
	}
}

// twoRepositoryTasks is twoAgentTasks at testing, with b's agents impl-b, test-b and rev-b, and a
// pull request the issue links (record.Store.ReplacePullRequestLinks), acme/other#45, open at b's
// head ownTaskHeadB on the issue's branch and confirmed conflicting with main: two repositories of
// the issue each hold an open pull request of that one number at that one head, b's own #45 in
// sjawhar/legion, the issue's repository, and the link in acme/other. The link is no task's,
// whatever its branch's name (record.StoredPlan.TaskOfBranch holds a task's branch to the issue's
// repository), so a's own pull request stays #42 in sjawhar/legion. Neither #45 holds a notice.
func twoRepositoryTasks(t *testing.T, pool *pgxpool.Pool) *Engine {
	t.Helper()
	engine := twoAgentTasks(t, pool, phase.Testing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
	link := record.PullRequestLink{Repo: "acme/other", Number: 45}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.ReplacePullRequestLinks(t.Context(), tx, "LEGION-208", []record.PullRequestLink{link})
	})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: link.Repo, Number: link.Number,
		Branch: claim.IssueBranch("LEGION-208"), Base: "main", HeadSHA: ownTaskHeadB, ConflictingHead: ownTaskHeadB, Failing: []string{}})
	linked, own := storedPullRequest(t, pool, link.Repo, link.Number), ownTaskPullRequest(t, pool, "a")
	if linked == nil || !linked.Linked || linked.Task != "" || own.Repo != "sjawhar/legion" || own.Number != 42 {
		t.Fatalf("premise: acme/other#45 is %+v and a's own pull request is %s#%d, want the link, no task's, and a's own #42 in sjawhar/legion",
			linked, own.Repo, own.Number)
	}
	return engine
}

// noticeOnItsOwnRowAlone fails the test unless, after what after names, the issue's pull request
// #45 in repo, read by its repository and number, holds the notice want, and its #45 in peer, read
// the same way at the same head, holds none; and unless each of tasks a's and b's own pull requests
// (ownTaskPullRequest) holds want where it is that row of repo and none otherwise.
func noticeOnItsOwnRowAlone(t *testing.T, pool *pgxpool.Pool, repo, peer string, want record.ConflictNoticeState, after string) {
	t.Helper()
	for _, of := range []string{repo, peer} {
		pr := storedPullRequest(t, pool, of, 45)
		if pr == nil || pr.Issue != "LEGION-208" || pr.HeadSHA != ownTaskHeadB {
			t.Fatalf("after %s, LEGION-208's row of %s#45 is %+v, want it at %s", after, of, pr, ownTaskHeadB)
		}
		switch {
		case of == repo && (pr.ConflictNotice == nil || *pr.ConflictNotice != want):
			t.Errorf("after %s, %s#45 holds the notice %+v, want %+v", after, repo, pr.ConflictNotice, want)
		case of == peer && pr.ConflictNotice != nil:
			t.Errorf("after %s, %s#45 holds the notice %+v, want none: the notice is of %s#45 alone, at the same number and head",
				after, peer, *pr.ConflictNotice, repo)
		}
	}
	for _, task := range []string{"a", "b"} {
		pr := ownTaskPullRequest(t, pool, task)
		told := pr.Repo == repo && pr.Number == 45
		switch {
		case told && (pr.ConflictNotice == nil || *pr.ConflictNotice != want):
			t.Errorf("after %s, %s's own #45 in %s holds the notice %+v, want %+v", after, task, repo, pr.ConflictNotice, want)
		case !told && pr.ConflictNotice != nil:
			t.Errorf("after %s, %s's own #%d in %s holds the notice %+v, want none: the notice is of %s#45 alone",
				after, task, pr.Number, pr.Repo, *pr.ConflictNotice, repo)
		}
	}
}

// Two repositories of the issue each hold an open pull request numbered 45 at ownTaskHeadB whose
// conflict with main is confirmed: task b's own in sjawhar/legion, the issue's repository, and a
// pull request the issue links in acme/other, which is no task's (twoRepositoryTasks). The conflict
// of one of them is told as the read that confirms it tells it (mergeability): its row read by its
// repository and number (Engine.pullRequest), the scope that row is read on (issueOfPullRequest),
// and tellConfirmedConflict on both. Its queued notice is then fenced (ConflictNoticeAt) and its
// delivered end at launch 1 recorded (ConflictNoticeEnded), as the daemon's executor delivers it
// (conflictNoticeRowDelivered). b's row is read on b's scope, whose tester's step test-b works, at
// testing, where b stands. The link is read on the scope of c, the task that merges
// (pullRequestScope, for a pull request no task holds), and told where c stands (conflictAt): c
// waits for a and b at no act, in admitted, which the architect works, so the notice goes to the
// architect that owns the issue, at admitted. The notice names that pull
// request's repository and number, and stays on that one pull request: its row holds the notice
// owned by its scope's recipient, the fence answers that row, its row then holds the notice
// delivered at launch 1, and the row of the other repository holds no notice throughout, nor does
// any task's own pull request but the told row. Each row is told in a run of its own.
//
// The faults it catches are a notice written by the issue, the number and the head alone (its
// control: record.Store.PutConflictNotice's update with no repository), which writes it on both
// rows at the assignment and at the delivered end, and a fence or a delivered end that reads one
// of the issue's rows of the notice's number (its control: replace PullRequestRowByNumber with a
// number-only read, retaining the pr.Issue == key ownership check), which answers one row for both
// notices, so that the other row's notice is neither fenced nor ended on its own row.
func TestAConflictNoticeOfOneRepositoryStaysOnItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, repo, peer, scope string
		at                      phase.Phase
		owner                   claim.Token
	}{
		{name: "the link in acme/other, on the scope of c, the task that merges", repo: "acme/other", peer: "sjawhar/legion", scope: "c",
			at: phase.Admitted, owner: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect))},
		{name: "b's own in sjawhar/legion, on b's scope", repo: "sjawhar/legion", peer: "acme/other", scope: "b",
			at: phase.Testing, owner: agentClaim(t, "LEGION-208", "test-b")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := twoRepositoryTasks(t, pool)

			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := engine.pullRequest(ctx, tx, tc.repo, 45)
				if err != nil {
					return err
				}
				if pr == nil {
					return fmt.Errorf("the record holds no row of %s#45", tc.repo)
				}
				s, ok, err := engine.issueOfPullRequest(ctx, tx, *pr)
				if err != nil {
					return err
				}
				if !ok || s.Task() != tc.scope {
					return fmt.Errorf("%s#45 is read on the scope of task %q (its issue recorded: %t), want task %s", tc.repo, s.Task(), ok, tc.scope)
				}
				return engine.tellConfirmedConflict(ctx, tx, s, pr)
			})
			told := record.ConflictDelivery{Generation: 1, Phase: tc.at, Repo: tc.repo, Number: 45, Head: ownTaskHeadB}
			if got := conflictDeliveries(t, pool); !reflect.DeepEqual(got, []record.ConflictDelivery{told}) {
				t.Fatalf("the conflict notices queued after %s#45's conflict was told are %+v, want %+v alone", tc.repo, got, told)
			}
			assigned := record.ConflictNoticeState{Head: ownTaskHeadB, Generation: 1, Phase: tc.at, Owner: tc.owner}
			noticeOnItsOwnRowAlone(t, pool, tc.repo, tc.peer, assigned, "the assignment")

			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				_, pr, err := ConflictNoticeAt(ctx, engine.store, tx, "LEGION-208", told, tc.owner)
				if err == nil && (pr == nil || pr.Repo != tc.repo || pr.Number != 45 || pr.HeadSHA != ownTaskHeadB) {
					t.Errorf("the fence of %s#45's queued notice answers the pull request %+v, want %s#45 at %s",
						tc.repo, pr, tc.repo, ownTaskHeadB)
				}
				return err
			})

			conflictNoticeRowDelivered(t, pool, engine)
			delivered := assigned
			delivered.Delivered, delivered.SentLaunch = true, 1
			noticeOnItsOwnRowAlone(t, pool, tc.repo, tc.peer, delivered, "the delivered end at launch 1")
		})
	}
}

// conflictNoticeRowDelivered is the daemon's executor delivering LEGION-208's one queued conflict
// notice to launch 1 of its owner's claim: under the fact lock (the project barrier) the row
// leaves the outbox, and the workflow records its delivered end (ConflictNoticeEnded).
func conflictNoticeRowDelivered(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		var payload []byte
		if err := tx.QueryRow(ctx, `delete from outbox where kind = $1 and issue = 'LEGION-208' and payload->'conflict' is not null returning payload`,
			string(record.OutboxKindRoleMessage)).Scan(&payload); err != nil {
			return err
		}
		var row record.RoleMessage
		if err := json.Unmarshal(payload, &row); err != nil {
			return err
		}
		return ConflictNoticeEnded(ctx, engine.store, tx, "LEGION-208", *row.Conflict, claim.Token(row.Role), true, 1, 0, engine.now())
	})
}

// At step the notice follows the role of the running step, which the phase alone does not name.
// On the task `implementer checker linter`, standing at the checker's step, a confirmed conflict
// that needs no merge (the one required check is green) tells the checker, on its own role topic
// and not the architect's (Walk.endingRole). The checker's pass then moves the task to the
// linter's step before that row is delivered: the issue stays at step, the notice moves to the
// linter, whose row the executor delivers, and the row addressed to the checker delivers nothing
// (tellConfirmedConflict and ConflictNoticeAt, by conflictStepLeft). A rule that keys the notice by
// the phase alone leaves it with the checker, whose step has ended, and tells the linter nothing.
func TestAConflictNoticeAtStepFollowsTheRunningStepsRole(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool, pr, toChecker := conflictAtTheCheckersStep(t)
	if pr.MergeForward != nil {
		t.Fatalf("the confirmed conflict asked a merge forward %+v, want none: the one required check is green", pr.MergeForward)
	}

	engine := readsAfter(conflictConfirmWait + time.Minute)
	checkersPass(t, pool, engine)
	toLinter := record.RoleMessage{Role: treeRoleToken(t, key, conflictLinter), Body: record.ConflictNotice(&pr)}
	assertRoleMessages(t, pool, key, []record.RoleMessage{toChecker, toLinter})
	if state := recordedPR(t, pool, key).ConflictNotice; state == nil || string(state.Owner) != toLinter.Role || state.Delivered {
		t.Fatalf("after the move to the linter's step the record's notice is %+v, want it addressed to %s and not delivered", state, toLinter.Role)
	}
	if delivers, want := conflictNoticeRowsDeliver(t, pool, engine), map[string]bool{toChecker.Role: false, toLinter.Role: true}; !reflect.DeepEqual(delivers, want) {
		t.Fatalf("the executor delivers the rows %v, want %v: the checker's step has ended, and the linter's runs", delivers, want)
	}
}

// A notice the checker received stays the checker's when the task moves on: a delivered notice
// does not move (tellConfirmedConflict), so the record's notice still names the checker's claim at
// step after the checker's pass moves the task to the linter's step. The checker's claim then
// launches again, and its launch queues the notice to it again (conflictNoticesAtLaunch,
// tellConflictAgain), since the record names it the notice's owner still. That row delivers
// nothing: the checker's step has ended. Nothing moved the row's addressee, so the record's own
// match passes it (matchesConflictNotice), and only the fence's read of the running step's role
// holds it back (ConflictNoticeAt, by conflictStepLeft). The control is the fence without that
// read, which delivers the row to the checker, whose step has ended.
func TestAConflictNoticeAtStepWhoseAddresseeStaysDeliversNothingOnceItsStepEnds(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool, _, toChecker := conflictAtTheCheckersStep(t)
	conflictNoticeRowDelivered(t, pool, readsAfter(conflictConfirmWait+time.Minute))

	engine := readsAfter(conflictConfirmWait + 2*time.Minute)
	checkersPass(t, pool, engine)
	if state := recordedPR(t, pool, key).ConflictNotice; state == nil || string(state.Owner) != toChecker.Role || !state.Delivered {
		t.Fatalf("after the move to the linter's step the record's notice is %+v, want it the checker's, delivered", state)
	}

	applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait+3*time.Minute), intake.ClaimReady{Issue: key, Role: conflictChecker, Launch: 2})
	assertRoleMessages(t, pool, key, []record.RoleMessage{toChecker})
	if delivers := conflictNoticeRowsDeliver(t, pool, engine); delivers[toChecker.Role] {
		t.Fatalf("the executor delivers the checker's row queued at its launch 2, want nothing: the checker's step has ended, and the linter's runs")
	}
}

// conflictChecker and conflictLinter are the roles of the deployment whose steps follow the
// implementer's on LEGION-208's task in the tests of a conflict notice at step
// (conflictAtTheCheckersStep).
const conflictChecker, conflictLinter claim.Role = "checker", "linter"

// conflictAtTheCheckersStep seeds LEGION-208 at step on the task `implementer checker linter`,
// its task at the checker's step with the checker's phase row, and confirms a conflict that needs
// no merge (the one required check is green), which queues one conflict notice, to the checker
// (Walk.endingRole). It answers the pool, the recorded pull request and that notice.
func conflictAtTheCheckersStep(t *testing.T) (*pgxpool.Pool, record.PullRequest, record.RoleMessage) {
	t.Helper()
	const key = "LEGION-208"
	pool := seedConflictIssueOn(t, phase.Step, "in_progress", settledGreen("ci"), func(pool *pgxpool.Pool) {
		seedStepsPlan(t, pool, key, 1, "implementer", string(conflictChecker), string(conflictLinter))
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, key, 1, "a"), stepPlace(2), record.TaskRunning)
		})
	})
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: conflictChecker, Claim: wakeTokenOf(t, key, conflictChecker), StepTask: "a", StepPlace: 2})
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	pr := recordedPR(t, pool, key)
	toChecker := record.RoleMessage{Role: treeRoleToken(t, key, conflictChecker), Body: record.ConflictNotice(&pr)}
	assertRoleMessages(t, pool, key, []record.RoleMessage{toChecker})
	return pool, pr, toChecker
}

// checkersPass applies the checker's pass of its step on LEGION-208, as engine reads the record,
// and holds the task to the linter's step after it.
func checkersPass(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	const key = "LEGION-208"
	result := complete(t, pool, engine, "the checker's pass", intake.HandoffComplete{Generation: 1, Issue: key, Role: conflictChecker,
		Claim: wakeTokenOf(t, key, conflictChecker), Summary: "checked", Verdict: "pass", Commit: conflictHead})
	if result.Refusal != nil {
		t.Fatalf("the checker's pass was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, key, phase.Step, stepPlace(3))
}

// conflictNoticeRowsDeliver is, by the claim each conflict notice LEGION-208's outbox holds is
// addressed to, whether the daemon's executor delivers that row as engine reads the record
// (ConflictNoticeAt).
func conflictNoticeRowsDeliver(t *testing.T, pool *pgxpool.Pool, engine *Engine) map[string]bool {
	t.Helper()
	const key = "LEGION-208"
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = $1 and issue = $2 and payload->'conflict' is not null order by id`,
		string(record.OutboxKindRoleMessage), key)
	if err != nil {
		t.Fatalf("read the conflict notice rows: %v", err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the conflict notice rows: %v", err)
	}
	delivers := map[string]bool{}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		for _, payload := range payloads {
			var row record.RoleMessage
			if err := json.Unmarshal(payload, &row); err != nil {
				return err
			}
			issue, _, err := ConflictNoticeAt(ctx, engine.store, tx, key, *row.Conflict, claim.Token(row.Role))
			if err != nil {
				return err
			}
			delivers[row.Role] = issue != nil
		}
		return nil
	})
	return delivers
}
