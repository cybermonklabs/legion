package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The tree of the tree-clear case: tcRoot runs with tcMember mid-merge. tcMember's own pull request
// is acme/widgets#42 at tcHead. tcWaiting is a root of its own that waits in the line.
const (
	tcRoot    = "LEGION-660"
	tcMember  = "LEGION-661"
	tcWaiting = "LEGION-750"
	tcPull    = 42
	tcHead    = "head-42"
)

// Through admission's real re-admission. A member stands at its merge: its merger
// called handoff_complete at the head of its own pull request #42, as its role does before it merges
// (prompts/roles/merger.md, step 2), so its merger's row is completed. Then GitHub's close of #42
// arrives in the run. It is the last open pull request of the member's set, so the daemon reads the
// member's branches, finds none open, and tells the architect `pr-closed-unmerged` (workflow's
// lastClosed). The record holds #42 closed.
//
//   - Control: the root is not reset. The closed row stands, the architect is told, and the member
//     stays at its merge.
//   - The reset: a person moves the root to backlog, so its tree lingers (workflow's beginLinger
//     queues the suspend of the member's claims, which the outbox runs), and back to todo inside the
//     linger. Admission re-admits the root (admit's readmit), whose ClearTreeGeneration keeps #42
//     closed, the own pull request of a member standing at its merge (record's keptAtMerge), and
//     empties each phases row's completion.
//
// After the reset the member must have a next move: a merger start queued, a notice, or the root's
// mark that its members are still owed their return (record.Issue.MembersOwed). A member standing
// at its merge with #42 gone and none of them stalls. Where the root waits in the line for a slot
// another issue took at the park, the mark is the move, and the root's promotion must then start
// the member's merger.
//
// The restart: the outbox runs that merger start (the claim resumes, its task given at the start's
// entry), and the merger takes its turn. It finds #42 closed and tells the architect, which the
// daemon does not hear; or it calls handoff_complete at #42's head before a merge GitHub then
// refuses, since #42 is closed (step 2 of its role); or it reopens #42, calls handoff_complete, and
// merges it. After that turn the member must not stand at its merge with #42 gone, its merger's row
// completed, nothing queued and no turn owed (workflow.PhaseWorkerOwedTurn, the store's half of the
// silence repair). The tree clear emptied the row's completion (record's ClearTreeGeneration), so the
// restarted merger is owed its turn.
func TestAMemberAtItsMergeWhoseOwnPullRequestClosedHasANextMoveAfterItsRootsReset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reset bool
		// waits has tcWaiting take the cap's one slot at the park, so the re-admitted root waits
		// in the line until tcWaiting is done.
		waits bool
		// restart delivers the merger start the re-admission queued and plays the merger's turn:
		// "silent" reports nothing, "closed" reports at the closed #42, "merged" reopens #42,
		// reports, and has GitHub merge it.
		restart string
	}{
		{name: "control: the root is not reset"},
		{name: "the root set back to todo inside its linger", reset: true},
		{name: "the root set back to todo inside its linger waits for a slot", reset: true, waits: true},
		{name: "the restarted merger finds #42 closed and reports nothing", reset: true, restart: "silent"},
		{name: "the restarted merger reports at the closed #42", reset: true, restart: "closed"},
		{name: "the restarted merger reopens #42, reports and merges it", reset: true, restart: "merged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			if tc.waits {
				seedWaiting(t, pool, tcWaiting, "A")
			}
			treeClearMemberClosed(t, pool, admission)
			if !tc.reset {
				_, held := treeClearPullState(t, pool)
				told := treeClearNotices(t, pool, 0)
				member := issue(t, pool, tcMember)
				starts := treeClearMergerStarts(t, pool, 0)
				t.Logf("control: #%d held %t; member in %s; notices %v; merger row completed %t; merger starts %+v",
					tcPull, held, member.Phase, told, !treeClearMergerCompletedAt(t, pool).IsZero(), starts)
				if !held || !treeClearTold(told, "pr-closed-unmerged") || member.Phase != phase.Merging || len(starts) != 0 {
					t.Fatalf("control: #%d held %t, notices %v, member in %s, merger starts %+v; want the closed row held, the architect told, the member at its merge and no merger start",
						tcPull, held, told, member.Phase, starts)
				}
				return
			}

			// The reviewer's row of tcMember waits on a deferred round, completed before the reset, so
			// the deferred-review read (record's DeferredReviewRows, deferred_review.go's dueReviewRows)
			// selects it: the control below shows the read can select a row of this member at all.
			treeClearSeedDeferredReview(t, pool)
			if !treeClearDeferredSelected(t, pool) {
				t.Fatalf("premise: the deferred-review read does not select %s's reviewer row waiting on a deferred round", tcMember)
			}
			applyFact(t, pool, admission, "root-backlog", intake.DispatchIssue{Key: tcRoot, ResolvedRepo: "acme/widgets", Seq: 2,
				Type: "issue.updated", Status: "backlog", Title: "root", Rank: "B", HandedOver: handed})
			if root := issue(t, pool, tcRoot); !root.Lingers() || root.Status != "backlog" {
				t.Fatalf("premise: the parked %s = %+v, want it lingering in backlog", tcRoot, root)
			}
			// The outbox runs the suspend the linger queued for the member's merger.
			if _, err := pool.Exec(context.Background(), `update claims set state = 'suspended', suspended_by = 'daemon' where token = $1`,
				string(roleToken(t, tcMember, claim.RoleMerger))); err != nil {
				t.Fatalf("suspend the merger's claim of %s as the outbox does: %v", tcMember, err)
			}
			top := treeClearOutboxTop(t, pool)
			mergerStartsBefore := treeClearMergerStarts(t, pool, 0)
			applyFact(t, pool, admission, "root-todo", intake.DispatchIssue{Key: tcRoot, ResolvedRepo: "acme/widgets", Seq: 3,
				Type: "issue.updated", Status: "todo", Title: "root", Rank: "B", HandedOver: handed})

			root := issue(t, pool, tcRoot)
			if root.Generation != 2 {
				t.Fatalf("premise: the re-admitted %s = %+v, want generation 2: the todo did not re-admit the root", tcRoot, root)
			}
			state, held := treeClearPullState(t, pool)
			member := issue(t, pool, tcMember)
			starts := treeClearMergerStarts(t, pool, top)
			told := treeClearNotices(t, pool, top)
			completed := !treeClearMergerCompletedAt(t, pool).IsZero()
			t.Logf("after the reset: root generation %d in %s, slot %t, members owed %t; #%d held %t (%s); member %s in %s at generation %d, status %s; "+
				"merger row completed %t; merger starts before the todo %d, queued by it %+v; notices queued by it %v",
				root.Generation, root.Phase, holdsSlot(t, pool, tcRoot), root.MembersOwed, tcPull, held, state, member.Key, member.Phase,
				member.Generation, member.Status, completed, len(mergerStartsBefore), starts, told)
			if member.Phase == phase.Merging && !held && len(starts) == 0 && len(told) == 0 && !root.MembersOwed {
				t.Fatalf("%s stands at its merge with #%d gone, its merger's row completed %t and nothing owed: no merger start, no notice, no members' return",
					tcMember, tcPull, completed)
			}
			// The clear keeps the closed #42 of the member standing at its merge. It empties the
			// completion of each phases row with its handoff, as workflow's clearHandoff does at a
			// step's next start, so the merger's row reads the zero completion and no decision of a row
			// so cleared, compared with one written that way.
			mergerAt, mergerNoDecision := treeClearRowState(t, pool, claim.RoleMerger)
			clearedAt, clearedNoDecision := treeClearHandoffClearedState(t, pool)
			t.Logf("after the reset: #%d %s held %t; merger row completed_at %v, decision null %t; a row with its handoff cleared: completed_at %v, decision null %t",
				tcPull, state, held, mergerAt, mergerNoDecision, clearedAt, clearedNoDecision)
			if !held || state != string(record.PullRequestClosed) {
				t.Fatalf("after the reset the record holds #%d %t (%s); want it kept closed: its member stands at its merge", tcPull, held, state)
			}
			if !mergerAt.Equal(clearedAt) || mergerNoDecision != clearedNoDecision || !clearedNoDecision {
				t.Fatalf("after the reset the merger's row reads completed_at %v, decision null %t; want what a row with its handoff cleared reads: %v, %t",
					mergerAt, mergerNoDecision, clearedAt, clearedNoDecision)
			}
			// The deferred-review read reads `completed_at <= $3 and decision ? 'deferredStuck'`, so a
			// zero completion is selected wherever a deferral stands: the clear's null decision is what
			// keeps the cleared reviewer row out. Control: with the deferral written back on the
			// cleared row, the read selects it.
			reviewerAt, reviewerNoDecision := treeClearRowState(t, pool, claim.RoleReviewer)
			if !reviewerAt.Equal(clearedAt) || !reviewerNoDecision || treeClearDeferredSelected(t, pool) {
				t.Fatalf("after the reset the reviewer's row reads completed_at %v, decision null %t, selected by the deferred-review read %t; want it cleared and not selected",
					reviewerAt, reviewerNoDecision, treeClearDeferredSelected(t, pool))
			}
			treeClearSetDeferral(t, pool, true)
			if !treeClearDeferredSelected(t, pool) {
				t.Fatalf("control: with its deferral written back, the cleared reviewer row of %s is not selected by the deferred-review read; the check cannot select it", tcMember)
			}
			treeClearSetDeferral(t, pool, false)
			t.Logf("control: the cleared reviewer row is selected by the deferred-review read only with its deferral written back")
			if tc.restart != "" {
				treeClearRestart(t, pool, admission, top, tc.restart)
				return
			}
			if !tc.waits {
				return
			}
			if holdsSlot(t, pool, tcRoot) || !root.MembersOwed || len(starts) != 0 {
				t.Fatalf("premise: the re-admitted %s holds a slot %t, owes its members %t, with merger starts %+v; want it waiting in the line, owing them, none started",
					tcRoot, holdsSlot(t, pool, tcRoot), root.MembersOwed, starts)
			}
			applyFact(t, pool, admission, "waiting-done", intake.DispatchIssue{Key: tcWaiting, ResolvedRepo: "acme/widgets", Seq: 2,
				Type: "issue.updated", Status: "done", Title: tcWaiting, Rank: "A"})
			root = issue(t, pool, tcRoot)
			starts = treeClearMergerStarts(t, pool, top)
			t.Logf("after %s's done: root slot %t, members owed %t; merger starts queued since the todo %+v",
				tcWaiting, holdsSlot(t, pool, tcRoot), root.MembersOwed, starts)
			if !holdsSlot(t, pool, tcRoot) || root.MembersOwed || len(starts) == 0 {
				t.Fatalf("after %s's done the root holds a slot %t and owes its members %t, with merger starts %+v; want it promoted and %s's merger started",
					tcWaiting, holdsSlot(t, pool, tcRoot), root.MembersOwed, starts, tcMember)
			}
		})
	}
}

