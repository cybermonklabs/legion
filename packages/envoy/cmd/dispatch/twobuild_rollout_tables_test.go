//go:build twobuild

package main

import (
	"encoding/json"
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

// rolloutUse is a request of the release before, and the tables of this release's policies that it reaches. The reads of a
// document reach none: they join tables of documents, and a new column there can break a statement that names one bare. Its
// path, body and holds may name a value that an earlier wave of its round kept, as {issue}.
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

		{wave: 1, tables: "graph_nodes refs", method: http.MethodPost, path: "/api/v1/issues/{issue}/artifacts", status: http.StatusCreated,
			body: `{"name":"notes.md","content":"Uploaded beside dispatch://ROLL-2.\n"}`},
		{wave: 1, tables: "comment_block_refs", method: http.MethodPost, path: "/api/v1/issues/{issue}/comments", body: both, status: http.StatusCreated},
		{wave: 1, tables: "message_block_refs", method: http.MethodPost, path: "/api/v1/issues/{issue}/messages", body: both, status: http.StatusCreated},
		{wave: 1, tables: "ask_block_refs", method: http.MethodPost, path: "/api/v1/issues/{issue}/asks", status: http.StatusCreated,
			body: `{"question":"Does dispatch://ROLL-1 still answer?"}`, keep: map[string]string{"ask": "id"}},
		{wave: 1, tables: "priority_nodes", method: http.MethodPost, path: "/api/v1/priorities", status: http.StatusCreated,
			body: `{"id":"p-{spec}","title":"Keep the answers of {issue}"}`},
		{wave: 1, tables: "merge_window_stack_lending", method: http.MethodPost, path: "/api/v2/projects/ROLL/delivery-rank", status: http.StatusOK,
			body: `{"returned":[],"starting":["ROLL-1","ROLL-2"]}`},

		{wave: 2, tables: "block_refs refs graph_tuples", method: http.MethodPost, path: "/api/v1/artifacts/{spec}/edits", status: http.StatusOK,
			body: `{"ops":[{"op":"insert","after":"end","markdown":"Edited after dispatch://ROLL-2.\n"}]}`},
		{wave: 2, tables: "priority_nodes", method: http.MethodPatch, path: "/api/v1/priorities/p-{spec}", body: `{"title":"Keep every answer of {issue}"}`, status: http.StatusOK},
		{wave: 2, tables: "priority_tuples priority_members", method: http.MethodPatch, path: "/api/v1/issues/{issue}", body: `{"advances":["p-{spec}"]}`, status: http.StatusOK},
		{wave: 2, tables: "workflow_nodes workflow_tuples", method: http.MethodPut, path: "/api/v1/issues/{issue}/steps/{ask}", status: http.StatusOK, daemon: true,
			body: `{` + rolloutDaemon + `,"task":"default","step":2,"kind":"step","role":"implementer","type":"implementation","generation":1,"agent":"legion-implementer","started_at":"2026-12-01T10:00:00Z"}`},

		rolloutGet("events", "/api/v1/issues/{issue}/events", "comment.created"),
		rolloutGet("", "/api/v1/issues/{issue}/artifacts", "notes.md"),
		rolloutGet("", "/api/v1/artifacts/{spec}/text", "Edited after"),
		rolloutGet("", "/api/v1/artifacts/{spec}/blocks", `"id"`),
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
		t.Errorf("%s: %s %s, for the tables %q: %v", when, use.method, path, use.tables, err)
		return ""
	}
	if holds := named.Replace(use.holds); answer.status != use.status || !strings.Contains(string(answer.body), holds) {
		t.Errorf("%s: %s %s, for the tables %q: %s, want %d and %q in it", when, use.method, path, use.tables, answer, use.status, holds)
	}
	return string(answer.body)
}

// rolloutLiveTables are read by the delivery timeline alone, which the release before serves on its live socket.
var rolloutLiveTables = strings.Fields(`delivery_runs delivery_run_jobs delivery_session_groups delivery_session_group_members pull_request_deploys`)

// rolloutBotTables are read and written by the server's own work on GitHub's events, and the last line's also by the read of
// a merge window, which a server answers only for the repositories that it is configured with. The test of that work,
// TestAServerOfTheReleaseBeforeKeepsItsAnswersInItsOwnWork, sends that read too.
var rolloutBotTables = strings.Fields(`ci_check_runs ci_check_suites ci_commit_statuses ci_merged_head_runs ci_workflow_jobs ci_workflow_runs
	merge_bot_judgements merge_bot_marks merge_bot_outcome_claims merge_bot_outcomes merge_bot_pull_request_claims merge_bot_queue_reads merge_bot_run_causes
	merge_bot_staging_cancels merge_bot_staging_claims merge_bot_staging_pushes
	merge_window_code_owners merge_window_merge_groups merge_window_passes merge_window_repositories
	pull_request_event_window_checks pull_request_link_reads pull_request_reviews pull_request_window_checks pull_request_window_facts pull_request_window_files
	ci_head_evidence ci_lane_covers ci_receipt_debts merge_window_base_force_pushes merge_window_queues`)

// rolloutReasons say why no request of the release before names a table.
var rolloutReasons = map[string]string{
	"backlink_count_epochs":             "refs/kept_counts_worker.go reads and writes it, and each write of a reference marks it by a trigger",
	"delivery_changes":                  "triggers write it, and legionfacts/consumer.go reads it as the server's own work",
	"delivery_changes_pending":          "triggers write it, and legionfacts/consumer.go reads it as the server's own work",
	"github_repository_identity_cursor": "store/github_repository_observations.go reads and writes it as the server's own work",
	"github_repository_observations":    "store/github_repository_observations.go reads and writes it as the server's own work",
	"delivery_run_warnings":             "delivery/production_warnings.go reads and writes it as the server's own work",
	"merge_bot_staging_prefixes":        "no statement of the release before names it",
	"merge_bot_tree_claims":             "no statement of the release before names it",
	"outbox_role_undelivered_notes":     "outbox/role_undelivered_notes.go reads and writes it as the server's own work",
	"pull_request_attribution_moves":    "no statement of the release before names it",
	"pull_request_reads_owed":           "no statement of the release before names it",
	"pull_request_texts":                "no statement of the release before names it",
	"repo_projects":                     "no statement of the release before names it",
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

// requireRolloutReaches fails for each table that a use names and no statement touched since before.
func requireRolloutReaches(t *testing.T, database *store.Store, before map[string]string, tables []string) {
	t.Helper()
	var untouched []string
	// The reads end with the wait, so the last one can fail in its place and would leave the tables unnamed.
	t.Cleanup(func() {
		if len(untouched) > 0 {
			t.Logf("no statement reached %s", strings.Join(untouched, " "))
		}
	})
	testwait.Until(t, "the round of requests to reach each table that it names", func() (string, bool) {
		touched := rolloutDiffering(before, rolloutActivity(t, database))
		untouched = nil
		for _, table := range tables {
			if !slices.Contains(touched, table) {
				untouched = append(untouched, table)
			}
		}
		return "not reached: " + strings.Join(untouched, " "), len(untouched) == 0
	})
}
