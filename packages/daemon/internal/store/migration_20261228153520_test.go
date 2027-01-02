package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const roundAndCloseReadNothingVersion = 20261228153520

func seedSandboxCheckCutover(t *testing.T) *Store {
	t.Helper()
	st := emptyStore(t)
	migrateThrough(t, st, unownedReleaseRemovedVersion)
	execAll(t, st, `insert into issues (key, tree, project, parent, title, phase, generation, tree_generation, status, rank, last_dispatch_seq) values
		('LEGION-100', 'LEGION-100', 'LEGION', null, 'Running tree', 'implementing', 2, 17, 'in_progress', 'A', 1),
		('LEGION-101', 'LEGION-100', 'LEGION', 'LEGION-100', 'Left child without live roles', 'done', 3, 1, 'backlog', 'B', 2),
		('LEGION-102', 'LEGION-100', 'LEGION', 'LEGION-100', 'Left child with live roles', 'done', 4, 1, 'backlog', 'C', 3),
		('LEGION-103', 'LEGION-100', 'LEGION', 'LEGION-100', 'Unowned pod', 'implementing', 5, 1, 'in_progress', 'D', 4),
		('LEGION-104', 'LEGION-100', 'LEGION', 'LEGION-100', 'Recovered claim', 'implementing', 6, 1, 'in_progress', 'E', 5),
		('LEGION-107', 'LEGION-100', 'LEGION', 'LEGION-100', 'Left child with no recorded pod UID', 'done', 9, 1, 'backlog', 'H', 8)`,
		`insert into claims (token, project, tree, issue, role, generation, state, session, session_file, locator,
			last_turn_start, last_turn_end, activity_at, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', 'LEGION-100', issue, role, 1, state, 'ses_' || token, 'ses_' || token || '.jsonl',
			case when pod is not null then jsonb_build_object('runtime', 'sandbox', 'claim', token, 'incarnation', pod || '/1',
				'sandbox', jsonb_build_object('namespace', 'legion', 'name', pod, 'podUid', pod, 'container', 'roles', 'generation', 1)) end,
			turned::timestamptz, turned::timestamptz + interval '1 minute', turned::timestamptz + interval '1 minute', 0, 0, 0, 0
		from (values
			('LEGION-101', 'implementer', 'implementer', 'failed', null, '2000-01-01T01:00:00Z'),
			('LEGION-102', 'architect', 'architect', 'idle', 'pod-roles', '2000-01-01T01:30:00Z'),
			('LEGION-102', 'implementer', 'implementer', 'idle', 'pod-roles', '2000-01-01T02:00:00Z'),
			('LEGION-102', 'implementer', 'fix-worker', 'idle', 'pod-roles', '2000-01-01T02:00:00Z'),
			('LEGION-102', 'implementer', 'other-worker', 'idle', 'different-pod', '2000-01-01T02:00:00Z'),
			('LEGION-103', 'implementer', 'implementer', 'failed', null, null),
			('LEGION-104', 'implementer', 'implementer', 'queued', null, null),
			('LEGION-107', 'tester', 'tester', 'idle', 'pod-without-uid-on-check', null)) seed(issue, role, agent, state, pod, turned)
		cross join lateral (select 'legion-legion-' || lower(issue) || '-' || agent as token) slot`,
		`update claims set activity_at = '2000-01-01T00:30:00Z' where issue = 'LEGION-107'`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('issue_bundle', 'LEGION-101', '{"tree":"LEGION-100","generation":3,"treeGeneration":17,"role":"","launcher":true,"close":true,"turnStart":"2000-01-01T01:00:00Z","podUid":"pod-launcher"}', 0, now(), ''),
			('issue_bundle', 'LEGION-102', '{"tree":"LEGION-100","generation":4,"treeGeneration":17,"role":"architect","closeRoles":["architect","implementer","implementer"],"turnStart":"2000-01-01T02:00:00Z","podUid":"pod-roles"}', 0, now(), ''),
			('issue_bundle', 'LEGION-103', '{"tree":"LEGION-100","generation":5,"treeGeneration":17,"role":"","launcher":true,"podUid":"pod-unowned"}', 0, now(), ''),
			('issue_bundle', 'LEGION-104', '{"tree":"LEGION-100","generation":6,"treeGeneration":17,"role":"implementer","podUid":"pod-claim"}', 0, now(), ''),
			('supervise', 'LEGION-104', '{"op":"start","tree":"LEGION-100","role":"implementer","generation":6,"phase":"implementing"}', 0, now(), ''),
			('issue_bundle', 'LEGION-107', '{"tree":"LEGION-100","generation":9,"treeGeneration":17,"role":"tester","closeRoles":["tester"]}', 0, now(), ''),
			('notice', 'LEGION-100', '{"kind":"workspace-kept","role":"architect","reason":"The pod stays."}', 0, now(), ''),
			('notice', 'LEGION-100', '{"kind":"workspace-taken","role":"architect","reason":"The pod was replaced."}', 0, now(), ''),
			('notice', 'LEGION-100', '{"kind":"workspace-no-reader","role":"architect","reason":"No reader can read the workspace."}', 0, now(), ''),
			('controller_notice', 'LEGION-100', '{"kind":"workspace-no-reader","reason":"No reader can read the workspace."}', 0, now(), ''),
			('notice', 'LEGION-100', '{"kind":"pod-wait-held","role":"architect","reason":"An update is pending."}', 0, now(), ''),
			('controller_notice', 'LEGION-100', '{"kind":"held","reason":"An issue needs a decision."}', 0, now(), '')`,
		`update claims set update_round = 'pod:pending-pod', update_opened_at = now(),
			update_reasons = 'the project controller asked for replacement'
		where issue = 'LEGION-104' and role = 'implementer'`,
		`insert into pod_holds (project, issue, reason, first_at, at)
		select 'legion', 'LEGION-102', reason, now(), now() from unnest(array[
			'unpushed_work', 'workspace_unread', 'workspace_no_reader', 'unowned_unpushed_work',
			'unowned_workspace_unread', 'unowned_workspace_no_reader', 'unowned_claim_process', 'paused']) as holds(reason)`,
		`insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, record) values
			('legion', 'replace-1', 'LEGION-100', 'pod-old', 'pod', 'pod-old', '{
				"round":"round-1","reasons":"image","by":"operator","claim":"legion-legion-legion-100-architect",
				"why":"Replace the old pod.","quiet":true,"repository":"owner/repo",
				"at":"2000-01-01T03:00:00Z","role":"architect","head":"abcdef","changed":true,
				"commits":["abcdef"],"count":1,"failed":"no reader","confirmed":{"by":"operator"}
			}')`,
		`insert into issue_pod_disks (issue, pod_uid, kept_since, holds_earlier_work)
		values ('LEGION-100', 'pod-old', now(), true)`,
		`insert into idle_release_declines (project, issue, declined_at, checked_at, role, reason)
		values ('legion', 'LEGION-100', now(), now(), 'architect', 'workspace_no_reader')`,
		`insert into workspace_no_reader_observations (project, issue, pod_uid, operation, observed_at, architect_outbox_id, controller_outbox_id)
		select 'legion', 'LEGION-100', 'pod-old', 'update_round', now(),
			max(id) filter (where kind = 'notice'), max(id) filter (where kind = 'controller_notice')
		from outbox where payload->>'kind' = 'workspace-no-reader'`,
		`insert into workspace_release_confirmations (project, issue, pod_uid, caller_kind, confirmed_by, reason, confirmed_at, started_row)
		values ('legion', 'LEGION-100', 'pod-old', 'operator', 'operator', 'Replace the old pod.', now(), 0)`)
	return st
}