// A takeover moves lifecycle membership before it moves the open run's environment. The old
// root's readmission must not reset or start that member, and the new root's must resume the
// same run after a park, not replace the run on its own new generation.
func TestReadmissionOfATakenOverMembersRoots(t *testing.T) {
	t.Parallel()
	const manager = "LEGION-662"
	const operation = "3ae6dd72-0c24-4408-b826-fc10ba2f3d93"
	for _, root := range []string{tcRoot, manager} {
		t.Run(root, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			admission := New(records, engine, 2, testProject, nil)
			admission.now = func() time.Time { return fixedNow }
			treeClearMemberClosed(t, pool, admission)
			seedSlotted(t, pool, manager, "A")
			seedGate(t, pool, record.DesignGate{Issue: manager, ArtifactID: "artifact-662", LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
			seedGate(t, pool, record.DesignGate{Issue: tcMember, ArtifactID: "artifact-661", LatestVersion: 2})
			token := roleToken(t, tcMember, claim.RoleMerger)
			// The closed-pull-request fixture may have already ended a merge attempt.
			// Open a real attempt before parking either root. A merge can still land
			// inside this test's unexpired linger, so that park must leave its run open.
			inTx(t, pool, func(tx pgx.Tx) {
				open, err := records.OpenRuns(ctx, tx, []string{tcMember})
				if err != nil {
					t.Fatal(err)
				}
				for _, run := range open {
					if run.Role == claim.RoleMerger {
						if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
							t.Fatal(err)
						}
					}
				}
				at := fixedNow.Add(-time.Minute)
				place := record.TaskPlace{Kind: record.PlaceMerge}
				task := storedTaskID(t, tx, records, tcMember, 1, "default")
				if _, err := records.StartRun(ctx, tx, task, place, record.RunStart{Claim: token, StartedAt: at,
					Entry: record.RunEntry{Entry: 7, Task: "Finish the merge already underway"},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(tcMember, 1, ref.Place(), ref.Starts()), Generation: 1,
							Task: task.String(), Kind: place.Kind, Role: string(claim.RoleMerger), Agent: string(token), StartedAt: &at}
					},
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, `update claims set given_entry = 7 where token = $1`, token); err != nil {
					t.Fatal(err)
				}
			})
			park := func() {
				applyFact(t, pool, admission, "park", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets",
					Seq: 10, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "B", HandedOver: handed})
				if got := issue(t, pool, root); got.Status != "backlog" || !record.Lingering(got, fixedNow) {
					t.Fatalf("premise: %s in %s, linger deadline %v; want backlog and an unexpired linger", root, got.Status, got.LingerUntil)
				}
			}
			if root == tcRoot {
				park()
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if err := records.PutTakeIn(ctx, tx, record.TakeIn{Operation: operation, Issue: tcMember, Tree: manager,
					Parent: manager, ExpectedParent: record.ParentOf(tcRoot), Kind: record.TakeInKindTakeover,
					State: record.TakeInTaken, Issues: []string{tcMember}}); err != nil {
					t.Fatal(err)
				}
				if err := records.PutIssueManager(ctx, tx, tcMember, record.Manager{Tree: manager, ManagedAway: true,
					Operation: operation}); err != nil {
					t.Fatal(err)
				}
				if err := records.PutTakeoverReading(ctx, tx, tcMember, manager, "in_progress", 3); err != nil {
					t.Fatal(err)
				}
			})
			if root == manager {
				park()
			}
			if _, err := pool.Exec(ctx, `update claims set state = 'suspended', suspended_by = 'daemon' where token = $1`, token); err != nil {
				t.Fatal(err)
			}
			readRun := func() record.Run {
				t.Helper()
				var run record.Run
				inTx(t, pool, func(tx pgx.Tx) {
					runs, err := records.OpenRuns(ctx, tx, []string{tcMember})
					if err != nil {
						t.Fatal(err)
					}
					if len(runs) != 1 || runs[0].Claim != token {
						t.Fatalf("open runs of %s = %+v; want its one merger attempt", tcMember, runs)
					}
					run = runs[0]
				})
				return run
			}
			before := readRun()
			completed := treeClearMergerCompletedAt(t, pool)
			if before.Entry.Entry != 7 || before.Entry.Task != "Finish the merge already underway" || completed.IsZero() {
				t.Fatalf("premise: merger entry %+v, completed at %v; want the recorded attempt and handoff", before.Entry, completed)
			}
			top := treeClearOutboxTop(t, pool)
			applyFact(t, pool, admission, "reopen", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets",
				Seq: 11, Type: "issue.updated", Status: "todo", Title: "root", Rank: "B", HandedOver: handed})
			if got := issue(t, pool, root); got.Generation != 2 || got.Lingers() || got.MembersOwed {
				t.Fatalf("reopened %s = generation %d, lingering %t, members owed %t; want its own new run with its members' return settled",
					root, got.Generation, got.Lingers(), got.MembersOwed)
			}
			member := issue(t, pool, tcMember)
			if member.Tree != tcRoot || member.Managing != manager || !member.ManagedAway || member.Generation != 1 || member.Phase != phase.Merging {
				t.Errorf("member after reopening %s = %+v; want original environment and generation, still merging under %s", root, member, manager)
			}
			if after := readRun(); after.Ref != before.Ref || after.Entry != before.Entry {
				t.Errorf("reopening %s changed the member's attempt from %+v / %+v to %+v / %+v", root, before.Ref, before.Entry, after.Ref, after.Entry)
			}
			if after := treeClearMergerCompletedAt(t, pool); !after.Equal(completed) {
				t.Errorf("reopening %s changed the member's handoff completion from %v to %v", root, completed, after)
			}
			if state, held := treeClearPullState(t, pool); !held || state != string(record.PullRequestClosed) {
				t.Errorf("reopening %s changed the member's pull request: state %q, present %t", root, state, held)
			}
			if gate := storedGate(t, pool, tcMember); gate.LatestVersion != 2 {
				t.Errorf("reopening %s changed the member's gate: %+v", root, gate)
			}
			starts := treeClearMergerStarts(t, pool, top)
			if root == tcRoot {
				if len(starts) != 0 {
					t.Fatalf("old root's todo started the moved merger: %+v", starts)
				}
			} else if len(starts) != 1 || starts[0].tree != tcRoot || starts[0].generation != 1 || starts[0].entry != 7 ||
				starts[0].readmittedBy != manager {
				t.Fatalf("managing root's todo queued %+v; want one resume of entry 7 in the old environment at generation 1", starts)
			}
		})
	}
}

