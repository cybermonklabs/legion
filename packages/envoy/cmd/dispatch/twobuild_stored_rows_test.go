//go:build twobuild

package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rolloutRepo = "acme/rollout"

// rolloutRow is a row that a server of the release before stores without a request.
type rolloutRow struct {
	writer    string // the file of internal/dispatch whose statement stores such a row
	statement string
}

const (
	storedRun    = "00000000-0000-4000-8000-0000000000e1"
	storedReport = "00000000-0000-4000-8000-0000000000e3"
)

// rolloutRows begin with their project and its two issues. The project's next number follows theirs, or the first issue that
// a server creates there would take the key of ROLL-1.
var rolloutRows = []rolloutRow{
	{"api/projects", `insert into projects (key, name, default_assignee, default_repo, next_number) values ('ROLL', 'Rollout', 'alice', 'acme/rollout', 3)`},
	{"api/issue_create", `insert into issues (key, project_key, number, title, status, created_by, rank, repo) values
		('ROLL-1', 'ROLL', 1, 'Shipped by a pull request', 'in_progress', '{"kind":"user","id":"alice"}', 'a1', 'acme/rollout'),
		('ROLL-2', 'ROLL', 2, 'A layer of a stack', 'todo', '{"kind":"user","id":"alice"}', 'a2', 'acme/rollout')`},
	{"access/items", `do $$ begin if to_regclass('public.agent_sessions') is not null then insert into agent_sessions (id) values ('rollout-one'), ('rollout-two'); end if; end $$`},
	{"delivery/store", `insert into delivery_settings (deploy_repo, deploy_workflow_path, pr_checks_workflow_path, population_authors, production_job_names, updated_by)
		values ('acme/rollout', '.github/workflows/deploy.yml', '.github/workflows/checks.yml', '{octocat}', '{release}', '{"kind":"system","id":"test"}')`},
	{"delivery/deploys", `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by)
		values ('acme/rollout', 'web', repeat('d', 40), now() - interval '1 hour', 'route', '', '{"kind":"system","id":"test"}')`},
	{"delivery/store", `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, merge_commit_sha, issue_key) values
		('acme/rollout', 1, 'Ship it', 'https://github.com/acme/rollout/pull/1', 'octocat', now() - interval '2 hours', repeat('c', 40), 'ROLL-1'),
		('acme/rollout', 2, 'Waits for its deploy', 'https://github.com/acme/rollout/pull/2', 'octocat', now() - interval '10 minutes', repeat('e', 40), 'ROLL-2')`},
	{"delivery/deploy_attribution", `insert into pull_request_deploys (repo, number, merge_sha, deploy_id, attributed_at)
		select 'acme/rollout', 1, repeat('c', 40), id, deployed_at from deploys where repo = 'acme/rollout'`},
	{"delivery/store", `insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, completed_at, conclusion, url, head_branch, event) values
		('acme/rollout', 11, 'deploy', null, repeat('d', 40), now() - interval '90 minutes', now() - interval '80 minutes', now() - interval '1 hour', 'success', 'https://github.com/acme/rollout/actions/runs/11', 'main', 'push'),
		('acme/rollout', 12, 'pr_checks', 1, repeat('a', 40), now() - interval '4 hours', now() - interval '4 hours', now() - interval '3 hours', 'success', 'https://github.com/acme/rollout/actions/runs/12', 'work', 'pull_request')`},
	{"delivery/store", `insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
		values ('acme/rollout', 11, 'release', now() - interval '75 minutes', now() - interval '1 hour', 'success')`},
	{"delivery/production_warnings", `insert into delivery_run_warnings (repo, run_id, job_names, apply_step) values ('acme/rollout', 11, '{release}', '')`},
	{"delivery/groups", `insert into delivery_session_groups (id, name, created_by, updated_by)
		values ('00000000-0000-4000-8000-0000000000a1', 'Rollout crew', '{"kind":"user","id":"alice"}', '{"kind":"user","id":"alice"}')`},
	{"delivery/groups", `insert into delivery_session_group_members (session_id, group_id)
		values ('rollout-one', '00000000-0000-4000-8000-0000000000a1'), ('rollout-two', '00000000-0000-4000-8000-0000000000a1')`},
	{"delivery/pull_request_heads", `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at) values
		('acme/rollout', 1, repeat('a', 40), 'work', 'main', 'merged', 'ROLL-1', 'link', 'Ship it', 'https://github.com/acme/rollout/pull/1', now() - interval '2 hours', now()),
		('acme/rollout', 3, repeat('b', 40), 'next', 'main', 'open', 'ROLL-1', 'link', 'Next', 'https://github.com/acme/rollout/pull/3', now(), now())`},
	{"delivery/pull_request_heads", `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ('acme/rollout', 1, repeat('9', 40), now() - interval '5 hours')`},
	{"delivery/pull_request_heads", `insert into pull_request_link_reads (repo, number, generation, due_at) values ('acme/rollout', 3, 1, now() + interval '1 day')`},
	{"delivery/pull_request_heads", `insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo) values ('acme/rollout', 3, repeat('b', 40), '', true)`},
	{"delivery/branch", `insert into branch_commits (repo, branch, sha, on_branch, checked_at) values ('acme/rollout', 'main', repeat('c', 40), true, now())`},
	{"delivery/merges", `insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ('acme/rollout', repeat('d', 40), repeat('c', 40), true, now())`},
	{"delivery/commit_pull_reads", `insert into commit_pull_reads (repo, sha, not_before) values ('acme/rollout', repeat('c', 40), now())`},
	{"specresults/reads", `insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, results, read_at)
		values ('acme/rollout', 21, 1, 'ROLL', '.github/workflows/checks.yml', 'push', repeat('c', 40), 'recorded', 1, now())`},
	{"architecture/ci_checks_map", `insert into ci_check_maps (repo, commit_sha, blob_sha, apps, entries, workflows) values ('acme/rollout', repeat('c', 40), repeat('1', 40), '{}', '{}', '{}')`},
	{"architecture/ci_checks_map", `insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq) select repo, id, commit_sha, 1 from ci_check_maps where repo = 'acme/rollout'`},
	{"mergewindow/evaluator_state", `insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
		values ('acme/rollout', 2, 'ROLL-2', 3, 'ROLL-1', 1, 'main', now())`},
	{"mergewindow/evaluator_state", `insert into merge_window_passes (repo) values ('acme/rollout')`},
	{"delivery/window_events", `insert into merge_window_events (repo, number, head, kind, source, event_at, verdict)
		values ('acme/rollout', 3, repeat('b', 40), 'review', 'github', now(), 'held')`},
	{"mergewindow/ci_gate", `insert into merge_window_label_writes (repo, number, head, action, outcome) values ('acme/rollout', 3, repeat('b', 40), 'add', 'written')`},
	{"mergebot/mergebotstore/store", `insert into merge_bot_judgements (repo, judgement) values ('acme/rollout', 11)`},
	{"mergebot/mergebotstore/store", `insert into merge_bot_groups (repo, id, pass_at, judgement, base_sha, members, size, left_out, mode)
		values ('acme/rollout', '00000000-0000-4000-8000-0000000000b1', now(), 11, repeat('c', 40), '[{"number":3,"head":"head-3"}]', 4, '[]', 'print')`},
	{"delivery/window_queue", `insert into merge_bot_queue_reads (repo, read_at, groups) values ('acme/rollout', now(), '[]')`},
	{"mergebot/mergebotstore/store", `insert into merge_bot_outcomes (repo, number, head, kind, ended_at) values ('acme/rollout', 3, 'head-3', 'landed', now())`},
	{"mergebot/mergebotstore/run_causes", `insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled)
		values ('acme/rollout', 12, 1, repeat('7', 40), now(), 'leaves', '{3}', '{}', false)`},
	{"mergebot/mergebotstore/staging", `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, tree, commits)
		values ('acme/rollout', '00000000-0000-4000-8000-0000000000c1', '00000000-0000-4000-8000-0000000000b1', repeat('c', 40), '[{"number":3,"head":"head-3","issue_key":"ROLL-1"}]', repeat('8', 40), repeat('6', 40), '[]')`},
	{"mergebot/mergebotstore/staging", `insert into merge_bot_staging_pushes (repo, staging, n, ref, reason)
		values ('acme/rollout', '00000000-0000-4000-8000-0000000000c1', 1, 'automation/merge-bot/c1/1', 'first')`},
	{"mergebot/mergebotstore/staging", `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
		values ('acme/rollout', '00000000-0000-4000-8000-0000000000c1', 2, 'head-2', 'ROLL-2', 'conflicts', 0, '')`},
	{"mergebot/mergebotstore/staging", `insert into merge_bot_staging_cancels (repo, staging, n, run, work) values ('acme/rollout', '00000000-0000-4000-8000-0000000000c1', 1, 12, 'unit')`},
	{"mergebot/mergebotstore/tells", `insert into merge_bot_tells (repo, number, head, staging) values ('acme/rollout', 2, 'head-2', '00000000-0000-4000-8000-0000000000c1')`},
	{"mergebot/mergebotstore/landing", `insert into merge_bot_merges (repo, staging, action, intended_at) values ('acme/rollout', '00000000-0000-4000-8000-0000000000c1', 'merge', now())`},
	{"mergebot/mergebotstore/outcome_claims", `insert into merge_bot_outcome_claims (repo, claimed_at) values ('acme/rollout', now())`},
	{"mergebot/mergebotstore/staging", `insert into merge_bot_staging_claims (repo, claimed_at) values ('acme/rollout', now())`},
	{"mergebot/mergebotstore/tree_checks", `insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, verdict, state, intended_at)
		values ('acme/rollout', '00000000-0000-4000-8000-0000000000d1', 'merge_group', repeat('8', 40), 'refs/heads/queue', repeat('c', 40), '[{"number":3,"head":"head-3","position":1}]', 'runs_ci', 'ci_running', now())`},
	{"legion/store", `insert into legion_observations (project, issue_key, field, value, observed_at) values ('ROLL', 'ROLL-1', 'phase', '"implementing"', now())`},
	{"architecture/importer", `insert into architecture_sources (project_key, repo, branch, installation_id, created_by, last_sync_at, succeeded_at, last_commit)
		values ('ROLL', 'acme/architecture', 'main', 1, '{"kind":"user","id":"alice"}', now(), now(), repeat('c', 40))`},
	{"architecture/importer", `insert into architecture_snapshots (project_key, commit, files) values ('ROLL', repeat('c', 40), '{}')`},
	{"architecture/importer", `insert into components (project_key, id, title, prose, parent, external, paths, snapshot_id, source_id)
		select 'ROLL', c.id, c.title, c.prose, c.parent, false, '{}', n.id, s.id
		from (values ('core', 'Core', 'What the rest stands on.', null), ('core-store', 'Store', 'Where the rows stand.', 'core')) c (id, title, prose, parent),
			architecture_snapshots n, architecture_sources s where n.project_key = 'ROLL' and s.project_key = 'ROLL'`},
	{"architecture/importer", `insert into component_depends (project_key, from_id, to_id, kind) values ('ROLL', 'core', 'core-store', 'runtime')`},
	{"architecture/importer", `insert into component_facts (project_key, id) values ('ROLL', 'core'), ('ROLL', 'core-store')`},
	{"workflowstore/reports", `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ('ROLL-1', '00000000-0000-4000-8000-0000000000e1', 1, 'default', 'step', 2, 1, 'rollout-one', '00000000-0000-4000-8000-0000000000e2')`},
	{"workflowstore/reports", `insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
		values ('00000000-0000-4000-8000-0000000000e3', 'ROLL-1', '00000000-0000-4000-8000-0000000000e1', 1, 'The step is done.', 'pass', repeat('c', 40), '{}')`},
}

