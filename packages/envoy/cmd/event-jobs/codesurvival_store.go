package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// clickhouseCodeStore uses the same HTTP client as the store's migrations.
type clickhouseCodeStore struct {
	client *telemetry.Client
}

func (s *clickhouseCodeStore) insert(ctx context.Context, table string, body []byte) error {
	err := s.client.Exec(ctx, "INSERT INTO events."+table+" SETTINGS deduplicate_insert = 'disable' FORMAT JSONEachRow\n"+string(body))
	if err != nil {
		return fmt.Errorf("insert into events.%s: %w", table, err)
	}
	return nil
}

const jsonRows = " FORMAT JSONEachRow"

// columns reads system.columns, which holds a table's or a view's columns only for a login that
// may use it, so a missing grant reads as a missing table, as the run would meet it.
func (s *clickhouseCodeStore) columns(ctx context.Context, tables []string) (map[string][]string, error) {
	rows, err := queryRows[struct {
		Table   string   `json:"table"`
		Columns []string `json:"columns"`
	}](ctx, s, `SELECT table, groupArray(name) AS columns FROM system.columns
WHERE database = 'events' AND table IN (`+quotedList(tables)+`)
GROUP BY table`+jsonRows)
	if err != nil {
		return nil, err
	}
	columns := make(map[string][]string, len(rows))
	for _, row := range rows {
		columns[row.Table] = row.Columns
	}
	return columns, nil
}

func (s *clickhouseCodeStore) listedRepositories(ctx context.Context) ([]listedRepository, error) {
	return queryRows[listedRepository](ctx, s, `SELECT project, repository, former_names, toUnixTimestamp64Milli(start_at) AS start_ms
FROM events.code_repository_list`+jsonRows)
}

func (s *clickhouseCodeStore) keptTip(ctx context.Context, repository string) (keptTip, error) {
	rows, err := queryRows[keptTip](ctx, s, `SELECT tip, toUnixTimestamp64Milli(start_at) AS start_ms, toUnixTimestamp64Milli(read_at) AS read_ms FROM events.code_tips
WHERE repository = `+quote(repository)+` ORDER BY read_at DESC, tip DESC LIMIT 1`+jsonRows)
	if err != nil || len(rows) == 0 {
		return keptTip{}, err
	}
	return rows[0], nil
}

func (s *clickhouseCodeStore) storedPulls(ctx context.Context, repository string) ([]storedPull, error) {
	return queryRows[storedPull](ctx, s, `SELECT pull_request, merge_commit, toUnixTimestamp64Milli(merged_at) AS merged_ms,
    toUnixTimestamp64Milli(counted_at) AS counted_ms, head_branch, login, issue_keys, trailer_keys, gone
FROM events.code_lines
WHERE repository = `+quote(repository)+`
ORDER BY pull_request, counted_at DESC
LIMIT 1 BY pull_request`+jsonRows)
}

func (s *clickhouseCodeStore) githubCoverage(ctx context.Context, names []string) (githubCoverage, error) {
	rows, err := queryRows[githubCoverage](ctx, s, `SELECT count() AS messages, toUnixTimestamp64Milli(min(received_at)) AS oldest_ms
FROM events.github_pull_messages
WHERE repository IN (`+quotedList(names)+`)`+jsonRows)
	if err != nil || len(rows) == 0 {
		return githubCoverage{}, err
	}
	return rows[0], nil
}

// mergedPulls needs no FINAL: a message stored twice is two equal rows, and LIMIT 1 BY keeps one.
func (s *clickhouseCodeStore) mergedPulls(ctx context.Context, names []string) ([]pullMessage, error) {
	return queryRows[pullMessage](ctx, s, `SELECT number, merge_commit_sha, head_ref, author, title, body, toBool(body_truncated) AS body_truncated
FROM events.github_pull_messages
WHERE merged AND repository IN (`+quotedList(names)+`)
ORDER BY received_at DESC
LIMIT 1 BY number`+jsonRows)
}

// commitPulls reads the repository's rows whole, not those of a run's commits: an IN list of every
// commit a run reads can pass the server's query size.
func (s *clickhouseCodeStore) commitPulls(ctx context.Context, repository string) ([]commitPullRow, error) {
	return queryRows[commitPullRow](ctx, s, `SELECT commit, pull_request, head_branch, login, issue_keys, trailer_keys
FROM events.code_commit_pulls
WHERE repository = `+quote(repository)+`
ORDER BY commit, read_at DESC
LIMIT 1 BY commit`+jsonRows)
}

func queryRows[T any](ctx context.Context, s *clickhouseCodeStore, sql string) ([]T, error) {
	body, err := s.client.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	var rows []T
	decoder := json.NewDecoder(strings.NewReader(body))
	for {
		var row T
		if err := decoder.Decode(&row); errors.Is(err, io.EOF) {
			return rows, nil
		} else if err != nil {
			return nil, fmt.Errorf("decode a row of %T: %w", row, err)
		}
		rows = append(rows, row)
	}
}

func quotedList(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = quote(value)
	}
	return strings.Join(quoted, ", ")
}

var clickhouseStringEscapes = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

func quote(value string) string {
	return "'" + clickhouseStringEscapes.Replace(value) + "'"
}
