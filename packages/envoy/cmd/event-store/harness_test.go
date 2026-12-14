//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// notificationStream creates the notification stream with persistent id id. In memory: a file
// stream deleted and created again at once under its name sometimes fails to create its store
// ("error creating store for stream"), as two recreation tests did in 2 of 180 runs under -race.
func notificationStream(t *testing.T, js nats.JetStreamContext, id string) {
	t.Helper()
	if _, err := js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: id}}); err != nil {
		t.Fatal(err)
	}
}

func publishAll(t *testing.T, js nats.JetStreamContext, subject string, payloads ...string) {
	t.Helper()
	for _, payload := range payloads {
		if _, err := js.Publish(subject, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
}

// settled reports whether the writer's durable has no message left to deliver or to be
// acknowledged.
func settled(js nats.JetStreamContext) bool {
	info, err := js.ConsumerInfo(streamName, "event-store")
	return err == nil && info.NumPending == 0 && info.NumAckPending == 0
}

// storedReader reads the stream's stored messages as the writer does, through a bus client of its
// own that the test closes when it ends.
func storedReader(t *testing.T, url string) func(context.Context, string, uint64) (bus.StoredMessage, error) {
	t.Helper()
	client, err := bus.Connect([]string{url}, bus.WithName("event-store-test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client.NextStoredMessage
}

// stepWriter builds a writer that a test drives one call at a time, over js and the fake replica
// server, with a stored-message reader of its own.
func stepWriter(t *testing.T, js nats.JetStreamContext, url string, server *httptest.Server) writer {
	t.Helper()
	return writer{js: js, stored: storedReader(t, url), clickhouse: clickhouse{urls: []string{server.URL}, client: server.Client()}}
}

// fakeTables holds the events tables as the writer's reads see them: bus rows by
// (stream, message_key), as a FINAL read collapses them, beside the count of rows inserted;
// gaps by their sorting key; and every checkpoint row, of which the newest wins.
type fakeTables struct {
	mu          sync.Mutex
	bus         map[fakeBusKey]fakeBusRow
	inserted    int
	tokens      map[string]bool
	gaps        map[fakeGap]bool
	checkpoints []fakeCheckpoint
}

type fakeBusKey struct{ stream, key string }

type fakeBusRow struct {
	Stream      string `json:"stream"`
	Seq         uint64 `json:"stream_seq"`
	Subject     string `json:"subject"`
	PublishedAt string `json:"published_at"`
	Raw         string `json:"raw"`
}

type fakeGap struct {
	Stream string `json:"stream"`
	First  uint64 `json:"first_seq"`
	Last   uint64 `json:"last_seq"`
	Reason string `json:"reason"`
}

type fakeCheckpoint struct {
	Stream     string `json:"stream"`
	Covered    uint64 `json:"covered_through"`
	LastSeen   uint64 `json:"last_seen"`
	LastSeenAt string `json:"last_seen_published_at"`
	At         string `json:"at"`
}

func newFakeTables() *fakeTables {
	return &fakeTables{bus: map[fakeBusKey]fakeBusRow{}, tokens: map[string]bool{}, gaps: map[fakeGap]bool{}}
}

// contractKey derives message_key as the plan's contract and the test schema do: the hex SHA-256
// of the subject, the stream timestamp in Unix nanoseconds and the raw bytes, joined by newlines.
func contractKey(t testing.TB, row fakeBusRow) string {
	published, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", row.PublishedAt, time.UTC)
	if err != nil {
		t.Errorf("published_at %q: %v", row.PublishedAt, err)
	}
	sum := sha256.Sum256([]byte(row.Subject + "\n" + strconv.FormatInt(published.UnixNano(), 10) + "\n" + row.Raw))
	return hex.EncodeToString(sum[:])
}

// copy returns the tables as a backup holds them.
func (f *fakeTables) copy() *fakeTables {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &fakeTables{bus: maps.Clone(f.bus), inserted: f.inserted, tokens: maps.Clone(f.tokens), gaps: maps.Clone(f.gaps), checkpoints: slices.Clone(f.checkpoints)}
}

// restore sets the tables back to backup, as DROP ... SYNC and RESTORE do: Keeper's block history,
// the deduplication tokens, goes with the dropped tables.
func (f *fakeTables) restore(backup *fakeTables) {
	f.restoreRows(backup, map[string]bool{})
}

// restoreKeepingBlockHistory sets the rows back to backup while Keeper keeps the token of every
// insert since, as a restore into tables whose replication path survives does.
func (f *fakeTables) restoreKeepingBlockHistory(backup *fakeTables) {
	f.mu.Lock()
	tokens := maps.Clone(f.tokens)
	f.mu.Unlock()
	f.restoreRows(backup, tokens)
}

func (f *fakeTables) restoreRows(backup *fakeTables, tokens map[string]bool) {
	saved := backup.copy()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bus, f.inserted, f.tokens, f.gaps, f.checkpoints = saved.bus, saved.inserted, tokens, saved.gaps, saved.checkpoints
}

// duplicate reports whether Keeper's block history drops this insert, and records it otherwise.
// ClickHouse 26.8 deduplicates every insert into a replicated table unless deduplicate_insert is
// disable, which supersedes insert_deduplicate; it knows an insert by its token, or by its bytes
// when it has none. The caller holds f.mu.
func (f *fakeTables) duplicate(req *http.Request, query string, body []byte) bool {
	if req.URL.Query().Get("deduplicate_insert") == "disable" {
		return false
	}
	block := req.URL.Query().Get("insert_deduplication_token")
	if block == "" {
		sum := sha256.Sum256(append([]byte(query+"\n"), body...))
		block = "content:" + hex.EncodeToString(sum[:])
	}
	if f.tokens[block] {
		return true
	}
	f.tokens[block] = true
	return false
}

// insertedRows counts every bus row inserted, before a FINAL read collapses them.
func (f *fakeTables) insertedRows() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inserted
}

// raws counts the stored rows of each payload, as a FINAL read sees them.
func (f *fakeTables) raws() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	counts := map[string]int{}
	for _, row := range f.bus {
		counts[row.Raw]++
	}
	return counts
}

func (f *fakeTables) subjects() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var subjects []string
	for _, row := range f.bus {
		subjects = append(subjects, row.Subject)
	}
	slices.Sort(subjects)
	return subjects
}

func (f *fakeTables) gapList() []fakeGap {
	f.mu.Lock()
	defer f.mu.Unlock()
	gaps := slices.Collect(maps.Keys(f.gaps))
	slices.SortFunc(gaps, func(a, b fakeGap) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	return gaps
}

func (f *fakeTables) checkpoint() fakeCheckpoint {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.newestCheckpoint()
}

func (f *fakeTables) newestCheckpoint() fakeCheckpoint {
	var newest fakeCheckpoint
	for _, row := range f.checkpoints {
		if row.At >= newest.At {
			newest = row
		}
	}
	return newest
}

// fakeReplica serves one replica's HTTP interface over tables. Two replicas that share tables are
// replicated; two that do not are a replica and a stale copy.
type fakeReplica struct {
	t         testing.TB
	tables    *fakeTables
	mu        sync.Mutex
	down      bool
	refuseBus bool
	reads     int
	// beforeBusInsert, when set, runs before the replica applies its nth bus insert, from 1.
	beforeBusInsert func(n int)
	busInserts      int
}

func (r *fakeReplica) set(down, refuseBus bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.down, r.refuseBus = down, refuseBus
}

func (r *fakeReplica) onBusInsert(hook func(n int)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.beforeBusInsert = hook
}

func (r *fakeReplica) checkpointReads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads
}

func (r *fakeReplica) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	down, refuseBus := r.down, r.refuseBus
	r.mu.Unlock()
	if down {
		http.Error(w, "replica down", http.StatusServiceUnavailable)
		return
	}
	query := req.URL.Query().Get("query")
	f := r.tables
	switch {
	case query == "" && bytes.Contains(body, []byte("events.writer_checkpoint")):
		r.mu.Lock()
		r.reads++
		r.mu.Unlock()
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.checkpoints) == 0 {
			return
		}
		row := f.newestCheckpoint()
		lastSeen, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", row.LastSeenAt, time.UTC)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		at, err := time.ParseInLocation("2006-01-02 15:04:05.999", row.At, time.UTC)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, "{\"stream\":%q,\"covered_through\":\"%d\",\"last_seen\":\"%d\",\"last_seen_ns\":\"%d\",\"at_ms\":\"%d\"}\n", row.Stream, row.Covered, row.LastSeen, lastSeen.UnixNano(), at.UnixMilli())
	case query == "INSERT INTO events.bus FORMAT JSONEachRow":
		if refuseBus {
			http.Error(w, "insert refused", http.StatusServiceUnavailable)
			return
		}
		r.mu.Lock()
		r.busInserts++
		n, hook := r.busInserts, r.beforeBusInsert
		r.mu.Unlock()
		if hook != nil {
			hook(n)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.duplicate(req, query, body) {
			return
		}
		scanner := bufio.NewScanner(bytes.NewReader(body))
		scanner.Buffer(nil, 1<<20)
		for scanner.Scan() {
			var row fakeBusRow
			if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f.bus[fakeBusKey{row.Stream, contractKey(r.t, row)}] = row
			f.inserted++
		}
	case query == "INSERT INTO events.gaps FORMAT JSONEachRow":
		var gap fakeGap
		if err := json.Unmarshal(body, &gap); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.duplicate(req, query, body) {
			return
		}
		f.gaps[gap] = true
	case query == "INSERT INTO events.writer_checkpoint FORMAT JSONEachRow":
		var row fakeCheckpoint
		if err := json.Unmarshal(body, &row); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if row.LastSeenAt == "" {
			row.LastSeenAt = "1970-01-01 00:00:00.000000000"
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.duplicate(req, query, body) {
			return
		}
		f.checkpoints = append(f.checkpoints, row)
	default:
		r.t.Errorf("unexpected request: query %q, body %q", query, body)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}
}

// serveReplica starts a fake replica over tables and stops it when the test ends.
func serveReplica(t *testing.T, tables *fakeTables) (*fakeReplica, *httptest.Server) {
	t.Helper()
	replica := &fakeReplica{t: t, tables: tables}
	server := httptest.NewServer(replica)
	t.Cleanup(server.Close)
	return replica, server
}

// startWriter runs the writer's command against natsURL and the replicas, in that order, and
// returns a stop that waits for it to end.
func startWriter(t *testing.T, natsURL string, replicas ...*httptest.Server) (stop func()) {
	t.Helper()
	urls := make([]string, len(replicas))
	for i, replica := range replicas {
		urls[i] = replica.URL
	}
	t.Setenv("NATS_URLS", natsURL)
	t.Setenv("CLICKHOUSE_URLS", strings.Join(urls, ","))
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-finished; err != nil {
				t.Errorf("writer: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func waitUntil(t *testing.T, what string, within time.Duration, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
