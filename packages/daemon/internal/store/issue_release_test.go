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

func seedRunningRoot(t *testing.T, store *Store, generation int) {
	t.Helper()
	seedRunningRootAt(t, store, generation, phase.Implementing)
}

func seedRunningRootAt(t *testing.T, store *Store, generation int, at phase.Phase) {
	t.Helper()
	putRunIssue(t, store, record.Issue{Key: rootIssue, Tree: rootIssue, Project: "LEGION", Title: "root", Phase: at,
		Generation: uint64(generation), Status: "in_progress", Rank: "A", LastDispatchSeq: 1})
}

func openRunningTree(t *testing.T, store *Store) {
	t.Helper()
	openRunningTreeAt(t, store, phase.Implementing)
}

func openRunningTreeAt(t *testing.T, store *Store, at phase.Phase) {
	t.Helper()
	if _, err := store.OpenTreeLifecycle(context.Background(), "legion", rootIssue, "workflow"); err != nil {
		t.Fatalf("open lifecycle of %s: %v", rootIssue, err)
	}
	seedRunningRootAt(t, store, 1, at)
}

func markRelease(t *testing.T, store *Store, first, boundary, last, started int64) {
	t.Helper()
	markReleaseOf(t, store, rootIssue, first, boundary, last, started)
}

func markReleaseOf(t *testing.T, store *Store, issue string, first, boundary, last, started int64) {
	t.Helper()
	if _, err := store.Pool().Exec(context.Background(), `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, marked_at)
		values ('legion', $1, 1, $2, $3, $4, $5, 'architect', now())`, issue, first, boundary, last, started); err != nil {
		t.Fatalf("mark the release of %s: %v", issue, err)
	}
}

func TestReleaseIdleIssueReadsTheDaemonsProjectPause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		paused string
		want   bool
	}{
		{"LEGION", false},
		{"OTHER", true},
	} {
		t.Run(tc.paused, func(t *testing.T) {
			st := migratedStore(t)
			openRunningTree(t, st)
			pauseProject(t, st, tc.paused, pausedAt)
			got, err := st.ReleaseIdleIssue(context.Background(), "legion", rootIssue, func(view pods.IdleView) (IdleReleaseMark, error) {
				return releaseRows(view), nil
			}, nil)
			if err != nil || got != tc.want || releaseMarked(t, st) != tc.want {
				t.Fatalf("marked = %t, %v; want %t after pausing %s", got, err, tc.want, tc.paused)
			}
		})
	}
}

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
				got, err := st.CommitIssueRelease(ctx, "legion", release, record.OutOfWorkflow)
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
			if stage != "uncommitted" {
				pauseProject(t, st, "LEGION", pausedAt)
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
				if cancelled, err := st.CancelIssueRelease(ctx, "legion", rootIssue); err != nil || !cancelled.Cancelled || releaseMarked(t, st) {
					t.Fatalf("cancel uncommitted release = %+v, %v; want the mark cleared", cancelled, err)
				}
				if cancelled, err := st.CancelIssueRelease(ctx, "legion", rootIssue); err != nil || cancelled.Cancelled {
					t.Fatalf("cancel again = %+v, %v; want no change", cancelled, err)
				}
				if queued := startRows(t, st); len(queued) != 0 {
					t.Fatalf("starts queued = %v; want none because the release stopped no roles", queued)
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

func TestIssueReleaseAuthorizesAnIssueInTheWorkflowAndWaitsForAllStoredRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		change    string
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
		{
			name: "the project paused after marking", state: supervise.StateQueued,
			want: ReleaseCancel, wantCause: ReleaseCausePaused,
			change: `insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION', now(), 'operator', 'held')`,
		},
		{
			name: "another project paused after marking", state: supervise.StateQueued, want: ReleaseActs,
			change: `insert into project_pauses (project, began_at, by_kind, reason) values ('OTHER', now(), 'operator', 'held')`,
		},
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
			name: "the tree's cleanup is reserved while a role stop is queued", state: supervise.StateQueued, want: ReleaseCancel,
			wantCause: ReleaseCauseUnauthorized,
			change: `update tree_lifecycles set cleanup_started = true where tree = 'LEGION-208';
				insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values
				(9,'supervise','LEGION-208','{"op":"end_session","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`,
		},
		{
			name: "a role started again while a role stop is queued", state: supervise.StateQueued,
			lastStart: 7, want: ReleaseCancel, wantCause: ReleaseCauseOvertaken,
			change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values
				(9,'supervise','LEGION-208','{"op":"end_session","tree":"LEGION-208","role":"architect","generation":1}',0,now(),'')`,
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
			if tc.wantCause == ReleaseCausePaused {
				committed, err := st.CommitIssueRelease(ctx, "legion", release, record.OutOfWorkflow)
				if err != nil || committed.Act != ReleaseCancel || committed.Cause != ReleaseCausePaused || committed.Committed {
					t.Fatalf("commit under pause = %+v, %v; want cancellation without commitment", committed, err)
				}
				if cancelled, err := st.CancelIssueRelease(ctx, "legion", rootIssue); err != nil || !cancelled.Cancelled {
					t.Fatalf("cancel after refused commitment = %+v, %v; want the uncommitted mark cleared", cancelled, err)
				}
			}
		})
	}
}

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

// A turn can start and finish after the release mark without changing the start row.
func TestAReleaseGivenACompletedTurnSinceItsMarkIsCancelled(t *testing.T) {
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
				State: supervise.StateQueued}); err != nil {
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
			_, teardown, _ := releaseThroughTheStore(t, st, rootIssue)

			turnAt(turned.Add(tc.later))
			release := IssueReleased{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1, Row: teardown}
			decision, err := st.IssueRelease(ctx, "legion", release, record.OutOfWorkflow)
			if err != nil {
				t.Fatalf("IssueRelease: %v", err)
			}
			if decision.Act != tc.want || decision.Cause != tc.cause {
				t.Fatalf("release = %s for %s, want %s for %s", decision.Act, decision.Cause, tc.want, tc.cause)
			}
		})
	}
}

func releaseMarked(t *testing.T, st *Store) bool {
	t.Helper()
	var marked bool
	if err := st.Pool().QueryRow(context.Background(),
		`select exists (select 1 from issue_releases where issue = $1)`, rootIssue).Scan(&marked); err != nil {
		t.Fatalf("read whether %s is being released: %v", rootIssue, err)
	}
	return marked
}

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

func rootClaim(t *testing.T, st *Store, role claim.Role, state supervise.ClaimState) {
	t.Helper()
	if _, err := st.PutClaim(context.Background(), supervise.Claim{
		Token: claim.Token("legion-legion-legion-208-" + string(role)), Project: "legion", Tree: rootIssue,
		Issue: rootIssue, Role: role, TreeEpoch: 1, Generation: 1, State: state}); err != nil {
		t.Fatalf("seed the %s %s: %v", state, role, err)
	}
}

func queueStart(t *testing.T, st *Store, role claim.Role, phase string) {
	t.Helper()
	queueStartPayload(t, st, role, fmt.Sprintf(`{"op":"start","tree":%q,"role":%q,"generation":1,"phase":%q,"task":"the phase's task"}`,
		rootIssue, role, phase))
}

func queueStartPayload(t *testing.T, st *Store, role claim.Role, payload string) {
	t.Helper()
	if _, err := st.Pool().Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('supervise', $1, $2, 0, now(), '', '')`, rootIssue, payload); err != nil {
		t.Fatalf("queue a start of the %s: %v", role, err)
	}
}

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
