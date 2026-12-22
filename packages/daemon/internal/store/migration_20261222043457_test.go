package store

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// An idle release in flight when a database upgrades past 20261222043457_idle_release_removed is
// one of two kinds. A release whose teardown committed (issue_releases.committed) or recorded the
// release (a pod_releases row names its mark) may have taken its pod already: its mark and its
// queued teardown row stay, and this release's teardown, which reads such a mark ReleaseActs whatever
// rule wrote it, finishes it: it records the release once and clears the mark. Every other release
// took no pod: its mark and its role stops go, and its workspace check and its teardown each read
// the release as over (ReleaseOver), so the pod stands. Each claim either release stopped comes
// out queued with no process and its session kept, the one wake the boot's start of a queued owner
// gives it (workflow's TestTheUpgradeReleasesEverySuspendedClaimToItsStep); a cancelled release's
// resume of its claim is deleted, so nothing wakes a claim twice. The marks and rows are seeded as
// the release before writes them: the teardown last in its mark's rows, the committed one on its
// retry.
func TestTheUpgradeFinishesACommittedIdleReleaseAndDeletesAnUncommittedOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, idleReleaseRemovedVersion-1)
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, suspended_by,
		session, session_file, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', issue, issue, 'implementer', 1, 'suspended', 'released', 'ses_' || token, 'ses_' || token || '.jsonl',
			jsonb_build_object('runtime', 'tmux', 'claim', token, 'incarnation', '1:2'), 0, 0, 0, 0
		from (values ('committed', 'LEGION-1'), ('uncommitted', 'LEGION-2'), ('recorded', 'LEGION-3'),
			('cancelled', 'LEGION-4')) seed(token, issue)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(3, 'issue_release', 'LEGION-1', '{"tree":"LEGION-1","generation":1,"treeGeneration":1}', 1, now(), 'the runtime failed after it took the pod'),
		(5, 'supervise', 'LEGION-2', '{"op":"release","tree":"LEGION-2","role":"tester","generation":1}', 0, now(), ''),
		(6, 'issue_bundle', 'LEGION-2', '{"tree":"LEGION-2","generation":1,"treeGeneration":1,"role":"implementer","allHeads":true}', 0, now(), ''),
		(7, 'issue_release', 'LEGION-2', '{"tree":"LEGION-2","generation":1,"treeGeneration":1}', 0, now(), ''),
		(10, 'issue_release', 'LEGION-3', '{"tree":"LEGION-3","generation":1,"treeGeneration":1}', 1, now(), 'the clear of the mark failed'),
		(11, 'supervise', 'LEGION-4', '{"op":"start","tree":"LEGION-4","role":"implementer","generation":1,"task":"Continue.","releaseResume":true}', 0, now(), '')`,
		`insert into issue_releases (project, issue, generation, first_row, boundary_row, last_row, started_row, role, kind,
			committed, teardown, suspended) values
		('legion', 'LEGION-1', 1, 1, 1, 3, 0, 'implementer', 'idle', true, 'reached', '{committed}'),
		('legion', 'LEGION-2', 1, 4, 4, 7, 0, 'implementer', 'idle', false, '', '{uncommitted}'),
		('legion', 'LEGION-3', 1, 8, 8, 10, 0, 'implementer', 'idle', false, 'reached', '{recorded}')`,
		`insert into pod_releases (project, issue, generation, roles, at, issue_release_id, claims)
		select 'legion', 'LEGION-3', 1, 'implementer', now(), id, 'recorded' from issue_releases where issue = 'LEGION-3'`)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the store: %v", err)
	}

	if got, want := rowsAsText(t, st, `select issue from issue_releases order by issue`), []string{"LEGION-1", "LEGION-3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the release marks are those of %q, want %q: the committed and the recorded release's, and not the uncommitted one's", got, want)
	}
	if got, want := rowsAsText(t, st, `select id::text from outbox order by outbox.id`), []string{"3", "6", "7", "10"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the outbox holds rows %q, want %q: each teardown and the uncommitted release's check, and neither its role stop nor the cancelled release's resume", got, want)
	}

	released := func(issue string, row int64) IssueReleased {
		return IssueReleased{Issue: issue, Tree: issue, IssueGeneration: 1, TreeGeneration: 1, Row: row}
	}
	for _, tc := range []struct {
		issue               string
		row                 int64
		podTaken, committed bool
	}{{"LEGION-1", 3, false, true}, {"LEGION-3", 10, true, false}} {
		first, err := st.IssueRelease(ctx, "legion", released(tc.issue, tc.row), record.OutOfWorkflow)
		if err != nil {
			t.Fatalf("the teardown of %s reads its release: %v", tc.issue, err)
		}
		if first.Act != ReleaseActs || first.PodTaken != tc.podTaken || first.Committed != tc.committed {
			t.Fatalf("the teardown of %s read %+v, want it to act on its release (taken %t, committed %t): the runtime may have taken the pod",
				tc.issue, first, tc.podTaken, tc.committed)
		}
		// The teardown's steps after the runtime's answer, as internal/daemon's releaseIssue takes
		// them: the runtime's read of a release not yet recorded, the record of the release, then
		// the clear of its mark.
		if !first.PodTaken {
			inner, err := st.CommitIssueRelease(ctx, "legion", released(tc.issue, tc.row), record.OutOfWorkflow)
			if err != nil || inner.Act != ReleaseActs {
				t.Fatalf("the runtime's read of the release of %s = %+v, %v; want it to act", tc.issue, inner, err)
			}
		}
		if _, _, err := st.RecordPodRelease(ctx, PodRelease{Project: "legion", Issue: tc.issue, Generation: 1, At: time.Now().UTC(), Release: first.Release}); err != nil {
			t.Fatalf("record the release of %s: %v", tc.issue, err)
		}
		if err := st.ClearIssueRelease(ctx, "legion", tc.issue); err != nil {
			t.Fatalf("clear the release mark of %s: %v", tc.issue, err)
		}
		again, err := st.IssueRelease(ctx, "legion", released(tc.issue, tc.row), record.OutOfWorkflow)
		if err != nil || again.Act != ReleaseOver {
			t.Fatalf("the finished teardown of %s read again = %+v, %v; want its release over", tc.issue, again, err)
		}
	}
	if got, want := rowsAsText(t, st, `select issue || ' ' || count(*) from pod_releases group by issue order by issue`), []string{"LEGION-1 1", "LEGION-3 1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the records of the finished teardowns are %q, want %q: one release each", got, want)
	}

	if decision, err := st.IssueRelease(ctx, "legion", released("LEGION-2", 7), record.OutOfWorkflow); err != nil || decision.Act != ReleaseOver {
		t.Fatalf("the uncommitted release's teardown read %+v, %v; want its release over, so it takes no pod", decision, err)
	}
	if decision, err := st.IssueReleaseCheck(ctx, "legion", "LEGION-2", 6); err != nil || decision.Act != ReleaseOver {
		t.Fatalf("the uncommitted release's workspace check read %+v, %v; want its release over", decision, err)
	}

	const claims = `select token || ' ' || state || ' ' || (locator is null)::text || ' ' || session from claims order by token`
	if got, want := rowsAsText(t, st, claims), []string{
		"cancelled queued true ses_cancelled", "committed queued true ses_committed",
		"recorded queued true ses_recorded", "uncommitted queued true ses_uncommitted",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the claims the releases stopped are %q, want %q: each queued with no process and its session kept", got, want)
	}
	if got := rowsAsText(t, st, `select id::text from outbox where kind = 'supervise' and payload->>'op' = 'start'`); len(got) != 0 {
		t.Fatalf("after the upgrade the outbox still holds the starts %q, which would wake a released claim a second time", got)
	}
}
