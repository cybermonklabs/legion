package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// declineWorkKeyVersion is the version of the migration that adds idle_release_declines.work_key.
const declineWorkKeyVersion = 20261129055642

// declineWorkKeyRelease names the release whose way back the migration's header carries.
const declineWorkKeyRelease = "the work key of a decline"

// A kept pod read repeatedly while a subagent edits files gets a new working-copy commit id on
// every jj snapshot. recordDecline keys its same-work check on the listed unpushed commits other
// than Head (work_key), the count of work commits (commits), whether the working copy holds a
// change (changed), and the role, never on Head: two reads whose Head differs while the other
// unpushed commits and Changed stay the same queue one message, a third read with a new unpushed
// commit queues one more, and a fourth with the same other commits whose working copy is now empty
// (Changed going from true to false) queues one more.
func TestDeclineWorkKeyIgnoresWorkingCopyHeadAndTellsOnNewWork(t *testing.T) {
	t.Parallel()
	const (
		head1   = "1111111111111111111111111111111111111111"
		head2   = "2222222222222222222222222222222222222222"
		head3   = "3333333333333333333333333333333333333333"
		head4   = "4444444444444444444444444444444444444444"
		commitA = "344b5c88aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		commitB = "98765432bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	message := IdleReleaseRow{
		Kind:    "role_message",
		Payload: []byte(`{"role":"legion-legion-legion-208-implementer","body":"push your work"}`),
	}
	declineFor := func(at time.Time, work runtime.WorkspaceWork) IdleReleaseDecline {
		return IdleReleaseDecline{
			At:      at,
			Role:    claim.RoleImplementer,
			Reason:  pods.DeclineUnpushedWork,
			Head:    work.Head,
			WorkKey: work.WorkKey(),
			Commits: work.Count,
			Changed: work.Changed,
			PodUID:  "pod-a",
			Message: &message,
		}
	}

	t.Run("moving_head_then_new_commit_then_emptied_working_copy", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		ctx := context.Background()
		openRunningTree(t, st)
		if err := st.PutClaim(ctx, supervise.Claim{
			Token: claim.Token("legion-legion-legion-208-implementer"), Project: "legion",
			Tree: rootIssue, Issue: rootIssue, Role: claim.RoleImplementer,
			TreeEpoch: 1, Generation: 1, State: supervise.StateIdle, LastStartRow: 5,
		}); err != nil {
			t.Fatal(err)
		}
		type declineRow struct {
			declined, checked time.Time
			head, workKey     string
			commits           int
			changed           bool
			messages          int
		}
		read := func() declineRow {
			t.Helper()
			var row declineRow
			if err := st.Pool().QueryRow(ctx, `select declined_at, checked_at, head, work_key, commits, changed,
				(select count(*) from outbox where issue = $1 and kind = 'role_message')
				from idle_release_declines where issue = $1`, rootIssue).Scan(
				&row.declined, &row.checked, &row.head, &row.workKey, &row.commits, &row.changed, &row.messages); err != nil {
				t.Fatalf("read the decline of %s: %v", rootIssue, err)
			}
			return row
		}

		at1 := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
		first := runtime.WorkspaceWork{Head: head1, Changed: true, Commits: []string{head1, commitA}, Count: 2}
		if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, declineFor(at1, first)); err != nil || !told {
			t.Fatalf("first decline = %t, %v; want role told once", told, err)
		}
		if row := read(); !row.declined.Equal(at1) || !row.checked.Equal(at1) || row.head != head1 || row.workKey != commitA || row.commits != 2 || !row.changed || row.messages != 1 {
			t.Fatalf("after first decline: %+v; want declined/checked %s, head %s, work_key %s, commits 2, changed true, 1 message", row, at1, head1, commitA)
		}

		// Working copy snapshotted to head2 while the other unpushed commit and Changed stayed the same.
		at2 := at1.Add(90 * time.Second)
		second := runtime.WorkspaceWork{Head: head2, Changed: true, Commits: []string{head2, commitA}, Count: 2}
		if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, declineFor(at2, second)); err != nil || told {
			t.Fatalf("second decline with changed Head and same other commits = %t, %v; want nobody told", told, err)
		}
		if row := read(); !row.declined.Equal(at1) || !row.checked.Equal(at2) || row.workKey != commitA || row.commits != 2 || !row.changed || row.messages != 1 {
			t.Fatalf("after second decline: %+v; want declined kept at %s, checked moved to %s, still 1 message", row, at1, at2)
		}

		// A new unpushed commit appeared: tells once more.
		at3 := at2.Add(90 * time.Second)
		third := runtime.WorkspaceWork{Head: head3, Changed: true, Commits: []string{head3, commitB, commitA}, Count: 3}
		if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, declineFor(at3, third)); err != nil || !told {
			t.Fatalf("third decline with new unpushed commit = %t, %v; want role told once more", told, err)
		}
		wantKey := commitB + "," + commitA
		if row := read(); !row.declined.Equal(at3) || !row.checked.Equal(at3) || row.head != head3 || row.workKey != wantKey || row.commits != 3 || !row.changed || row.messages != 2 {
			t.Fatalf("after third decline: %+v; want declined/checked %s, head %s, work_key %s, commits 3, changed true, 2 messages", row, at3, head3, wantKey)
		}

		// Same other unpushed commits, working copy emptied (Changed: true -> false): tells once.
		at4 := at3.Add(90 * time.Second)
		fourth := runtime.WorkspaceWork{Head: head4, Changed: false, Commits: []string{commitB, commitA}, Count: 2}
		if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, declineFor(at4, fourth)); err != nil || !told {
			t.Fatalf("fourth decline with Changed true->false = %t, %v; want role told once", told, err)
		}
		if row := read(); !row.declined.Equal(at4) || !row.checked.Equal(at4) || row.workKey != wantKey || row.commits != 2 || row.changed || row.messages != 3 {
			t.Fatalf("after fourth decline: %+v; want declined/checked %s, work_key %s, commits 2, changed false, 3 messages", row, at4, wantKey)
		}
	})

	t.Run("working_copy_change_only_with_moving_head", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		ctx := context.Background()
		openRunningTree(t, st)
		at1 := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
		first := runtime.WorkspaceWork{Head: head1, Changed: true, Commits: []string{head1}, Count: 1}
		if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, declineFor(at1, first)); err != nil || !told {
			t.Fatalf("first working-copy-only decline = %t, %v; want told", told, err)
		}
		at2 := at1.Add(time.Minute)
		second := runtime.WorkspaceWork{Head: head2, Changed: true, Commits: []string{head2}, Count: 1}
		if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, declineFor(at2, second)); err != nil || told {
			t.Fatalf("second working-copy-only decline with moved Head = %t, %v; want nobody told", told, err)
		}
		var commits, messages int
		var workKey string
		if err := st.Pool().QueryRow(ctx, `select work_key, commits,
			(select count(*) from outbox where issue = $1 and kind = 'role_message')
			from idle_release_declines where issue = $1`, rootIssue).Scan(&workKey, &commits, &messages); err != nil {
			t.Fatal(err)
		}
		if workKey != "-" || commits != 1 || messages != 1 {
			t.Fatalf("after working-copy-only declines: work_key=%q commits=%d messages=%d; want %q, 1, 1", workKey, commits, messages, "-")
		}
	})
}