// treeClearMemberClosed records the running tree and applies the close of the member's own pull
// request. tcRoot holds the cap's one slot at admitted with its design gate opened (as
// readmitted_members_test.go's runningTree records its root). tcMember stands in merging at
// generation 1, its run started two hours before the close. Its merger's claim is at work, and its
// merger's row is completed at tcHead, as its handoff_complete before the merge leaves it. #42 is
// open at tcHead. Then GitHub closes #42 an hour before fixedNow, after the run's start, and the
// daemon's read of the member's branches finds none open.
func treeClearMemberClosed(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	seedSlottedInPhase(t, pool, testProject, tcRoot, "B", phase.Admitted, func(root *record.Issue) {
		root.Title, root.DispatchStatus, root.LastDispatchSeq = "root", "in_progress", 1
	})
	approved := 3
	seedGate(t, pool, record.DesignGate{Issue: tcRoot, ArtifactID: "artifact-660", LatestVersion: 3, ApprovedVersion: &approved, EverOpened: true})
	parent := tcRoot
	putIssue(t, pool, record.Issue{Key: tcMember, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: tcMember, Tree: tcRoot, Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B1", LastDispatchSeq: 1})
	putClaimRow(t, pool, tcRoot, tcMember, "", claim.RoleMerger, 1, "working")
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		if err := records.MarkRunStarted(ctx, tx, tcMember, 1, tcRoot, fixedNow.Add(-2*time.Hour), false); err != nil {
			t.Fatalf("start the run of %s: %v", tcMember, err)
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: tcMember, Repo: "acme/widgets", Number: tcPull,
			Branch: "legion/" + tcMember, Base: "main", HeadSHA: tcHead, Generation: 1, State: record.PullRequestOpen, Failing: []string{}}); err != nil {
			t.Fatalf("seed #%d of %s: %v", tcPull, tcMember, err)
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: tcMember, Role: claim.RoleMerger, Claim: roleToken(t, tcMember, claim.RoleMerger),
			HandoffCommit: tcHead, HandoffRecord: "merger-661", HandoffVersion: 1,
			Summary: fmt.Sprintf("Merging acme/widgets#%d at %s.", tcPull, tcHead), CompletedAt: fixedNow.Add(-90 * time.Minute)}); err != nil {
			t.Fatalf("seed the merger's handoff_complete of %s: %v", tcMember, err)
		}
	})
	if treeClearMergerCompletedAt(t, pool).IsZero() {
		t.Fatalf("premise: the merger's row of %s is not completed", tcMember)
	}
	made := fixedNow.Add(-time.Hour)
	if _, err := applyRankedFact(t, context.Background(), pool, "github", "closed-42", intake.PullRequestClosed{Repo: "acme/widgets", Number: tcPull,
		HeadSHA: tcHead, UpdatedAt: made, ClosedAt: made}, admission.engine, admission); err != nil {
		t.Fatalf("apply the close of #%d: %v", tcPull, err)
	}
	var id int64
	var payload []byte
	if err := pool.QueryRow(context.Background(), `select id, payload from outbox where issue = $1 and kind = $2 order by id`,
		tcMember, string(record.OutboxKindPullRequestBranchRead)).Scan(&id, &payload); err != nil {
		t.Fatalf("premise: the close of #%d queued no read of %s's branches: %v", tcPull, tcMember, err)
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKindPullRequestBranchRead, Issue: tcMember, Payload: payload})
	if err != nil {
		t.Fatalf("decode the branch read row %d of %s: %v", id, tcMember, err)
	}
	read := decoded.(record.PullRequestBranchRead)
	if _, err := pool.Exec(context.Background(), "delete from outbox where id = $1", id); err != nil {
		t.Fatalf("end the branch read row %d of %s: %v", id, tcMember, err)
	}
	if _, err := applyRankedFact(t, context.Background(), pool, "outbox", fmt.Sprintf("branch-read:%s:%d", tcMember, id),
		intake.PullRequestBranchReadDone{Issue: tcMember, Generation: read.Generation, Repo: read.Repo, Number: read.Number},
		admission.engine, admission); err != nil {
		t.Fatalf("apply the read of %s's branches: %v", tcMember, err)
	}
}

