package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventstoreaccess"
)

type clickhouseCodeStore struct {
	client   *eventstoreaccess.Client
	replicas []replicaClient
	quorum   int
}

type replicaClient struct {
	address string
	client  *eventstoreaccess.Client
}

var runTables = []string{"code_removals", "code_line_versions", "code_tips"}

func newClickhouseCodeStore(ctx context.Context, endpoint string, login eventstoreaccess.Login) (*clickhouseCodeStore, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("EVENT_JOBS_CLICKHOUSE_URL names no host: %q", endpoint)
	}
	addresses, err := replicaAddresses(ctx, parsed.Hostname())
	if err != nil {
		return nil, err
	}
	store := &clickhouseCodeStore{}
	for _, address := range addresses {
		store.replicas = append(store.replicas, replicaClient{address: address, client: eventstoreaccess.NewClientAt(endpoint, login, address)})
	}
	store.client = store.replicas[0].client
	return store, nil
}

func replicaAddresses(ctx context.Context, host string) ([]string, error) {
	if address, err := netip.ParseAddr(host); err == nil {
		return []string{address.String()}, nil
	}
	found, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolve the store's host %s: %w", host, err)
	}
	var v4, v6 []string
	for _, address := range found {
		if address = address.Unmap(); address.Is4() {
			v4 = append(v4, address.String())
		} else {
			v6 = append(v6, address.String())
		}
	}
	addresses := v4
	if len(addresses) == 0 {
		addresses = v6
	}
	if len(addresses) == 0 {
		return nil, fmt.Errorf("the store's host %s resolves to no address", host)
	}
	slices.Sort(addresses)
	return slices.Compact(addresses), nil
}

func (s *clickhouseCodeStore) settle(ctx context.Context) error {
	quorum, err := s.coverReplicas(ctx)
	if err != nil {
		return err
	}
	for _, replica := range s.replicas {
		if err := endEarlierStatements(ctx, replica); err != nil {
			return err
		}
	}
	for _, table := range runTables {
		if err := s.client.Exec(ctx, "SYSTEM SYNC REPLICA events."+table); err != nil {
			return fmt.Errorf("sync the replica's events.%s: %w", table, err)
		}
	}
	s.quorum = quorum
	return nil
}

const replicaNames = `SELECT replica_name, mapKeys(replica_is_active) AS registered FROM system.replicas
WHERE database = 'events' AND table = 'code_tips'` + jsonRows

func (s *clickhouseCodeStore) coverReplicas(ctx context.Context) (int, error) {
	var registered []string
	at := map[string]string{}
	for i, replica := range s.replicas {
		rows, err := rowsOf[struct {
			Name       string   `json:"replica_name"`
			Registered []string `json:"registered"`
		}](ctx, replica.client, replicaNames)
		if err != nil {
			return 0, fmt.Errorf("read which replica of events.code_tips answers at %s: %w", replica.address, err)
		}
		if len(rows) != 1 || rows[0].Name == "" {
			return 0, fmt.Errorf("system.replicas at %s answers %d rows of events.code_tips, want its own replica's", replica.address, len(rows))
		}
		name := rows[0].Name
		if other, seen := at[name]; seen {
			return 0, fmt.Errorf("replica %s of events.code_tips answers at both %s and %s", name, other, replica.address)
		}
		at[name] = replica.address
		if i == 0 {
			registered = slices.Sorted(slices.Values(rows[0].Registered))
		}
	}
	reached := slices.Sorted(maps.Keys(at))
	if !slices.Equal(reached, registered) {
		var gaps []string
		if unreached := slices.DeleteFunc(slices.Clone(registered), func(name string) bool { return at[name] != "" }); len(unreached) > 0 {
			gaps = append(gaps, fmt.Sprintf("no address reaches %v", unreached))
		}
		if unregistered := slices.DeleteFunc(slices.Clone(reached), func(name string) bool { return slices.Contains(registered, name) }); len(unregistered) > 0 {
			gaps = append(gaps, fmt.Sprintf("Keeper registers no %v", unregistered))
		}
		return 0, fmt.Errorf("the store's host resolves to the replicas %v of events.code_tips, and Keeper registers %v: %s",
			reached, registered, strings.Join(gaps, "; "))
	}
	return len(registered), nil
}

const (
	readsAfterKill = 20
	pauseAfterKill = 50 * time.Millisecond
)

const runningStatements = `SELECT query_id FROM system.processes WHERE user = currentUser() AND query_id != queryID()` + jsonRows

