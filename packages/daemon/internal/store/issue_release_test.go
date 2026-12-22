package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// seedRunningRoot is the state an idle release binds to, and the opposite of a close's: the
// root's issue row in the workflow at generation, not lingering, standing in implementing as its
// walk leaves it there (seedRunningRootAt): the task default at the implementer's step, the
// planner's run ended and the implementer's run open, each on its role's own claim
// (`legion-legion-legion-208-implementer` for the implementer's), as the seed starts every run.
func seedRunningRoot(t *testing.T, store *Store, generation int) {
	t.Helper()
	seedRunningRootAt(t, store, generation, phase.Implementing)
}

// seedRunningRootAt is seedRunningRoot standing at at (putRunIssue): on the task default where the
// generation has no plan rows, and in the plan a test wrote first otherwise.
func seedRunningRootAt(t *testing.T, store *Store, generation int, at phase.Phase) {
	t.Helper()
	putRunIssue(t, store, record.Issue{Key: rootIssue, Tree: rootIssue, Project: "LEGION", Title: "root", Phase: at,
		Generation: uint64(generation), Status: "in_progress", Rank: "A", LastDispatchSeq: 1})
}

// openRunningTree is a workflow tree admitted at epoch one whose root is still running: the one
// shape a release authorizes and a close does not.
func openRunningTree(t *testing.T, store *Store) {
	t.Helper()
	openRunningTreeAt(t, store, phase.Implementing)
}

// openRunningTreeAt is openRunningTree with its root standing at at (seedRunningRootAt).
func openRunningTreeAt(t *testing.T, store *Store, at phase.Phase) {
	t.Helper()
	if _, err := store.OpenTreeLifecycle(context.Background(), "legion", rootIssue, "workflow"); err != nil {
		t.Fatalf("open lifecycle of %s: %v", rootIssue, err)
	}
	seedRunningRootAt(t, store, 1, at)
}

// markRelease is the mark ReleaseIdleIssue leaves, written by hand so a fence can be tested on
// its own: the ids of the release's first row, of its boundary and of its last, and the newest
// start row the pod's claims held when the release was marked.
func markRelease(t *testing.T, store *Store, first, boundary, last, started int64) {
	t.Helper()
	markReleaseOf(t, store, rootIssue, first, boundary, last, started)
}

// markReleaseOf is markRelease for the pod of issue.
func markReleaseOf(t *testing.T, store *Store, issue string, first, boundary, last, started int64) {
	t.Helper()
	if _, err := store.Pool().Exec(context.Background(), `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, marked_at)
		values ('legion', $1, 1, $2, $3, $4, $5, 'architect', now())`, issue, first, boundary, last, started); err != nil {
		t.Fatalf("mark the release of %s: %v", issue, err)
	}
}

// The check reads the pause of the daemon's project, including for a claim on another project's
// issue. A pause of that other project must not cancel this daemon's release.
func TestAReleaseCheckReadsTheDaemonsProjectPause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, paused string
		want         ReleaseAct
		cause        ReleaseCause
	}{
		{"the daemon's project is paused", "LEGION", ReleaseCancel, ReleaseCausePaused},
		{"the issue's project alone is paused", "OTHER", ReleaseActs, ReleaseCauseNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			markReleaseOf(t, st, "OTHER-5", 18, 20, 22, 0)
			pauseProject(t, st, tc.paused, pausedAt)
			got, err := st.IssueReleaseCheck(context.Background(), "legion", "OTHER-5", 18)
			if err != nil || got.Act != tc.want || got.Cause != tc.cause {
				t.Fatalf("release check = %s for %s, %v; want %s for %s", got.Act, got.Cause, err, tc.want, tc.cause)
			}
		})
	}
}

// Once a teardown is authorized or recorded, a later claim cannot cancel it. An uncommitted
// release given work is cancelled instead, and its mark can be cleared.
func TestAnUnownedReleaseCannotBeCancelledAfterCommitOrRecord(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"uncommitted", "committed", "recorded"} {
		t.Run(stage, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			markRelease(t, st, 18, 20, 22, 0)
			release := IssueReleased{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: 22}
			if stage == "committed" {
				got, err := st.CommitIssueRelease(ctx, "legion", release, PauseStopFence{}, record.OutOfWorkflow)
				if err != nil || got.Act != ReleaseActs || !got.Committed {
					t.Fatalf("commit = %+v, %v; want an authorized release", got, err)
				}
			}
			if stage == "recorded" {
				id, wrote, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue, Generation: 1, At: time.Now().UTC()})
				if err != nil || !wrote {
					t.Fatalf("record = %d, %t, %v; want a new record", id, wrote, err)
				}
				again, wrote, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: rootIssue, Generation: 1, At: time.Now().UTC()})
				if err != nil || wrote || again != id {
					t.Fatalf("record again = %d, %t, %v; want the existing record %d", again, wrote, err, id)
				}
			}
			rootClaim(t, st, claim.RoleImplementer, supervise.StateWorking)
			got, err := st.IssueRelease(ctx, "legion", release, record.OutOfWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			if stage == "uncommitted" {
				if got.Act != ReleaseCancel || got.Cause != ReleaseCauseOvertaken {
					t.Fatalf("uncommitted release = %+v, want a cancel for new work", got)
				}
				if _, err := st.CancelIssueRelease(ctx, "legion", rootIssue); err != nil || releaseMarked(t, st) {
					t.Fatalf("cancel uncommitted release: %v; want the mark cleared", err)
				}
				return
			}
			if got.Act != ReleaseActs || got.Committed != (stage == "committed") || got.PodTaken != (stage == "recorded") {
				t.Fatalf("%s release = %+v, want it to finish", stage, got)
			}
			if _, err := st.CancelIssueRelease(ctx, "legion", rootIssue); err == nil || !releaseMarked(t, st) {
				t.Fatalf("cancel %s release = %v; want refusal and the mark kept", stage, err)
			}
		})
	}
}