// 20261129055642 adds idle_release_declines.work_key (text not null default ”). A row written
// before the column takes the empty string and compares as not the same once against a read with a
// key, telling its role once and recording the key so later reads with a moving Head tell nobody.
// Its way back drops the column and deletes its schema_version row so a roll-forward applies it again.
func TestTheDeclineWorkKeyMigrationAddsDefaultAndWayBackReArmsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, declineWorkKeyVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const column = `select count(*)::text from information_schema.columns where table_schema = 'public' and table_name = 'idle_release_declines' and column_name = 'work_key'`
	if got := rowsAsText(t, st, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("work_key column before migration = %v, want none", got)
	}
	const (
		head1   = "1111111111111111111111111111111111111111"
		head2   = "2222222222222222222222222222222222222222"
		commitA = "344b5c88aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	exec(`insert into idle_release_declines
		(project, issue, declined_at, checked_at, role, reason, head, commits, changed, started_row, pod_uid)
		values ('legion', 'LEGION-208', now() - interval '10 minutes', now() - interval '10 minutes', 'implementer', 'unpushed_work', $1, 1, false, 0, 'pod-a')`,
		head1)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through decline work_key: %v", err)
	}
	if got := rowsAsText(t, st, column); !reflect.DeepEqual(got, []string{"1"}) {
		t.Fatalf("work_key column after migration = %v, want 1", got)
	}
	if got := rowsAsText(t, st, `select issue || '=' || work_key from idle_release_declines where issue = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"LEGION-208="}) {
		t.Fatalf("pre-migration row work_key = %v, want empty default", got)
	}

	// Pre-migration row (work_key = '') compares as not the same once, tells once, and stores the key.
	openRunningTree(t, st)
	message := IdleReleaseRow{
		Kind:    "role_message",
		Payload: []byte(`{"role":"legion-legion-legion-208-implementer","body":"push your work"}`),
	}
	work1 := runtime.WorkspaceWork{Head: head1, Changed: false, Commits: []string{commitA}, Count: 1}
	at := time.Now().UTC().Truncate(time.Millisecond)
	if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, IdleReleaseDecline{
		At: at, Role: claim.RoleImplementer, Reason: pods.DeclineUnpushedWork,
		Head: work1.Head, WorkKey: work1.WorkKey(), Commits: work1.Count, Changed: work1.Changed, PodUID: "pod-a", Message: &message,
	}); err != nil || !told {
		t.Fatalf("first decline over pre-migration row = %t, %v; want told once", told, err)
	}
	work2 := runtime.WorkspaceWork{Head: head2, Changed: false, Commits: []string{commitA}, Count: 1}
	if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, IdleReleaseDecline{
		At: at.Add(time.Minute), Role: claim.RoleImplementer, Reason: pods.DeclineUnpushedWork,
		Head: work2.Head, WorkKey: work2.WorkKey(), Commits: work2.Count, Changed: work2.Changed, PodUID: "pod-a", Message: &message,
	}); err != nil || told {
		t.Fatalf("second decline with moved Head = %t, %v; want nobody told", told, err)
	}

	exec(wayBackOf(t, declineWorkKeyVersion, declineWorkKeyRelease))
	const version = `select count(*)::text from schema_version where version = 20261129055642`
	if got := append(rowsAsText(t, st, column), rowsAsText(t, st, version)...); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("after way back, work_key column and schema_version row = %v, want neither", got)
	}

	applied, err := st.Migrate(ctx)
	if err != nil || applied != 1 {
		t.Fatalf("roll forward applied %d migrations (%v), want 1", applied, err)
	}
	if got := rowsAsText(t, st, column); !reflect.DeepEqual(got, []string{"1"}) {
		t.Fatalf("work_key column after roll forward = %v, want 1", got)
	}
}
