package store

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestHistoricalIdleReleaseSQLKeepsMarkedTeardownsAndRecoversUncommittedClaims(t *testing.T) {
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
		(13, 'issue_bundle', 'LEGION-5', '{"tree":"LEGION-5","generation":3,"treeGeneration":7,"launcher":true,"close":true}', 0, now(), ''),
		(14, 'issue_release', 'LEGION-5', '{"tree":"LEGION-5","generation":3,"treeGeneration":7}', 0, now(), ''),
		(15, 'supervise', 'LEGION-6', '{"op":"release","tree":"LEGION-6","role":"architect","generation":1}', 0, now(), '')`,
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

	// Run the historic SQL by itself to observe what it did before the guard.
	applyHistoricalReleaseSQL(t, st, idleReleaseRemovedVersion)
	migrateThrough(t, st, unownedReleaseRemovedVersion-1)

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
	if applied, err := st.Migrate(ctx); applied != 0 || err == nil || !strings.Contains(err.Error(), "settle pending automatic releases") {
		t.Fatalf("upgrade with committed and recorded teardowns: applied=%d err=%v, want refusal before teardown removal", applied, err)
	}
	if got := rowsAsText(t, st, startsOfClaims); len(got) != 6 || got[0] != "legion-legion-legion-1-implementer 0" || got[3] != "legion-legion-legion-3-implementer 0" {
		t.Fatalf("refused upgrade changed recovery authorization: %q", got)
	}
	if got := rowsAsText(t, st, `select issue from issue_releases order by issue`); !reflect.DeepEqual(got, []string{"LEGION-1", "LEGION-3"}) {
		t.Fatalf("refused upgrade changed preserved release marks: %q", got)
	}
}

func applyHistoricalReleaseSQL(t *testing.T, st *Store, version int) {
	t.Helper()
	all := migrationsThrough(t, version)
	migration := all[len(all)-1]
	if migration.Version != version {
		t.Fatalf("no embedded historical migration %d", version)
	}
	execAll(t, st, migration.SQL, `insert into schema_version (version) values (`+strconv.Itoa(version)+`)`)
}

func TestTheUpgradeRefusesUnsettledAutomaticReleasesBeforeRemovingIdleRelease(t *testing.T) {
	t.Parallel()
	const idleMark = `insert into issue_releases (project, issue, generation, first_row, boundary_row, last_row, started_row, role, kind, committed, teardown)
		values ('legion', 'LEGION-1', 1, 20, 21, 22, 0, 'implementer', 'idle', false, '')`
	const outbox = `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values `
	const releasedClaim = `insert into claims (token, project, tree, issue, role, generation, state, suspended_by, session, session_file,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('legion-legion-legion-1-implementer', 'legion', 'LEGION-1', 'LEGION-1', 'implementer', 1,
			'suspended', 'released', 'ses_released', 'ses_released.jsonl', 0, 0, 0, 0)`
	const staleStart = outbox + `(23, 'supervise', 'LEGION-1',
		'{"op":"start","tree":"LEGION-1","role":"implementer","generation":2,"releaseResume":true}', 0, now(), '')`
	const currentStart = outbox + `(23, 'supervise', 'LEGION-1',
		'{"op":"start","tree":"LEGION-1","role":"implementer","generation":1,"releaseResume":true}', 0, now(), '')`
	const copyStart = `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error)
		select 24, kind, issue, payload, attempts, next_at, last_error from outbox where id = 23`
	const namedSuspension = `update issue_releases set suspended = '{legion-legion-legion-1-implementer}'`
	const activeLease = `update outbox set lease_token = 'old-executor', lease_until = now() + interval '1 day'`
	const pauseHold = `with ended_pause as (
		insert into project_pauses (project, began_at, by_kind, by_session, reason, ended_at, ended_by_kind, ended_by_session)
		values ('LEGION', now() - interval '2 days', 'operator', '', 'waiting for the pod', now() - interval '1 day', 'operator', '')
		returning id, project
	)
	insert into project_pause_pod_holds (pause_id, project, issue, held_at)
	select id, project, 'LEGION-1', now() - interval '2 days' from ended_pause`
	for _, tc := range []struct {
		name       string
		statements []string
	}{
		{"committed mark", []string{idleMark, `update issue_releases set committed = true`}},
		{"recorded mark", []string{idleMark, `insert into pod_releases (project, issue, generation, at, issue_release_id)
			select project, issue, generation, '2000-01-01T00:00:00Z', id from issue_releases`}},
		{"receipt names a mark of another project", []string{idleMark, `insert into pod_releases (project, issue, generation, at, issue_release_id)
			select 'other', 'OTHER-1', generation, '2000-01-01T00:00:00Z', id from issue_releases`}},
		{"unowned mark", []string{idleMark, `update issue_releases set kind = 'unowned', role = ''`}},
		{"release effect without a mark", []string{outbox + `(21, 'supervise', 'LEGION-1', '{"op":"release"}', 1, now(), '')`}},
		{"teardown after the range", []string{idleMark, outbox + `(23, 'issue_release', 'LEGION-1', '{}', 1, now(), '')`}},
		{"workspace read before the range", []string{idleMark, outbox + `(19, 'issue_bundle', 'LEGION-1', '{}', 1, now(), '')`}},
		{"release effect of another issue", []string{idleMark, outbox + `(21, 'supervise', 'LEGION-2', '{"op":"release"}', 1, now(), '')`}},
		{"release mark of another project", []string{idleMark, `update issue_releases set project = 'other'`,
			outbox + `(21, 'supervise', 'LEGION-1', '{"op":"release"}', 1, now(), '')`}},
		{"close in another project's mark range", []string{idleMark, `update issue_releases set project = 'other'`,
			outbox + `(21, 'issue_bundle', 'LEGION-1', '{"close":true}', 1, now(), '')`}},
		{"claim of another project names the same issue", []string{idleMark,
			`update issue_releases set suspended = '{legion-other-legion-1-implementer}'`,
			`insert into claims (token, project, tree, issue, role, generation, state, suspended_by, session, session_file,
				launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-other-legion-1-implementer', 'other', 'LEGION-1', 'LEGION-1', 'implementer', 1,
				'suspended', 'released', 'ses_other', 'ses_other.jsonl', 0, 0, 0, 0)`}},
		{"launcher close at the first row", []string{idleMark, outbox + `(20, 'issue_bundle', 'LEGION-1', '{"close":true}', 1, now(), '')`}},
		{"role close at the last row", []string{idleMark, outbox + `(22, 'issue_bundle', 'LEGION-1', '{"closeRoles":["planner"]}', 1, now(), '')`}},
		{"released claim without a mark or a start", []string{releasedClaim}},
		{"released claim has only a stale cancellation start", []string{releasedClaim, staleStart}},
		{"stale start prevents recovery of a marked claim", []string{releasedClaim, idleMark, namedSuspension, staleStart}},
		{"cancellation start encodes generation as a string", []string{releasedClaim,
			outbox + `(23, 'supervise', 'LEGION-1',
				'{"op":"start","tree":"LEGION-1","role":"implementer","generation":"1","releaseResume":true}', 0, now(), '')`}},
		{"an empty explicit claim would cause a duplicate default start", []string{releasedClaim, idleMark, namedSuspension,
			outbox + `(23, 'supervise', 'LEGION-1',
				'{"op":"start","tree":"LEGION-1","role":"implementer","generation":1,"claim":"","releaseResume":true}', 0, now(), '')`}},
		{"two valid starts address the released claim", []string{releasedClaim, currentStart, copyStart}},
		{"an empty claim competes with a valid start", []string{releasedClaim, idleMark, namedSuspension, currentStart, copyStart,
			`update outbox set payload = payload || '{"claim":""}'::jsonb where id = 24`}},
		{"a malformed start competes with a valid start", []string{releasedClaim, currentStart, copyStart,
			`update outbox set payload = payload || '{"generation":"1"}'::jsonb where id = 24`}},
		{"a role change targets the same named claim", []string{releasedClaim, currentStart, copyStart,
			`update outbox set payload = payload || '{"role":"tester","claim":"legion-legion-legion-1-implementer"}'::jsonb where id = 24`}},
		{"foreign token stored under the canonical project", []string{releasedClaim, idleMark,
			`update claims set token = 'legion-other-legion-1-implementer'`,
			`update issue_releases set suspended = '{legion-other-legion-1-implementer}'`}},
		{"cancellation start names another issue", []string{releasedClaim,
			outbox + `(23, 'supervise', 'LEGION-1',
				'{"op":"start","tree":"LEGION-1","role":"implementer","generation":1,"issue":"LEGION-2","releaseResume":true}', 0, now(), '')`}},
		{"recovery start repeats the row issue in its payload", []string{releasedClaim, idleMark, namedSuspension,
			outbox + `(23, 'supervise', 'LEGION-1',
				'{"op":"start","tree":"LEGION-1","role":"implementer","generation":1,"issue":"LEGION-1","releaseResume":true}', 0, now(), '')`}},
		{"unexpired lease of a matched teardown", []string{idleMark,
			outbox + `(22, 'issue_release', 'LEGION-1', '{}', 0, now(), '')`, activeLease}},
		{"unexpired lease of a cancellation start", []string{releasedClaim, currentStart, activeLease}},
		{"unexpired lease of a recovery start without releaseResume", []string{releasedClaim, idleMark, namedSuspension,
			outbox + `(23, 'supervise', 'LEGION-1',
				'{"op":"start","tree":"LEGION-1","role":"implementer","generation":1}', 0, now(), '')`, activeLease}},
		{"open pod hold after its pause ended", []string{pauseHold}},
		{"open wake awaits its first turn", []string{
			`insert into pod_resumes (project, issue, role, kind, at, claim, queued)
			values ('legion', 'LEGION-1', 'implementer', 'delivery', now(), 'legion-legion-legion-1-implementer', true)`}},
		{"armed backstop has not fired", []string{
			`insert into pod_wake_backstops (project, issue, role, due_at, claim)
			values ('legion', 'LEGION-1', 'implementer', now() + interval '1 day', 'legion-legion-legion-1-implementer')`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			migrateThrough(t, st, idleReleaseRemovedVersion-1)
			execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
				values ('LEGION-1', 'LEGION-1', 'LEGION', 'first', 'implementing', 1, 'in_progress', 'A', 1, 1),
				('LEGION-2', 'LEGION-2', 'LEGION', 'second', 'implementing', 1, 'in_progress', 'B', 1, 1)`)
			execAll(t, st, tc.statements...)
			assertAutomaticReleaseRefusal(t, st, "20261225235258",
				`select row_to_json(p)::text from project_pauses p order by id`,
				`select row_to_json(h)::text from project_pause_pod_holds h order by id`,
				`select row_to_json(w)::text from pod_resumes w order by id`,
				`select row_to_json(b)::text from pod_wake_backstops b order by id`)
		})
	}
}