// IssueRelease authorizes the pod of an issue that is IN the workflow — the mirror of
// IssueSuspension, which authorizes one that has left it. It refuses or waits on the same fences
// in the same order: generations unmoved, the pod not taken up again, the tree's cleanup
// unreserved, a wait while one of the release's own role stops is unrun or a stored claim may
// still hold a process. It then makes the release-only wait while its own workspace check is queued.
func TestIssueReleaseAuthorizesAnIssueInTheWorkflowAndWaitsForAllStoredRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change string
		// moved moves the root before the release reads it, as the workflow's move leaves it
		// (moveRunIssue), nil for no move.
		moved     func(t *testing.T, st *Store)
		state     supervise.ClaimState
		lastStart int64
		noMark    bool
		want      ReleaseAct
		wantCause ReleaseCause
		wantWait  string
	}{
		{name: "every role released", state: supervise.StateQueued, want: ReleaseActs},
		{name: "no mark: the release was cancelled or is over", state: supervise.StateQueued, noMark: true, want: ReleaseOver},
		// A claim holding a process is the pod being used again, which the teardown must not
		// take: it is cancelled rather than waited on, since the check's read of the workspace is
		// already older than whatever that process is doing.
		{name: "held turn", state: supervise.StateWorking, want: ReleaseCancel, wantCause: ReleaseCauseOvertaken},
		{name: "uncertain launch", state: supervise.StateLaunching, want: ReleaseCancel, wantCause: ReleaseCauseOvertaken},
		{name: "a role resumed into the pod", state: supervise.StateIdle, wantWait: "stored claim"},
		{
			name: "the issue left the workflow", state: supervise.StateQueued, want: ReleaseCancel,
			wantCause: ReleaseCauseUnauthorized,
			change:    "update issues set status='backlog' where key='LEGION-208'",
		},
		{
			name: "the issue is done", state: supervise.StateQueued, want: ReleaseCancel,
			wantCause: ReleaseCauseUnauthorized,
			moved: func(t *testing.T, st *Store) {
				moveRunIssue(t, st, rootIssue, phase.Done, func(root *record.Issue) { root.Status = "done" })
			},
		},
		{
			name: "the issue merged and still verifies", state: supervise.StateQueued,
			want: ReleaseCancel, wantCause: ReleaseCauseUnauthorized,
			moved: func(t *testing.T, st *Store) {
				moveRunIssue(t, st, rootIssue, phase.Verifying, func(root *record.Issue) { root.Status = "testing" })
			},
		},
		{
			name: "the tree lingers", state: supervise.StateQueued, want: ReleaseCancel,
			wantCause: ReleaseCauseUnauthorized,
			change:    "update issues set linger_until = now() + interval '1 hour' where key='LEGION-208'",
		},
		{
			name: "a re-admission moved the generation", state: supervise.StateQueued, want: ReleaseCancel,
			wantCause: ReleaseCauseUnauthorized,
			moved: func(t *testing.T, st *Store) {
				moveRunIssue(t, st, rootIssue, phase.Implementing, func(root *record.Issue) { root.Generation = 2 })
			},
		},
		{
			name: "the tree's cleanup is reserved", state: supervise.StateQueued, want: ReleaseCancel,
			wantCause: ReleaseCauseUnauthorized,
			change:    "update tree_lifecycles set cleanup_started = true where tree = 'LEGION-208'",
		},
		{
			// R4's boundary never saw this one: the start ran before the role stop that would
			// have caught it, so the claim is in the pod again and the teardown would take it.
			// The cause is the one a role stop reads for the same start, so the records of a
			// deployment carry one reason and not two.
			name: "a role started again since the mark", state: supervise.StateQueued,
			lastStart: 7, want: ReleaseCancel, wantCause: ReleaseCauseOvertaken,
		},
		{
			name: "a start of a role of the pod is queued above the release's rows", state: supervise.StateQueued,
			want: ReleaseCancel, wantCause: ReleaseCauseOvertaken,
			change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values
				(30,'supervise','LEGION-208','{"op":"start","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`,
		},
		{
			name: "a close's suspend of the same run is still unrun", state: supervise.StateQueued, wantWait: "role stop effects",
			change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values
				(9,'supervise','LEGION-208','{"op":"end_session","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`,
		},
		{
			// The release's own workspace check, row 5 of its range, still in the outbox after
			// failed attempts and under a lease that has expired: whatever its attempts, retry time
			// or lease, nobody has read the workspace the teardown would delete.
			name: "the release's own workspace check is still queued", state: supervise.StateQueued, wantWait: "workspace check",
			change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error,lease_token,lease_until) values
				(5,'issue_bundle','LEGION-208','{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"architect"}',
				3,now() + interval '1 hour','the workspace could not be read','expired',now() - interval '1 minute')`,
		},
		{
			// A check below the mark's range is an earlier release's, and holds no pod of this one.
			name: "an earlier release's check is still queued", state: supervise.StateQueued, want: ReleaseActs,
			change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values
				(4,'issue_bundle','LEGION-208','{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"architect"}',
				2,now() + interval '1 hour','the workspace could not be read')`,
		},
		{
			// A pending check is a wait, and a wait never stands in for a cancel the store decides
			// first: a reserved cleanup deletes the Sandbox itself.
			name: "the tree's cleanup is reserved while the check is queued", state: supervise.StateQueued, want: ReleaseCancel,
			wantCause: ReleaseCauseUnauthorized,
			change: `update tree_lifecycles set cleanup_started = true where tree = 'LEGION-208';
				insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values
				(5,'issue_bundle','LEGION-208','{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"architect"}',
				1,now() + interval '1 hour','the workspace could not be read')`,
		},
		{
			name: "a role started again while the check is queued", state: supervise.StateQueued,
			lastStart: 7, want: ReleaseCancel, wantCause: ReleaseCauseOvertaken,
			change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values
				(5,'issue_bundle','LEGION-208','{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"architect"}',
				1,now() + interval '1 hour','the workspace could not be read')`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			if !tc.noMark {
				markRelease(t, st, 5, 6, 10, 0)
			}
			c := supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion", Tree: rootIssue,
				Issue: rootIssue, Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: tc.state,
				LastStartRow: tc.lastStart}
			if _, err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			if tc.change != "" {
				if _, err := st.Pool().Exec(ctx, tc.change); err != nil {
					t.Fatal(err)
				}
			}
			if tc.moved != nil {
				tc.moved(t, st)
			}
			release := IssueReleased{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: 10}
			decision, err := st.IssueRelease(ctx, "legion", release, record.OutOfWorkflow)
			if tc.wantWait != "" {
				if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), tc.wantWait) || decision.Act == ReleaseActs {
					t.Fatalf("release = %s, %v; want the wait %q", decision.Act, err, tc.wantWait)
				}
				return
			}
			if err != nil || decision.Act != tc.want {
				t.Fatalf("release = %s, %v; want %s", decision.Act, err, tc.want)
			}
			if decision.Cause != tc.wantCause {
				t.Fatalf("the cancel's cause = %s, want %s", decision.Cause, tc.wantCause)
			}
		})
	}
}

// The teardown reads a start queued above the release's rows by the one rule the idle hold and
// the boundary read (idleWaitingRow). A start queued for news alone does not cancel it: the start
// wakes the claim the release suspended, as any start wakes one, and the role comes back with its
// news in the pod that replaces this one. A phase start queued after it is the pod being used
// again, and cancels the release as overtaken, as it does at a role stop.
func TestTheTeardownIsCancelledByAPhaseStartQueuedAfterTheReleaseAndNotByAStartOfNewsAlone(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	markRelease(t, st, 5, 6, 10, 0)
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion", Tree: rootIssue,
		Issue: rootIssue, Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	queue := func(id int64, payload string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'supervise', $2, $3, 0, now(), '')`, id, rootIssue, payload); err != nil {
			t.Fatal(err)
		}
	}
	release := IssueReleased{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: 10}

	queue(30, `{"op":"start","tree":"LEGION-208","role":"architect","generation":1,"news":true}`)
	if decision, err := st.IssueRelease(ctx, "legion", release, record.OutOfWorkflow); err != nil || decision.Act != ReleaseActs {
		t.Fatalf("the teardown with a start of news alone queued after the release's rows = %s (%s), %v; want %s",
			decision.Act, decision.Cause, err, ReleaseActs)
	}

	queue(31, `{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"phase":"testing"}`)
	decision, err := st.IssueRelease(ctx, "legion", release, record.OutOfWorkflow)
	if err != nil || decision.Act != ReleaseCancel || decision.Cause != ReleaseCauseOvertaken {
		t.Fatalf("the teardown with a phase start queued after the release's rows = %s (%s), %v; want %s for %s",
			decision.Act, decision.Cause, err, ReleaseCancel, ReleaseCauseOvertaken)
	}
}