// treeClearPullState is the state the record holds of #42, and whether it holds a row of it.
func treeClearPullState(t *testing.T, pool *pgxpool.Pool) (string, bool) {
	t.Helper()
	var state string
	err := pool.QueryRow(context.Background(), `select state from pull_requests where repo = 'acme/widgets' and number = $1`, tcPull).Scan(&state)
	if err == pgx.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatalf("read #%d: %v", tcPull, err)
	}
	return state, true
}

// treeClearMergerCompletedAt is the newest completion the merger's phases rows of tcMember hold,
// the zero time for none. completed_at is never null: the column's default, Go's zero time, is a
// row with no completion (migration 0026_phase_completed_at), so a test of `is not null` passes
// every row.
func treeClearMergerCompletedAt(t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	var at time.Time
	if err := pool.QueryRow(context.Background(), `select coalesce(max(completed_at), '0001-01-01 00:00:00+00') from phases
		where issue = $1 and role = $2`, tcMember, string(claim.RoleMerger)).Scan(&at); err != nil {
		t.Fatalf("read the merger's row of %s: %v", tcMember, err)
	}
	if at.Year() <= 1 {
		return time.Time{}
	}
	return at.UTC()
}

// treeClearRestart delivers the merger start the re-admission queued after the outbox row of id
// since, as the outbox runs it: the row goes, and the merger's claim resumes at work, given the
// start's entry. Then the merger's turn: it reports nothing the daemon hears ("silent": it finds
// #42 closed and tells the architect, merger.md's "If none fits"), or it reports again through the
// completion route (asTheDaemon) at the closed #42 ("closed"), or it reopens #42, reports, and
// GitHub merges #42 ("merged"). It fails where the member is left at its merge with #42 gone, its
// merger's row completed, nothing queued since the delivery and no turn owed. Its control clears
// the completion of the merger's row, the write no line makes at the restart, and fails unless the
// silence repair's store half then reads a turn owed, so a reading of no turn owed is the row's.
func treeClearRestart(t *testing.T, pool *pgxpool.Pool, admission *Admission, since int64, outcome string) {
	t.Helper()
	ctx := context.Background()
	token := roleToken(t, tcMember, claim.RoleMerger)
	var id int64
	var payload []byte
	if err := pool.QueryRow(ctx, `select id, payload from outbox where issue = $1 and kind = 'supervise' and id > $2
		and payload->>'op' = 'start' and payload->>'role' = $3 and coalesce(payload->>'task', '') <> '' order by id`,
		tcMember, since, string(claim.RoleMerger)).Scan(&id, &payload); err != nil {
		t.Fatalf("premise: no merger start of %s to deliver: %v", tcMember, err)
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKindSupervise, Issue: tcMember, Payload: payload})
	if err != nil {
		t.Fatalf("decode the merger start %d of %s: %v", id, tcMember, err)
	}
	start := decoded.(record.SuperviseRequest)
	if _, err := pool.Exec(ctx, "delete from outbox where id = $1", id); err != nil {
		t.Fatalf("run the merger start %d of %s: %v", id, tcMember, err)
	}
	if _, err := pool.Exec(ctx, `update claims set state = 'working', suspended_by = '', given_entry = $2, last_start_row = $3 where token = $1`,
		string(token), start.Entry, id); err != nil {
		t.Fatalf("resume the merger's claim of %s as the start does: %v", tcMember, err)
	}
	t.Logf("restart: delivered the merger start %d (entry %d, generation %d); merger row completed at %v; rows %s; runs %s; turn owed %t",
		id, start.Entry, start.Generation, treeClearMergerCompletedAt(t, pool), treeClearMergerRows(t, pool), treeClearMergerRuns(t, pool),
		treeClearOwedTurn(t, pool, admission))
	if outcome == "merged" {
		if _, err := applyRankedFact(t, ctx, pool, "github", "reopened-42", intake.PullRequestOpened{Repo: "acme/widgets", Number: tcPull,
			Branch: "legion/" + tcMember, Base: "main", HeadSHA: tcHead, UpdatedAt: fixedNow.Add(time.Minute), Reopened: true},
			admission.engine, admission); err != nil {
			t.Fatalf("apply the reopen of #%d: %v", tcPull, err)
		}
		state, held := treeClearPullState(t, pool)
		t.Logf("restart: after the merger's reopen #%d held %t (%s)", tcPull, held, state)
	}
	reported := treeClearOutboxTop(t, pool)
	if outcome != "silent" {
		result, err := applyRankedFact(t, ctx, pool, "api", "merger-again", intake.HandoffComplete{Issue: tcMember, Role: claim.RoleMerger,
			Claim: token, Generation: 1, Entry: start.Entry, Commit: tcHead,
			Summary: fmt.Sprintf("Merging acme/widgets#%d at %s.", tcPull, tcHead)}, admission.engine, admission)
		if err != nil {
			t.Fatalf("apply the merger's second handoff_complete: %v", err)
		}
		refusal := ""
		if result.Refusal != nil {
			refusal = fmt.Sprintf("%+v", *result.Refusal)
		}
		t.Logf("restart: the merger's second handoff_complete: refusal %q, duplicate %t; merger row completed at %v; rows %s",
			refusal, result.Duplicate, treeClearMergerCompletedAt(t, pool), treeClearMergerRows(t, pool))
	}
	if outcome == "merged" {
		if _, err := applyRankedFact(t, ctx, pool, "github", "merged-42", intake.PullRequestMerged{Repo: "acme/widgets", Number: tcPull,
			MergeSHA: "merge-42", HeadSHA: tcHead, Base: "main", MergedAt: fixedNow.Add(2 * time.Minute)}, admission.engine, admission); err != nil {
			t.Fatalf("apply the merge of #%d: %v", tcPull, err)
		}
	}
	// The merger's turn ends.
	if _, err := pool.Exec(ctx, `update claims set state = 'idle' where token = $1`, string(token)); err != nil {
		t.Fatalf("end the merger's turn on %s: %v", tcMember, err)
	}
	member := issue(t, pool, tcMember)
	state, held := treeClearPullState(t, pool)
	completedAt := treeClearMergerCompletedAt(t, pool)
	owed := treeClearOwedTurn(t, pool, admission)
	starts := treeClearMergerStarts(t, pool, reported)
	told := treeClearNotices(t, pool, reported)
	t.Logf("restart (%s): member in %s, status %s; #%d held %t (%s); merger row completed at %v; turn owed %t; merger starts queued since the delivery %+v; notices %v; runs %s",
		outcome, member.Phase, member.Status, tcPull, held, state, completedAt, owed, starts, told, treeClearMergerRuns(t, pool))
	stalled := member.Phase == phase.Merging && !held && !completedAt.IsZero() && len(starts) == 0 && len(told) == 0 && !owed
	if member.Phase == phase.Merging {
		if _, err := pool.Exec(ctx, `update phases set completed_at = '0001-01-01 00:00:00+00' where issue = $1 and role = $2`,
			tcMember, string(claim.RoleMerger)); err != nil {
			t.Fatalf("control: clear the completion of the merger's row of %s: %v", tcMember, err)
		}
		if !treeClearOwedTurn(t, pool, admission) {
			t.Fatalf("control: with the completion of its merger's row cleared %s's merger is still owed no turn; the check cannot read an owed turn", tcMember)
		}
		t.Logf("control: with the completion of the merger's row cleared, the merger is owed a turn")
	}
	if stalled {
		t.Fatalf("after the restart (%s) %s stands at its merge with #%d gone, its merger's row completed at %v and nothing owed: no merger start, no notice, no turn",
			outcome, tcMember, tcPull, completedAt)
	}
	if outcome == "merged" && member.Phase == phase.Merging {
		t.Fatalf("after the merge of #%d %s still stands in merging, want it moved on by the merge", tcPull, tcMember)
	}
	// #42 kept closed. Silent: the clear emptied the completion, so the restarted merger is owed its
	// turn. Closed: the architect holds the close's pr-closed-unmerged and no merger turn starts after
	// the merger's report.
	switch outcome {
	case "silent":
		if !held || state != string(record.PullRequestClosed) || !owed {
			t.Fatalf("after the restart (silent) #%d held %t (%s), the merger owed a turn %t; want #%d kept closed and the restarted merger owed its turn",
				tcPull, held, state, owed, tcPull)
		}
	case "closed":
		all := treeClearNotices(t, pool, 0)
		if !held || state != string(record.PullRequestClosed) || !treeClearTold(all, "pr-closed-unmerged") || len(starts) != 0 {
			t.Fatalf("after the restart (closed) #%d held %t (%s), notices %v, merger starts since the report %+v; want #%d kept closed, the architect told and no merger start",
				tcPull, held, state, all, starts, tcPull)
		}
	}
}

