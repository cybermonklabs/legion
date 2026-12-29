//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// writeRelationshipRows has the previous build relate the world's items to each other, and stores beside them what a server
// stores without a request.
func (w *keylessWorld) writeRelationshipRows(t *testing.T, builds *twoBuilds, child, thread string) {
	t.Helper()
	p := builds.previous()
	issue, project := "/api/v1/issues/"+w.issue, "/api/v1/projects/"+w.project
	spec, daemon := "dispatch://"+w.issue+"/spec", seedSession("legion-daemon:"+w.project)
	write := func(method, path string, status int, body map[string]any) string {
		t.Helper()
		var written struct {
			Address string `json:"address"`
		}
		answer := p.call(t, method, path, jsonBody(t, body), status)
		if err := json.Unmarshal(answer, &written); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, answer)
		}
		return written.Address
	}

	uploadText(t, p, issue+"/artifacts", "verification.md", readBackChecks, nil)
	uploadText(t, p, issue+"/artifacts", "reasons.md", "# Reasons\n\nThey rest on "+spec+"#b-r1.\n", nil)
	awaitNothingOwed(t, builds.database)
	write(http.MethodPost, issue+"/results", http.StatusCreated, map[string]any{
		"check": "k1", "role": "implementer", "verdict": "pass", "commit": strings.Repeat("c", 40),
		"negative_control": "Broke what the check proves, and the run failed.",
	})
	write(http.MethodPost, issue+"/nodes/"+url.PathEscape(refs.BlockRef(spec, "r1"))+"/state", http.StatusOK, map[string]any{"state": graphstore.StateProposed})
	lens := write(http.MethodPost, issue+"/lenses", http.StatusCreated, map[string]any{
		"on": spec, "kind": "trade-off", "verdict": "Keep one region.", "findings": []string{"A second region doubles the cost."},
	})
	premortem := write(http.MethodPost, issue+"/lenses", http.StatusCreated, map[string]any{
		"on": spec, "kind": graphstore.LensKindPreMortem, "verdict": "The migration is the risk.", "triggered_by": lens,
	})
	write(http.MethodPost, issue+"/risks", http.StatusCreated, map[string]any{
		"lens": premortem, "heading": "The migration locks the table.", "early_warning": "Writes queue.", "prevention": "Build the index concurrently.",
	})
	write(http.MethodPost, issue+"/constraints", http.StatusCreated, map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"})
	write(http.MethodPost, issue+"/constraints", http.StatusCreated, map[string]any{
		"measurement": "p99 write latency", "value": "41 ms", "taken_where": "staging, in one run",
	})

	both := "- " + spec + "\n- dispatch://" + child
	write(http.MethodPost, issue+"/comments", http.StatusCreated, map[string]any{"body": both})
	write(http.MethodPost, issue+"/messages", http.StatusCreated, map[string]any{"body": both})
	write(http.MethodPost, issue+"/asks", http.StatusCreated, map[string]any{"question": "Does " + spec + " still stand?"})
	seedAgentCall(t, p, http.MethodPost, issue+"/comments", map[string]any{
		"actor": seedSession(intentSessionTwo), "body": "A session answers the thread.", "reply_to": thread,
	}, http.StatusCreated)
	write(http.MethodPatch, "/api/v1/priorities/"+w.priority, http.StatusOK, map[string]any{"title": "Read every row back alike"})

	seedAgentCall(t, p, http.MethodPut, issue+"/plans/"+w.spec, map[string]any{
		"actor": daemon, "generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}}},
	}, http.StatusOK)
	seedAgentCall(t, p, http.MethodPut, issue+"/steps/"+storedRun, map[string]any{
		"actor": daemon, "task": "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation", "generation": 1,
		"agent": "legion-implementer", "started_at": "2026-12-01T10:00:00Z",
	}, http.StatusOK)
	seedAgentCall(t, p, http.MethodPut, "/api/v2/issues/"+w.issue+"/attestations/1/default/reviewer/1", map[string]any{
		"actor": daemon, "step": storedRun, "entry": 1, "attempt": 1, "source_head": strings.Repeat("a", 40), "read_head": strings.Repeat("c", 40), "verdict": "pass",
	}, http.StatusOK)
	write(http.MethodPut, project+"/legion/daemon", http.StatusOK, map[string]any{"state_url": "http://daemon.example.test"})
	write(http.MethodPatch, "/api/v1/issues/"+child, http.StatusOK, map[string]any{"status": "done"})

	migrateSQL(t, builds.database, `update projects set default_repo = $2 where key = $1`, w.project, rolloutRepo)
	const owners = 2
	storeRollout(t, builds.database, rowsOfProject(slices.Concat(rolloutRows[owners:], readBackRows), w.project, w.issue, child))
}