// readBackRows give the routes a row that no other row of the world shows. The issue is ROLL-1, as in rolloutRows.
var readBackRows = []rolloutRow{
	{"api/issue_role_holders", `insert into issue_role_holders (issue_key, role, session) values ('ROLL-1', 'planner', 'rollout-one')`},
	{"api/issue_role_holders", `insert into issue_role_session_holders (issue_key, role, session) values ('ROLL-1', 'planner', 'rollout-one') on conflict do nothing`},
	{"api/agent_tokens", `insert into agent_tokens (owner, name, token_hash, prefix) values ('alice', 'A token of the read-back', '\x01', 'readback')`},
	{"api/answer_agreements", `insert into answer_agreements (login, ask_id, answer_event_id, answer_at)
		select 'alice', (payload ->> 'id')::uuid, id, (payload -> 'answer' ->> 'at')::timestamptz from events
		where type = 'ask.answered' and issue_key = 'ROLL-1' order by id limit 1`},
	{"api/definitions", `insert into definitions (id, person, ask_id, project, words, definitions, created_at, finished_at)
		select '00000000-0000-4000-8000-0000000000f2', 'alice', id, 'ROLL', '{keyless}', '[{"words": "keyless", "meaning": "Without a key.", "links": []}]',
			now() - interval '1 day', now() - interval '1 day' from asks where issue_key = 'ROLL-1' order by id limit 1`},
	{"store/word_questions", `insert into word_questions (source, text_key, person, project, written_at, day, words, state, verdict)
		values ('define', 'read-back', 'alice', 'ROLL', now(), current_date, '{keyless}', 'done', 'asks_word_meaning')`},
	{"access/store", `insert into project_access (project_key, principal_kind, principal, added_by) values ('ROLL', 'person', 'reader@example.com', '{"kind":"user","id":"alice"}')`},
	{"api/project_controller", `insert into project_controllers (project_key, session, written_at) values ('ROLL', 'rollout-one', now())`},
	{"api/spec_source", `insert into spec_sources (project_key, repo, branch, enabled, created_by) values ('ROLL', 'acme/rollout', 'main', false, '{"kind":"user","id":"alice"}')`},
	{"api/new_issue_settings", `insert into new_issue_settings (label, session, updated_by) values ('Ask the crew', 'rollout-one', '{"kind":"user","id":"alice"}')`},
	{"api/design_gate_changes", `insert into design_gate_changes (issue) values ('ROLL-1')`},
	{"delivery/ci_reconcile", `insert into ci_reconcile_passes (instance, started_at, ended_at, outcome)
		values ('00000000-0000-4000-8000-0000000000f1', now() - interval '2 minutes', now() - interval '1 minute', 'complete')`},
}

// rowsOfProject gives rows to a project and two issues of its own that stand already.
func rowsOfProject(rows []rolloutRow, project, first, second string) []rolloutRow {
	named := strings.NewReplacer("ROLL-1", first, "ROLL-2", second, "'ROLL'", "'"+project+"'")
	rows = slices.Clone(rows)
	for index := range rows {
		rows[index].statement = named.Replace(rows[index].statement)
	}
	return rows
}

// storeRollout stores the rows on one connection and has it publish its counters at once. Later they would count as a
// request's work in requireRolloutReaches.
func storeRollout(t *testing.T, database *store.Store, rows []rolloutRow) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, row := range rows {
			if _, err := tx.Exec(ctx, row.statement); err != nil {
				return fmt.Errorf("store the row of %s: %w\n%s", row.writer, err, row.statement)
			}
		}
		_, err := tx.Exec(ctx, `select pg_stat_force_next_flush()`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
