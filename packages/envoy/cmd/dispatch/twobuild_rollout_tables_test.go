//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

var rolloutRows = []rolloutRow{
	{"api/projects", `insert into projects (key, name, default_assignee, default_repo) values ('ROLL', 'Rollout', 'alice', 'acme/rollout')`},
	{"api/issue_create", `insert into issues (key, project_key, number, title, status, created_by, rank, repo) values
		('ROLL-1', 'ROLL', 1, 'Shipped by a pull request', 'in_progress', '{"kind":"user","id":"alice"}', 'a1', 'acme/rollout'),
		('ROLL-2', 'ROLL', 2, 'A layer of a stack', 'todo', '{"kind":"user","id":"alice"}', 'a2', 'acme/rollout')`},
	{"access/items", `insert into agent_sessions (id) values ('rollout-one'), ('rollout-two')`},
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
}

// rolloutUse is a request of the release before, and the tables of this release's policies that it reaches. Its path, body and
// holds may name a value that an earlier wave of its round kept, as {issue}.
type rolloutUse struct {
	tables             string
	wave               int // the requests of a wave are sent at the same time, after those of the wave before
	method, path, body string
	status             int
	daemon             bool              // sent with the shared agent token
	keep               map[string]string // the name of a value, and the member of the answer that gives it
	holds              string            // what an answer has to hold that changes with each round. Every other GET has to answer as in the first round
}

const rolloutDaemon = `"actor":{"kind":"session","id":"legion-daemon:ROLL"}`

// rolloutVerification is the document that gives ROLL-1 its checks, for the results read.
const rolloutVerification = `{"name":"verification.md","content":":::check{#c1 negative_control=\"A head whose unit run failed.\" ci_check=\"unit\"}\nThe units pass.\n:::\n\n:::check{#c2 surface=\"cli\" run=\"go test ./...\" when=\"after_merge\"}\nThe merge holds it.\n:::\n"}`

func rolloutUses(today time.Time) []rolloutUse {
	const both = `{"body":"- dispatch://ROLL-1\n- dispatch://ROLL-2"}`
	day := "?repo=" + rolloutRepo + "&day=" + today.UTC().Format(time.DateOnly)
	return []rolloutUse{
		{tables: "events graph_nodes graph_tuples refs", method: http.MethodPost, path: "/api/v1/issues", status: http.StatusCreated,
			body: `{"project":"ROLL","title":"Written while the release rolls out","spec":"Follows dispatch://ROLL-1.\n","force":true}`,
			keep: map[string]string{"issue": "key", "spec": "primary_artifact_id"}},

		{wave: 1, tables: "workflow_nodes workflow_tuples", method: http.MethodPut, path: "/api/v1/issues/{issue}/plans/{spec}", status: http.StatusOK, daemon: true,
			body: `{` + rolloutDaemon + `,"generation":1,"source":"default","tasks":[{"id":"default","steps":["planner","implementer","tester","reviewer","acceptance:owner"]}]}`},

		{wave: 1, tables: "comment_block_refs", method: http.MethodPost, path: "/api/v1/issues/{issue}/comments", body: both, status: http.StatusCreated},
		{wave: 1, tables: "message_block_refs", method: http.MethodPost, path: "/api/v1/issues/{issue}/messages", body: both, status: http.StatusCreated},
		{wave: 1, tables: "ask_block_refs", method: http.MethodPost, path: "/api/v1/issues/{issue}/asks", status: http.StatusCreated,
			body: `{"question":"Does dispatch://ROLL-1 still answer?"}`, keep: map[string]string{"ask": "id"}},
		{wave: 1, tables: "priority_nodes", method: http.MethodPost, path: "/api/v1/priorities", status: http.StatusCreated,
			body: `{"id":"p-{spec}","title":"Keep the answers of {issue}"}`},
		{wave: 1, tables: "merge_window_stack_lending", method: http.MethodPost, path: "/api/v2/projects/ROLL/delivery-rank", status: http.StatusOK,
			body: `{"returned":[],"starting":["ROLL-1","ROLL-2"]}`},

		{wave: 2, tables: "priority_nodes", method: http.MethodPatch, path: "/api/v1/priorities/p-{spec}", body: `{"title":"Keep every answer of {issue}"}`, status: http.StatusOK},
		{wave: 2, tables: "priority_tuples priority_members", method: http.MethodPatch, path: "/api/v1/issues/{issue}", body: `{"advances":["p-{spec}"]}`, status: http.StatusOK},
		{wave: 2, tables: "workflow_nodes workflow_tuples", method: http.MethodPut, path: "/api/v1/issues/{issue}/steps/{ask}", status: http.StatusOK, daemon: true,
			body: `{` + rolloutDaemon + `,"task":"default","step":2,"kind":"step","role":"implementer","type":"implementation","generation":1,"agent":"legion-implementer","started_at":"2026-12-01T10:00:00Z"}`},

		rolloutGet("events", "/api/v1/issues/{issue}/events", "comment.created"),
		rolloutGet("backlink_counts backlink_marks backlink_pending", "/api/v1/issues/{issue}/asks", "{ask}"),
		rolloutGet("block_refs refs ask_block_refs comment_block_refs message_block_refs graph_tuples", "/api/v1/references?to=dispatch://ROLL-1", "{issue}"),
		rolloutGet("refs graph_nodes", "/api/v1/issues/{issue}/references", "ROLL-1"),
		rolloutGet("issue_resolved priority_members", "/api/v1/issues?project=ROLL", "{issue}"),
		rolloutGet("issue_resolved priority_members", "/api/v2/issues?project=ROLL", "{issue}"),
		rolloutGet("priority_nodes priority_tuples priority_members", "/api/v1/priorities", "Keep every answer of {issue}"),
		rolloutGet("workflow_nodes workflow_tuples", "/api/v1/issues/{issue}/steps", "{ask}"),
		rolloutGet("deploys", "/api/v1/deploys?repo="+rolloutRepo, ""),
		rolloutGet("delivery_settings", "/api/v1/settings/delivery", ""),
		rolloutGet("pull_request_heads delivery_pull_requests", "/api/v2/issues/ROLL-1/pull-requests", ""),
		rolloutGet("pull_request_heads pull_request_former_heads branch_commits commit_holds commit_pull_reads ci_check_maps ci_check_map_heads",
			"/api/v1/issues/ROLL-1/results", ""),
		rolloutGet("spec_check_run_reads", "/api/v1/projects/ROLL/results?commit="+strings.Repeat("c", 40), ""),
		rolloutGet("merge_window_events", "/api/v2/merge-window/decisions"+day, ""),
		rolloutGet("merge_window_label_writes", "/api/v2/merge-window/labels"+day, ""),
		rolloutGet("merge_bot_groups", "/api/v2/merge-bot/groups"+day, ""),
		rolloutGet("merge_bot_stagings merge_bot_staging_left merge_bot_tells", "/api/v2/merge-bot/staging"+day, ""),
		rolloutGet("merge_bot_tree_checks", "/api/v2/merge-bot/tree-checks"+day, ""),
		rolloutGet("merge_bot_merges", "/api/v2/merge-bot/journal"+day, ""),
	}
}