// A start that waits because the issue's pod was built before its role, queued above the
// release's rows, does not cancel the teardown either: the pod cannot run it, and the release is
// one of the two things that let it start (idleWaitingRow, pods.StartWaitsForPodSQL). A teardown
// that read it as the pod being used again would cancel the very release it waits for, and the
// start would wait on until the pod's update round. The wait is the row's awaits_pod_since, which
// its try recorded: the same start whose try ended another way is the pod being used again, and
// cancels the release, with an empty last error or with one that reads as the wait.
func TestTheTeardownIsNotCancelledByAStartThatWaitsForItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		lastError string
		awaitsPod bool
		want      ReleaseAct
	}{
		{name: "a start that waits for its pod", lastError: waitText("checker"), awaitsPod: true, want: ReleaseActs},
		{name: "control: the same start, its try recording no wait", lastError: "", want: ReleaseCancel},
		{name: "the same start, its last error reading as the wait and none recorded", lastError: waitText("checker"), want: ReleaseCancel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			markRelease(t, st, 5, 6, 10, 0)
			endedImplementer(t, st)
			queueTriedStart(t, st, 30, "checker", tc.lastError, tc.awaitsPod)
			release := IssueReleased{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: 10}
			if decision, err := st.IssueRelease(ctx, "legion", release, record.OutOfWorkflow); err != nil || decision.Act != tc.want {
				t.Fatalf("the teardown with %s queued after the release's rows = %s (%s), %v; want %s", tc.name, decision.Act, decision.Cause, err, tc.want)
			}
		})
	}
}

