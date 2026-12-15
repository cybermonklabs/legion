package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// clickhouseCodeStore is the job's store: the events tables over the writer's ClickHouse client.
type clickhouseCodeStore struct {
	clickhouse
}

// query and insert send a request to each replica in order until one answers, since a run has no
// later loop to send a failed one again. An insert a replica took before it failed is one row
// once sent again, as each table's key collapses a repeat.
func (s *clickhouseCodeStore) query(ctx context.Context, sql string) ([]byte, error) {
	var err error
	for range s.urls {
		var body []byte
		if body, err = s.clickhouse.query(ctx, sql); err == nil {
			return body, nil
		}
	}
	return nil, err
}

func (s *clickhouseCodeStore) insert(ctx context.Context, table string, body []byte) error {
	var err error
	for range s.urls {
		if err = s.clickhouse.insert(ctx, table, body); err == nil {
			return nil
		}
	}
	return err
}

// Each read ends in this, so 64-bit integers arrive as JSON numbers, not quoted strings.
const jsonRows = " SETTINGS output_format_json_quote_64bit_integers = 0 FORMAT JSONEachRow"

func (s *clickhouseCodeStore) listedRepositories(ctx context.Context) ([]listedRepository, error) {
	return queryRows[listedRepository](ctx, s, `SELECT project, repository, former_names, toUnixTimestamp64Milli(start_at) AS start_ms
FROM events.code_repositories FINAL
WHERE version = (SELECT max(version) FROM events.code_repositories)`+jsonRows)
}

func (s *clickhouseCodeStore) keptTip(ctx context.Context, repository string) (keptTip, error) {
	rows, err := queryRows[keptTip](ctx, s, `SELECT tip, toUnixTimestamp64Milli(read_at) AS read_ms FROM events.code_tips
WHERE repository = `+quoteString(repository)+` ORDER BY read_at DESC, tip DESC LIMIT 1`+jsonRows)
	if err != nil || len(rows) == 0 {
		return keptTip{}, err
	}
	return rows[0], nil
}

// storedPulls reads only the rows with an empty project, the job's own: the table's older rows
// name a project and no merge commit.
func (s *clickhouseCodeStore) storedPulls(ctx context.Context, repository string) ([]storedPull, error) {
	return queryRows[storedPull](ctx, s, `SELECT pull_request, merge_commit, toUnixTimestamp64Milli(merged_at) AS merged_ms,
    head_branch, login, issue_keys, trailer_keys, gone
FROM events.code_lines
WHERE project = '' AND repository = `+quoteString(repository)+`
ORDER BY pull_request, counted_at DESC
LIMIT 1 BY pull_request`+jsonRows)
}

// Both bus reads parse the payload of a pull request's messages alone: the listener puts each on a
// subject with a .pr. part, so the subject filter keeps the JSON reads off every other message.
func (s *clickhouseCodeStore) githubCoverage(ctx context.Context, names []string) (githubCoverage, error) {
	rows, err := queryRows[githubCoverage](ctx, s, `SELECT count() AS messages, toUnixTimestamp64Milli(min(published_at)) AS oldest_ms,
    (SELECT toUnixTimestamp64Milli(max(found_at)) FROM events.gaps) AS gap_ms
FROM events.bus
WHERE startsWith(subject, 'notifications.github.') AND position(subject, '.pr.') > 0
    AND lower(JSONExtractString(JSONExtractString(raw, 'payload'), 'repo')) IN (`+quotedList(names)+`)`+jsonRows)
	if err != nil || len(rows) == 0 {
		return githubCoverage{}, err
	}
	return rows[0], nil
}

// mergedPulls needs no FINAL: a message stored twice is two equal rows, and LIMIT 1 BY keeps one.
func (s *clickhouseCodeStore) mergedPulls(ctx context.Context, names []string) ([]busPull, error) {
	return queryRows[busPull](ctx, s, `SELECT number, merge_commit_sha, head_ref, author, title, body, body_truncated
FROM (
    SELECT published_at,
        JSONExtractString(raw, 'payload') AS payload,
        JSONExtractString(payload, 'kind') AS kind,
        JSONExtractString(payload, 'merged') AS merged,
        lower(JSONExtractString(payload, 'repo')) AS repo,
        JSONExtractString(payload, 'number') AS number,
        JSONExtractString(payload, 'merge_commit_sha') AS merge_commit_sha,
        JSONExtractString(payload, 'head_ref') AS head_ref,
        JSONExtractString(payload, 'author') AS author,
        JSONExtractString(payload, 'title') AS title,
        JSONExtractString(payload, 'body') AS body,
        JSONExtractString(payload, 'body_truncated') AS body_truncated
    FROM events.bus
    WHERE startsWith(subject, 'notifications.github.') AND position(subject, '.pr.') > 0
)
WHERE kind = 'pr' AND merged = 'true' AND repo IN (`+quotedList(names)+`)
ORDER BY published_at DESC
LIMIT 1 BY number`+jsonRows)
}

// commitPulls reads the repository's rows whole, not those of a run's commits: an IN list of every
// commit a run reads can pass the server's query size.
func (s *clickhouseCodeStore) commitPulls(ctx context.Context, repository string) ([]commitPullRow, error) {
	return queryRows[commitPullRow](ctx, s, `SELECT commit, pull_request, head_branch, login, issue_keys, trailer_keys
FROM events.code_commit_pulls
WHERE repository = `+quoteString(repository)+`
ORDER BY commit, read_at DESC
LIMIT 1 BY commit`+jsonRows)
}

func queryRows[T any](ctx context.Context, s *clickhouseCodeStore, sql string) ([]T, error) {
	body, err := s.query(ctx, sql)
	if err != nil {
		return nil, err
	}
	var rows []T
	decoder := json.NewDecoder(bytes.NewReader(body))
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

func quoteString(value string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
}

func quotedList(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = quoteString(value)
	}
	return strings.Join(quoted, ", ")
}
