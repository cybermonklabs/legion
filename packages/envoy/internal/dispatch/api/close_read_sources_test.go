package api

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const everyColumn = "*"

const closeReadSourcesLimits = "this test names a view or a function and not the tables behind it, and it sees no branch of the read that no row of closingReads reaches"

type closeReadSource struct{ name, columns, seen string }

func closeReadSources() []closeReadSource {
	const (
		outcomes    = "closeCIRead.outcomes, which selects each named job's outcome again"
		attesters   = "closeCheckInputs.attesters, which judges each result of an absent job again"
		issueRepo   = "closeCheckInputs.basis.repo, and approved where an ancestor decides it"
		heads       = "closeCheckInputs.basis.heads, and closeCheckRead.landings for a pull request of no issue"
		storedWords = "nothing has to: the words of a stored version never change, and closeCheckInputs names the version"
		asksAgain   = "nothing has to: it decides whether GitHub is asked again, and no check passes on a missing answer"
		notCompared = "nothing, as before the close kept its read: it decides a job only until Dispatch's own CI record serves, and a close that searches is open to a change for longer"
	)
	return []closeReadSource{
		{"artifacts", "created_at created_by id is_primary issue_key kind name project_key ref_key role session_id slug", "closeCheckInputs.artifact, which finds the Verification document again"},
		{"artifact_retirements", "artifact_id", "closeCheckInputs.artifact, which finds the Verification document again"},
		{"artifact_deletions", everyColumn, "nothing has to: the checks of a deleted document count as before"},
		{"artifact_reviews", everyColumn, "closeCheckInputs.approved"},
		{"artifact_versions", "artifact_id id number", "closeCheckInputs.version"},
		{"artifact_versions", "markdown", storedWords},
		{"artifact_version_forms", everyColumn, storedWords},
		{"artifact_version_text()", "", storedWords},
		{"document_block_texts", everyColumn, storedWords},
		{"document_indexed_versions", everyColumn, storedWords},
		{"doc_updates", everyColumn, "closeCheckInputs.update, by its row version"},
		{"document_blocks", "artifact_id block_id changed_version text_sha256 type", "closeCheckInputs.blocks"},
		{"check_results", everyColumn, "closeCheckInputs.results, by its row version"},
		{"check_result_retractions", everyColumn, "closeCheckInputs.retractions: a retraction is only ever added"},
		{"issues", "key parent_key project_key repo", issueRepo},
		{"issues", "closed_at status", "writeIssueInTry, which reads them under its lock"},
		{"projects", "default_repo key", issueRepo},
		{"projects", "gated_steps", "closeCheckInputs.approved"},
		{"issue_external_links", "issue_key url", heads},
		{"pull_request_heads", "attribution_rule base_ref head_ref head_sha issue_key merge_commit_sha merged_at number read_via repo state", heads},
		{"pull_request_heads", "attribution_complete checked_at ci_read_whole_sha closed_at event_at opened_at", asksAgain},
		{"pull_request_head_in_repo()", "", heads},
		{"pull_request_former_heads", everyColumn, "closeCheckInputs.basis.heads: a push that leaves a former head gives its pull request another"},
		{"check_states_repo_spellings()", "", "closeCheckInputs.basis.heads"},
		{"branch_commits", "branch checked_at on_branch repo sha", "closeCheckRead.commits"},
		{"commit_holds", "commit_sha holds merge_sha repo", "nothing has to: whether one commit holds another never changes"},
		{"commit_pull_reads", "answered not_before repo sha", asksAgain},
		{"github_rate_limits", everyColumn, asksAgain},
		{"deploys", everyColumn, "closeCheckRead.deploys: a deploy is only ever added"},
		{"workflow_nodes", everyColumn, attesters},
		{"workflow_tuples", everyColumn, attesters},
		{"events", "created_at issue_key payload seq type", attesters},
		{"merge_window_repositories", "repo", outcomes},
		{"pull_request_window_checks", "head_sha number repo settlement", outcomes},
		{"ci_check_map_heads", everyColumn, outcomes},
		{"ci_check_maps", everyColumn, outcomes},
		{"ci_check_runs", everyColumn, outcomes},
		{"ci_check_suites", everyColumn, outcomes},
		{"ci_commit_statuses", everyColumn, outcomes},
		{"ci_lane_controls", everyColumn, outcomes},
		{"ci_lane_covers", everyColumn, outcomes},
		{"ci_lane_head_holds", everyColumn, outcomes},
		{"ci_lane_serving", everyColumn, outcomes},
		{"ci_receipt_uncovered", everyColumn, outcomes},
		{"ci_repair_needs", everyColumn, outcomes},
		{"ci_suite_current()", "", outcomes},
		{"ci_suite_short()", "", outcomes},
		{"ci_workflow_jobs", everyColumn, outcomes},
		{"ci_workflow_runs", everyColumn, outcomes},
		{"GitHub /repos/{repo}", "", "closeCheckRead.defaults"},
		{"GitHub /repos/{repo}/compare/main...{commit}", "", "closeCheckRead.commits, from the answer stored in branch_commits"},
		{"GitHub /repos/{repo}/compare/{commit}...{commit}", "", "nothing has to: whether one commit holds another never changes"},
		{"GitHub /repos/{repo}/commits/{commit}/check-runs", "", notCompared},
		{"the listener's CI bucket", "", notCompared},
		{"GitHub /repos/{repo}/installation", "", "nothing has to: it is the credential of the other requests"},
		{"GitHub /app/installations/77/access_tokens", "", "nothing has to: it is the credential of the other requests"},
	}
}