// releaseThroughTheStore marks the release of issue's pod no claim owns under project legion the
// way the pod pass does — its rows in one transaction with the mark that records them
// (ReleaseIdleIssue) — and answers the ids the mark holds, all of them its one row, the teardown.
func releaseThroughTheStore(t *testing.T, st *Store, issue string) (first, boundary, last int64) {
	t.Helper()
	ctx := context.Background()
	marked, err := st.ReleaseIdleIssue(ctx, "legion", issue, func(view pods.IdleView) (IdleReleaseMark, error) {
		return IdleReleaseMark{Generation: view.Generation, Rows: []IdleReleaseRow{
			{Kind: "issue_release", Payload: []byte(fmt.Sprintf(`{"tree":%q,"generation":1,"treeGeneration":1}`, issue)), Boundary: true},
		}}, nil
	}, nil)
	if err != nil || !marked {
		t.Fatalf("ReleaseIdleIssue of %s = %t, %v; want the release marked", issue, marked, err)
	}
	if err := st.Pool().QueryRow(ctx, `select first_row, boundary_row, last_row from issue_releases
		where project = 'legion' and issue = $1`, issue).Scan(&first, &boundary, &last); err != nil {
		t.Fatalf("read the mark of the release of %s: %v", issue, err)
	}
	return first, boundary, last
}

// The workspace check is the release's first row, and the pod can be given work between the mark
// and the check's read just as between the mark and a role's stop: a whole turn there leaves no
// claim in a turn and no start row, and a decline taken over it would hold the pod for work that
// turn may have pushed. The check reads the mark's turn (issue_releases.turn_start) as the stops do,
// and a claim whose last turn started after it cancels the release before any read
// (releaseOvertaken). The control keeps the turn the mark was taken at, and the check acts.
func TestAWorkspaceCheckOfAReleaseGivenWorkSinceItsMarkIsCancelled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		later time.Duration
		want  ReleaseAct
		cause ReleaseCause
	}{
		{name: "a turn that started after the mark", later: time.Second, want: ReleaseCancel, cause: ReleaseCauseOvertaken},
		{name: "control: the turn the mark was taken at", want: ReleaseActs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			if _, err := st.PutClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion",
				Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1,
				State: supervise.StateIdle}); err != nil {
				t.Fatal(err)
			}
			turnAt := func(at time.Time) {
				t.Helper()
				if _, err := st.Pool().Exec(ctx, `update claims set last_turn_start = $2 where issue = $1`, rootIssue, at); err != nil {
					t.Fatalf("stamp the architect's turn: %v", err)
				}
			}
			turned := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
			turnAt(turned)
			first, _, _ := releaseThroughTheStore(t, st, rootIssue)

			// The turn is over by the check: the claim is idle again, as it was at the mark.
			turnAt(turned.Add(tc.later))
			decision, err := st.IssueReleaseCheck(ctx, "legion", rootIssue, first)
			if err != nil {
				t.Fatalf("IssueReleaseCheck: %v", err)
			}
			if decision.Act != tc.want || decision.Cause != tc.cause {
				t.Fatalf("the check = %s for %s, want %s for %s", decision.Act, decision.Cause, tc.want, tc.cause)
			}
		})
	}
}

// releaseMarked is whether a release of the root issue is marked in flight.
func releaseMarked(t *testing.T, st *Store) bool {
	t.Helper()
	var marked bool
	if err := st.Pool().QueryRow(context.Background(),
		`select exists (select 1 from issue_releases where issue = $1)`, rootIssue).Scan(&marked); err != nil {
		t.Fatalf("read whether %s is being released: %v", rootIssue, err)
	}
	return marked
}