func assertAutomaticReleaseRefusal(t *testing.T, st *Store, version string, extraQueries ...string) {
	t.Helper()
	queries := []string{
		`select row_to_json(o)::text from outbox o order by id`,
		`select row_to_json(m)::text from issue_releases m order by id`,
		`select row_to_json(p)::text from pod_releases p order by id`,
		`select row_to_json(w)::text from issue_release_worker_sessions w order by issue_release_id, claim`,
		`select row_to_json(c)::text from claims c order by token`,
		`select version::text from schema_version order by version`,
		`select (to_regclass('pod_releases_archive') is null)::text`,
	}
	queries = append(queries, extraQueries...)
	before := make([][]string, len(queries))
	for i, query := range queries {
		before[i] = rowsAsText(t, st, query)
	}
	applied, err := st.Migrate(t.Context())
	if applied != 0 || err == nil || !strings.Contains(err.Error(), version) ||
		!strings.Contains(err.Error(), "settle pending automatic releases") {
		t.Fatalf("upgrade with unsettled automatic releases: applied=%d err=%v, want refusal at %s", applied, err, version)
	}
	for i, query := range queries {
		if got := rowsAsText(t, st, query); !reflect.DeepEqual(got, before[i]) {
			t.Errorf("refused upgrade changed rows for %q: got %q, want %q", query, got, before[i])
		}
	}
}