func closingReads() []closingChange {
	return append(closingChanges(),
		closingChange{change: "a pass of an absent job with no plan", prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingJobCheck)
			c.passesAbsentJob(t, "reviewer")
			return nil
		}},
		closingChange{change: "an open pull request at the merged head", prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingJobCheck)
			c.passesAbsentJob(t, "reviewer")
			writePullRequestHeads(t, c.database, pullRequestHead{repo: closeCheckRepo, number: 13, state: "open", issue: c.key})
			seedExec(t, c.database, "the head of the open pull request", `update pull_request_heads set head_sha = $3 where repo = $1 and number = $2`, closeCheckRepo, 13, c.head)
			return nil
		}},
	)
}

func TestTheComparisonOfACloseCoversEachSourceOfItsRead(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	read := map[string]map[string]string{}
	t.Run("read", func(t *testing.T) {
		for _, row := range closingReads() {
			t.Run(row.change, func(t *testing.T) {
				t.Parallel()
				for source, columns := range sourcesOfACloseRead(t, row) {
					mu.Lock()
					if read[source] == nil {
						read[source] = map[string]string{}
					}
					maps.Copy(read[source], columns)
					mu.Unlock()
				}
			})
		}
	})
	named := map[string]map[string]bool{}
	for _, source := range closeReadSources() {
		if source.seen == "" {
			t.Errorf("%s says neither what sees a change of it nor why nothing has to", source.name)
		}
		if named[source.name] == nil {
			named[source.name] = map[string]bool{}
		}
		for _, column := range strings.Fields(source.columns) {
			named[source.name][column] = true
		}
	}
	for source, columns := range read {
		var missed, statements []string
		for _, column := range slices.Sorted(maps.Keys(columns)) {
			if !named[source][column] && !named[source][everyColumn] {
				missed, statements = append(missed, column), append(statements, columns[column])
			}
		}
		if _, ok := named[source]; !ok || len(missed) != 0 {
			t.Errorf("the read of a close takes %s (%s), and nothing says what sees a change of it between two tries: compare it in confirmCloseCheckRead, or say in closeReadSources why it needs none (%s)\n%s",
				source, strings.Join(missed, " "), closeReadSourcesLimits, strings.Join(slices.Compact(statements), "\n"))
		}
	}
	for source, columns := range named {
		for column := range columns {
			if _, taken := read[source][column]; !taken && (column != everyColumn || read[source] == nil) {
				t.Errorf("closeReadSources names %s (%s), which no read of a close takes here: take it out, or add the row whose read takes it", source, column)
			}
		}
		if len(columns) == 0 && read[source] == nil {
			t.Errorf("closeReadSources names %s, which no read of a close takes here: take it out, or add the row whose read takes it", source)
		}
	}
}