func rolloutGet(tables, path, holds string) rolloutUse {
	return rolloutUse{tables: tables, wave: 3, method: http.MethodGet, path: path, status: http.StatusOK, holds: holds}
}

// rolloutClocks are the members that give the moment of the read.
var rolloutClocks = regexp.MustCompile(`"(?:made_at|as_of|at)":"[^"]*"`)

// rolloutRounds sends the uses round after round, and holds each answer against the first round's.
type rolloutRounds struct {
	rolling *rollout
	uses    []rolloutUse
	first   map[string]string
}

func (r *rolloutRounds) send(t *testing.T, p *dispatchProcess, when string) {
	t.Helper()
	answers, opening := make([]string, len(r.uses)), r.first == nil
	values := map[string]string{}
	for wave := range 4 {
		var sent sync.WaitGroup
		named := rolloutValues(values)
		for index, use := range r.uses {
			if use.wave != wave {
				continue
			}
			sent.Go(func() { answers[index] = r.sendOne(t, p, when, use, named) })
		}
		sent.Wait()
		for _, fault := range r.rolling.refusals(when) {
			t.Error(fault)
		}
		for index, use := range r.uses {
			if use.wave != wave {
				continue
			}
			var members map[string]any
			_ = json.Unmarshal([]byte(answers[index]), &members)
			for name, member := range use.keep {
				value, kept := members[member].(string)
				if !kept {
					t.Fatalf("%s: %s %s answers no %s: %s", when, use.method, use.path, member, answers[index])
				}
				values[name] = value
			}
		}
	}
	if opening {
		r.first = map[string]string{}
	}
	for index, use := range r.uses {
		if use.method != http.MethodGet || use.holds != "" {
			continue
		}
		read := rolloutClocks.ReplaceAllString(answers[index], "")
		if opening {
			r.first[use.path] = read
		} else if read != r.first[use.path] {
			t.Errorf("%s: GET %s, which reads %s, answers\n%s\nwant, as before the release,\n%s", when, use.path, use.tables, read, r.first[use.path])
		}
	}
}

func rolloutValues(values map[string]string) *strings.Replacer {
	var pairs []string
	for name, value := range values {
		pairs = append(pairs, "{"+name+"}", value)
	}
	return strings.NewReplacer(pairs...)
}

func (r *rolloutRounds) sendOne(t *testing.T, p *dispatchProcess, when string, use rolloutUse, named *strings.Replacer) string {
	header := asUser(dispatchTestLogin)
	if use.daemon {
		header = agentBearer()
	}
	path := named.Replace(use.path)
	answer, err := p.trySend(use.method, path, named.Replace(use.body), header)
	if err != nil {
		t.Errorf("%s: %s %s, which names %s: %v", when, use.method, path, use.tables, err)
		return ""
	}
	if holds := named.Replace(use.holds); answer.status != use.status || !strings.Contains(string(answer.body), holds) {
		t.Errorf("%s: %s %s, which names %s: %s, want %d and %q in it", when, use.method, path, use.tables, answer, use.status, holds)
	}
	return string(answer.body)
}

