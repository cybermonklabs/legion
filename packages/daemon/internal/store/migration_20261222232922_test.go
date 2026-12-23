package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// An idle release in flight when a database upgrades past 20261222232922_idle_release_removed is
// one of two kinds. A release whose teardown committed (issue_releases.committed) or recorded the
// release (a pod_releases row names its mark) may have taken its pod already: its mark and its
// queued teardown row stay, and this release's teardown, which reads such a mark ReleaseActs whatever
// rule wrote it, finishes it: it records the release once and clears the mark. It queues no start:
// the claims it stopped come back in the pod that replaces it, once its teardown has finished.
// Every other release took no pod: its mark and every row it queued (its workspace check, role
// stops and teardown) go, so nothing holds the issue's starts, and a row of another kind that took
// an id inside the release's range stays. Each claim the release stopped that still stands stopped
// by it is given one start, which brings its role back where it stands: the role's own claim with
// no claim named, a second claim of the role by its token, each on the issue's tree and its start
// generation, so a claim that still names a tree its issue left (a child re-admitted as a root of
// its own) is started in the issue's tree, as its tree architect. A cancelled release's resume of
// its claim stays as a plain start, the one
// wake that claim is owed. So each stopped claim is woken exactly once. A kept teardown loses the
// scope and the confirmation of its check's read (readScope, readConfirmed), which the release
// before writes and this release's strict decoding refuses. The marks, rows and claims are seeded
// as the release before writes them: the check first and the teardown last in its mark's rows, the
// committed one on its retry, the claim tokens as claim.NewToken spells them.
func TestTheUpgradeFinishesACommittedIdleReleaseAndWakesEachClaimOfAnUncommittedOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, idleReleaseRemovedVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
		select key, tree, 'LEGION', key, 'implementing', generation, 'in_progress', rank, 1, tree_generation
		from (values ('LEGION-1', 'LEGION-1', 1, 1, 'A'), ('LEGION-2', 'LEGION-2', 2, 2, 'B'), ('LEGION-3', 'LEGION-3', 1, 1, 'C'),
			('LEGION-4', 'LEGION-4', 1, 1, 'D'), ('LEGION-5', 'LEGION-5', 3, 7, 'E'), ('LEGION-6', 'LEGION-6', 1, 1, 'F'))
			seed(key, tree, generation, tree_generation, rank)`,
		`insert into claims (token, project, tree, issue, role, generation, state, suspended_by,
		session, session_file, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', tree, issue, role, 1, 'suspended', 'released', 'ses_' || token, 'ses_' || token || '.jsonl',
			jsonb_build_object('runtime', 'tmux', 'claim', token, 'incarnation', '1:2'), 0, 0, 0, 0
		from (values ('legion-legion-legion-1-implementer', 'LEGION-1', 'LEGION-1', 'implementer'),
			('legion-legion-legion-2-implementer', 'LEGION-2', 'LEGION-2', 'implementer'),
			('legion-legion-legion-2-implementer-2', 'LEGION-2', 'LEGION-2', 'implementer'),
			('legion-legion-legion-3-implementer', 'LEGION-3', 'LEGION-3', 'implementer'),
			('legion-legion-legion-4-implementer', 'LEGION-4', 'LEGION-4', 'implementer'),
			-- A child of LEGION-6's closed tree, re-admitted as a root of its own: its claim still
			-- names the tree it left.
			('legion-legion-legion-5-architect', 'LEGION-5', 'LEGION-6', 'architect')) seed(token, issue, tree, role)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(3, 'issue_release', 'LEGION-1', '{"tree":"LEGION-1","generation":1,"treeGeneration":1,"readScope":"allHeads","readConfirmed":true}', 1, now(), 'the runtime failed after it took the pod'),
		(4, 'issue_bundle', 'LEGION-2', '{"tree":"LEGION-2","generation":2,"treeGeneration":2,"role":"implementer","allHeads":true}', 0, now(), ''),
		(5, 'supervise', 'LEGION-2', '{"op":"release","tree":"LEGION-2","role":"tester","generation":2}', 0, now(), ''),
		(6, 'supervise', 'LEGION-2', '{"op":"start","tree":"LEGION-2","role":"tester","generation":2,"phase":"implementing","task":"Continue."}', 0, now(), ''),
		(7, 'issue_release', 'LEGION-2', '{"tree":"LEGION-2","generation":2,"treeGeneration":2}', 0, now(), ''),
		(10, 'issue_release', 'LEGION-3', '{"tree":"LEGION-3","generation":1,"treeGeneration":1,"readScope":"ordinary"}', 1, now(), 'the clear of the mark failed'),
		(11, 'supervise', 'LEGION-4', '{"op":"start","tree":"LEGION-4","role":"implementer","generation":1,"task":"Continue.","releaseResume":true}', 0, now(), ''),
		(12, 'issue_bundle', 'LEGION-5', '{"tree":"LEGION-5","generation":3,"treeGeneration":7,"role":"architect"}', 0, now(), ''),
		(14, 'issue_release', 'LEGION-5', '{"tree":"LEGION-5","generation":3,"treeGeneration":7}', 0, now(), '')`,
		// The ids above are the outbox's own: a row queued later takes one above them.
		`select setval(pg_get_serial_sequence('outbox', 'id'), (select max(id) from outbox))`,
		`insert into issue_releases (project, issue, generation, first_row, boundary_row, last_row, started_row, role, kind,
			committed, teardown, suspended) values
		('legion', 'LEGION-1', 1, 1, 2, 3, 0, 'implementer', 'idle', true, 'reached', '{legion-legion-legion-1-implementer}'),
		('legion', 'LEGION-2', 2, 4, 5, 7, 0, 'implementer', 'idle', false, '',
			'{legion-legion-legion-2-implementer,legion-legion-legion-2-implementer-2}'),
		('legion', 'LEGION-3', 1, 8, 9, 10, 0, 'implementer', 'idle', false, 'reached', '{legion-legion-legion-3-implementer}'),
		('legion', 'LEGION-5', 3, 12, 13, 14, 0, 'architect', 'idle', false, '', '{legion-legion-legion-5-architect}')`,
		`insert into pod_releases (project, issue, generation, roles, at, issue_release_id, claims)
		select 'legion', 'LEGION-3', 1, 'implementer', now(), id, 'legion-legion-legion-3-implementer' from issue_releases where issue = 'LEGION-3'`)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the store: %v", err)
	}

	if got, want := rowsAsText(t, st, `select issue from issue_releases order by issue`), []string{"LEGION-1", "LEGION-3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the release marks are those of %q, want %q: the committed and the recorded release's, and not the uncommitted one's", got, want)
	}
	const rows = `select issue || ' ' || kind || coalesce(' ' || (payload->>'op'), '') || coalesce(' ' || (payload->>'claim'), '')
		from outbox order by issue, kind, coalesce(payload->>'claim', ''), payload->>'role'`
	if got, want := rowsAsText(t, st, rows), []string{
		"LEGION-1 issue_release",
		"LEGION-2 supervise start",
		"LEGION-2 supervise start",
		"LEGION-2 supervise start legion-legion-legion-2-implementer-2",
		"LEGION-3 issue_release",
		"LEGION-4 supervise start",
		"LEGION-5 supervise start",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the outbox holds %q, want %q: the committed and the recorded release's teardowns, one start for each claim an uncommitted release stopped and none of its own rows, the start of another kind in its range, and the cancelled release's resume", got, want)
	}
	const starts = `select payload::text from outbox where kind = 'supervise' order by issue, coalesce(payload->>'claim', ''), payload->>'role'`
	if got, want := rowsAsText(t, st, starts), []string{
		`{"op": "start", "role": "implementer", "tree": "LEGION-2", "generation": 2}`,
		`{"op": "start", "role": "tester", "task": "Continue.", "tree": "LEGION-2", "phase": "implementing", "generation": 2}`,
		`{"op": "start", "role": "implementer", "tree": "LEGION-2", "claim": "legion-legion-legion-2-implementer-2", "generation": 2}`,
		`{"op": "start", "role": "implementer", "task": "Continue.", "tree": "LEGION-4", "generation": 1}`,
		`{"op": "start", "role": "architect", "tree": "LEGION-5", "generation": 7}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the starts are %q, want %q: a bare start of each stopped claim in its issue's tree on its start generation, the start of another kind kept, and the cancelled release's resume without its mark", got, want)
	}
	if got, want := rowsAsText(t, st, `select payload::text from outbox where kind = 'issue_release' order by issue`), []string{
		`{"tree": "LEGION-1", "generation": 1, "treeGeneration": 1}`,
		`{"tree": "LEGION-3", "generation": 1, "treeGeneration": 1}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the kept teardowns are %q, want %q: each without the scope and the confirmation of its check's read", got, want)
	}
	decodeEveryOutboxRow(t, st)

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

	const claims = `select token || ' ' || state || ' ' || (locator is null)::text || ' ' || session from claims order by token`
	var want []string
	for _, token := range []string{"legion-legion-legion-1-implementer", "legion-legion-legion-2-implementer",
		"legion-legion-legion-2-implementer-2", "legion-legion-legion-3-implementer", "legion-legion-legion-4-implementer",
		"legion-legion-legion-5-architect"} {
		want = append(want, token+" queued true ses_"+token)
	}
	if got := rowsAsText(t, st, claims); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the claims the releases stopped are %q, want %q: each queued with no process and its session kept", got, want)
	}
	// The starts of each claim: a row naming no claim starts the role's own (claim.NewToken).
	const startsOfClaims = `select c.token || ' ' || count(o.id) from claims c left join outbox o on o.issue = c.issue
		and o.kind = 'supervise' and o.payload->>'op' = 'start' and o.payload->>'role' = c.role
		and coalesce(o.payload->>'claim', 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role) = c.token
		group by c.token order by c.token`
	if got, want := rowsAsText(t, st, startsOfClaims), []string{
		"legion-legion-legion-1-implementer 0", "legion-legion-legion-2-implementer 1", "legion-legion-legion-2-implementer-2 1",
		"legion-legion-legion-3-implementer 0", "legion-legion-legion-4-implementer 1", "legion-legion-legion-5-architect 1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the queued starts of each claim are %q, want %q: one for each claim an uncommitted and the cancelled release stopped, none for a claim whose release keeps its teardown", got, want)
	}
}

// decodeEveryOutboxRow fails t for each outbox row this release's strict decoding refuses
// (record.DecodeOutboxPayload), which a row left by the upgrade must never be.
func decodeEveryOutboxRow(t *testing.T, st *Store) {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), `select id, kind, issue, payload from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatal(err)
		}
		if _, err := record.DecodeOutboxPayload(row); err != nil {
			t.Errorf("row %d left by the upgrade does not decode: %v", row.ID, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
