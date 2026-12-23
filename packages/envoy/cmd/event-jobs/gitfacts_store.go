package main

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// clickhouseGitStore sends every statement of a run to one replica, the first address the store
// URL's host resolves to, as code survival's store does, so each of the run's reads sees what the
// run wrote before it.
type clickhouseGitStore struct {
	client *telemetry.Client
	// mergeQuorum is the insert_quorum of each insert into events.git_merges: every replica Keeper
	// registers for the table, live or not, as readMergeQuorum read it at the start of the run. 0
	// until then.
	mergeQuorum int
}

func newClickhouseGitStore(ctx context.Context, endpoint string, login telemetry.Login) (*clickhouseGitStore, error) {
	pinned, err := newClickhouseCodeStore(ctx, endpoint, login)
	if err != nil {
		return nil, err
	}
	return &clickhouseGitStore{client: pinned.client}, nil
}

// unknownTable is ClickHouse's exception code for a table or view the server does not have, and
// unknownFunction its code for a parameterized view it does not have: a call such as
// events.git_pull_roots(...) names an unknown table function there.
const (
	unknownTable    = 60
	unknownFunction = 46
)

// mergeReplicas reads, on one server, every replica of events.git_merges Keeper registers: a
// replica that is down counts, so a quorum insert fails while it is.
const mergeReplicas = `SELECT length(mapKeys(replica_is_active)) AS replicas FROM system.replicas
WHERE database = 'events' AND table = 'git_merges'` + jsonRows

func (s *clickhouseGitStore) readMergeQuorum(ctx context.Context) error {
	rows, err := rowsOf[struct {
		Replicas int `json:"replicas"`
	}](ctx, s.client, mergeReplicas)
	if err != nil {
		return err
	}
	if len(rows) != 1 || rows[0].Replicas < 1 {
		return fmt.Errorf("system.replicas answers %d rows of events.git_merges, want one that names its replicas", len(rows))
	}
	s.mergeQuorum = rows[0].Replicas
	return nil
}

// insert sends one insert. One into events.git_merges goes with insert_quorum of every replica,
// one at a time, so it answers success only once every replica holds the part, and the run's
// git_pr_runs rows, sent after it, never reach a replica before its merge rows.
func (s *clickhouseGitStore) insert(ctx context.Context, table string, body []byte) error {
	settings := "deduplicate_insert = 'disable'"
	if table == "git_merges" {
		if s.mergeQuorum < 1 {
			return fmt.Errorf("insert into events.git_merges before the run read its replicas")
		}
		settings += fmt.Sprintf(", insert_quorum = %d, insert_quorum_parallel = 0", s.mergeQuorum)
	}
	if err := s.client.Exec(ctx, "INSERT INTO events."+table+" SETTINGS "+settings+" FORMAT JSONEachRow\n"+string(body)); err != nil {
		return fmt.Errorf("insert into events.%s: %w", table, err)
	}
	return nil
}

func (s *clickhouseGitStore) columns(ctx context.Context, tables []string) (map[string][]string, error) {
	return (&clickhouseCodeStore{client: s.client}).columns(ctx, tables)
}

func (s *clickhouseGitStore) listedRepositories(ctx context.Context) ([]listedRepository, error) {
	return (&clickhouseCodeStore{client: s.client}).listedRepositories(ctx)
}

func (s *clickhouseGitStore) reviewApps(ctx context.Context) ([]reviewApp, error) {
	return rowsOf[reviewApp](ctx, s.client, `SELECT repo, login FROM events.review_app_list
WHERE kind = 'legion-reviewer'`+jsonRows)
}

func (s *clickhouseGitStore) lastRun(ctx context.Context, repository string) (lastGitRun, error) {
	rows, err := rowsOf[lastGitRun](ctx, s.client, `SELECT tip, toUnixTimestamp64Milli(run_at) AS run_ms,
    toUnixTimestamp64Milli(backfill_from) AS backfill_ms
FROM events.git_runs FINAL
WHERE repo = `+quote(repository)+` AND ok = 1
ORDER BY run_at DESC LIMIT 1`+jsonRows)
	if err != nil || len(rows) == 0 {
		return lastGitRun{}, err
	}
	return rows[0], nil
}