// rolloutLiveTables are read by the delivery timeline alone, which the release before serves on its live socket.
var rolloutLiveTables = strings.Fields(`delivery_runs delivery_run_jobs delivery_session_groups delivery_session_group_members pull_request_deploys`)

// rolloutBotTables are read and written by the server's own work on GitHub's events, and the last line's also by the read of
// a merge window, which a server answers only for the repositories that it is configured with. The test of that work,
// TestAServerOfTheReleaseBeforeKeepsItsAnswersInItsOwnWork, sends that read too.
var rolloutBotTables = strings.Fields(`ci_check_runs ci_check_suites ci_commit_statuses ci_merged_head_runs ci_workflow_jobs ci_workflow_runs
	merge_bot_judgements merge_bot_outcome_claims merge_bot_outcomes merge_bot_pull_request_claims merge_bot_queue_reads merge_bot_run_causes
	merge_bot_staging_cancels merge_bot_staging_claims merge_bot_staging_pushes
	merge_window_code_owners merge_window_merge_groups merge_window_passes merge_window_repositories
	pull_request_event_window_checks pull_request_link_reads pull_request_reviews pull_request_window_checks pull_request_window_facts pull_request_window_files
	ci_lane_covers ci_receipt_debts merge_window_base_force_pushes merge_window_queues`)

// rolloutReasons say why no request of the release before names a table.
var rolloutReasons = map[string]string{
	"backlink_count_epochs":          "refs/kept_counts_worker.go reads and writes it, and each write of a reference marks it by a trigger",
	"delivery_changes":               "triggers write it, and legionfacts/consumer.go reads it as the server's own work",
	"delivery_changes_pending":       "triggers write it, and legionfacts/consumer.go reads it as the server's own work",
	"delivery_run_warnings":          "delivery/production_warnings.go reads and writes it as the server's own work",
	"merge_bot_staging_prefixes":     "no statement of the release before names it",
	"merge_bot_tree_claims":          "no statement of the release before names it",
	"outbox_role_undelivered_notes":  "outbox/role_undelivered_notes.go reads and writes it as the server's own work",
	"pull_request_attribution_moves": "no statement of the release before names it",
	"pull_request_reads_owed":        "no statement of the release before names it",
	"pull_request_texts":             "no statement of the release before names it",
	"repo_projects":                  "no statement of the release before names it",
}

// rolloutRights are the rights and policies of dispatch_app on each table, by its name.
func rolloutRights(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	return rolloutRead(t, database, `
		select c.relname, concat_ws(' ', has_table_privilege('dispatch_app', c.oid, 'select'), has_table_privilege('dispatch_app', c.oid, 'insert'),
			c.relrowsecurity, (select md5(string_agg(concat_ws('|', p.polname, p.polcmd, p.polroles::text,
				pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)), '|' order by p.polname)) from pg_policy p where p.polrelid = c.oid))
		from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm') and not c.relispartition`)
}

// rolloutActivity counts what statements did on each table. A partition counts for its parent.
func rolloutActivity(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	return rolloutRead(t, database, `
		select coalesce(pg_partition_root(s.relid), s.relid::regclass)::text,
			sum(s.seq_scan + coalesce(s.idx_scan, 0) + s.n_tup_ins + s.n_tup_upd + s.n_tup_del)::text
		from pg_stat_user_tables s where s.schemaname = 'public' group by 1`)
}

func rolloutRead(t *testing.T, database *store.Store, query string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	read := map[string]string{}
	var name, value string
	if _, err := pgx.ForEachRow(rows, []any{&name, &value}, func() error {
		read[name] = value
		return nil
	}); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return read
}

func rolloutDiffering(before, after map[string]string) []string {
	var names []string
	for name, value := range before {
		if later, kept := after[name]; !kept || later != value {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func rolloutNamed(uses []rolloutUse) []string {
	named := slices.Concat(rolloutLiveTables, rolloutBotTables, slices.Collect(maps.Keys(rolloutReasons)))
	for _, use := range uses {
		named = append(named, strings.Fields(use.tables)...)
	}
	slices.Sort(named)
	return slices.Compact(named)
}

// rolloutUnnamed gives the changed tables that nothing names, and the named ones that did not change.
func rolloutUnnamed(changed, named []string) (missing, stale []string) {
	for _, table := range changed {
		if !slices.Contains(named, table) {
			missing = append(missing, table)
		}
	}
	for _, table := range named {
		if !slices.Contains(changed, table) {
			stale = append(stale, table)
		}
	}
	return missing, stale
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

// requireRolloutReaches fails for each table that a use names and no statement touched since before.
func requireRolloutReaches(t *testing.T, database *store.Store, before map[string]string, tables []string) {
	t.Helper()
	testwait.Until(t, "the round of requests to reach each table that it names", func() (string, bool) {
		touched := rolloutDiffering(before, rolloutActivity(t, database))
		var untouched []string
		for _, table := range tables {
			if !slices.Contains(touched, table) {
				untouched = append(untouched, table)
			}
		}
		return "not reached: " + strings.Join(untouched, " "), len(untouched) == 0
	})
}