func endEarlierStatements(ctx context.Context, replica replicaClient) error {
	running := func() ([]string, error) {
		rows, err := rowsOf[struct {
			QueryID string `json:"query_id"`
		}](ctx, replica.client, runningStatements)
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.QueryID)
		}
		return ids, err
	}
	ids, err := running()
	if err != nil {
		return fmt.Errorf("read the job's statements running on %s: %w", replica.address, err)
	}
	if len(ids) == 0 {
		return nil
	}
	if err := replica.client.Exec(ctx, "KILL QUERY WHERE user = currentUser() AND query_id IN ("+quotedList(ids)+") SYNC"); err != nil {
		return fmt.Errorf("kill the job's statements %v running on %s: %w", ids, replica.address, err)
	}
	for range readsAfterKill {
		if ids, err = running(); err != nil {
			return fmt.Errorf("read the job's statements running on %s after the kill: %w", replica.address, err)
		}
		if len(ids) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pauseAfterKill):
		}
	}
	return fmt.Errorf("the job's statements %v still run on %s after the kill", ids, replica.address)
}

func (s *clickhouseCodeStore) newestStamp(ctx context.Context, repository string) (int64, error) {
	rows, err := queryRows[struct {
		Newest int64 `json:"newest_ms"`
	}](ctx, s, `SELECT toUnixTimestamp64Milli(greatest(lines_at, removals_at, tips_at)) AS newest_ms FROM events.code_run_stamps
WHERE repository = `+quote(repository)+jsonRows)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return rows[0].Newest, nil
}

func (s *clickhouseCodeStore) insert(ctx context.Context, table string, body []byte) error {
	settings := "deduplicate_insert = 'disable'"
	if slices.Contains(runTables, table) {
		if s.quorum < 1 {
			return fmt.Errorf("insert into events.%s before the store was settled", table)
		}
		settings += fmt.Sprintf(", insert_quorum = %d, insert_quorum_parallel = 0", s.quorum)
	}
	if err := s.client.Exec(ctx, "INSERT INTO events."+table+" SETTINGS "+settings+" FORMAT JSONEachRow\n"+string(body)); err != nil {
		return fmt.Errorf("insert into events.%s: %w", table, err)
	}
	return nil
}

const jsonRows = " FORMAT JSONEachRow"

const committedRows = " SETTINGS select_sequential_consistency = 1" + jsonRows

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
	rows, err := queryRows[keptTip](ctx, s, `SELECT tip, toUnixTimestamp64Milli(start_at) AS start_ms FROM events.code_tips
WHERE repository = `+quote(repository)+` ORDER BY read_at DESC, tip DESC LIMIT 1`+committedRows)
	if err != nil || len(rows) == 0 {
		return keptTip{}, err
	}
	return rows[0], nil
}

func (s *clickhouseCodeStore) storedPulls(ctx context.Context, repository string) ([]storedPull, error) {
	return queryRows[storedPull](ctx, s, `SELECT pull_request, merge_commit, toUnixTimestamp64Milli(merged_at) AS merged_ms,
    head_branch, login, issue_keys, trailer_keys, gone
FROM events.code_line_versions
WHERE repository = `+quote(repository)+`
    AND counted_at IN (SELECT read_at FROM events.code_tips WHERE repository = `+quote(repository)+`)
ORDER BY pull_request, counted_at DESC
LIMIT 1 BY pull_request`+committedRows)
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

func (s *clickhouseCodeStore) mergedPulls(ctx context.Context, names []string) ([]pullMessage, error) {
	return queryRows[pullMessage](ctx, s, `SELECT number, merge_commit_sha, head_ref, author, title, body, toBool(body_truncated) AS body_truncated
FROM events.github_pull_messages
WHERE merged AND repository IN (`+quotedList(names)+`)
ORDER BY received_at DESC
LIMIT 1 BY number`+jsonRows)
}

func (s *clickhouseCodeStore) commitPulls(ctx context.Context, repository string) ([]commitPullRow, error) {
	return queryRows[commitPullRow](ctx, s, `SELECT commit, pull_request, head_branch, login, issue_keys, trailer_keys
FROM events.code_commit_pulls
WHERE repository = `+quote(repository)+`
ORDER BY commit, read_at DESC
LIMIT 1 BY commit`+jsonRows)
}

func queryRows[T any](ctx context.Context, s *clickhouseCodeStore, sql string) ([]T, error) {
	return rowsOf[T](ctx, s.client, sql)
}

func rowsOf[T any](ctx context.Context, client *eventstoreaccess.Client, sql string) ([]T, error) {
	body, err := client.Query(ctx, sql)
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