func retireSandboxChecksFor(t *testing.T, st *Store, project string) {
	t.Helper()
	st.Pool().UseProject(project)
	if err := st.RetireObsoleteWorkAtBoot(t.Context(), project, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func assertSandboxCutoverPayloads(t *testing.T, st *Store, issue, kind string, expected ...string) {
	t.Helper()
	got := rowsAsText(t, st, `select payload::text from outbox
		where issue = $1 and kind = $2 order by payload->>'role', payload->>'claim' nulls first, id`, issue, kind)
	want := rowsAsText(t, st, `select value::jsonb::text from unnest($1::text[]) with ordinality as payloads(value, ord)
		order by ord`, expected)
	if !slices.Equal(got, want) {
		t.Errorf("%s %s rows = %q, want %q", issue, kind, got, want)
	}
}

const sandboxInspectionRows = `select 'decline ' || to_jsonb(d)::text from idle_release_declines d
	union all select 'disk ' || to_jsonb(p)::text from issue_pod_disks p
	union all select 'observation ' || to_jsonb(o)::text from workspace_no_reader_observations o
	union all select 'confirmation ' || to_jsonb(c)::text from workspace_release_confirmations c
	order by 1`

func TestTheSandboxCheckCutoverSettlesEveryQueuedRow(t *testing.T) {
	t.Parallel()
	st := seedSandboxCheckCutover(t)
	migrateThrough(t, st, roundAndCloseReadNothingVersion-1)

	preserved := []struct {
		name  string
		query string
		count int
	}{
		{"unrelated outbox rows", `select to_jsonb(o)::text from outbox o
			where (kind = 'supervise' and issue = 'LEGION-104')
				or (kind in ('notice', 'controller_notice') and payload->>'kind' in ('pod-wait-held', 'held'))
			order by id`, 3},
		{"recovered claim", `select to_jsonb(c)::text from claims c
			where issue = 'LEGION-104' and role = 'implementer' and state = 'queued' and locator is null`, 1},
		{"explicit update", `select update_round || '/' || update_reasons || '/' || update_opened_at::text
			from claims where issue = 'LEGION-104' and update_round = 'pod:pending-pod'`, 1},
		{"inspection records", sandboxInspectionRows, 4},
	}
	before := make([][]string, len(preserved))
	for i, p := range preserved {
		before[i] = rowsAsText(t, st, p.query)
		if len(before[i]) != p.count {
			t.Fatalf("setup: %s has %d rows, want %d", p.name, len(before[i]), p.count)
		}
	}
	const lifecycleIndex = `select pg_get_indexdef('outbox_project_kind_due'::regclass)`
	indexBefore := rowsAsText(t, st, lifecycleIndex)
	if len(indexBefore) != 1 || !strings.Contains(indexBefore[0], "'issue_bundle'::text, ") ||
		strings.Contains(indexBefore[0], "'task_attestation_read'::text") {
		t.Fatalf("setup: the lifecycle index before the cutover = %q, want one index with issue_bundle and without task_attestation_read", indexBefore)
	}

	applyVersion(t, st, roundAndCloseReadNothingVersion)
	retireSandboxChecksFor(t, st, "LEGION")

	t.Run("launcher form", func(t *testing.T) {
		assertSandboxCutoverPayloads(t, st, "LEGION-101", "supervise")
		assertSandboxCutoverPayloads(t, st, "LEGION-101", "issue_suspend",
			`{"tree":"LEGION-100","generation":3,"treeGeneration":17,"turnStart":"2000-01-01T01:00:00Z","podUid":"pod-launcher"}`)
	})
	t.Run("roles form", func(t *testing.T) {
		assertSandboxCutoverPayloads(t, st, "LEGION-102", "supervise",
			`{"op":"end_session","tree":"LEGION-100","role":"architect","generation":4,"reason":"LEGION-102 left the workflow","turnStart":"2000-01-01T02:00:00Z","podUid":"pod-roles"}`,
			`{"op":"end_session","tree":"LEGION-100","role":"implementer","generation":4,"reason":"LEGION-102 left the workflow","turnStart":"2000-01-01T02:00:00Z","podUid":"pod-roles"}`,
			`{"op":"end_session","tree":"LEGION-100","role":"implementer","claim":"legion-legion-legion-102-fix-worker","generation":4,"reason":"LEGION-102 left the workflow","turnStart":"2000-01-01T02:00:00Z","podUid":"pod-roles"}`)
		assertSandboxCutoverPayloads(t, st, "LEGION-102", "issue_suspend",
			`{"tree":"LEGION-100","generation":4,"treeGeneration":17,"turnStart":"2000-01-01T02:00:00Z","podUid":"pod-roles"}`)
		if got, want := rowsAsText(t, st, `select kind from outbox where issue = 'LEGION-102' and kind <> 'issue_bundle' order by id`),
			[]string{"supervise", "supervise", "supervise", "issue_suspend"}; !slices.Equal(got, want) {
			t.Errorf("LEGION-102 close order = %q, want %q", got, want)
		}
	})
	t.Run("no recorded pod UID or turn", func(t *testing.T) {
		assertSandboxCutoverPayloads(t, st, "LEGION-107", "supervise",
			`{"op":"end_session","tree":"LEGION-100","role":"tester","generation":9,"reason":"LEGION-107 left the workflow","turnStart":"0001-01-01T00:00:00Z"}`)
		assertSandboxCutoverPayloads(t, st, "LEGION-107", "issue_suspend",
			`{"tree":"LEGION-100","generation":9,"treeGeneration":17,"turnStart":"0001-01-01T00:00:00Z"}`)
	})

	if got := rowsAsText(t, st, `select issue || ' ' || kind || coalesce(' ' || (payload->>'kind'), '') from outbox
		where kind = 'issue_bundle'
			or (kind in ('notice', 'controller_notice') and payload->>'kind' in ('workspace-kept', 'workspace-taken', 'workspace-no-reader'))
		order by id`); len(got) != 0 {
		t.Errorf("retired outbox rows remain: %q", got)
	}
	for i, p := range preserved {
		if got := rowsAsText(t, st, p.query); !slices.Equal(got, before[i]) {
			t.Errorf("%s after the cutover = %q, want the original %q", p.name, got, before[i])
		}
	}
	if got, want := rowsAsText(t, st, `select reason || ':' || ended::text from pod_holds order by reason`), []string{
		"paused:false", "unowned_claim_process:false", "unowned_unpushed_work:true", "unowned_workspace_no_reader:true",
		"unowned_workspace_unread:true", "unpushed_work:true", "workspace_no_reader:true", "workspace_unread:true",
	}; !slices.Equal(got, want) {
		t.Errorf("hold streaks = %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, st, `select (record = '{"round":"round-1","reasons":"image","by":"operator",
		"claim":"legion-legion-legion-100-architect","why":"Replace the old pod.","quiet":true,"repository":"owner/repo"}'::jsonb)::text
		from pod_replacements where project = 'legion' and operation = 'replace-1' and issue = 'LEGION-100'
			and pod_uid = 'pod-old' and takes = 'pod' and target_uid = 'pod-old'`), []string{"true"}; !slices.Equal(got, want) {
		t.Errorf("replacement target and retained record match = %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, st, lifecycleIndex), []string{strings.Replace(indexBefore[0], "'issue_bundle'::text, ", "", 1)}; !slices.Equal(got, want) {
		t.Errorf("the lifecycle index after the cutover = %q, want the index before it without issue_bundle, %q", got, want)
	}
}

func TestTheSandboxCheckCutoverNeedsBothCloseForms(t *testing.T) {
	t.Parallel()
	st := seedSandboxCheckCutover(t)
	applyVersion(t, st, roundAndCloseReadNothingVersion)
	const rolesPredicate = "\n\t\t\tor coalesce(jsonb_array_length(payload->'closeRoles'), 0) > 0"
	if n := strings.Count(queueSandboxCheckCloses, rolesPredicate); n != 1 {
		t.Fatalf("the control found %d close-role predicates to remove, want 1", n)
	}
	broken := strings.Replace(queueSandboxCheckCloses, rolesPredicate, "", 1)
	for _, apply := range []struct {
		sql  string
		args []any
	}{{broken, []any{"LEGION", time.Now()}}, {retireSandboxCheckBundles, []any{"LEGION"}}} {
		if _, err := st.Pool().Exec(t.Context(), apply.sql, apply.args...); err != nil {
			t.Fatalf("apply the Close-only variant: %v", err)
		}
	}
	assertSandboxCutoverPayloads(t, st, "LEGION-101", "issue_suspend",
		`{"tree":"LEGION-100","generation":3,"treeGeneration":17,"turnStart":"2000-01-01T01:00:00Z","podUid":"pod-launcher"}`)
	if got := rowsAsText(t, st, `select kind from outbox where issue = 'LEGION-102' order by id`); len(got) != 0 {
		t.Fatalf("the Close-only variant leaves roles-form rows %q, want none: it loses both the stops and suspension", got)
	}
}

func TestTheSandboxCheckCutoverWayBackRestoresTheSchema(t *testing.T) {
	t.Parallel()
	st := seedSandboxCheckCutover(t)
	migrateThrough(t, st, roundAndCloseReadNothingVersion-1)
	before := schemaShape(t, st)
	inspection := rowsAsText(t, st, sandboxInspectionRows)
	if len(inspection) != 4 {
		t.Fatalf("setup: inspection tables have %d rows, want one per table", len(inspection))
	}
	applyVersion(t, st, roundAndCloseReadNothingVersion)
	retireSandboxChecksFor(t, st, "LEGION")
	after := schemaShape(t, st)
	back := wayBackOf(t, roundAndCloseReadNothingVersion, "the sandbox check cutover")
	if err := runWayBack(t, st, back); err == nil || !strings.Contains(err.Error(), "Finish pod-fenced end_session rows") {
		t.Fatalf("way back with a pending pod-fenced stop = %v, want a refusal to discard its pod fence", err)
	}
	if got := schemaShape(t, st); !slices.Equal(got, after) {
		extra, missing := shapeDiff(got, after)
		t.Fatalf("the refused way back changed the schema: extra %q, missing %q", extra, missing)
	}

	execAll(t, st, `delete from outbox where kind = 'supervise' and payload->>'op' = 'end_session' and payload ? 'podUid'`)
	const outbox = `select to_jsonb(o)::text from outbox o order by id`
	kept := rowsAsText(t, st, outbox)
	if len(kept) == 0 {
		t.Fatal("no queued lifecycle rows remain to check across the way back")
	}
	for range 2 {
		if err := runWayBack(t, st, back); err != nil {
			t.Fatalf("run the way back after the fenced stops finish: %v", err)
		}
		if got := schemaShape(t, st); !slices.Equal(got, before) {
			extra, missing := shapeDiff(got, before)
			t.Errorf("restored schema: extra %q, missing %q", extra, missing)
		}
		if got := rowsAsText(t, st, outbox); !slices.Equal(got, kept) {
			t.Errorf("outbox after the way back = %q, want the retained rows %q", got, kept)
		}
		if got := rowsAsText(t, st, sandboxInspectionRows); !slices.Equal(got, inspection) {
			t.Errorf("inspection rows after the way back = %q, want the original %q", got, inspection)
		}
	}
	applyVersion(t, st, roundAndCloseReadNothingVersion)
	if got := schemaShape(t, st); !slices.Equal(got, after) {
		extra, missing := shapeDiff(got, after)
		t.Errorf("schema after rolling forward again: extra %q, missing %q", extra, missing)
	}
}

func TestTheSandboxCheckCutoverDoesNotClosePodsThatStillHaveWork(t *testing.T) {
	t.Parallel()
	st := seedSandboxCheckCutover(t)
	migrateThrough(t, st, roundAndCloseReadNothingVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, parent, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
		select 'LEGION-' || n, 'LEGION-100', 'LEGION', 'LEGION-100', 'Left child', 'done', 1, 1, 'backlog', 'A', 1
		from generate_series(120, 126) n`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('hook_prompt', 'LEGION-126', '{"hook":"back-to-implementing","role":"implementer","from":"reviewing","to":"implementing","count":1,"counts":{"reviewing-implementing":1},"prompt":"Read the review."}',
			 1, now(), 'no live session holds the role')`,
		`insert into claims (token, project, tree, issue, role, generation, state, session, session_file, locator,
			last_turn_start, activity_at, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', i.tree, i.key, 'implementer', 1, 'idle', 'ses_' || token, 'ses_' || token || '.jsonl',
			jsonb_build_object('runtime', 'sandbox', 'claim', token, 'incarnation', pod || '/1',
				'sandbox', jsonb_build_object('namespace', 'legion', 'name', pod, 'podUid', pod, 'container', 'roles', 'generation', 1)),
			'2000-01-01T02:00:00Z', '2000-01-01T02:01:00Z', 0, 0, 0, 0
		from issues i cross join lateral (select 'legion-legion-' || lower(i.key) || '-implementer' as token, lower(i.key) as pod) names
		where i.key between 'LEGION-120' and 'LEGION-126'`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'issue_bundle', key, jsonb_build_object('tree', tree, 'generation', generation, 'treeGeneration', 17,
			'role', 'implementer', 'closeRoles', jsonb_build_array('implementer'),
			'turnStart', '2000-01-01T02:00:00Z', 'podUid', lower(key)),
			1, now() + interval '1 minute', 'the read did not finish'
		from issues where key between 'LEGION-120' and 'LEGION-126'`,
		`insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at,
			role, looks, look_open, look_wake_at, look_id, look_id_look, look_id_opened_at, opened_generation, generation)
		values ('LEGION-121', 'LEGION', 'LEGION-100', 'owner/repo', 121, 'abcdef', '2000-01-01T03:00:00Z',
			now() + interval '336 hours', 'implementer', 1, true, now(), 'test-cutover-look-1', 1, '2000-01-01T03:00:00Z', 1, 1)`,
		`insert into run_retros (issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, outcome, ended_by)
		select key, 1, tree, now() - interval '2 hours', now() - interval '1 hour', now() - interval '1 hour',
			now() + interval '23 hours', 'legion-legion-' || lower(key) || '-implementer', '', ''
		from issues where key in ('LEGION-122', 'LEGION-123')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since) values
			('hook_prompt', 'LEGION-120', '{"hook":"back-to-implementing","role":"implementer","from":"reviewing","to":"implementing","count":1,"counts":{"reviewing-implementing":1},"prompt":"Read the review."}', 0, now(), '', null),
			('supervise', 'LEGION-121', '{"op":"start","tree":"LEGION-100","role":"implementer","generation":1,"checkLook":1,"checkOpenedAt":"2000-01-01T03:00:00Z","lookId":"test-cutover-look-1","task":"Production check of LEGION-121."}', 0, now(), '', null),
			('supervise', 'LEGION-122', '{"op":"start","tree":"LEGION-100","role":"implementer","generation":1,"retroRun":1,"task":"Run the retro for LEGION-122."}', 0, now(), '', null),
			('supervise', 'LEGION-124', '{"op":"start","tree":"LEGION-100","role":"implementer","generation":1,"news":true}', 0, now(), '', null),
			('supervise', 'LEGION-124', '{"op":"start","tree":"LEGION-100","role":"implementer","generation":1,"needsSlot":true}', 0, now(), '', null),
			('supervise', 'LEGION-124', '{"op":"start","tree":"LEGION-100","role":"tester","generation":1}', 1, now(), 'the start waits for its issue''s pod: tester', now()),
			('hook_prompt', 'LEGION-125', '{"hook":"back-to-implementing","role":"tester","from":"reviewing","to":"implementing","count":1,"counts":{"reviewing-implementing":1},"prompt":"Read the review."}', 0, now(), '', null)`)

	cases := []struct {
		name, issue          string
		waiting, look, retro bool
	}{
		{name: "delivery to a live role", issue: "LEGION-120", waiting: true},
		{name: "later start of a production look", issue: "LEGION-121", waiting: true, look: true},
		{name: "later start of a retro", issue: "LEGION-122", waiting: true, retro: true},
		{name: "open retro without a queued start", issue: "LEGION-123", retro: true},
		{name: "starts that do not hold the current pod", issue: "LEGION-124"},
		{name: "delivery with no live recipient", issue: "LEGION-125"},
		{name: "older delivery that now has a live recipient", issue: "LEGION-126", waiting: true},
	}
	for _, tc := range cases {
		view := idleViewOf(t, st, tc.issue)
		if !view.Found || view.Waiting != tc.waiting || view.CheckLookOpen != tc.look || view.RetroHolds != tc.retro {
			t.Fatalf("setup %s: found=%t, waiting=%t, open look=%t, retro=%t; want found with %t, %t, %t",
				tc.name, view.Found, view.Waiting, view.CheckLookOpen, view.RetroHolds, tc.waiting, tc.look, tc.retro)
		}
	}
	const work = `select to_jsonb(w)::text from outbox w
		where w.issue between 'LEGION-120' and 'LEGION-126' and (w.kind = 'hook_prompt' or (w.kind = 'supervise' and w.payload->>'op' = 'start'))
		order by w.id`
	before := rowsAsText(t, st, work)
	if got := rowsAsText(t, st, `select count(*)::text from outbox b join outbox w on w.issue = b.issue and w.id > b.id
		where b.kind = 'issue_bundle' and w.issue between 'LEGION-120' and 'LEGION-126'`); !slices.Equal(got, []string{"7"}) || len(before) != 8 {
		t.Fatalf("setup: %q work rows follow a check, and %d work rows are queued; want 7 later rows and 8 total", got, len(before))
	}

	applyVersion(t, st, roundAndCloseReadNothingVersion)
	retireSandboxChecksFor(t, st, "LEGION")

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rowsAsText(t, st, `select kind from outbox where issue = $1
				and (kind = 'issue_suspend' or (kind = 'supervise' and payload->>'op' = 'end_session')) order by id`, tc.issue)
			var want []string
			if !tc.waiting && !tc.look && !tc.retro {
				want = []string{"supervise", "issue_suspend"}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s close rows = %q, want %q", tc.issue, got, want)
			}
		})
	}
	if got := rowsAsText(t, st, work); !slices.Equal(got, before) {
		t.Errorf("pending work after the cutover = %q, want unchanged rows %q", got, before)
	}
	if got := rowsAsText(t, st, `select issue from outbox where kind = 'issue_bundle' order by issue`); len(got) != 0 {
		t.Errorf("checks remain queued after the cutover: %q", got)
	}
}