func sourcesOfACloseRead(t *testing.T, row closingChange) map[string]map[string]string {
	t.Helper()
	probe := newRelationProbe()
	c := newClosingIssue(t, row.stagedCI, probe)
	row.prepare(t, c)
	before := len(c.requests.Requests())
	c.bucket.reads.Store(0)
	kept, err := c.served.readCloseChecks(context.WithValue(t.Context(), probedRead{}, asOfProbeRead{route: "a close"}), c.key, nil, false)
	if err != nil || kept == nil || kept.refusal != nil {
		t.Fatalf("the read of the close ended with %v and %+v, want checks that all pass", err, kept)
	}
	sources := map[string]map[string]string{}
	for _, request := range c.requests.Requests()[before:] {
		sources["GitHub "+gitHubSource(request.Path)] = map[string]string{}
	}
	if c.bucket.reads.Load() != 0 {
		sources["the listener's CI bucket"] = map[string]string{}
	}
	seen := map[string]bool{}
	for _, statement := range probe.recorded() {
		if !planned(statement.sql) || seen[statement.sql] {
			continue
		}
		seen[statement.sql] = true
		for _, taken := range takenByStatement(t, c.database, statement.sql) {
			if sources[taken.source] == nil {
				sources[taken.source] = map[string]string{}
			}
			if taken.column != "" {
				sources[taken.source][taken.column] = strings.Join(strings.Fields(statement.sql), " ")
			}
		}
	}
	return sources
}

var gitHubNames = strings.NewReplacer(closeCheckRepo, "{repo}")

var gitHubCommit = regexp.MustCompile(`[0-9a-f]{40}`)

func gitHubSource(path string) string {
	return gitHubCommit.ReplaceAllString(gitHubNames.Replace(path), "{commit}")
}

type takenSource struct{ source, column string }

func takenByStatement(t *testing.T, database *store.Store, sql string) []takenSource {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	prepared, err := tx.Prepare(ctx, "", sql)
	if err != nil {
		t.Fatalf("prepare %s: %v", sql, err)
	}
	var parameters string
	if err := tx.QueryRow(ctx, `select coalesce(string_agg(format_type(given.type, null), ', ' order by given.place), '')
		from unnest($1::oid[]) with ordinality as given (type, place)`, prepared.ParamOIDs).Scan(&parameters); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "create function pg_temp.close_read("+parameters+") returns void language sql begin atomic\n"+sql+"\n;\nend"); err != nil {
		t.Fatalf("make a function of %s: %v", sql, err)
	}
	rows, err := tx.Query(ctx, `
		select distinct case taken.refclassid when 'pg_proc'::regclass then taken.refobjid::regproc::text || '()' else taken.refobjid::regclass::text end,
		       coalesce(held.attname::text, '')
		  from pg_depend taken
		  left join pg_attribute held on taken.refclassid = 'pg_class'::regclass and held.attrelid = taken.refobjid
		       and held.attnum = taken.refobjsubid and taken.refobjsubid <> 0
		 where taken.classid = 'pg_proc'::regclass and taken.objid = to_regproc('pg_temp.close_read')
		   and taken.refclassid in ('pg_class'::regclass, 'pg_proc'::regclass)`)
	if err != nil {
		t.Fatal(err)
	}
	taken, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (takenSource, error) {
		var source takenSource
		return source, row.Scan(&source.source, &source.column)
	})
	if err != nil {
		t.Fatal(err)
	}
	return taken
}