// startRows are the roles of the `start` rows queued for the root issue, in id order: what a
// cancel left behind to bring the pod's roles back.
func startRows(t *testing.T, st *Store) []string {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), `select payload->>'role' from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, rootIssue)
	if err != nil {
		t.Fatalf("read the queued starts of %s: %v", rootIssue, err)
	}
	defer rows.Close()
	var roles []string
	for rows.Next() {
		var role string
		if err := rows.Scan(&role); err != nil {
			t.Fatalf("read the queued starts of %s: %v", rootIssue, err)
		}
		roles = append(roles, role)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the queued starts of %s: %v", rootIssue, err)
	}
	return roles
}

// A decline is the cancel and two writes more, all in the cancel's one transaction: the decline
// row the idle rule reads (idle_release_declines, with the newest start row of the issue's claims)
// and the one message that tells the role the release waits for its push. One transaction is what
// makes "one declined release, one message" hold. And a decline that finds no mark — the check of a
// release that is over, or the lane's retry of a check whose decline already committed — writes
// nothing and answers Declined false, so no second row and no second message is ever written for
// one release.
func TestADeclineWritesItsRowAndItsMessageOnceWithTheCancel(t *testing.T) {
	t.Parallel()
	const first, boundary, last = 18, 20, 22
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	markRelease(t, st, first, boundary, last, 0)
	rootClaim(t, st, claim.RoleArchitect, supervise.StateQueued)
	if _, err := st.Pool().Exec(ctx, `update claims set last_start_row = 9 where issue = $1`, rootIssue); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	message := IdleReleaseRow{Kind: "role_message", Payload: []byte(`{"role":"legion-legion-legion-208-architect","body":"push your work"}`)}
	decline := IdleReleaseDecline{At: at, Role: claim.RoleArchitect, Reason: pods.DeclineUnpushedWork,
		Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", Commits: 1, Message: &message}
	counts := func() (declines, messages int) {
		t.Helper()
		if err := st.Pool().QueryRow(ctx, `select (select count(*) from idle_release_declines where issue = $1),
			(select count(*) from outbox where issue = $1 and kind = 'role_message')`, rootIssue).Scan(&declines, &messages); err != nil {
			t.Fatalf("count the decline rows of %s: %v", rootIssue, err)
		}
		return declines, messages
	}

	declined, err := st.DeclineIssueRelease(ctx, "legion", rootIssue, decline)
	if err != nil || !declined.Declined {
		t.Fatalf("decline the release = %+v, %v; want it declined", declined, err)
	}
	if releaseMarked(t, st) {
		t.Fatal("the decline left the release's mark standing")
	}
	if declines, messages := counts(); declines != 1 || messages != 1 {
		t.Fatalf("after the decline the store holds %d decline rows and %d messages, want one of each", declines, messages)
	}
	var row struct {
		at              time.Time
		role, reason    string
		head            string
		commits         int
		changed         bool
		started         int64
		messageRole     string
		messageBodyRead string
	}
	if err := st.Pool().QueryRow(ctx, `select d.declined_at, d.role, d.reason, d.head, d.commits, d.changed, d.started_row,
		o.payload->>'role', o.payload->>'body'
		from idle_release_declines d, outbox o where d.issue = $1 and o.issue = $1 and o.kind = 'role_message'`, rootIssue).Scan(
		&row.at, &row.role, &row.reason, &row.head, &row.commits, &row.changed, &row.started, &row.messageRole, &row.messageBodyRead); err != nil {
		t.Fatalf("read the decline of %s: %v", rootIssue, err)
	}
	if !row.at.Equal(at) || row.role != "architect" || row.reason != pods.DeclineUnpushedWork || row.head != decline.Head ||
		row.commits != 1 || row.changed || row.started != 9 {
		t.Fatalf("decline row = %+v, want the check's own findings at %s with the claims' newest start row 9", row, at)
	}
	if row.messageRole != "legion-legion-legion-208-architect" || row.messageBodyRead != "push your work" {
		t.Fatalf("message row = %q to %q, want the decline's own message to the architect", row.messageBodyRead, row.messageRole)
	}

	// The lane runs the check again — its row's first attempt committed the decline and failed to
	// report it — and the mark is gone: nothing is written a second time.
	again, err := st.DeclineIssueRelease(ctx, "legion", rootIssue, decline)
	if err != nil || again.Declined {
		t.Fatalf("a decline of a release that is over = %+v, %v; want nothing declined", again, err)
	}
	if declines, messages := counts(); declines != 1 || messages != 1 {
		t.Fatalf("after the second decline the store holds %d decline rows and %d messages, want the first decline's one of each", declines, messages)
	}
	if queued := startRows(t, st); len(queued) != 0 {
		t.Fatalf("starts queued = %v, want none: a decline resumes nothing", queued)
	}
}

// A check that reads the same work the decline on record names — the same working-copy commit,
// the same count of commits and the same change — is a read the role was already told of. The
// message of the first decline starts a turn, the turn ends the decline, and the next pass's check
// finds the same work: a second message would start the next turn, and so on for as long as the
// work stays unpushed. So that decline keeps its first moment, moves only what the last check read
// (checked_at, started_row, pod_uid) and tells nobody. A check that finds other work replaces the
// row at its own moment and tells the role again.
func TestADeclineOfTheSameWorkKeepsItsMomentAndTellsNobody(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	message := IdleReleaseRow{Kind: "role_message", Payload: []byte(`{"role":"legion-legion-legion-208-architect","body":"push your work"}`)}
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	decline := IdleReleaseDecline{At: at, Role: claim.RoleArchitect, Reason: pods.DeclineUnpushedWork,
		Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", Commits: 1, PodUID: "pod-a", Message: &message}
	// declineAt marks a release, with the architect's newest start row at started, and declines it.
	declineAt := func(first, started int64, d IdleReleaseDecline) ReleaseCancelled {
		t.Helper()
		markRelease(t, st, first, first+2, first+4, started)
		rootClaim(t, st, claim.RoleArchitect, supervise.StateQueued)
		if _, err := st.Pool().Exec(ctx, `update claims set last_start_row = $2 where issue = $1`, rootIssue, started); err != nil {
			t.Fatal(err)
		}
		declined, err := st.DeclineIssueRelease(ctx, "legion", rootIssue, d)
		if err != nil || !declined.Declined {
			t.Fatalf("decline the release at %s = %+v, %v; want it declined", d.At, declined, err)
		}
		return declined
	}
	type declineRow struct {
		declined, checked time.Time
		commits           int
		started           int64
		pod               string
		messages          int
	}
	read := func() declineRow {
		t.Helper()
		var row declineRow
		if err := st.Pool().QueryRow(ctx, `select declined_at, checked_at, commits, started_row, pod_uid,
			(select count(*) from outbox where issue = $1 and kind = 'role_message')
			from idle_release_declines where issue = $1`, rootIssue).Scan(
			&row.declined, &row.checked, &row.commits, &row.started, &row.pod, &row.messages); err != nil {
			t.Fatalf("read the decline of %s: %v", rootIssue, err)
		}
		return row
	}

	if first := declineAt(18, 9, decline); !first.Told {
		t.Fatalf("the first decline = %+v, want its message queued", first)
	}
	if row := read(); !row.declined.Equal(at) || !row.checked.Equal(at) || row.started != 9 || row.pod != "pod-a" || row.messages != 1 {
		t.Fatalf("after the first decline the row = %+v, want it declined and checked at %s in pod-a at start row 9, with one message", row, at)
	}

	// The role's turn ended the decline, and the next release's check read the same work again, in
	// the pod a relaunch made, after a start row.
	again := decline
	again.At, again.PodUID = at.Add(20*time.Minute), "pod-b"
	if second := declineAt(30, 11, again); second.Told {
		t.Fatalf("the decline of the same work = %+v, want nobody told", second)
	}
	if row := read(); !row.declined.Equal(at) || !row.checked.Equal(again.At) || row.started != 11 || row.pod != "pod-b" || row.messages != 1 {
		t.Fatalf("after the decline of the same work the row = %+v, want it declined at %s, checked at %s in pod-b at start row 11, and still one message",
			row, at, again.At)
	}

	// The role committed again without pushing: other work, so the role is told of it.
	other := decline
	other.At, other.Commits = at.Add(40*time.Minute), 2
	if third := declineAt(40, 11, other); !third.Told {
		t.Fatalf("the decline of other work = %+v, want its message queued", third)
	}
	if row := read(); !row.declined.Equal(other.At) || !row.checked.Equal(other.At) || row.commits != 2 || row.messages != 2 {
		t.Fatalf("after the decline of other work the row = %+v, want it declined and checked at %s with 2 commits, and a second message",
			row, other.At)
	}
}

// The close of a pod whose issue left the workflow marks no release (workflow.LeftPodClose), so
// a check that declines it has nothing to cancel: DeclineLeftPodClose writes the decline row and
// its message and touches no mark, under the same rule for the same work as a release's decline.
func TestALeftPodCloseDeclineRecordsWithNoMark(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion",
		Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1,
		State: supervise.StateIdle, LastStartRow: 7}); err != nil {
		t.Fatal(err)
	}
	message := IdleReleaseRow{Kind: "role_message", Payload: []byte(`{"role":"legion-legion-legion-208-architect","body":"push your work"}`)}
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	decline := IdleReleaseDecline{At: at, Role: claim.RoleArchitect, Reason: pods.DeclineUnpushedWork,
		Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", Commits: 1, PodUID: "pod-a", Message: &message}
	read := func() (declined, checked time.Time, started int64, messages, marks int) {
		t.Helper()
		if err := st.Pool().QueryRow(ctx, `select declined_at, checked_at, started_row,
			(select count(*) from outbox where issue = $1 and kind = 'role_message'),
			(select count(*) from issue_releases where issue = $1)
			from idle_release_declines where issue = $1`, rootIssue).Scan(&declined, &checked, &started, &messages, &marks); err != nil {
			t.Fatalf("read the decline of %s: %v", rootIssue, err)
		}
		return declined, checked, started, messages, marks
	}

	if _, err := st.DeclineLeftPodClose(ctx, "", rootIssue, decline); err == nil {
		t.Fatal("a decline with no project was taken")
	}
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, decline); err != nil || !told {
		t.Fatalf("decline the close = %t, %v; want the role told", told, err)
	}
	if declined, checked, started, messages, marks := read(); !declined.Equal(at) || !checked.Equal(at) || started != 7 || messages != 1 || marks != 0 {
		t.Fatalf("after the decline: declined %s, checked %s, start row %d, %d messages, %d marks; want %s, %s, 7, one message and no mark",
			declined, checked, started, messages, marks, at, at)
	}

	again := decline
	again.At = at.Add(20 * time.Minute)
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, again); err != nil || told {
		t.Fatalf("decline the close over the same work = %t, %v; want nobody told", told, err)
	}
	if declined, checked, _, messages, _ := read(); !declined.Equal(at) || !checked.Equal(again.At) || messages != 1 {
		t.Fatalf("after the same work: declined %s, checked %s, %d messages; want %s, %s and still one message",
			declined, checked, messages, at, again.At)
	}
}

// A decline names the role it told, and the same work read through another role is news to that
// role: the decline replaces the row at its own moment and tells the role, whatever the other role
// was told. A read that failed says nothing of the disk: it moves the decline's reason, its last
// check, its start row and its pod, and keeps what the last read that could read found — the
// working-copy commit, the commits, the change, the role told and the moment it was told — so the
// idle view still reads work on the disk (pods.IdleDecline.Work), and it tells nobody. The next read
// that finds that same work through that same role is no news: it keeps the moment, puts the
// reason back and tells nobody.
func TestADeclineToAnotherRoleIsToldAndAFailedReadKeepsTheWork(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion",
		Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle}); err != nil {
		t.Fatal(err)
	}
	messageTo := func(role claim.Role) *IdleReleaseRow {
		return &IdleReleaseRow{Kind: "role_message", Payload: []byte(fmt.Sprintf(`{"role":"legion-legion-legion-208-%s","body":"push your work"}`, role))}
	}
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	work := IdleReleaseDecline{At: at, Role: claim.RoleArchitect, Reason: pods.DeclineUnpushedWork,
		Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", Commits: 1, PodUID: "pod-a", Message: messageTo(claim.RoleArchitect)}
	type declineRow struct {
		declined, checked time.Time
		role, reason      string
		head              string
		commits           int
		changed           bool
		messages          int
	}
	read := func() declineRow {
		t.Helper()
		var row declineRow
		if err := st.Pool().QueryRow(ctx, `select declined_at, checked_at, role, reason, head, commits, changed,
			(select count(*) from outbox where issue = $1 and kind = 'role_message')
			from idle_release_declines where issue = $1`, rootIssue).Scan(
			&row.declined, &row.checked, &row.role, &row.reason, &row.head, &row.commits, &row.changed, &row.messages); err != nil {
			t.Fatalf("read the decline of %s: %v", rootIssue, err)
		}
		return row
	}
	decline := func(d IdleReleaseDecline) bool {
		t.Helper()
		told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, d)
		if err != nil {
			t.Fatalf("decline at %s through the %s: %v", d.At, d.Role, err)
		}
		return told
	}

	if !decline(work) {
		t.Fatal("the first decline told nobody")
	}

	// The same work, read through the implementer, who was never told of it.
	toImplementer := work
	toImplementer.At, toImplementer.Role, toImplementer.Message = at.Add(10*time.Minute), claim.RoleImplementer, messageTo(claim.RoleImplementer)
	if !decline(toImplementer) {
		t.Fatal("the same work read through the implementer told nobody; the implementer was never told of it")
	}
	if row := read(); row.role != "implementer" || !row.declined.Equal(toImplementer.At) || row.messages != 2 {
		t.Fatalf("after the read through the implementer the row = %+v, want it the implementer's, declined at %s, with a second message",
			row, toImplementer.At)
	}

	// A read through the architect that failed: the work on record and the role it told stand.
	unread := IdleReleaseDecline{At: at.Add(20 * time.Minute), Role: claim.RoleArchitect, Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a"}
	if decline(unread) {
		t.Fatal("a read that failed told a role")
	}
	row := read()
	if row.reason != pods.DeclineWorkspaceUnread || !row.checked.Equal(unread.At) || !row.declined.Equal(toImplementer.At) ||
		row.role != "implementer" || row.head != work.Head || row.commits != 1 || row.changed || row.messages != 2 {
		t.Fatalf("after the failed read the row = %+v, want the reason %s and the check at %s, and the work, the role and the moment of the read before",
			row, pods.DeclineWorkspaceUnread, unread.At)
	}
	if view := idleViewOf(t, st, rootIssue); !view.Declined.Work || view.Declined.Reason != pods.DeclineWorkspaceUnread {
		t.Fatalf("the idle view's decline after the failed read = %+v, want the work the read before found", view.Declined)
	}

	// The same work through the implementer again: no news.
	again := toImplementer
	again.At = at.Add(30 * time.Minute)
	if decline(again) {
		t.Fatal("the same work read again through the role told of it told it again")
	}
	if row := read(); row.reason != pods.DeclineUnpushedWork || !row.declined.Equal(toImplementer.At) || !row.checked.Equal(again.At) || row.messages != 2 {
		t.Fatalf("after the same work again the row = %+v, want the reason back at %s, declined at %s, checked at %s and no third message",
			row, pods.DeclineUnpushedWork, toImplementer.At, again.At)
	}
}

// A silent Kept decline (Kept, with no message), the keep a launch writes over its read of every
// head of a pod a stop of a project's pause covers (internal/daemon's recordPauseStopKept), or the
// idle release's read of every head, tells nobody. Over a role worker's row of the same pod and
// the same work it is therefore a read that role was already told of (recordDecline's same): the
// row stays the implementer's, and the implementer's next read of that work queues it no message.
// A role worker is told only of work, since a read through a role that fails tells nobody, so over
// its row the work and the pod alone decide, and the row's reason, the result of the last read, is
// no part of it. Each case holds this: the silent keep straight after the implementer's decline,
// and a silent keep whose read of the same pod failed (pods.DeclineWorkspaceUnread) between them,
// which moves the row's reason to the failed read and keeps the implementer's row and its work.
//
// Two wrong copies fail it. One compares told_reason on every row: the implementer's row holds
// none, so in each case the silent keep of the work replaces the row whole as the architect's, and
// the implementer's next read of the same work tells it again. The other compares the row's reason
// on a row of any role but the controller: after the failed read the row's reason is the failed
// read's, so the silent keep of the work replaces the row as the architect's, and the implementer
// is told again.
func TestASilentKeepOverARoleWorkersDeclineOfTheSameWorkKeepsTheRowAndTellsTheRoleNothingMore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// failedRead is a silent keep of pod-a whose read failed, between the implementer's
		// decline and the silent keep of the work.
		failedRead bool
	}{
		{name: "the silent keep straight after the implementer's decline"},
		{name: "a silent keep of a failed read between the implementer's decline and the keep of the work", failedRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			message := IdleReleaseRow{Kind: "role_message", Payload: []byte(`{"role":"legion-legion-legion-208-implementer","body":"push your work"}`)}
			work := IdleReleaseDecline{At: pausedAt, Role: claim.RoleImplementer, Reason: pods.DeclineUnpushedWork, Head: "head", Commits: 1,
				PodUID: "pod-a", Message: &message}
			// read is the role and pod the decline row names, and the messages queued for the issue.
			read := func(when string) (role, pod string, messages int) {
				t.Helper()
				if err := st.Pool().QueryRow(ctx, `select role, pod_uid, (select count(*) from outbox where issue = $1 and kind = 'role_message')
					from idle_release_declines where issue = $1`, rootIssue).Scan(&role, &pod, &messages); err != nil {
					t.Fatalf("read the decline of %s %s: %v", rootIssue, when, err)
				}
				return role, pod, messages
			}

			told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, work)
			if err != nil {
				t.Fatalf("the implementer's decline of the work in pod-a: %v", err)
			}
			if role, pod, messages := read("after the implementer's decline"); !told || role != "implementer" || pod != "pod-a" || messages != 1 {
				t.Fatalf("after the implementer's decline: told %t, the row the %s's of %q, %d messages; want the implementer told, its row of pod-a, one message",
					told, role, pod, messages)
			}

			at := pausedAt
			if tc.failedRead {
				at = at.Add(time.Minute)
				failed := IdleReleaseDecline{At: at, Role: claim.RoleArchitect, Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a", Kept: true}
				if told, err = st.DeclinePodReplacement(ctx, "legion", rootIssue, failed); err != nil {
					t.Fatalf("the silent keep of a failed read of pod-a: %v", err)
				}
				if role, pod, messages := read("after the silent keep of a failed read"); told || role != "implementer" || pod != "pod-a" || messages != 1 {
					t.Fatalf("after the silent keep of a failed read: told %t, the row the %s's of %q, %d messages; want nobody told and still the implementer's row of pod-a, one message",
						told, role, pod, messages)
				}
			}

			keep := work
			at = at.Add(time.Minute)
			keep.At, keep.Role, keep.Message, keep.Kept = at, claim.RoleArchitect, nil, true
			if told, err = st.DeclinePodReplacement(ctx, "legion", rootIssue, keep); err != nil {
				t.Fatalf("the silent keep of the same work in pod-a: %v", err)
			}
			if role, pod, messages := read("after the silent keep"); told || role != "implementer" || pod != "pod-a" || messages != 1 {
				t.Errorf("after the silent keep: told %t, the row the %s's of %q, %d messages; want nobody told and still the implementer's row of pod-a, one message",
					told, role, pod, messages)
			}

			again := work
			again.At = at.Add(time.Minute)
			if told, err = st.DeclineLeftPodClose(ctx, "legion", rootIssue, again); err != nil {
				t.Fatalf("the implementer's next decline of the same work in pod-a: %v", err)
			}
			if _, _, messages := read("after the implementer's next decline"); told || messages != 1 {
				t.Fatalf("the implementer's next decline of the same work: told %t, %d messages; want nobody told and no second message", told, messages)
			}
		})
	}
}

// A failed read keeps the work the read before it found only where both reads were made in the
// same pod. A read that failed in another pod than the row's was made after a relaunch built the
// issue's pod again, and the work the row names was found on a disk that pod replaced: the row
// keeps no work, so the idle view reads none (pods.IdleDecline.Work) and no rule holds the new pod
// for it. A failed read in the same pod, or in a pod the runtime could not name, keeps the work.
func TestAFailedReadInAnotherPodKeepsNoWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pod  string
		work bool
	}{
		{name: "another pod", pod: "pod-b"},
		{name: "the same pod", pod: "pod-a", work: true},
		{name: "a pod the runtime could not name", pod: "", work: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			if _, err := st.PutClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion",
				Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle}); err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
			message := IdleReleaseRow{Kind: "role_message", Payload: []byte(`{"role":"legion-legion-legion-208-architect","body":"push your work"}`)}
			if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, IdleReleaseDecline{At: at, Role: claim.RoleArchitect,
				Reason: pods.DeclineUnpushedWork, Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", Commits: 1, PodUID: "pod-a",
				Message: &message}); err != nil {
				t.Fatalf("decline for the work in pod-a: %v", err)
			}
			if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, IdleReleaseDecline{At: at.Add(10 * time.Minute),
				Role: claim.RoleArchitect, Reason: pods.DeclineWorkspaceUnread, PodUID: tc.pod}); err != nil {
				t.Fatalf("decline for a read that failed in %q: %v", tc.pod, err)
			}
			var commits int
			if err := st.Pool().QueryRow(ctx, `select commits from idle_release_declines where issue = $1`, rootIssue).Scan(&commits); err != nil {
				t.Fatalf("read the decline: %v", err)
			}
			view := idleViewOf(t, st, rootIssue)
			if view.Declined.Work != tc.work || (commits == 1) != tc.work || view.Declined.Reason != pods.DeclineWorkspaceUnread {
				t.Fatalf("after a failed read in %q the decline = %+v with %d commits, want work on record %t", tc.pod, view.Declined, commits, tc.work)
			}
		})
	}
}

// rootClaim records the root issue's claim of role in state.
func rootClaim(t *testing.T, st *Store, role claim.Role, state supervise.ClaimState) {
	t.Helper()
	if _, err := st.PutClaim(context.Background(), supervise.Claim{
		Token: claim.Token("legion-legion-legion-208-" + string(role)), Project: "legion", Tree: rootIssue,
		Issue: rootIssue, Role: role, TreeEpoch: 1, Generation: 1, State: state}); err != nil {
		t.Fatalf("seed the %s %s: %v", state, role, err)
	}
}

// queueStart queues a phase's `start` of the root's role above the release's rows, as a fact's
// transaction does: a start that names phase and carries the phase's task.
func queueStart(t *testing.T, st *Store, role claim.Role, phase string) {
	t.Helper()
	queueStartPayload(t, st, role, fmt.Sprintf(`{"op":"start","tree":%q,"role":%q,"generation":1,"phase":%q,"task":"the phase's task"}`,
		rootIssue, role, phase))
}

// queueStartPayload queues payload, a `start` of the root's role, as a supervise row of the outbox.
func queueStartPayload(t *testing.T, st *Store, role claim.Role, payload string) {
	t.Helper()
	if _, err := st.Pool().Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('supervise', $1, $2, 0, now(), '', '')`, rootIssue, payload); err != nil {
		t.Fatalf("queue a start of the %s: %v", role, err)
	}
}

// queueSupervise queues req, a supervise request of the root issue, as the workflow's enqueue
// writes it (record.NewOutboxRow), and answers the row's id.
func queueSupervise(t *testing.T, st *Store, req record.SuperviseRequest) int64 {
	t.Helper()
	row, err := record.NewOutboxRow(rootIssue, req, time.Now().UTC())
	if err != nil {
		t.Fatalf("encode the %s of %s's %s: %v", req.Op, rootIssue, req.Role, err)
	}
	var id int64
	if err := st.Pool().QueryRow(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ($1, $2, $3, 0, now(), '', '') returning id`, string(row.Kind), rootIssue, string(row.Payload)).Scan(&id); err != nil {
		t.Fatalf("queue the %s of %s's %s: %v", req.Op, rootIssue, req.Role, err)
	}
	return id
}