func TestTheSandboxCheckCutoverDoesNotCloseAPodWhoseRoleStillReportsWork(t *testing.T) {
	t.Parallel()
	st := seedSandboxCheckCutover(t)
	execAll(t, st, `insert into issues (key, tree, project, parent, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
		select 'LEGION-' || n, 'LEGION-100', 'LEGION', 'LEGION-100', 'Left child', 'done', 1, 1, 'backlog', 'A', 1
		from generate_series(130, 133) n`,
		`insert into claims (token, project, tree, issue, role, generation, state, session, session_file, locator,
			last_turn_start, activity_at, activity_background, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select 'legion-legion-' || lower(key) || '-implementer', 'legion', tree, key, 'implementer', 1, 'idle',
			'ses_' || lower(key), 'ses_' || lower(key) || '.jsonl',
			jsonb_build_object('runtime', 'sandbox', 'claim', 'legion-legion-' || lower(key) || '-implementer', 'incarnation', lower(key) || '/1',
				'sandbox', jsonb_build_object('namespace', 'legion', 'name', lower(key), 'podUid', lower(key), 'container', 'roles', 'generation', 1)),
			'2000-01-01T02:00:00Z', reported, running, 0, 0, 0, 0
		from issues join (values
			('LEGION-130', '2000-01-01T02:01:00Z'::timestamptz, false),
			('LEGION-131', '2000-01-01T02:01:00Z'::timestamptz, true),
			('LEGION-132', null, false),
			('LEGION-133', '2000-01-01T02:01:00Z'::timestamptz, false)) activity(issue, reported, running) on issue = key`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, delivered_at)
		values ('legion-legion-legion-133-implementer', 'delivery-133', 'Read the review.', '2000-01-01T02:04:00Z', '2000-01-01T02:05:00Z')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'issue_bundle', key, jsonb_build_object('tree', tree, 'generation', generation, 'treeGeneration', 17,
			'role', 'implementer', 'closeRoles', jsonb_build_array('implementer'),
			'turnStart', '2000-01-01T02:00:00Z', 'podUid', lower(key)), 0, now(), ''
		from issues where key between 'LEGION-130' and 'LEGION-133'`)

	applyVersion(t, st, roundAndCloseReadNothingVersion)
	retireSandboxChecksFor(t, st, "LEGION")

	for _, tc := range []struct {
		name, issue string
		closed      bool
	}{
		{"a quiet role", "LEGION-130", true},
		{"a role whose last report names running background work", "LEGION-131", false},
		{"a role that never reported", "LEGION-132", false},
		{"a role whose last report predates its latest delivery", "LEGION-133", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := rowsAsText(t, st, `select kind from outbox where issue = $1
				and (kind = 'issue_suspend' or (kind = 'supervise' and payload->>'op' = 'end_session')) order by id`, tc.issue)
			var want []string
			if tc.closed {
				want = []string{"supervise", "issue_suspend"}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s close rows = %q, want %q", tc.issue, got, want)
			}
		})
	}
}

func TestTheSandboxCheckCutoverRetiresQueuedCheckoutWarnings(t *testing.T) {
	t.Parallel()
	st := seedSandboxCheckCutover(t)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('role_message', 'LEGION-102', '{"role":"legion-legion-legion-102-implementer","body":"The daemon did not close this issue''s pod. Its workspace holds work that no branch or tag on origin holds. The pod stays until that work is resolved. The daemon does not push for you."}', 0, now(), ''),
		('role_message', 'LEGION-102', '{"role":"legion-legion-legion-102-implementer","body":"The reviewer asks for one more test."}', 0, now(), ''),
		('controller_notice', 'LEGION-104', '{"kind":"pod-wait-held","role":"implementer","reason":"implementer of LEGION-104 cannot start. The pod pod-claim of LEGION-104 was made 2000-01-01T00:00:00Z. The last read of its workspace that did not fail found work that no branch or tag on origin holds. Have a role push that work first. You are told this once."}', 0, now(), ''),
		('controller_notice', 'LEGION-104', '{"kind":"pod-wait-held","role":"implementer","reason":"implementer of LEGION-104 cannot start. The pod pod-claim of LEGION-104 was made 2000-01-01T00:00:00Z. No path in the pod can read its workspace, so the daemon cannot show that the workspace holds nothing that no branch or tag on origin holds."}', 0, now(), ''),
		('controller_notice', 'LEGION-104', '{"kind":"pod-wait-held","reason":"Pod pod-claim of LEGION-104 has breaking drift ([image]). Its update round has not opened because the repository cache of owner/repo needs a restart: not ready."}', 0, now(), '')`)
	const queued = `select kind || ' ' || coalesce(payload->>'body', payload->>'reason') from outbox
		where (kind = 'role_message' and issue = 'LEGION-102') or (kind = 'controller_notice' and issue = 'LEGION-104')
		order by id`
	before := rowsAsText(t, st, queued)
	if len(before) != 5 {
		t.Fatalf("setup: %d queued warnings and notices, want 5", len(before))
	}

	applyVersion(t, st, roundAndCloseReadNothingVersion)
	retireSandboxChecksFor(t, st, "LEGION")

	if got, want := rowsAsText(t, st, queued), []string{before[1], before[4]}; !slices.Equal(got, want) {
		t.Errorf("queued rows after the cutover = %q, want only the worker's message and the cache notice %q", got, want)
	}
}

