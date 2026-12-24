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
			name: "the release's own workspace check is still queued", state: supervise.StateQueued, wantWait: "workspace check",
			change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error,lease_token,lease_until) values
				(5,'issue_bundle','LEGION-208','{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"architect"}',
				3,now() + interval '1 hour','the workspace could not be read','expired',now() - interval '1 minute')`,
		},
		{
			name: "an earlier release's check is still queued", state: supervise.StateQueued, want: ReleaseActs,
			change: `insert into outbox (id,kind,issue,payload,attempts,next_at,last_error) values
				(4,'issue_bundle','LEGION-208','{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"architect"}',
				2,now() + interval '1 hour','the workspace could not be read')`,
		},
		{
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

func TestADeclineOfTheSameWorkKeepsItsMomentAndTellsNobody(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	message := IdleReleaseRow{Kind: "role_message", Payload: []byte(`{"role":"legion-legion-legion-208-architect","body":"push your work"}`)}
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	decline := IdleReleaseDecline{At: at, Role: claim.RoleArchitect, Reason: pods.DeclineUnpushedWork,
		Head: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", Commits: 1, PodUID: "pod-a", Message: &message}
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

	again := decline
	again.At, again.PodUID = at.Add(20*time.Minute), "pod-b"
	if second := declineAt(30, 11, again); second.Told {
		t.Fatalf("the decline of the same work = %+v, want nobody told", second)
	}
	if row := read(); !row.declined.Equal(at) || !row.checked.Equal(again.At) || row.started != 11 || row.pod != "pod-b" || row.messages != 1 {
		t.Fatalf("after the decline of the same work the row = %+v, want it declined at %s, checked at %s in pod-b at start row 11, and still one message",
			row, at, again.At)
	}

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

	toImplementer := work
	toImplementer.At, toImplementer.Role, toImplementer.Message = at.Add(10*time.Minute), claim.RoleImplementer, messageTo(claim.RoleImplementer)
	if !decline(toImplementer) {
		t.Fatal("the same work read through the implementer told nobody; the implementer was never told of it")
	}
	if row := read(); row.role != "implementer" || !row.declined.Equal(toImplementer.At) || row.messages != 2 {
		t.Fatalf("after the read through the implementer the row = %+v, want it the implementer's, declined at %s, with a second message",
			row, toImplementer.At)
	}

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