// treeClearMergerRows is each phases row of tcMember's merger: its step, handoff commit and
// completion.
func treeClearMergerRows(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select format('[step %s/%s commit %L completed %s]', step_task, step_place, handoff_commit, completed_at)
		from phases where issue = $1 and role = $2 order by step_task, step_place`, tcMember, string(claim.RoleMerger))
	if err != nil {
		t.Fatalf("read the merger rows of %s: %v", tcMember, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the merger rows of %s: %v", tcMember, err)
	}
	return fmt.Sprint(read)
}

// treeClearMergerRuns is each run of tcMember's merger: its place, mark and entry.
func treeClearMergerRuns(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var out []string
	inTx(t, pool, func(tx pgx.Tx) {
		runs, err := record.NewStore().EntryRuns(context.Background(), tx, []string{tcMember})
		if err != nil {
			t.Fatalf("read the runs of %s: %v", tcMember, err)
		}
		for _, run := range runs {
			if run.Role == claim.RoleMerger {
				out = append(out, fmt.Sprintf("[%v mark %v entry %d]", run.Ref, run.Mark, run.Entry.Entry))
			}
		}
	})
	return fmt.Sprint(out)
}

// treeClearOwedTurn is whether tcMember's merger is still owed a turn by the silence repair's
// store half (workflow.PhaseWorkerOwedTurn), on the merger's row with the newest completion.
func treeClearOwedTurn(t *testing.T, pool *pgxpool.Pool, admission *Admission) bool {
	t.Helper()
	var owed bool
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		member, err := records.Issue(ctx, tx, tcMember)
		if err != nil || member == nil {
			t.Fatalf("read %s: %v", tcMember, err)
		}
		rows, err := records.Phases(ctx, tx, tcMember)
		if err != nil {
			t.Fatalf("read the rows of %s: %v", tcMember, err)
		}
		var row record.PhaseRow
		for _, r := range rows {
			if r.Role == claim.RoleMerger && (row.Role == "" || r.CompletedAt.After(row.CompletedAt)) {
				row = r
			}
		}
		if owed, err = workflow.PhaseWorkerOwedTurn(ctx, records, admission.engine.RepositoryRenames(), tx, *member, phase.Merging, row); err != nil {
			t.Fatalf("read whether the merger of %s is owed a turn: %v", tcMember, err)
		}
	})
	return owed
}

// treeClearOutboxTop is the id of the outbox's newest row, 0 for none.
func treeClearOutboxTop(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var top int64
	if err := pool.QueryRow(context.Background(), "select coalesce(max(id), 0) from outbox").Scan(&top); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	return top
}

// treeClearStart is a merger start of tcMember: its generation, phase and task, and whether it is a
// resume task and names a re-admission.
type treeClearStart struct {
	tree         string
	entry        int64
	generation   uint64
	phase        phase.Phase
	resume       bool
	readmitted   bool
	readmittedBy string
	task         string
}

// treeClearMergerStarts is each supervise start of tcMember's merger queued after the outbox row of
// id since that carries work (no news-only start), oldest first.
func treeClearMergerStarts(t *testing.T, pool *pgxpool.Pool, since int64) []treeClearStart {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, payload from outbox where issue = $1 and kind = 'supervise' and id > $2
		and payload->>'op' = 'start' and payload->>'role' = $3 order by id`, tcMember, since, string(claim.RoleMerger))
	if err != nil {
		t.Fatalf("read the merger starts of %s: %v", tcMember, err)
	}
	defer rows.Close()
	var starts []treeClearStart
	for rows.Next() {
		var id int64
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			t.Fatalf("scan a merger start of %s: %v", tcMember, err)
		}
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKindSupervise, Issue: tcMember, Payload: payload})
		if err != nil {
			t.Fatalf("decode the merger start %d of %s: %v", id, tcMember, err)
		}
		start := decoded.(record.SuperviseRequest)
		if start.News {
			continue
		}
		var readmittedBy string
		if start.Readmission != nil {
			readmittedBy = start.Readmission.Issue
		}
		starts = append(starts, treeClearStart{tree: start.Tree, entry: start.Entry, generation: start.Generation, phase: start.Phase,
			resume: start.ResumeTask, readmitted: start.Readmission != nil, readmittedBy: readmittedBy, task: start.Task})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the merger starts of %s: %v", tcMember, err)
	}
	return starts
}