// TestTheBootRetiresQueuedStallNoticesOfWaitsThatEndByThemselves seeds the update-stalled rows an
// earlier daemon queued. Rows I32 (two pods) and I36 (a busy role machine) of INFRA-9487's routing
// table send nothing, so the boot deletes their queued rows, for the controller or the architect,
// and logs how many it deleted. Each row that differs from them in one term stays: the row of a
// round with no process to replace the pod through (row I33), the same words under another notice
// kind or another outbox kind, the words after other text, and the same row of another project.
func TestTheBootRetiresQueuedStallNoticesOfWaitsThatEndByThemselves(t *testing.T) {
	t.Parallel()
	st := seedSandboxCheckCutover(t)
	const (
		twoPods = "The bound of the update round is past. The claims of the issue record two pods. A replacement is in flight, and the round waits for it."
		busy    = "The bound of the update round is past. The pod replacement waits for a role''s machine, which was deciding something when the replacement tried to hold the role''s process. The daemon tries again at each sweep. The refusal, in quotes, is: the claim''s machine is busy."
		noPod   = "The bound of the update round is past. No claim of the issue records a process in the pod of the round. The daemon has no process to replace the pod through."
	)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
		values ('FOREIGN-900', 'FOREIGN-900', 'FOREIGN', 'Another project', 'done', 3, 1, 'backlog', 'A', 1)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('controller_notice', 'LEGION-104', '{"kind":"update-stalled","reason":"`+twoPods+`"}', 0, now(), ''),
		('controller_notice', 'LEGION-104', '{"kind":"update-stalled","reason":"`+busy+`"}', 0, now(), ''),
		('notice', 'LEGION-104', '{"kind":"update-stalled","reason":"`+twoPods+`"}', 0, now(), ''),
		('controller_notice', 'LEGION-104', '{"kind":"update-stalled","reason":"`+noPod+`"}', 0, now(), ''),
		('notice', 'LEGION-104', '{"kind":"pod-wait-held","reason":"`+twoPods+`"}', 0, now(), ''),
		('role_message', 'LEGION-104', '{"kind":"update-stalled","reason":"`+busy+`"}', 0, now(), ''),
		('notice', 'LEGION-104', '{"kind":"update-stalled","reason":"Pod pod-claim of LEGION-104: `+twoPods+`"}', 0, now(), ''),
		('controller_notice', 'LEGION-104', '{"kind":"update-stalled","reason":"Pod pod-claim of LEGION-104: `+busy+`"}', 0, now(), ''),
		('notice', 'FOREIGN-900', '{"kind":"update-stalled","reason":"`+twoPods+`"}', 0, now(), ''),
		('controller_notice', 'FOREIGN-900', '{"kind":"update-stalled","reason":"`+busy+`"}', 0, now(), '')`)
	const queued = `select project || ' ' || kind || ' ' || (payload->>'kind') || ' ' || (payload->>'reason') from outbox
		where payload->>'reason' like '%The bound of the update round is past.%' order by id`
	if before := rowsAsText(t, st, queued); len(before) != 10 {
		t.Fatalf("setup: %d queued rows with a stalled round's words, want 10: %q", len(before), before)
	}

	applyVersion(t, st, roundAndCloseReadNothingVersion)
	log := captureLog(t, st.pool)
	retireSandboxChecksFor(t, st, "LEGION")

	want := []string{
		"LEGION controller_notice update-stalled The bound of the update round is past. No claim of the issue records a process in the pod of the round. The daemon has no process to replace the pod through.",
		"LEGION notice pod-wait-held The bound of the update round is past. The claims of the issue record two pods. A replacement is in flight, and the round waits for it.",
		"LEGION role_message update-stalled The bound of the update round is past. The pod replacement waits for a role's machine, which was deciding something when the replacement tried to hold the role's process. The daemon tries again at each sweep. The refusal, in quotes, is: the claim's machine is busy.",
		"LEGION notice update-stalled Pod pod-claim of LEGION-104: The bound of the update round is past. The claims of the issue record two pods. A replacement is in flight, and the round waits for it.",
		"LEGION controller_notice update-stalled Pod pod-claim of LEGION-104: The bound of the update round is past. The pod replacement waits for a role's machine, which was deciding something when the replacement tried to hold the role's process. The daemon tries again at each sweep. The refusal, in quotes, is: the claim's machine is busy.",
		"FOREIGN notice update-stalled The bound of the update round is past. The claims of the issue record two pods. A replacement is in flight, and the round waits for it.",
		"FOREIGN controller_notice update-stalled The bound of the update round is past. The pod replacement waits for a role's machine, which was deciding something when the replacement tried to hold the role's process. The daemon tries again at each sweep. The refusal, in quotes, is: the claim's machine is busy.",
	}
	if got := rowsAsText(t, st, queued); !slices.Equal(got, want) {
		t.Errorf("queued rows after the boot = %q, want every row but LEGION's three two-pod and busy notices %q", got, want)
	}
	const line = `msg="deleted obsolete outbox rows at boot"`
	if n := logged(log, line, "project=LEGION ", " workspace_notices=4 ", " two_pod_and_busy_stall_notices=3 "); n != 1 {
		t.Errorf("the log holds %d lines %s naming LEGION's 4 workspace notices and 3 two-pod and busy notices, want 1:\n%s", n, line, log.String())
	}

	retireSandboxChecksFor(t, st, "LEGION")
	if n := logged(log, line); n != 1 {
		t.Errorf("after a second boot that deletes nothing the log holds %d lines %s, want still 1:\n%s", n, line, log.String())
	}
}

func TestTheSandboxCheckCutoverLeavesOtherProjectsUntilTheirOwnBoot(t *testing.T) {
	t.Parallel()
	st := seedSandboxCheckCutover(t)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
		values ('FOREIGN-900', 'FOREIGN-900', 'FOREIGN', 'Another project', 'done', 3, 1, 'backlog', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, state, session, session_file, update_head,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('legion-foreign-foreign-900-implementer', 'foreign', 'FOREIGN-900', 'FOREIGN-900', 'implementer', 1, 'idle',
			'ses_foreign', 'ses_foreign.jsonl', 'original-head', 0, 0, 0, 0)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('issue_bundle', 'FOREIGN-900', '{"close":true,"generation":3,"treeGeneration":1}', 0, now(), ''),
			('notice', 'FOREIGN-900', '{"kind":"workspace-kept"}', 0, now(), ''),
			('controller_notice', 'FOREIGN-900', '{"kind":"workspace-no-reader"}', 0, now(), ''),
			('role_message', 'FOREIGN-900', '{"body":"The daemon did not close this issue''s pod. Its workspace holds work that no branch or tag on origin holds."}', 0, now(), ''),
			('notice', 'FOREIGN-900', '{"kind":"pod-wait-held","reason":"The last read of its workspace failed"}', 0, now(), ''),
			('notice', 'FOREIGN-900', '{"kind":"pod-wait-held","reason":"The cache is still starting."}', 0, now(), '')`,
		`insert into pod_holds (project, issue, reason, first_at, at)
		values ('foreign', 'FOREIGN-900', 'unpushed_work', now(), now())`,
		`insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, record)
		values ('foreign', 'replace-1', 'FOREIGN-900', 'pod-old', 'pod', 'pod-old', '{"round":"round-1","head":"abc123","changed":true}')`)
	const foreignRows = `select ($1::jsonb || to_jsonb(o))::text from outbox o where o.project = 'FOREIGN'
		union all select to_jsonb(h)::text from pod_holds h where h.project = 'foreign'
		union all select to_jsonb(r)::text from pod_replacements r where r.project = 'foreign'
		order by 1`
	wantForeignRows := rowsAsText(t, st, foreignRows, `{"refusals":0,"send_fault":null,"first_reading":null,"task_check_failure":null,"first_attempt_at":null}`)
	if len(wantForeignRows) != 8 {
		t.Fatalf("setup: the other project has %d rows, want six outbox rows, a hold and a replacement", len(wantForeignRows))
	}
	ctx := t.Context()
	open := func(project string) *Store {
		t.Helper()
		gated, err := OpenGated(ctx, st.Pool().Config().ConnString(), pg.Gate{Project: project}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(gated.Close)
		return gated
	}
	own := open("LEGION")
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	pending := 0
	for _, migration := range all {
		if migration.Version > unownedReleaseRemovedVersion {
			pending++
		}
	}
	if n, err := own.Migrate(ctx); n != pending || err != nil {
		t.Fatalf("migrate shared schema: applied %d, error %v; want the %d migrations after the seed", n, err, pending)
	}
	const legacyHead = `select c.update_head from claims c where c.project = 'foreign' and not c.over`
	if got := rowsAsText(t, st, legacyHead); !slices.Equal(got, []string{"original-head"}) {
		t.Fatalf("the earlier daemon's read after schema cutover = %q, want its original claim head", got)
	}
	execAll(t, st, `update claims set update_head = 'earlier-daemon-head'
		where project = 'foreign' and issue = 'FOREIGN-900'`)
	if err := own.RetireObsoleteWorkAtBoot(ctx, "LEGION", time.Now()); !errors.Is(err, pg.ErrNoEpoch) {
		t.Fatalf("retirement before taking the epoch = %v, want ErrNoEpoch", err)
	}
	if _, err := own.PG().TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := own.RetireObsoleteWorkAtBoot(ctx, "LEGION", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := rowsAsText(t, st, legacyHead); !slices.Equal(got, []string{"earlier-daemon-head"}) {
		t.Errorf("the legacy head after another project's boot = %q, want the earlier daemon's write", got)
	}
	if got := rowsAsText(t, st, foreignRows, `{}`); !slices.Equal(got, wantForeignRows) {
		t.Errorf("another project's outbox, hold and replacement after LEGION's boot = %q, want the original rows with the shipped column defaults %q", got, wantForeignRows)
	}
	assertSandboxCutoverPayloads(t, st, "LEGION-101", "issue_suspend",
		`{"tree":"LEGION-100","generation":3,"treeGeneration":17,"turnStart":"2000-01-01T01:00:00Z","podUid":"pod-launcher"}`)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('notice', 'FOREIGN-900', '{"kind":"workspace-taken"}', 0, now(), ''),
		('notice', 'FOREIGN-900', '{"kind":"pod-wait-held","reason":"A new cache notice."}', 0, now(), '')`)
	foreign := open("FOREIGN")
	if n, err := foreign.Migrate(ctx); n != 0 || err != nil {
		t.Fatalf("the second boot migrated the shared schema again: applied %d, error %v", n, err)
	}
	if _, err := foreign.PG().TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := foreign.RetireObsoleteWorkAtBoot(ctx, "FOREIGN", time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, `select payload->>'reason' from outbox where project = 'FOREIGN' order by id`),
		[]string{"The cache is still starting.", "A new cache notice."}; !slices.Equal(got, want) {
		t.Errorf("the other project's queue after its own boot = %q, want %q", got, want)
	}
	if got := rowsAsText(t, st, `select ended::text from pod_holds where project = 'foreign'`); !slices.Equal(got, []string{"true"}) {
		t.Errorf("the other project's hold after its own boot = %q, want ended", got)
	}
	if got := rowsAsText(t, st, `select (record = '{"round":"round-1"}'::jsonb)::text from pod_replacements where project = 'foreign'`); !slices.Equal(got, []string{"true"}) {
		t.Errorf("the other project's replacement after its own boot = %q, want only its round", got)
	}
}

func TestTheSandboxCheckCutoverKeepsInspectionTreeFences(t *testing.T) {
	t.Parallel()
	st := seedSandboxCheckCutover(t)
	const triggers = `select tgrelid::regclass::text || ' ' || tgenabled::text || ' ' || pg_get_triggerdef(oid)
		from pg_trigger where not tgisinternal and tgfoid = 'legion_tree_fence()'::regprocedure
			and tgrelid::regclass::text in ('idle_release_declines', 'issue_pod_disks', 'workspace_no_reader_observations', 'workspace_release_confirmations')
		order by tgrelid::regclass::text, tgname`
	const truncate = `begin; set local legion.fence = 'trees:LEGION-100';
		truncate workspace_release_confirmations; rollback;`
	before := rowsAsText(t, st, triggers)
	if len(before) != 8 {
		t.Fatalf("setup: inspection tables have %d tree fences, want eight: %q", len(before), before)
	}
	if err := runWayBack(t, st, truncate); !refusedBy(err, "LGT01", "") {
		t.Fatalf("setup: TRUNCATE with a tree fence = %v, want SQLSTATE LGT01", err)
	}

	applyVersion(t, st, roundAndCloseReadNothingVersion)
	if got := rowsAsText(t, st, triggers); !slices.Equal(got, before) {
		t.Fatalf("inspection guards after the cutover = %q, want the original %q", got, before)
	}
	if err := runWayBack(t, st, truncate); !refusedBy(err, "LGT01", "") {
		t.Errorf("TRUNCATE with a tree fence after the cutover = %v, want SQLSTATE LGT01", err)
	}
	if err := runWayBack(t, st, wayBackOf(t, roundAndCloseReadNothingVersion, "the sandbox check cutover")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got := rowsAsText(t, st, triggers); !slices.Equal(got, before) {
		extra, missing := shapeDiff(got, before)
		t.Errorf("inspection guards after the way back: extra %q, missing %q", extra, missing)
	}
	if err := runWayBack(t, st, truncate); !refusedBy(err, "LGT01", "") {
		t.Errorf("TRUNCATE with a tree fence after the way back = %v, want SQLSTATE LGT01", err)
	}
}

func TestTheSandboxCheckCutoverDoesNotQueueClosesWhilePaused(t *testing.T) {
	t.Parallel()
	st := seedSandboxCheckCutover(t)
	migrateThrough(t, st, roundAndCloseReadNothingVersion-1)
	execAll(t, st, `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', now(), 'operator', 'Pause the project.')`,
		`insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
		values ('OTHER', now() - interval '1 hour', 'operator', 'Pause the other project.', now(), 'operator', '')`,
		`insert into issues (key, tree, project, parent, title, phase, generation, tree_generation, status, rank, last_dispatch_seq) values
			('OTHER-100', 'OTHER-100', 'OTHER', null, 'Running tree', 'implementing', 1, 1, 'in_progress', 'A', 1),
			('OTHER-101', 'OTHER-100', 'OTHER', 'OTHER-100', 'Left child', 'done', 1, 1, 'backlog', 'A', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, state, session, session_file,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('legion-other-other-101-implementer', 'other', 'OTHER-100', 'OTHER-101', 'implementer', 1, 'failed',
			'ses_paused_project_control', 'ses_paused_project_control.jsonl', 0, 0, 0, 0)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('issue_bundle', 'OTHER-101', '{"tree":"OTHER-100","generation":1,"treeGeneration":1,"role":"","launcher":true,"close":true,"podUid":"pod-other-project"}', 0, now(), '')`)
	for _, issue := range []string{"LEGION-101", "LEGION-102"} {
		view := idleViewOf(t, st, issue)
		if !view.Found || !view.Paused || view.Waiting || view.IssueSuspendQueued {
			t.Fatalf("setup %s: found=%t paused=%t waiting=%t suspension queued=%t; want a paused issue with no other hold",
				issue, view.Found, view.Paused, view.Waiting, view.IssueSuspendQueued)
		}
	}

	applyVersion(t, st, roundAndCloseReadNothingVersion)
	retireSandboxChecksFor(t, st, "LEGION")

	if got := rowsAsText(t, st, `select issue || ' ' || kind from outbox where project = 'LEGION'
		and (kind in ('issue_suspend', 'issue_bundle') or (kind = 'supervise' and payload->>'op' = 'end_session'))
		order by id`); len(got) != 0 {
		t.Errorf("paused project's queued checks or new close rows = %q, want none", got)
	}
	assertSandboxCutoverPayloads(t, st, "OTHER-101", "issue_bundle",
		`{"tree":"OTHER-100","generation":1,"treeGeneration":1,"role":"","launcher":true,"close":true,"podUid":"pod-other-project"}`)
	assertSandboxCutoverPayloads(t, st, "OTHER-101", "issue_suspend")
	retireSandboxChecksFor(t, st, "OTHER")
	assertSandboxCutoverPayloads(t, st, "OTHER-101", "issue_suspend",
		`{"tree":"OTHER-100","generation":1,"treeGeneration":1,"turnStart":"0001-01-01T00:00:00Z","podUid":"pod-other-project"}`)
}

