package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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

func TestADeclineWritesItsRowAndItsMessageOnce(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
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

	told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, decline)
	if err != nil || !told {
		t.Fatalf("decline the close = %t, %v; want the role told", told, err)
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

	again, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, decline)
	if err != nil || again {
		t.Fatalf("a decline of the same work again = %t, %v; want nobody told", again, err)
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
	declineAt := func(started int64, d IdleReleaseDecline) bool {
		t.Helper()
		rootClaim(t, st, claim.RoleArchitect, supervise.StateQueued)
		if _, err := st.Pool().Exec(ctx, `update claims set last_start_row = $2 where issue = $1`, rootIssue, started); err != nil {
			t.Fatal(err)
		}
		told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, d)
		if err != nil {
			t.Fatalf("decline the close at %s: %v", d.At, err)
		}
		return told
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

	if first := declineAt(9, decline); !first {
		t.Fatal("the first decline told nobody, want its message queued")
	}
	if row := read(); !row.declined.Equal(at) || !row.checked.Equal(at) || row.started != 9 || row.pod != "pod-a" || row.messages != 1 {
		t.Fatalf("after the first decline the row = %+v, want it declined and checked at %s in pod-a at start row 9, with one message", row, at)
	}

	again := decline
	again.At, again.PodUID = at.Add(20*time.Minute), "pod-b"
	if second := declineAt(11, again); second {
		t.Fatal("the decline of the same work told a role, want nobody told")
	}
	if row := read(); !row.declined.Equal(at) || !row.checked.Equal(again.At) || row.started != 11 || row.pod != "pod-b" || row.messages != 1 {
		t.Fatalf("after the decline of the same work the row = %+v, want it declined at %s, checked at %s in pod-b at start row 11, and still one message",
			row, at, again.At)
	}

	other := decline
	other.At, other.Commits = at.Add(40*time.Minute), 2
	if third := declineAt(11, other); !third {
		t.Fatal("the decline of other work told nobody, want its message queued")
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
	read := func() (declined, checked time.Time, started int64, messages int) {
		t.Helper()
		if err := st.Pool().QueryRow(ctx, `select declined_at, checked_at, started_row,
			(select count(*) from outbox where issue = $1 and kind = 'role_message')
			from idle_release_declines where issue = $1`, rootIssue).Scan(&declined, &checked, &started, &messages); err != nil {
			t.Fatalf("read the decline of %s: %v", rootIssue, err)
		}
		return declined, checked, started, messages
	}

	if _, err := st.DeclineLeftPodClose(ctx, "", rootIssue, decline); err == nil {
		t.Fatal("a decline with no project was taken")
	}
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, decline); err != nil || !told {
		t.Fatalf("decline the close = %t, %v; want the role told", told, err)
	}
	if declined, checked, started, messages := read(); !declined.Equal(at) || !checked.Equal(at) || started != 7 || messages != 1 {
		t.Fatalf("after the decline: declined %s, checked %s, start row %d, %d messages; want %s, %s, 7 and one message",
			declined, checked, started, messages, at, at)
	}

	again := decline
	again.At = at.Add(20 * time.Minute)
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, again); err != nil || told {
		t.Fatalf("decline the close over the same work = %t, %v; want nobody told", told, err)
	}
	if declined, checked, _, messages := read(); !declined.Equal(at) || !checked.Equal(again.At) || messages != 1 {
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