// treeClearNotices is the kind of each notice of tcMember queued after the outbox row of id since,
// oldest first.
func treeClearNotices(t *testing.T, pool *pgxpool.Pool, since int64) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload->>'kind' from outbox where issue = $1 and kind = $2 and id > $3 order by id`,
		tcMember, string(record.OutboxKindNotice), since)
	if err != nil {
		t.Fatalf("read the notices of %s: %v", tcMember, err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the notices of %s: %v", tcMember, err)
	}
	return kinds
}

// treeClearTold says whether kinds holds kind.
func treeClearTold(kinds []string, kind string) bool {
	for _, k := range kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// treeClearDeferral is the deferred round tcMember's reviewer row waits on in the control of the
// deferred-review read.
var treeClearDeferral = &record.ReviewDecision{DeferredStuck: &record.DeferredReviewStuck{Repo: "acme/widgets", Number: tcPull, Head: tcHead,
	HandoffRecord: "reviewer-661", HandoffVersion: 1}}

// treeClearSeedDeferredReview writes tcMember's reviewer row completed at tcHead before the reset and
// waiting on a deferred round (record.ReviewDecision.DeferredStuck), which only the daemon's entry
// sweep reads (the workflow's HasDeferredReviewDue, on its tick), so no fact of the test reads it.
func treeClearSeedDeferredReview(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: tcMember, Role: claim.RoleReviewer,
			Claim: roleToken(t, tcMember, claim.RoleReviewer), HandoffCommit: tcHead, HandoffRecord: "reviewer-661", HandoffVersion: 1,
			Decision: treeClearDeferral, CompletedAt: fixedNow.Add(-100 * time.Minute)}); err != nil {
			t.Fatalf("seed the deferred review of %s: %v", tcMember, err)
		}
	})
}

// treeClearDeferredSelected says whether the deferred-review read (record.Store.DeferredReviewRows,
// the query of deferred_review.go's dueReviewRows) selects tcMember's reviewer row, completed by
// fixedNow.
func treeClearDeferredSelected(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	selected := false
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := record.NewStore().DeferredReviewRows(context.Background(), tx, testProject, fixedNow)
		if err != nil {
			t.Fatalf("run the deferred-review read: %v", err)
		}
		for _, row := range rows {
			selected = selected || (row.Issue == tcMember && row.Role == claim.RoleReviewer)
		}
	})
	return selected
}

// treeClearSetDeferral writes the deferral back on tcMember's reviewer row (on), or empties the
// row's decision (off), leaving every other column, its completion included, as it stands.
func treeClearSetDeferral(t *testing.T, pool *pgxpool.Pool, on bool) {
	t.Helper()
	decision := []byte("null")
	if on {
		encoded, err := json.Marshal(treeClearDeferral)
		if err != nil {
			t.Fatalf("encode the deferral of %s: %v", tcMember, err)
		}
		decision = encoded
	}
	if _, err := pool.Exec(context.Background(), `update phases set decision = nullif($3::text, 'null')::jsonb where issue = $1 and role = $2`,
		tcMember, string(claim.RoleReviewer), string(decision)); err != nil {
		t.Fatalf("write the decision of %s's reviewer row: %v", tcMember, err)
	}
}

// treeClearRowState is the completion and whether the decision is null of tcMember's one phases row
// of role.
func treeClearRowState(t *testing.T, pool *pgxpool.Pool, role claim.Role) (time.Time, bool) {
	t.Helper()
	var at time.Time
	var none bool
	if err := pool.QueryRow(context.Background(), `select completed_at, decision is null from phases where issue = $1 and role = $2`,
		tcMember, string(role)).Scan(&at, &none); err != nil {
		t.Fatalf("read the %s row of %s: %v", role, tcMember, err)
	}
	return at.UTC(), none
}

// treeClearHandoffClearedState is the completion and whether the decision is null of a phases row
// written as workflow's clearHandoff writes one (PutPhase of the row with an empty handoff,
// phaseHandoff{}.onto: no commit, record, version, verdict, summary, decision or completion), in a
// transaction rolled back, so it leaves nothing.
func treeClearHandoffClearedState(t *testing.T, pool *pgxpool.Pool) (time.Time, bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: tcMember, Role: claim.RoleTester,
		Claim: roleToken(t, tcMember, claim.RoleTester)}); err != nil {
		t.Fatalf("write a row with its handoff cleared: %v", err)
	}
	var at time.Time
	var none bool
	if err := tx.QueryRow(ctx, `select completed_at, decision is null from phases where issue = $1 and role = $2`,
		tcMember, string(claim.RoleTester)).Scan(&at, &none); err != nil {
		t.Fatalf("read the row with its handoff cleared: %v", err)
	}
	return at.UTC(), none
}