func TestTheUpgradeRecoversTheCurrentClaimOfAnUncommittedIdleRelease(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, idleReleaseRemovedVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'first', 'implementing', 1, 'in_progress', 'A', 1, 7),
		('LEGION-2', 'LEGION-2', 'LEGION', 'second', 'implementing', 1, 'in_progress', 'B', 1, 1)`,
		`insert into claims (token, project, tree, issue, role, generation, state, suspended_by, session, session_file, locator,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('legion-legion-legion-1-worker-a', 'legion', 'LEGION-2', 'LEGION-1', 'architect', 1,
		'suspended', 'released', 'ses_current', 'ses_current.jsonl', '{"runtime":"tmux","incarnation":"1:2"}', 0, 0, 0, 0),
		('legion-legion-legion-1-tester', 'legion', 'LEGION-1', 'LEGION-1', 'tester', 1,
		'suspended', 'operator', 'ses_other', 'ses_other.jsonl', '{"runtime":"tmux","incarnation":"1:3"}', 0, 0, 0, 0),
		('legion-legion-legion-2-implementer', 'legion', 'LEGION-2', 'LEGION-2', 'implementer', 1,
		'suspended', 'released', 'ses_cancelled', 'ses_cancelled.jsonl', null, 0, 0, 0, 0)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(18, 'supervise', 'LEGION-2', '{"op":"start","tree":"LEGION-2","role":"implementer","claim":"legion-legion-legion-2-worker-b","generation":1}', 0, now(), ''),
		(19, 'issue_bundle', 'LEGION-1', '{"tree":"LEGION-1","generation":1,"treeGeneration":7,"launcher":true,"close":true}', 0, now(), ''),
		(20, 'issue_bundle', 'LEGION-1', '{"tree":"LEGION-1","generation":1,"treeGeneration":7,"role":"architect"}', 0, now(), ''),
		(21, 'supervise', 'LEGION-1', '{"op":"release","tree":"LEGION-1","role":"architect","generation":7}', 0, now(), ''),
		(22, 'issue_release', 'LEGION-1', '{"tree":"LEGION-1","generation":1,"treeGeneration":7}', 0, now(), ''),
		(23, 'supervise', 'LEGION-2', '{"op":"start","tree":"LEGION-2","role":"implementer","task":"Continue.","generation":1,"releaseResume":true}', 0, now(), '')`,
		`update outbox set lease_token = 'expired-executor', lease_until = now() - interval '1 day' where id = 21`,
		`select setval(pg_get_serial_sequence('outbox', 'id'), 23)`,
		`insert into issue_releases (project, issue, generation, first_row, boundary_row, last_row, started_row, role, committed, teardown, suspended)
		values ('legion', 'LEGION-1', 1, 20, 21, 22, 0, 'architect', false, '',
		'{legion-legion-legion-1-worker-a,legion-legion-legion-1-tester}')`,
		`with ended_pause as (
			insert into project_pauses (project, began_at, by_kind, by_session, reason, ended_at, ended_by_kind, ended_by_session)
			values ('LEGION', now() - interval '2 days', 'operator', '', 'settled hold', now() - interval '1 day', 'operator', '')
			returning id, project
		)
		insert into project_pause_pod_holds (pause_id, project, issue, held_at, ended_at, ended_why)
		select id, project, 'LEGION-1', now() - interval '2 days', now() - interval '1 day', 'ready' from ended_pause`,
		`insert into pod_resumes (project, issue, role, kind, at, claim, first_turn_at, closed_at) values
			('legion', 'LEGION-1', 'implementer', 'delivery', now(), 'legion-legion-legion-1-implementer', now(), null),
			('legion', 'LEGION-2', 'implementer', 'delivery', now(), 'legion-legion-legion-2-implementer', null, now())`,
		`insert into pod_wake_backstops (project, issue, role, due_at, claim, fired)
		values ('legion', 'LEGION-1', 'implementer', now() - interval '1 day', 'legion-legion-legion-1-implementer', true)`)

	migrateThrough(t, st, unownedReleaseRemovedVersion)
	const starts = `select id || ' ' || issue || ' ' || payload::text from outbox where kind = 'supervise' order by id`
	if got, want := rowsAsText(t, st, starts), []string{
		`18 LEGION-2 {"op": "start", "role": "implementer", "tree": "LEGION-2", "claim": "legion-legion-legion-2-worker-b", "generation": 1}`,
		`23 LEGION-2 {"op": "start", "role": "implementer", "task": "Continue.", "tree": "LEGION-2", "generation": 1}`,
		`24 LEGION-1 {"op": "start", "role": "architect", "tree": "LEGION-1", "claim": "legion-legion-legion-1-worker-a", "generation": 7}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("starts after recovery = %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, st, `select token || ' ' || state || ' ' || session from claims order by token`),
		[]string{"legion-legion-legion-1-tester queued ses_other", "legion-legion-legion-1-worker-a queued ses_current",
			"legion-legion-legion-2-implementer queued ses_cancelled"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("claims after recovery = %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, st, `select id || ' ' || kind from outbox order by id`),
		[]string{"18 supervise", "19 issue_bundle", "23 supervise", "24 supervise"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox after recovery = %q, want %q", got, want)
	}
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("upgrade the recovered store to the last migration: %v", err)
	}
	retireSandboxChecksFor(t, st, "LEGION")
	decodeEveryOutboxRow(t, st)
}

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
