package store

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// A legacy wait uses the reviewer's current row on each task, even if the task is held or
// another task has the higher entry. Its original completion, not the deploy, sets the deadline.
func TestLegacyTechnicalReviewsGainLiveCorePoints(t *testing.T) {
	t.Parallel()
	version := legacyTechnicalReadsVersion(t)
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, held_from)
		values ('LEGION-901', 'LEGION-901', 'LEGION', 'review with tasks', 'held', 2, 'needs_review', 'A', 1, 'reviewing'),
		       ('LEGION-902', 'LEGION-902', 'LEGION', 'review without a plan', 'reviewing', 1, 'needs_review', 'B', 1, null)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 values ('LEGION-901', 2, 1, 'owner', 'plan', '', '2026-12-21T01:00:00Z')`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
		 values ('LEGION-901', 2, 'a', 1, 'Do a.', 'held', 'step', 2),
		        ('LEGION-901', 2, 'b', 1, 'Do b.', 'running', 'step', 2)`,
		`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
		 select 'LEGION-901', 2, task, place, 'reviewer', 'review', '', 'reviewer'
		 from (values ('a', 2), ('b', 1), ('b', 2)) s(task, place)`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, role, branch)
		 select 'LEGION-901', generation, task, 'step', place, 1, 'reviewer', '2026-12-21T01:00:00Z', 'ended', entry, 'reviewer', ''
		 from (values (2, 'a', 5, 7), (2, 'a', 2, 4), (2, 'b', 1, 5), (2, 'b', 2, 6), (1, 'a', 5, 9)) s(generation, task, place, entry)`,
		`insert into phases (issue, role, claim, step_task, step_place, completed_at, handoff_commit, verdict, handoff_record, handoff_version, decision)
		 select issue, 'reviewer', 'reviewer', task, place, completed, 'head', '', 'review', 1,
		   case when deferred then '{"state":"","deferredStuck":{"repo":"acme/widgets","number":42,"head":"head","handoffRecord":"review","handoffVersion":1}}'::jsonb end
		 from (values ('LEGION-901', 'a', 5, '2026-12-21T01:00:00Z'::timestamptz, true),
		              ('LEGION-901', 'a', 2, '2026-12-21T02:01:00.123456Z', true),
		              ('LEGION-901', 'b', 1, '2026-12-21T01:00:00Z', true),
		              ('LEGION-901', 'b', 2, '2026-12-21T02:00:00Z', false),
		              ('LEGION-902', '', 0, '2026-12-21T02:03:00Z', true)) p(issue, task, place, completed, deferred)`,
		`insert into core_subjects (core, subject, now, minted) values ('workflow', 'LEGION-901', 0, 10)`,
		`insert into core_obligation_tables (core, project, state) values ('workflow', 'LEGION',
		 '{"Table":{"Entries":[{"ID":{"Kind":"start","Subject":"LEGION-901/a/2/reviewer/agent-wait","Episode":6}}],"Highest":null,"LastEffect":40}}')`)

	const scheduled = `select issue || ' ' || (payload#>>'{obligation,subject}') from outbox where kind = 'core_point'`
	if before := rowsAsText(t, st, scheduled); len(before) != 0 {
		t.Fatalf("before upgrade the legacy reviews already have points: %q", before)
	}
	if ran := migrateThrough(t, st, version); ran != 1 {
		t.Fatalf("upgrade ran %d migrations, want one", ran)
	}
	if got, want := rowsAsText(t, st, scheduled+` order by issue`), []string{
		"LEGION-901 LEGION-901/a/2/technical-read", "LEGION-902 LEGION-902//4/technical-read",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("scheduled points = %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, st, `select issue || ' ' || generation || ' ' || subject || ' ' || episode
		from core_live_obligations where core = 'workflow' and project = 'LEGION' and kind = 'technical_read' order by issue`), []string{
		"LEGION-901 2 LEGION-901/a/2/technical-read 11", "LEGION-902 1 LEGION-902//4/technical-read 1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("live obligations = %q, want %q", got, want)
	}
	var stateJSON []byte
	if err := st.Pool().QueryRow(t.Context(), `select state from core_obligation_tables where core = 'workflow' and project = 'LEGION'`).Scan(&stateJSON); err != nil {
		t.Fatal(err)
	}
	var state composed.WorkflowState
	if err := json.Unmarshal(stateJSON, &state); err != nil {
		t.Fatal(err)
	}
	proj := state.Table
	if len(proj.Entries) != 3 || proj.Entries[0].ID.Kind != "start" || len(proj.Highest) != 2 || proj.LastEffect != 42 {
		t.Fatalf("obligation table = %+v, want the existing start and two open technical reads with one new point ID each", proj)
	}
	for i, tc := range []struct {
		issue, task, subject string
		place, episode       int64
		due                  time.Time
	}{
		{"LEGION-901", "a", "LEGION-901/a/2/technical-read", 2, 11, time.Date(2026, 12, 21, 2, 31, 0, 123000000, time.UTC)},
		{"LEGION-902", "", "LEGION-902//4/technical-read", 0, 1, time.Date(2026, 12, 21, 2, 33, 0, 0, time.UTC)},
	} {
		var at time.Time
		var body []byte
		if err := st.Pool().QueryRow(t.Context(), `select next_at, payload from outbox where issue = $1 and kind = 'core_point'`, tc.issue).Scan(&at, &body); err != nil {
			t.Fatal(err)
		}
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindCorePoint, Issue: tc.issue, Payload: body})
		if err != nil {
			t.Fatal(err)
		}
		point := payload.(record.CorePoint)
		if point.Core != "workflow" || point.Project != "LEGION" || point.ID != int64(41+i) || point.Point != "work" ||
			point.Obligation.Kind != "technical_read" || point.Obligation.Subject != tc.subject || point.Obligation.Episode != tc.episode ||
			point.Due != tc.due.UnixMilli() || !at.Equal(tc.due) {
			t.Fatalf("%s's point = %+v, scheduled %s; want a work point of %s episode %d at %s", tc.issue, point, at, tc.subject, tc.episode, tc.due)
		}
		entry := proj.Entries[i+1]
		if entry.ID != (composed.ID{Kind: "technical_read", Subject: tc.subject, Episode: tc.episode}) ||
			int64(entry.WorkPoint) != point.Due || entry.WorkDue || entry.AlertPoint != 0 || entry.OutagePoint != 0 {
			t.Fatalf("%s's obligation = %+v, want the live obligation of %+v with no other points", tc.issue, entry, point)
		}
		var episode int64
		if err := st.Pool().QueryRow(t.Context(), `select (decision#>>'{deferredStuck,episode}')::bigint from phases
			where issue = $1 and role = 'reviewer' and step_task = $2 and step_place = $3`, tc.issue, tc.task, tc.place).Scan(&episode); err != nil || episode != tc.episode {
			t.Fatalf("%s's stored episode = %d, %v; want %d", tc.issue, episode, err, tc.episode)
		}
	}

	execAll(t, st, `update core_obligation_tables set state = jsonb_set(state, '{Table,Entries,0,RetryPoint}', '0'::jsonb)
		where core = 'workflow' and project = 'LEGION'`)
	back := wayBackOf(t, version, "legacy technical reads")
	for range 2 {
		execAll(t, st, back)
	}
	if got := rowsAsText(t, st, scheduled); len(got) != 0 {
		t.Fatalf("way back left scheduled points %q", got)
	}
	if got, want := rowsAsText(t, st, `select (e#>>'{ID,Kind}') || ' ' || (e ? 'RetryPoint')::text
		from core_obligation_tables t, jsonb_array_elements(t.state#>'{Table,Entries}') e`), []string{"start false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("way back left obligations %q, want %q with the earlier release's JSON fields", got, want)
	}
	if got := rowsAsText(t, st, `select phase.issue from phases phase where phase.decision->'deferredStuck' ? 'episode'`); len(got) != 0 {
		t.Fatalf("way back left episodes on rows of %q", got)
	}
	if got := rowsAsText(t, st, `select issue from phases where decision ? 'deferredStuck' order by issue, step_place`); len(got) != 4 {
		t.Fatalf("way back left legacy waits on %q, want the four recorded before the upgrade", got)
	}
	if ran := migrateThrough(t, st, version); ran != 1 {
		t.Fatalf("roll forward ran %d migrations, want one", ran)
	}
	if got, want := rowsAsText(t, st, `select issue || ' ' || (payload->>'id') || ' ' || (payload#>>'{obligation,episode}')
		from outbox where kind = 'core_point' order by issue`), []string{"LEGION-901 43 12", "LEGION-902 44 2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("roll forward scheduled %q, want %q without reusing IDs from the first upgrade", got, want)
	}
}

func TestLegacyTasklessTechnicalReadUsesStandingTaskWhenNoBranchMatches(t *testing.T) {
	t.Parallel()
	version := legacyTechnicalReadsVersion(t)
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, held_from, repo, github_repo)
		values ('LEGION-903', 'LEGION-903', 'LEGION', 'active review', 'testing', 1, 'testing', 'A', 1, null, 'acme/widgets', 'acme/widgets'),
		       ('LEGION-904', 'LEGION-904', 'LEGION', 'held review', 'held', 1, 'testing', 'B', 1, 'testing', 'acme/widgets', 'acme/widgets'),
		       ('LEGION-905', 'LEGION-905', 'LEGION', 'matching branch', 'held', 1, 'testing', 'C', 1, 'testing', 'acme/old-widgets', 'Acme/Widgets'),
		       ('LEGION-906', 'LEGION-906', 'LEGION', 'matching branch with its own review', 'held', 1, 'testing', 'D', 1, 'testing', 'acme/widgets', 'acme/widgets'),
		       ('LEGION-907', 'LEGION-907', 'LEGION', 'review beside a child wait', 'reviewing', 1, 'needs_review', 'E', 1, null, 'acme/widgets', 'acme/widgets')`,
		`update issues set children_wait_owner = 'a', children_wait_start = 'step',
		 children_wait_task = 'Do a', children_wait_reason = 'open children',
		 children_wait_since = '2026-12-21T01:00:00Z' where key = 'LEGION-907'`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 select key, generation, 1, 'owner', 'plan', '', '2026-12-21T01:00:00Z' from issues`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, branch, needs)
		 select key, generation, task, 1, 'Do ' || task, state, kind, place, branch, needs
		 from issues cross join lateral (values
		   ('a', case when key = 'LEGION-907' then 'running' else 'held' end, 'step',
		         case when key = 'LEGION-907' then 3 else 2 end, 'legion/' || key || '-a', array[]::text[]),
		   ('b', case when key in ('LEGION-903', 'LEGION-907') then 'running' else 'held' end, 'step',
		         case when key in ('LEGION-903', 'LEGION-907') then 3 else 2 end, 'legion/' || key || '-b', array[]::text[]),
		   ('c', 'waiting', '', 0, '', array['a', 'b'])
		 ) t(task, state, kind, place, branch, needs)`,
		`insert into plan_steps (issue, generation, task, position, role, type, agent)
		 select key, generation, task, place, role, type, role from issues cross join (values
		   ('a', 1, 'implementer', 'implementation'), ('a', 2, 'reviewer', 'review'),
		   ('b', 1, 'implementer', 'implementation'), ('b', 2, 'tester', 'testing'), ('b', 3, 'reviewer', 'review'),
		   ('c', 1, 'implementer', 'implementation')
		 ) s(task, place, role, type)
		 union all select 'LEGION-907', 1, 'a', 3, 'checker', 'testing', 'checker'`,
		`insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at, conflicting_head,
		 failing, check_runs, generation, snapshot, fix_attempts, blocked_attempts, head_counted)
		 values ('LEGION-903', 'acme/docs', 43, 'docs-active', 'main', 'head', '2026-12-21T01:00:00Z', 'head', '[]', '[]', 1, '', 0, 0, ''),
		        ('LEGION-904', 'acme/docs', 44, 'legion/LEGION-904-b', 'main', 'head', '2026-12-21T01:00:00Z', 'head', '[]', '[]', 1, '', 0, 0, ''),
		        ('LEGION-905', 'acme/widgets', 45, 'legion/LEGION-905-b', 'main', 'head', '2026-12-21T01:00:00Z', 'head', '[]', '[]', 1, '', 0, 0, ''),
		        ('LEGION-906', 'acme/widgets', 46, 'legion/LEGION-906-b', 'main', 'head', '2026-12-21T01:00:00Z', 'head', '[]', '[]', 1, '', 0, 0, ''),
		        ('LEGION-907', 'acme/widgets', 47, 'review-input', 'main', 'head', '2026-12-21T01:00:00Z', 'head', '[]', '[]', 1, '', 0, 0, '')`,
		`insert into pull_request_links (issue, repo, number)
		 values ('LEGION-903', 'acme/docs', 43), ('LEGION-904', 'acme/docs', 44), ('LEGION-907', 'acme/widgets', 47)`,
		`insert into phases (issue, role, claim, completed_at, handoff_commit, verdict, handoff_record, handoff_version, decision)
		 select issue, 'reviewer', 'legion-legion-' || lower(issue) || '-reviewer', '2026-12-21T02:00:00Z', head_sha, '', 'review', 1,
		   jsonb_build_object('deferredStuck', jsonb_build_object('repo', repo, 'number', number, 'head', head_sha,
		     'handoffRecord', 'review', 'handoffVersion', 1))
		 from pull_requests`,
		`insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
		 values ('LEGION-906', 'reviewer', 'legion-legion-legion-906-reviewer', '', '', 'b', 3)`)

	if ran := migrateThrough(t, st, version); ran != 1 {
		t.Fatalf("upgrade ran %d migrations, want one", ran)
	}
	// A running review takes precedence over a held one, even if the issue's phase copy is
	// stale. When both tasks are held, the sweep used the first held task, not the earlier
	// held-from phase, even with a matching branch name in another repository. A branch
	// match in the issue's GitHub repository still wins unless the review step has its own row.
	// A custom step held for children is not running while its sibling reviews.
	if got, want := rowsAsText(t, st, `select (o.payload#>>'{obligation,subject}') || ' ' || (o.payload->>'point') ||
		  case when p.issue is null then ' (no matching phase episode)' else '' end
		from outbox o left join phases p on p.issue = o.issue and p.role = 'reviewer'
		  and p.step_task = '' and p.step_place = 0
		  and p.decision#>>'{deferredStuck,episode}' = o.payload#>>'{obligation,episode}'
		where o.kind = 'core_point' order by o.issue`), []string{
		"LEGION-903/b/3/technical-read work", "LEGION-904/a/2/technical-read work", "LEGION-905/b/3/technical-read work",
		"LEGION-907/b/3/technical-read work",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("work points for legacy taskless waits = %q, want %q", got, want)
	}
}

func legacyTechnicalReadsVersion(t *testing.T) int {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool {
		return strings.HasSuffix(m.Name, "_legacy_technical_reads.up.sql")
	})
	if at < 0 {
		t.Fatal("legacy technical read migration not found")
	}
	return all[at].Version
}
