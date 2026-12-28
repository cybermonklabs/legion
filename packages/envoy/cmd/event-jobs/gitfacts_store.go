package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

type clickhouseGitStore struct {
	client      *telemetry.Client
	mergeQuorum int
}

func newClickhouseGitStore(ctx context.Context, endpoint string, login telemetry.Login) (*clickhouseGitStore, error) {
	pinned, err := newClickhouseCodeStore(ctx, endpoint, login)
	if err != nil {
		return nil, err
	}
	return &clickhouseGitStore{client: pinned.client}, nil
}

const (
	unknownTable    = 60
	unknownFunction = 46
)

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

func (s *clickhouseGitStore) insert(ctx context.Context, table string, body []byte) error {
	settings := "deduplicate_insert = 'disable'"
	if table == "git_merges" {
		if s.mergeQuorum < 1 {
			return fmt.Errorf("insert into events.git_merges before the run read its replicas")
		}
		settings += fmt.Sprintf(", insert_quorum = %d, insert_quorum_parallel = 0", s.mergeQuorum)
	}
	if table == "git_merge_proofs" {
		settings += ", input_format_json_ignore_unknown_keys_in_named_tuple = 0"
	}
	if err := s.client.Exec(ctx, "INSERT INTO events."+table+" SETTINGS "+settings+" FORMAT JSONEachRow\n"+string(body)); err != nil {
		return fmt.Errorf("insert into events.%s: %w", table, err)
	}
	return nil
}

func (s *clickhouseGitStore) columns(ctx context.Context, tables []string) (map[string][]string, error) {
	return (&clickhouseCodeStore{client: s.client}).columns(ctx, tables)
}

func (s *clickhouseGitStore) checkProofFiles(ctx context.Context) error {
	rows, err := rowsOf[struct {
		Type string `json:"type"`
	}](ctx, s.client, `SELECT type FROM system.columns
WHERE database = 'events' AND table = 'git_merge_proofs' AND name = 'files'`+jsonRows)
	if err != nil {
		return fmt.Errorf("read the type of events.git_merge_proofs.files: %w", err)
	}
	if len(rows) != 1 || !proofFilesHaveDeclarationsAndReason(rows[0].Type) {
		return fmt.Errorf("events.git_merge_proofs.files must end with a declarations array followed by reason LowCardinality(String)")
	}
	return nil
}

func proofFilesHaveDeclarationsAndReason(columnType string) bool {
	fields, ok := strings.CutPrefix(columnType, "Array(Tuple(")
	if !ok {
		return false
	}
	fields, ok = strings.CutSuffix(fields, "))")
	if !ok {
		return false
	}
	const declarations = "declarations Array(Tuple("
	const reason = "reason LowCardinality(String)"
	depth, from, previous := 0, 0, ""
	for i, char := range fields {
		switch char {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				previous, from = strings.TrimSpace(fields[from:i]), i+1
			}
		}
	}
	return depth == 0 && strings.HasPrefix(previous, declarations) && strings.TrimSpace(fields[from:]) == reason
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

func (s *clickhouseGitStore) pullItems(ctx context.Context, repository string) ([]pullItem, error) {
	return rowsOf[pullItem](ctx, s.client, `SELECT number, argMax(state, received_at) AS state, argMax(merged, received_at) AS merged,
    toUnixTimestamp64Milli(max(received_at)) AS received_ms
FROM events.github_pull_items
WHERE repository = `+quote(repository)+` AND kind = 'pr'
GROUP BY number`+jsonRows)
}

func (s *clickhouseGitStore) repositoryID(ctx context.Context, repository string) (uint64, error) {
	rows, err := rowsOf[struct {
		ID uint64 `json:"id"`
	}](ctx, s.client, `SELECT argMax(repository_id, received_at) AS id
FROM events.github_pull_items
WHERE repository = `+quote(repository)+` AND repository_id > 0`+jsonRows)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return rows[0].ID, nil
}

func (s *clickhouseGitStore) mergedCloses(ctx context.Context, repository string) ([]mergedClose, error) {
	return rowsOf[mergedClose](ctx, s.client, `SELECT DISTINCT number, repository_id, merge_commit_sha,
    ifNull(toUnixTimestamp64Milli(merged_at), 0) AS merged_ms
FROM events.github_pull_items
WHERE repository = `+quote(repository)+` AND kind = 'pr' AND action = 'closed' AND merged`+jsonRows)
}

func (s *clickhouseGitStore) storedJoins(ctx context.Context, repository string) ([]storedJoin, error) {
	return rowsOf[storedJoin](ctx, s.client, `SELECT sha AS merge_commit_sha, pr_state, ifNull(pr, 0) AS number, ifNull(repository_id, 0) AS repository_id,
    ifNull(toUnixTimestamp64Milli(merged_at), 0) AS merged_ms
FROM events.git_merge_proofs FINAL
WHERE repo = `+quote(repository)+jsonRows)
}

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

func (s *clickhouseGitStore) prRuns(ctx context.Context, repository string) ([]prRun, error) {
	return rowsOf[prRun](ctx, s.client, `SELECT pr, toUnixTimestamp64Milli(state_at) AS state_ms, head_sha, state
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