// pullItems takes each pull request's newest pr item by received_at: its state and merged then are
// the pull request's. written_ms is the newest store write of any of its pr items, which runList
// compares with the pull request's last run.
func (s *clickhouseGitStore) pullItems(ctx context.Context, repository string) ([]pullItem, error) {
	return rowsOf[pullItem](ctx, s.client, `SELECT number, argMax(state, received_at) AS state, argMax(merged, received_at) AS merged,
    toUnixTimestamp64Milli(max(written_at)) AS written_ms
FROM events.github_pull_items
WHERE repository = `+quote(repository)+` AND kind = 'pr'
GROUP BY number`+jsonRows)
}

// reviewItems keeps one item of each review and action: a delivery stored twice is two equal rows.
func (s *clickhouseGitStore) reviewItems(ctx context.Context, repository string) ([]reviewItem, error) {
	return rowsOf[reviewItem](ctx, s.client, `SELECT number, review_id, action, review_state, commit_id, author,
    toUnixTimestamp64Milli(ifNull(submitted_at, received_at)) AS submitted_ms
FROM events.github_pull_items
WHERE repository = `+quote(repository)+` AND kind = 'review' AND review_id > 0
ORDER BY received_at DESC
LIMIT 1 BY review_id, action`+jsonRows)
}

func (s *clickhouseGitStore) firstItem(ctx context.Context, repository string) (int64, error) {
	rows, err := rowsOf[struct {
		Items uint64 `json:"items"`
		First int64  `json:"first_ms"`
	}](ctx, s.client, `SELECT count() AS items, toUnixTimestamp64Milli(min(received_at)) AS first_ms
FROM events.github_pull_items
WHERE repository = `+quote(repository)+jsonRows)
	if err != nil || len(rows) == 0 || rows[0].Items == 0 {
		return 0, err
	}
	return rows[0].First, nil
}

// prRuns reads with FINAL: run_at is events.git_pr_runs' version, so each pull request's row is
// its newest.
func (s *clickhouseGitStore) prRuns(ctx context.Context, repository string) ([]prRun, error) {
	return rowsOf[prRun](ctx, s.client, `SELECT pr, toUnixTimestamp64Milli(run_at) AS run_ms, head_sha, state
FROM events.git_pr_runs FINAL
WHERE repo = `+quote(repository)+jsonRows)
}

func (s *clickhouseGitStore) conflictStates(ctx context.Context, repository string) ([]conflictState, error) {
	return rowsOf[conflictState](ctx, s.client, `SELECT pr, argMax(conflicted, run_at) AS conflicted
FROM events.git_conflicts FINAL
WHERE repo = `+quote(repository)+`
GROUP BY pr`+jsonRows)
}

func (s *clickhouseGitStore) storedMerges(ctx context.Context, repository string) ([]storedMerge, error) {
	return rowsOf[storedMerge](ctx, s.client, `SELECT sha, conflicted, conflict_files
FROM events.git_merges FINAL
WHERE repo = `+quote(repository)+`
LIMIT 1 BY sha`+jsonRows)
}

func (s *clickhouseGitStore) returnFixReviews(ctx context.Context, repository string) ([]storedReturnFix, error) {
	return rowsOf[storedReturnFix](ctx, s.client, `SELECT pr, review_id, reviewer, toUnixTimestamp64Milli(reviewed_at) AS reviewed_ms, review_sha
FROM events.git_return_fixes FINAL
WHERE repo = `+quote(repository)+jsonRows)
}

func (s *clickhouseGitStore) approvals(ctx context.Context, repository string) ([]storedApproval, error) {
	return rowsOf[storedApproval](ctx, s.client, `SELECT pr, review_id, reviewer, toUnixTimestamp64Milli(approved_at) AS approved_ms, approved_head, dismissed
FROM events.git_approvals FINAL
WHERE repo = `+quote(repository)+jsonRows)
}

// pullRoots reads the parameterized view events.git_pull_roots for project's issues. A store
// whose view is not there yet answers unknownFunction, and one whose tree walk is not there yet
// unknownTable; the run then writes no pair rows.
func (s *clickhouseGitStore) pullRoots(ctx context.Context, project, at string) ([]pullRoot, bool, error) {
	rows, err := rowsOf[pullRoot](ctx, s.client, `SELECT repository, number, root
FROM events.git_pull_roots(issues = `+quote(project+"-%")+`, at = `+quote(at)+`)`+jsonRows)
	if telemetry.IsCode(err, unknownTable) || telemetry.IsCode(err, unknownFunction) {
		return nil, false, nil
	}
	return rows, err == nil, err
}