func TestTheSandboxCheckCutoverDoesNotDuplicateAQueuedSuspensionOfAnEmptyPod(t *testing.T) {
	t.Parallel()
	st := seedSandboxCheckCutover(t)
	migrateThrough(t, st, roundAndCloseReadNothingVersion-1)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('issue_suspend', 'LEGION-101', '{"tree":"LEGION-100","generation":3,"treeGeneration":17,"podUid":"pod-launcher"}',
			2, now() + interval '30 minutes', 'waiting for the pod to disappear'),
		('issue_suspend', 'LEGION-102', '{"tree":"LEGION-100","generation":4,"treeGeneration":17,"podUid":"pod-roles"}',
			2, now() + interval '30 minutes', 'waiting for role processes to end')`)
	for _, tc := range []struct {
		issue string
		live  bool
	}{{"LEGION-101", false}, {"LEGION-102", true}} {
		view := idleViewOf(t, st, tc.issue)
		live := false
		for _, c := range view.Claims {
			live = live || c.Live()
		}
		if !view.Found || !view.IssueSuspendQueued || view.Waiting || live != tc.live {
			t.Fatalf("setup %s: found=%t suspension queued=%t waiting=%t live=%t; want a queued suspension, no delivery hold, live=%t",
				tc.issue, view.Found, view.IssueSuspendQueued, view.Waiting, live, tc.live)
		}
	}
	const originalSuspensions = `select to_jsonb(s)::text from outbox s
		where kind = 'issue_suspend' and attempts = 2 order by id`
	before := rowsAsText(t, st, originalSuspensions)
	if len(before) != 2 {
		t.Fatalf("setup: %d old suspensions, want 2", len(before))
	}

	applyVersion(t, st, roundAndCloseReadNothingVersion)
	retireSandboxChecksFor(t, st, "LEGION")

	if got := rowsAsText(t, st, `select kind from outbox where issue = 'LEGION-101' order by id`); !slices.Equal(got, []string{"issue_suspend"}) {
		t.Errorf("launcher pod with a pending suspension has %q, want only the earlier suspension", got)
	}
	if got, want := rowsAsText(t, st, `select kind from outbox where issue = 'LEGION-102' order by id`),
		[]string{"issue_suspend", "supervise", "supervise", "supervise", "issue_suspend"}; !slices.Equal(got, want) {
		t.Errorf("pod with live roles and a pending suspension has %q, want %q", got, want)
	}
	if got := rowsAsText(t, st, originalSuspensions); !slices.Equal(got, before) {
		t.Errorf("earlier suspensions after the cutover = %q, want unchanged rows %q", got, before)
	}
}
