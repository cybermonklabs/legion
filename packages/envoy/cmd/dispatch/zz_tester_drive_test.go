package main

// The INFRA-7307 tester's own drive of c-check and c-role-holders against envoy-dispatch built from
// this checkout. Scratch: never committed. It reuses the package's rig to start the binary on a
// database of its own with a stub broker and to sign each daemon request; every request, every
// expectation and every read of the database and /metrics below is the tester's.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

const tEpochHeader = "Legion-Epoch"

// tStart starts envoy-dispatch as the rig does, with TESTER_CTL passed to the process when set, so a
// control build's gate opens in the served binary alone.
func tStart(t *testing.T, bucket *filestest.S3) *servedFence {
	t.Helper()
	served := newServedFence(t, storetest.Open(t))
	served.bucket = bucket
	env := served.settings(t)
	if bucket != nil {
		env["DISPATCH_FILE_STORE_BUCKET"] = servedFenceBucket
		for _, entry := range os.Environ() {
			if name, value, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "AWS_") {
				env[name] = value
			}
		}
	}
	if ctl := os.Getenv("TESTER_CTL"); ctl != "" {
		env["TESTER_CTL"] = ctl
		t.Logf("CONTROL BUILD: TESTER_CTL=%s", ctl)
	}
	tServe(t, served, dispatchOptions{SettleDelay: time.Hour, Env: env})
	t.Logf("TESTER BINARIES: %s", tBinaryDigests(t))
	t.Cleanup(func() {
		if t.Failed() || os.Getenv("TESTER_DUMP") != "" {
			out := served.process.Output.String()
			if len(out) > 20000 {
				out = out[len(out)-20000:]
			}
			t.Logf("Dispatch's output (tail):\n%s", out)
		}
	})
	return served
}

var (
	tDigestsOnce sync.Once
	tDigests     string
)

// tBinaryDigests names the sha256 of this test binary and of the envoy-dispatch binary the rig
// built and started (cmdtest.Build keeps one build per process, so this is the served one).
func tBinaryDigests(t *testing.T) string {
	t.Helper()
	digest := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			return path + " sha256 unreadable: " + err.Error()
		}
		sum := sha256.Sum256(data)
		return path + " sha256 " + hex.EncodeToString(sum[:])
	}
	tDigestsOnce.Do(func() {
		self, err := os.Executable()
		if err != nil {
			self = os.Args[0]
		}
		tDigests = "test binary " + digest(self) + "; envoy-dispatch " + digest(cmdtest.Build(t, "envoy-dispatch", serverTag))
	})
	return tDigests
}

// tMetrics is every series of envoy_dispatch_legion_fence_checks_total, by check/outcome.
func tMetrics(t *testing.T, s *servedFence) map[string]int64 {
	t.Helper()
	scrape := s.process.send(t, http.MethodGet, "/metrics", "", nil)
	if scrape.status != http.StatusOK {
		t.Fatalf("GET /metrics: %s", scrape)
	}
	out := map[string]int64{}
	for _, line := range strings.Split(string(scrape.body), "\n") {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, "envoy_dispatch_legion_fence_checks_total{")
		if !ok {
			continue
		}
		labels, value, ok := strings.Cut(rest, "} ")
		if !ok {
			t.Fatalf("unparsed metric line %q", line)
		}
		named := map[string]string{}
		for _, pair := range strings.Split(labels, ",") {
			k, v, _ := strings.Cut(pair, "=")
			named[k] = strings.Trim(v, `"`)
		}
		n, err := strconv.ParseFloat(strings.Fields(value)[0], 64)
		if err != nil {
			t.Fatalf("metric value %q: %v", line, err)
		}
		if _, hasCheck := named["check"]; !hasCheck || len(named) != 2 {
			t.Errorf("FAIL a fence checks series carries labels %v, want check and outcome alone", named)
		}
		out[named["check"]+"/"+named["outcome"]] = int64(n)
	}
	return out
}

func tDelta(before, after map[string]int64) map[string]int64 {
	d := map[string]int64{}
	for k, v := range after {
		if v-before[k] != 0 {
			d[k] = v - before[k]
		}
	}
	for k, v := range before {
		if _, ok := after[k]; !ok && v != 0 {
			d[k] = -v
		}
	}
	return d
}

func tSameDelta(got, want map[string]int64) bool {
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	for k, v := range got {
		if want[k] != v {
			return false
		}
	}
	return true
}

// tBackground is the tables a background pass of the process writes from what committed before a
// request (derived indexes, cursors, fills, the process registry), and the caller's bookkeeping:
// dpop_proofs, the spent proof of each request, and session_owners, the tie of a broker token's
// session to its person that the server records before the request does anything else, on a read
// as on a write (api/broker_token.go recordSessionToken). A change of one of them is printed, never
// judged; every other table of the database is judged.
func tBackground(table string) bool {
	switch table {
	case "dpop_proofs", "session_owners", "duty_holds", "server_processes", "embeddings", "embeddings_rate_limit", "search_items", "search_items_queue", "search_word_counts", "search_word_projects",
		// The timer loops record each served period of a leased duty (duty/exclusive.go, migration 0115).
		"duty_passes",
		// The search coverage pass folds the deltas that committed writes queued into the counts.
		"search_coverage_counts", "search_coverage_deltas",
		// The search text indexer and the event stream's horizon mark catch up on committed writes.
		"event_horizon",
		// The issue-facts pass's cursors over committed writes.
		"issue_facts_cursor",
		// The kept backlink counts' worker (refs/kept_counts_worker.go) drains backlink_pending and
		// backlink_marks into backlink_counts after the writes that queued them committed; a write
		// adds a mark or a pending row only through the triggers of the reference tables it
		// changes, which are judged.
		"backlink_pending", "backlink_marks", "backlink_counts", "backlink_count_epochs",
		// The block index's roll and the refs workers (docs/block_index_roll.go, docs/block_index.go,
		// refs/) derive these from documents, messages and references that committed; those
		// primary tables are judged.
		"block_index_event_cursors", "refs_grammar_owed", "embedding_window_states", "message_block_state",
		// A version that settles a person's edit opens or moves its notice window in the version's
		// own transaction (docs/edit_notices.go recordEditNotice), beside artifact_versions, which is
		// judged; the notice duty deletes the row once its quiet window ends (edit_notices.go:158).
		"document_edit_notices",
		// Main's hourly write counts of embeddings (migration 20261224022140): only the triggers on
		// embeddings append to it and only the maintenance sweep folds and deletes its rows
		// (store/embeddings_write_counts_triggers.go, embeddings_write_counts.go), so it moves under the
		// embedding queue's writes of embeddings, which is background, never under a request's own write.
		"embeddings_write_counts",
		"outbox_role_copy_expiries", "outbox_kept_expiry_cursor":
		return true
	}
	for _, prefix := range []string{"document_block", "document_search", "document_indexed", "text_tree", "search_text_versions"} {
		if strings.HasPrefix(table, prefix) {
			return true
		}
	}
	return false
}

type tSnapshot map[string][]string

// tSnap reads every row of every base table of the public schema, as text, sorted. A table the
// listing named that is gone by its read (42P01: the display trees' retention drops a partition
// in the background) is recorded as gone; every other error fails the test.
func tSnap(t *testing.T, db *store.Store) tSnapshot {
	t.Helper()
	ctx := context.Background()
	rows, err := db.Pool.Query(ctx, `select table_name from information_schema.tables where table_schema = 'public' and table_type = 'BASE TABLE' order by 1`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("list tables: %v", err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list tables: %v", err)
	}
	gone := func(err error) bool {
		var pgErr *pgconn.PgError
		return errors.As(err, &pgErr) && pgErr.Code == "42P01"
	}
	snap := tSnapshot{}
	for _, table := range tables {
		lines, err := func() ([]string, error) {
			r, err := db.Pool.Query(ctx, fmt.Sprintf(`select t::text from %s t`, pgx.Identifier{"public", table}.Sanitize()))
			if err != nil {
				return nil, err
			}
			defer r.Close()
			var lines []string
			for r.Next() {
				var line string
				if err := r.Scan(&line); err != nil {
					return nil, err
				}
				lines = append(lines, line)
			}
			r.Close()
			return lines, r.Err()
		}()
		if gone(err) {
			t.Logf("OBS %s was listed but is gone at its read: %v", table, err)
			snap[table] = []string{"<table gone>"}
			continue
		}
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		sort.Strings(lines)
		snap[table] = lines
	}
	return snap
}

func tShort(s string) string {
	if len(s) > 300 {
		return s[:300] + "..."
	}
	return s
}

// tDiff names each table whose rows differ, judged and background apart, with the rows added and
// removed of each judged one.
func tDiff(before, after tSnapshot) (judged []string, background []string, detail string) {
	var b strings.Builder
	names := make([]string, 0, len(after))
	for name := range after {
		names = append(names, name)
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if slices.Equal(before[name], after[name]) {
			continue
		}
		if tBackground(name) {
			background = append(background, name)
			continue
		}
		judged = append(judged, name)
		old := map[string]int{}
		for _, row := range before[name] {
			old[row]++
		}
		for _, row := range after[name] {
			if old[row] > 0 {
				old[row]--
				continue
			}
			fmt.Fprintf(&b, "    %s +%s\n", name, tShort(row))
		}
		for row, n := range old {
			for ; n > 0; n-- {
				fmt.Fprintf(&b, "    %s -%s\n", name, tShort(row))
			}
		}
	}
	return judged, background, b.String()
}

// tSettled takes snapshots a second apart until three in a row judge the same, so the background
// passes that derive from writes committed before it have caught up; after a minute it logs that
// the judged tables still change and returns the last.
func tSettled(t *testing.T, db *store.Store) tSnapshot {
	t.Helper()
	last := tSnap(t, db)
	quiet := 0
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); {
		time.Sleep(time.Second)
		next := tSnap(t, db)
		if judged, _, _ := tDiff(last, next); len(judged) == 0 {
			quiet++
			if quiet == 2 {
				return next
			}
		} else {
			quiet = 0
			t.Logf("OBS settling: judged tables %v still changed", judged)
		}
		last = next
	}
	t.Logf("OBS settling: the judged tables still changed a minute after the last write")
	return last
}

func tJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

type tWrite struct {
	name   string
	send   func(t *testing.T, header http.Header) httpAnswer // header carries the Legion-Epoch field lines to send
	want   int                                               // the status at P/2, as today
	txs    int64                                             // transactions of the passed write that wrote
	absent func(t *testing.T) string                         // "" while the write's own effect is absent, else what is there
	lands  string                                            // what absent reads once the write is stored at P/2
}

type tEpoch struct {
	label   string
	lines   []string // field lines of Legion-Epoch; nil sends none
	status  int
	code    string
	outcome string
}

// TestZZTesterCCheck is the tester's drive of c-check.
func TestZZTesterCCheck(t *testing.T) {
	bucket := filestest.ServeS3(t, servedFenceBucket)
	s := tStart(t, bucket)
	p := s.process
	const P, Q, R = servedFenceA, servedFenceB, servedFenceC
	for _, project := range []string{P, Q, R} {
		p.createProject(t, project, "Tester's project "+project)
	}
	daemonIssue, _ := p.createIssueIn(t, P, "Tester: written by P's daemon", "Body.\n")
	closeIssue, closeSpec := p.createIssueIn(t, P, "Tester: closed by P's daemon", "draft")
	editor := tRole(s, "rooms").openEditor(t, closeSpec, "draft\n")
	waitForSettlementOwed(t, s.database, closeSpec, true)
	marked := settlementMarkedAt(t, s.database, closeSpec)
	replaceText(t, editor, "draft", "edited-live")
	waitForSettlementMarkedAfter(t, s.database, closeSpec, marked)
	uploadIssue, _ := p.createIssueIn(t, P, "Tester: files from P's daemon", "Files.\n")
	qIssue, _ := p.createIssueIn(t, Q, "Tester: Q's issue", "Q.\n")
	rIssue, _ := p.createIssueIn(t, R, "Tester: R's issue (no fence)", "R.\n")
	personIssue, _ := p.createIssueIn(t, P, "Tester: moved by a person", "Person.\n")

	m0 := tMetrics(t, s)
	s.raise(t, P, 2)
	if d := tDelta(m0, tMetrics(t, s)); len(d) != 0 {
		t.Errorf("RAISE P->2 moved the checks counter: %v, want nothing", d)
	}
	t.Logf("OBS raise P to 2: 200")
	fenceRow := func() string {
		var row string
		if err := s.database.Pool.QueryRow(context.Background(), `select coalesce((select project_key||'/'||epoch from legion_fences where project_key=$1),'none')`, P).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	t.Logf("OBS legion_fences row of P: %s", fenceRow())

	actor := servedDaemonActor(P)
	send := func(project, method, path string, extra http.Header, body string) func(t *testing.T, header http.Header) httpAnswer {
		return func(t *testing.T, header http.Header) httpAnswer {
			h := http.Header{}
			for k, v := range extra {
				h[k] = v
			}
			for k, v := range header {
				h[k] = v
			}
			// daemonWrite sets the header only when epoch is non-empty: pass the field lines here.
			return s.daemonWrite(t, project, method, path, "", h, body)
		}
	}
	status := func(issue string) string { return s.issueStatus(t, issue) }
	daemonOpen, closeOpen, qOpen := status(daemonIssue), status(closeIssue), status(qIssue)
	specVersion, _, _ := latestVersion(t, s.database, closeSpec)
	const msgKey = "tester-keyed-daemon-message"
	refusedBytes := []byte("bytes a deposed daemon uploads, tester\n")
	var steps []string
	if err := s.database.Pool.QueryRow(context.Background(), `select gated_steps from projects where key=$1`, P).Scan(&steps); err != nil {
		t.Fatal(err)
	}
	t.Logf("OBS P's gated steps before: %v", steps)
	uploadBody, uploadType, err := apitest.MultipartUpload(map[string]string{"name": "tester.bin"}, "tester.bin", "application/octet-stream", refusedBytes)
	if err != nil {
		t.Fatal(err)
	}
	uploadPayload := uploadBody.String()
	count := func(q string, args ...any) int {
		var n int
		if err := s.database.Pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}

	writes := []tWrite{
		{name: "role-holder set PUT /api/v1", want: 200, txs: 1, lands: "the tester pair is stored",
			send: send(P, http.MethodPut, "/api/v1/issues/"+daemonIssue+"/role-holders", nil,
				tJSON(t, map[string]any{"holders": []map[string]string{{"role": "tester", "session": "ses-tester-drive"}}, "actor": actor})),
			absent: func(t *testing.T) string {
				if n := count(`select count(*) from issue_role_holders where issue_key=$1 and session='ses-tester-drive'`, daemonIssue); n != 0 {
					return "the tester pair is stored"
				}
				return ""
			}},
		{name: "status PATCH", want: 200, txs: 1, lands: "status is in_progress",
			send: send(P, http.MethodPatch, "/api/v1/issues/"+daemonIssue, nil, tJSON(t, map[string]any{"status": "in_progress", "actor": actor})),
			absent: func(t *testing.T) string {
				if got := status(daemonIssue); got != daemonOpen {
					return "status is " + got
				}
				return ""
			}},
		{name: "close PATCH (spec owes a settlement)", want: 200, txs: 2,
			lands: fmt.Sprintf("status is done; NEW DOCUMENT VERSION %d (%q), was %d; settlement no longer owed", specVersion+1, "edited-live", specVersion),
			send:  send(P, http.MethodPatch, "/api/v1/issues/"+closeIssue, nil, tJSON(t, map[string]any{"status": "done", "actor": actor})),
			absent: func(t *testing.T) string {
				var why []string
				if got := status(closeIssue); got != closeOpen {
					why = append(why, "status is "+got)
				}
				if n, md, _ := latestVersion(t, s.database, closeSpec); n != specVersion {
					why = append(why, fmt.Sprintf("NEW DOCUMENT VERSION %d (%q), was %d", n, strings.TrimSpace(md), specVersion))
				}
				if !settlementOwed(t, s.database, closeSpec) {
					why = append(why, "settlement no longer owed")
				}
				return strings.Join(why, "; ")
			}},
		{name: "keyed message POST /api/v2", want: 201, txs: 1, lands: "request_keys holds 1 rows of the key; 1 messages stored",
			send: send(P, http.MethodPost, "/api/v2/issues/"+daemonIssue+"/messages", http.Header{"Idempotency-Key": {msgKey}},
				tJSON(t, map[string]any{"body": "A keyed notice from the tester's daemon."})),
			absent: func(t *testing.T) string {
				var why []string
				if n := count(`select count(*) from request_keys where idempotency_key=$1`, msgKey); n != 0 {
					why = append(why, fmt.Sprintf("request_keys holds %d rows of the key", n))
				}
				if n := count(`select count(*) from messages where issue_key=$1`, daemonIssue); n != 0 {
					why = append(why, fmt.Sprintf("%d messages stored", n))
				}
				return strings.Join(why, "; ")
			}},
		{name: "upload of a file POST /api/v1 artifacts", want: 201, txs: 1, lands: "FILE OBJECT stored in the bucket; 1 versions name the bytes",
			send: send(P, http.MethodPost, "/api/v1/issues/"+uploadIssue+"/artifacts", http.Header{"Content-Type": {uploadType}}, uploadPayload),
			absent: func(t *testing.T) string {
				var why []string
				if _, _, held := bucket.Object(files.Key(files.SHA256(refusedBytes))); held {
					why = append(why, "FILE OBJECT stored in the bucket")
				}
				if n := count(`select count(*) from artifact_versions where sha256=$1`, files.SHA256(refusedBytes)); n != 0 {
					why = append(why, fmt.Sprintf("%d versions name the bytes", n))
				}
				return strings.Join(why, "; ")
			}},
		{name: "gated-steps PUT that changes nothing", want: 200, txs: 0,
			send:   send(P, http.MethodPut, "/api/v1/projects/"+P+"/gated-steps", nil, tJSON(t, map[string]any{"steps": steps, "actor": actor})),
			absent: func(t *testing.T) string { return "" }},
		{name: "status PATCH of Q's issue", want: 200, txs: 1, lands: "Q issue status is in_progress",
			send: send(P, http.MethodPatch, "/api/v1/issues/"+qIssue, nil, tJSON(t, map[string]any{"status": "in_progress", "actor": actor})),
			absent: func(t *testing.T) string {
				if got := status(qIssue); got != qOpen {
					return "Q issue status is " + got
				}
				return ""
			}},
	}
	refusals := []tEpoch{
		{"P/1", []string{P + "/1"}, 409, "STALE_EPOCH", "stale_epoch"},
		{"no header", nil, 409, "STALE_EPOCH", "stale_epoch"},
		{"P/3", []string{P + "/3"}, 409, "EPOCH_NOT_RAISED", "epoch_not_raised"},
		{"Q/2", []string{Q + "/2"}, 400, "EPOCH_INPUT", "epoch_input"},
		{"P/0", []string{P + "/0"}, 400, "EPOCH_INPUT", "epoch_input"},
		{"P/-1", []string{P + "/-1"}, 400, "EPOCH_INPUT", "epoch_input"},
		{"P/x", []string{P + "/x"}, 400, "EPOCH_INPUT", "epoch_input"},
		{"P2", []string{P + "2"}, 400, "EPOCH_INPUT", "epoch_input"},
		// Attacks beyond the check's list, each a header the grammar refuses.
		{"two field lines P/2,P/2", []string{P + "/2", P + "/2"}, 400, "EPOCH_INPUT", "epoch_input"},
		{"comma list", []string{P + "/2, " + P + "/2"}, 400, "EPOCH_INPUT", "epoch_input"},
		{"leading zero P/02", []string{P + "/02"}, 400, "EPOCH_INPUT", "epoch_input"},
		{"lower-case project", []string{strings.ToLower(P) + "/2"}, 400, "EPOCH_INPUT", "epoch_input"},
		{"overflow", []string{P + "/99999999999999999999"}, 400, "EPOCH_INPUT", "epoch_input"},
	}
	headerOf := func(lines []string) http.Header {
		if lines == nil {
			return http.Header{}
		}
		return http.Header{tEpochHeader: lines}
	}

	refusedTotal := 0
	for _, w := range writes {
		before := tSettled(t, s.database)
		puts := s.bucketRequests()
		for _, r := range refusals {
			m := tMetrics(t, s)
			answer := w.send(t, headerOf(r.lines))
			d := tDelta(m, tMetrics(t, s))
			after := tSnap(t, s.database)
			judged, background, detail := tDiff(before, after)
			var bucketPuts []string
			for _, req := range bucket.Requests()[puts:] {
				if strings.HasPrefix(req, "PUT ") {
					bucketPuts = append(bucketPuts, req)
				}
			}
			absent := w.absent(t)
			ok := answer.status == r.status && answer.code() == r.code && tSameDelta(d, map[string]int64{"request/" + r.outcome: 1}) &&
				len(judged) == 0 && len(bucketPuts) == 0 && absent == ""
			refusedTotal++
			t.Logf("OBS %-40s at %-26s -> %d %-16s counter %v judged-changed %v background-changed %v bucket-puts %d own-effect %q ok=%v",
				w.name, r.label, answer.status, answer.code(), d, judged, background, len(bucketPuts), absent, ok)
			if !ok {
				t.Errorf("FAIL %s at %s: answered %s, counter delta %v (want request/%s:1), judged tables changed %v, bucket PUTs %v, own effect %q\n%s",
					w.name, r.label, answer, d, r.outcome, judged, bucketPuts, absent, detail)
			}
		}
		m := tMetrics(t, s)
		answer := w.send(t, headerOf([]string{P + "/2"}))
		d := tDelta(m, tMetrics(t, s))
		want := map[string]int64{"request/passed": 1}
		if w.txs > 0 {
			want["transaction/passed"] = w.txs
		}
		stored := w.absent(t)
		changed, _, changes := tDiff(before, tSnap(t, s.database))
		t.Logf("OBS %-40s at %-26s -> %d counter %v judged-changed %v own-effect-now %q", w.name, "P/2", answer.status, d, changed, stored)
		if answer.status != w.want || !tSameDelta(d, want) {
			t.Errorf("FAIL %s at P/2 answered %s with counter %v, want %d and %v", w.name, answer, d, w.want, want)
		}
		if stored != w.lands {
			t.Errorf("FAIL %s at P/2 left its own effect %q, want %q", w.name, stored, w.lands)
		}
		if w.txs == 0 && len(changed) != 0 {
			t.Errorf("FAIL %s at P/2 changed judged tables %v, want none\n%s", w.name, changed, changes)
		}
	}
	t.Logf("OBS refusals sent: %d", refusedTotal)

	// R has no fence: no header is stored; R/1 is refused EPOCH_NOT_RAISED and stores nothing.
	{
		patch := tJSON(t, map[string]any{"status": "in_progress", "actor": servedDaemonActor(R)})
		before := tSnap(t, s.database)
		m := tMetrics(t, s)
		answer := s.daemonWrite(t, R, http.MethodPatch, "/api/v1/issues/"+rIssue, R+"/1", nil, patch)
		d := tDelta(m, tMetrics(t, s))
		judged, background, detail := tDiff(before, tSnap(t, s.database))
		t.Logf("OBS R's daemon at R/1 -> %d %s counter %v judged %v background %v", answer.status, answer.code(), d, judged, background)
		if answer.status != 409 || answer.code() != "EPOCH_NOT_RAISED" || !tSameDelta(d, map[string]int64{"request/epoch_not_raised": 1}) || len(judged) != 0 {
			t.Errorf("FAIL R/1: %s counter %v judged %v\n%s", answer, d, judged, detail)
		}
		m = tMetrics(t, s)
		answer = s.daemonWrite(t, R, http.MethodPatch, "/api/v1/issues/"+rIssue, "", nil, patch)
		d = tDelta(m, tMetrics(t, s))
		t.Logf("OBS R's daemon with no header -> %d counter %v status now %s", answer.status, d, status(rIssue))
		if answer.status != 200 || status(rIssue) != "in_progress" || !tSameDelta(d, map[string]int64{"request/unfenced": 1, "transaction/passed": 1}) {
			t.Errorf("FAIL R with no header: %s counter %v status %s", answer, d, status(rIssue))
		}
	}
	// A person's write carrying P/1 is stored as today, counted ignored.
	{
		h := asUser(dispatchTestLogin)
		h.Set(tEpochHeader, P+"/1")
		m := tMetrics(t, s)
		answer := p.send(t, http.MethodPatch, "/api/v1/issues/"+personIssue, `{"status":"in_progress"}`, h)
		d := tDelta(m, tMetrics(t, s))
		t.Logf("OBS person's PATCH with P/1 -> %d counter %v status now %s", answer.status, d, status(personIssue))
		if answer.status != 200 || status(personIssue) != "in_progress" || !tSameDelta(d, map[string]int64{"request/ignored": 1}) {
			t.Errorf("FAIL person's write: %s counter %v", answer, d)
		}
	}
	// A daemon read with a stale header is answered, and counted nowhere.
	{
		m := tMetrics(t, s)
		answer := s.daemonWrite(t, P, http.MethodGet, "/api/v1/issues/"+daemonIssue, P+"/1", nil, "")
		d := tDelta(m, tMetrics(t, s))
		t.Logf("OBS daemon GET with P/1 -> %d counter %v", answer.status, d)
		if answer.status != 200 || len(d) != 0 {
			t.Errorf("FAIL daemon GET with stale header: %s counter %v", answer, d)
		}
	}
	t.Logf("OBS legion_fences row of P at the end: %s", fenceRow())
}

type tRH struct {
	Holders []struct {
		Role    string `json:"role"`
		Session string `json:"session"`
	} `json:"holders"`
	Revision *int64 `json:"revision"`
}

func tPairs(set tRH) string {
	var pairs []string
	for _, h := range set.Holders {
		pairs = append(pairs, h.Role+"="+h.Session)
	}
	sort.Strings(pairs)
	return strings.Join(pairs, ",")
}

// TestZZTesterCRoleHolders is the tester's drive of c-role-holders.
func TestZZTesterCRoleHolders(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	actor := servedDaemonActor(P)
	type pair = map[string]string
	A := []pair{{"role": "implementer", "session": "ses-i-1"}, {"role": "tester", "session": "ses-t-1"}}
	B := []pair{{"role": "implementer", "session": "ses-i-2"}, {"role": "tester", "session": "ses-t-1"}}
	C := []pair{{"role": "reviewer", "session": "ses-r-3"}}
	pairsOf := func(set []pair) string {
		var out []string
		for _, h := range set {
			out = append(out, h["role"]+"="+h["session"])
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}

	for _, route := range []struct{ version, path string }{{"v1", "/api/v1/issues/%s/role-holders"}, {"v2", "/api/v2/issues/%s/role-holder-set"}} {
		t.Run(route.version, func(t *testing.T) {
			issue, _ := p.createIssueIn(t, P, "Tester RH "+route.version, "Body.\n")
			path := fmt.Sprintf(route.path, issue)
			read := func(t *testing.T) (int64, string) {
				t.Helper()
				a := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
				var set tRH
				if err := json.Unmarshal(a.body, &set); err != nil || a.status != 200 || set.Revision == nil {
					t.Fatalf("read %s: %s (%v)", path, a, err)
				}
				return *set.Revision, tPairs(set)
			}
			put := func(t *testing.T, holders []pair, expected *int64) (httpAnswer, *int64, string) {
				t.Helper()
				body := map[string]any{"holders": holders, "actor": actor}
				if expected != nil {
					body["expected_revision"] = *expected
				}
				a := s.daemonWrite(t, P, http.MethodPut, path, "", nil, tJSON(t, body))
				var set tRH
				_ = json.Unmarshal(a.body, &set)
				return a, set.Revision, tPairs(set)
			}
			rev := func(n int64) *int64 { return &n }
			last := func() int64 {
				var n int64
				if err := s.database.Pool.QueryRow(context.Background(), `select last_seq from issues where key=$1`, issue).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}

			r0, p0 := read(t)
			t.Logf("OBS %s read of a never-written set: revision %d pairs %q", route.version, r0, p0)
			if r0 != 0 || p0 != "" {
				t.Errorf("FAIL never-written set reads %d %q, want 0 and none", r0, p0)
			}
			{
				// A second issue: expected_revision 0 on a never-written set is its revision.
				fresh, _ := p.createIssueIn(t, P, "Tester RH zero "+route.version, "Body.\n")
				freshPath := fmt.Sprintf(route.path, fresh)
				a := s.daemonWrite(t, P, http.MethodPut, freshPath, "", nil, tJSON(t, map[string]any{"holders": A, "actor": actor, "expected_revision": 0}))
				var set tRH
				_ = json.Unmarshal(a.body, &set)
				t.Logf("OBS %s PUT naming expected_revision 0 on a never-written set -> %d revision %v pairs %q", route.version, a.status, deref(set.Revision), tPairs(set))
				if a.status != 200 || set.Revision == nil || *set.Revision != 1 || tPairs(set) != pairsOf(A) {
					t.Errorf("FAIL %s PUT naming 0 on a never-written set: %s", route.version, a)
				}
			}
			a, ar, ap := put(t, A, nil)
			rr, rp := read(t)
			t.Logf("OBS %s PUT A no revision -> %d answer revision %v pairs %q; read %d %q", route.version, a.status, deref(ar), ap, rr, rp)
			if a.status != 200 || ar == nil || *ar <= r0 || *ar != rr || rp != pairsOf(A) {
				t.Errorf("FAIL PUT A no revision: %s; read %d %q", a, rr, rp)
			}
			stored := rr
			a, ar, _ = put(t, A, nil)
			rr, rp = read(t)
			t.Logf("OBS %s PUT A again (stored pairs) -> %d answer revision %v; read %d %q", route.version, a.status, deref(ar), rr, rp)
			if a.status != 200 || ar == nil || *ar != stored || rr != stored {
				t.Errorf("FAIL PUT of stored pairs moved the revision: answer %v read %d, want %d", deref(ar), rr, stored)
			}
			a, ar, _ = put(t, B, rev(stored))
			rr, rp = read(t)
			t.Logf("OBS %s PUT B expected_revision=%d -> %d answer revision %v; read %d %q", route.version, stored, a.status, deref(ar), rr, rp)
			if a.status != 200 || ar == nil || *ar <= stored || *ar != rr || rp != pairsOf(B) {
				t.Errorf("FAIL PUT B naming the stored revision: %s; read %d %q", a, rr, rp)
			}
			older, current := stored, rr
			for _, attempt := range []struct {
				name     string
				holders  []pair
				expected int64
			}{{"other pairs C", C, older}, {"the stored pairs B", B, older}, {"other pairs C at a revision above the stored one", C, current + 5}, {"the stored pairs B at a revision above the stored one", B, current + 5}} {
				seq := last()
				snapBefore := tSnap(t, s.database)
				a, _, _ = put(t, attempt.holders, rev(attempt.expected))
				judged, background, detail := tDiff(snapBefore, tSnap(t, s.database))
				t.Logf("OBS %s refused PUT %s: judged tables changed %v, background %v", route.version, attempt.name, judged, background)
				if len(judged) != 0 {
					t.Errorf("FAIL the refused PUT %s changed judged tables %v\n%s", attempt.name, judged, detail)
				}
				rr, rp = read(t)
				t.Logf("OBS %s PUT %s expected_revision=%d (stored %d) -> %d %s; read %d %q; last_seq %d->%d", route.version, attempt.name, attempt.expected, current, a.status, a.code(), rr, rp, seq, last())
				if a.status != 409 || a.code() != "ROLE_HOLDERS_CHANGED" || rr != current || rp != pairsOf(B) || last() != seq {
					t.Errorf("FAIL PUT %s naming revision %d: %s; read %d %q", attempt.name, attempt.expected, a, rr, rp)
				}
			}
			// Two PUTs at once naming one revision, held behind the issue's owner lock.
			for round := range 3 {
				r1, _ := read(t)
				holder := lockIssue(t, s.database, issue)
				// Two sets that each differ from the stored one, so each PUT would change the pairs.
				sets := [][]pair{
					{{"role": "reviewer", "session": fmt.Sprintf("ses-x-%d", round)}},
					{{"role": "reviewer", "session": fmt.Sprintf("ses-y-%d", round)}},
				}
				answers := make([]httpAnswer, 2)
				errs := make([]error, 2)
				var wg sync.WaitGroup
				for i, set := range sets {
					body := tJSON(t, map[string]any{"holders": set, "actor": actor, "expected_revision": r1})
					signed := s.daemon.Signed(t, http.MethodPut, servedFenceOrigin+path, servedDaemonToken(P))
					h := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
					wg.Add(1)
					go func() { defer wg.Done(); answers[i], errs[i] = p.trySend(http.MethodPut, path, body, h) }()
				}
				waiters := storetest.WaitForLockWaiters(t, holder, 2)
				if err := holder.Rollback(context.Background()); err != nil {
					t.Fatal(err)
				}
				wg.Wait()
				oks, conflicts, kept := 0, 0, -1
				for i := range answers {
					if errs[i] != nil {
						t.Fatalf("concurrent PUT: %v", errs[i])
					}
					switch {
					case answers[i].status == 200:
						oks++
						kept = i
					case answers[i].status == 409 && answers[i].code() == "ROLE_HOLDERS_CHANGED":
						conflicts++
					}
				}
				rr, rp = read(t)
				t.Logf("OBS %s concurrent pair %d naming %d (lock waiters %d): %d / %d -> %d stored, %d ROLE_HOLDERS_CHANGED; read %d %q",
					route.version, round, r1, waiters, answers[0].status, answers[1].status, oks, conflicts, rr, rp)
				if oks != 1 || conflicts != 1 || rr != r1+1 || kept < 0 || rp != pairsOf(sets[kept]) {
					t.Errorf("FAIL concurrent pair %d: %s and %s; read %d %q", round, answers[0], answers[1], rr, rp)
				}
			}
			// Observation only: a PUT of the stored pairs (a no-op, which raises no revision) beside a
			// PUT of new pairs, both naming the stored revision, in both lock orders.
			for _, first := range []string{"no-op first", "new first"} {
				r1, p1 := read(t)
				var storedSet []pair
				for _, pr := range strings.Split(p1, ",") {
					role, sess, _ := strings.Cut(pr, "=")
					storedSet = append(storedSet, pair{"role": role, "session": sess})
				}
				fresh := []pair{{"role": "reviewer", "session": "ses-fresh-" + strings.ReplaceAll(first, " ", "-")}}
				order := [][]pair{storedSet, fresh}
				if first == "new first" {
					order = [][]pair{fresh, storedSet}
				}
				var answers []httpAnswer
				for _, set := range order {
					a, _, _ := put(t, set, rev(r1))
					answers = append(answers, a)
				}
				rr, rp := read(t)
				t.Logf("OBS %s sequential pair naming %d (%s): %d %s / %d %s; read %d %q", route.version, r1, first,
					answers[0].status, answers[0].code(), answers[1].status, answers[1].code(), rr, rp)
			}
			// A statement on issue_role_holders that names no revision, as the earlier build writes.
			if os.Getenv("TESTER_DROP_TRIGGER") != "" {
				// CONTROL trigger-dropped: the revision triggers of both tables (an unmarked write of
				// issue_role_holders reaches issue_role_session_holders through role_holders_mirror, whose
				// own revision triggers would raise it too).
				for _, drop := range []struct{ table, trigger string }{
					{"issue_role_holders", "issue_role_holders_revise_insert"},
					{"issue_role_holders", "issue_role_holders_revise_delete"},
					{"issue_role_holders", "issue_role_holders_revise_update"},
					{"issue_role_session_holders", "issue_role_session_holders_revise_insert"},
					{"issue_role_session_holders", "issue_role_session_holders_revise_delete"},
					{"issue_role_session_holders", "issue_role_session_holders_revise_update"},
				} {
					if _, err := s.database.Pool.Exec(context.Background(), `drop trigger if exists `+drop.trigger+` on public.`+drop.table); err != nil {
						t.Fatalf("CONTROL: drop the trigger %s on %s: %v", drop.trigger, drop.table, err)
					}
				}
				var left []string
				if err := s.database.Pool.QueryRow(context.Background(), `select coalesce(array_agg(tgrelid::regclass::text || '.' || tgname order by tgrelid::regclass::text, tgname), '{}') from pg_trigger
					where tgrelid in ('public.issue_role_holders'::regclass, 'public.issue_role_session_holders'::regclass) and not tgisinternal`).Scan(&left); err != nil {
					t.Fatal(err)
				}
				t.Logf("CONTROL: dropped the six revision triggers on issue_role_holders and issue_role_session_holders; triggers left: %v", left)
			}
			for _, stmt := range []struct{ name, sql string }{
				{"update of a pair's session", `update issue_role_holders set session = 'ses-earlier-build' where issue_key = $1 and role = (select min(role) from issue_role_holders where issue_key = $1)`},
				{"insert of a pair", `insert into issue_role_holders (issue_key, role, session, recorded_at) values ($1, 'planner', 'ses-earlier-planner', now())`},
				{"delete of a pair", `delete from issue_role_holders where issue_key = $1 and role = 'planner'`},
				{"update that changes no pair (recorded_at)", `update issue_role_holders set recorded_at = recorded_at + interval '1 second' where issue_key = $1`},
				{"update of session to itself", `update issue_role_holders set session = session where issue_key = $1`},
			} {
				b, _ := read(t)
				if _, err := s.database.Pool.Exec(context.Background(), stmt.sql, issue); err != nil {
					t.Fatalf("%s: %v", stmt.name, err)
				}
				a2, ap2 := read(t)
				changes := !strings.Contains(stmt.name, "changes no pair") && !strings.Contains(stmt.name, "to itself")
				t.Logf("OBS %s statement %q: revision %d -> %d (pairs %q)", route.version, stmt.name, b, a2, ap2)
				if changes && a2 <= b {
					t.Errorf("FAIL statement %q left the revision at %d", stmt.name, a2)
				}
				if !changes && a2 != b {
					t.Errorf("FAIL statement %q moved the revision %d -> %d", stmt.name, b, a2)
				}
			}
		})
	}

	t.Run("v2 by session", func(t *testing.T) {
		issue, _ := p.createIssueIn(t, P, "Tester RH by session", "Body.\n")
		setPath := "/api/v2/issues/" + issue + "/role-holder-set"
		sessPath := "/api/v2/issues/" + issue + "/role-holder-session-set"
		readSet := func(t *testing.T) (int64, string) {
			a := p.send(t, http.MethodGet, setPath, "", asUser(dispatchTestLogin))
			var set tRH
			if err := json.Unmarshal(a.body, &set); err != nil || a.status != 200 || set.Revision == nil {
				t.Fatalf("read: %s", a)
			}
			return *set.Revision, tPairs(set)
		}
		putTo := func(t *testing.T, path string, holders []map[string]any) httpAnswer {
			return s.daemonWrite(t, P, http.MethodPut, path, "", nil, tJSON(t, map[string]any{"holders": holders, "actor": actor}))
		}
		claim := func(role string) string { return legionclaim.RoleToken(strings.ToLower(P), issue, role) }
		a := putTo(t, setPath, []map[string]any{{"role": "implementer", "session": "ses-i-1"}, {"role": "tester", "session": "ses-t-1"}})
		start, pairs := readSet(t)
		t.Logf("OBS by-session start: per-role PUT %d -> revision %d %q", a.status, start, pairs)
		keep := []map[string]any{
			{"role": "implementer", "session": "ses-i-1", "claim": claim("implementer"), "works_step": true},
			{"role": "tester", "session": "ses-t-1", "claim": claim("tester"), "works_step": true},
			{"role": "tester", "session": "ses-t-2"},
		}
		a = putTo(t, sessPath, keep)
		r1, p1 := readSet(t)
		sessAnswer := p.send(t, http.MethodGet, sessPath, "", asUser(dispatchTestLogin))
		t.Logf("OBS by-session PUT keeping the per-role pairs -> %d; per-role read %d %q; by-session read %s", a.status, r1, p1, tShort(string(sessAnswer.body)))
		if a.status != 200 || r1 != start || p1 != pairs {
			t.Errorf("FAIL by-session PUT that keeps the fold: %s; read %d %q, want %d %q", a, r1, p1, start, pairs)
		}
		var ans map[string]any
		_ = json.Unmarshal(a.body, &ans)
		if _, has := ans["revision"]; has {
			t.Errorf("FAIL the by-session PUT answers a revision: %s", a)
		}
		moved := []map[string]any{
			{"role": "implementer", "session": "ses-i-1", "claim": claim("implementer"), "works_step": true},
			{"role": "tester", "session": "ses-t-1"},
			{"role": "tester", "session": "ses-t-2", "claim": claim("tester"), "works_step": true},
		}
		a = putTo(t, sessPath, moved)
		r2, p2 := readSet(t)
		t.Logf("OBS by-session PUT moving the tester -> %d %s; per-role read %d %q (body %s)", a.status, a.code(), r2, p2, tShort(tJSON(t, moved)))
		if a.status != 200 || r2 <= start || p2 == pairs {
			t.Errorf("FAIL by-session PUT that moves the tester's pair: %s; read %d %q, want above %d and other pairs than %q", a, r2, p2, start, pairs)
		}
	})
}

// TestZZTesterRoleHolderCITriggers drives the role-holder writes of an issue that recorded a result
// for a check on another issue whose CI job was absent. A change of issue_role_session_holders then
// owes that check's state and, where the merge window reads a repository, a window change, in the
// write's own transaction (the check_states_owe_ci_role_holders triggers). A log table, written by
// the tester's triggers on both queues, keeps what their workers drain, and says whether a
// role-holder PUT wrote each row. A write that the fence or the revision refuses must leave no log
// row and the set as it was, one refused at its commit included: its triggers ran, as the log's
// sequence shows, and rolled back. A stored write must log both queues.
func TestZZTesterRoleHolderCITriggers(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	ctx := context.Background()
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	actor := servedDaemonActor(P)
	exec := func(t *testing.T, what, sql string, args ...any) {
		t.Helper()
		if _, err := s.database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec(t, "give the merge window a repository", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('tester/repo', 'main', 'base', '{}', now())`)
	exec(t, "create the log", `create table tester_ci_owed_log (id bigint generated always as identity primary key, source text not null, issue text, by_put boolean not null)`)
	exec(t, "create the log's function", `create function tester_ci_owed_log_row() returns trigger language plpgsql as $$
		declare
			owed text;
		begin
			if tg_table_name = 'check_states_owed' then
				owed := new.issue_key;
			else
				owed := new.issue;
			end if;
			insert into tester_ci_owed_log (source, issue, by_put)
			values (tg_table_name, owed, coalesce(current_setting('legion.role_holders_by_session', true), '') = 'on');
			return null;
		end $$`)
	for _, table := range []string{"check_states_owed", "merge_window_dispatch_changes"} {
		exec(t, "log "+table, `create trigger tester_ci_owed_log after insert on `+table+` for each row execute function tester_ci_owed_log_row()`)
	}
	if os.Getenv("TESTER_DROP_CI_TRIGGERS") != "" {
		for _, trigger := range []string{"check_states_owe_ci_role_holders_insert", "check_states_owe_ci_role_holders_update", "check_states_owe_ci_role_holders_delete"} {
			exec(t, "CONTROL: drop "+trigger, `drop trigger `+trigger+` on issue_role_session_holders`)
		}
		t.Logf("CONTROL: dropped the three check_states_owe_ci_role_holders triggers on issue_role_session_holders")
	}
	epoch := int64(2)
	s.raise(t, P, epoch)
	at := func(n int64) string { return fmt.Sprintf("%s/%d", P, n) }
	fired := func(t *testing.T) int64 {
		t.Helper()
		var n int64
		if err := s.database.Pool.QueryRow(ctx, `select coalesce((select last_value from pg_sequences where schemaname = 'public' and sequencename = 'tester_ci_owed_log_id_seq'), 0)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, route := range []struct {
		name, path string
		revised    bool
	}{
		{"v1 role-holders", "/api/v1/issues/%s/role-holders", true},
		{"v2 role-holder-set", "/api/v2/issues/%s/role-holder-set", true},
		{"v2 role-holder-session-set", "/api/v2/issues/%s/role-holder-session-set", false},
	} {
		t.Run(route.name, func(t *testing.T) {
			recorder, _ := p.createIssueIn(t, P, "Tester: records a result, "+route.name, "Body.\n")
			checked, spec := p.createIssueIn(t, P, "Tester: holds the check, "+route.name, "Check.\n")
			exec(t, "record an absent-job result", `
				insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, ci_absent)
				values ($1, $2, $3::uuid, 'tester-check', 1, '', 'tester', repeat('a', 40), 'pass', '{"kind":"session","id":"ses-tester"}', true)`, recorder, checked, spec)
			path := fmt.Sprintf(route.path, recorder)
			body := func(session string, expected *int64) string {
				sent := map[string]any{"holders": []map[string]string{{"role": "tester", "session": session}}, "actor": actor}
				if expected != nil {
					sent["expected_revision"] = *expected
				}
				return tJSON(t, sent)
			}
			set := func(t *testing.T) string {
				t.Helper()
				var row string
				if err := s.database.Pool.QueryRow(ctx, `select format('revision %s, by role [%s], by session [%s], last_seq %s',
					coalesce((select revision from issue_role_holder_revisions where issue_key = $1), 0),
					(select string_agg(role || '=' || session, ',' order by role) from issue_role_holders where issue_key = $1),
					(select string_agg(role || '=' || session, ',' order by role, session) from issue_role_session_holders where issue_key = $1),
					(select last_seq from issues where key = $1))`, recorder).Scan(&row); err != nil {
					t.Fatal(err)
				}
				return row
			}
			revision := func(t *testing.T) int64 {
				t.Helper()
				var n int64
				if err := s.database.Pool.QueryRow(ctx, `select coalesce((select revision from issue_role_holder_revisions where issue_key = $1), 0)`, recorder).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			owed := func(t *testing.T, byPut bool) string {
				t.Helper()
				var states, window int
				if err := s.database.Pool.QueryRow(ctx, `select count(*) filter (where source = 'check_states_owed'), count(*) filter (where source = 'merge_window_dispatch_changes')
					from tester_ci_owed_log where issue = $1 and by_put = $2`, checked, byPut).Scan(&states, &window); err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("check_states_owed %d, merge_window_dispatch_changes %d", states, window)
			}
			const none = "check_states_owed 0, merge_window_dispatch_changes 0"
			refuse := func(t *testing.T, what string, answer httpAnswer, code, setBefore, owedBefore string) {
				t.Helper()
				setAfter, owedAfter := set(t), owed(t, true)
				t.Logf("OBS %s refused %s -> %d %s; set %s; owed by PUTs %s", route.name, what, answer.status, answer.code(), setAfter, owedAfter)
				if answer.status != http.StatusConflict || answer.code() != code || setAfter != setBefore || owedAfter != owedBefore {
					t.Errorf("FAIL %s %s: %s, want 409 %s; set %s -> %s; owed by PUTs %s -> %s", route.name, what, answer, code, setBefore, setAfter, owedBefore, owedAfter)
				}
			}

			set0 := set(t)
			if got := owed(t, true); got != none {
				t.Fatalf("INCONCLUSIVE before any PUT the log holds %s by a PUT", got)
			}
			refuse(t, "PUT one below the fence", s.daemonWrite(t, P, http.MethodPut, path, at(epoch-1), nil, body("ses-stale", nil)), "STALE_EPOCH", set0, none)
			refuse(t, "PUT with no header", s.daemonWrite(t, P, http.MethodPut, path, "", nil, body("ses-stale", nil)), "STALE_EPOCH", set0, none)
			refuse(t, "PUT one above the fence", s.daemonWrite(t, P, http.MethodPut, path, at(epoch+1), nil, body("ses-stale", nil)), "EPOCH_NOT_RAISED", set0, none)

			revision0 := revision(t)
			stored := s.daemonWrite(t, P, http.MethodPut, path, at(epoch), nil, body("ses-one", nil))
			set1, owed1, revision1 := set(t), owed(t, true), revision(t)
			t.Logf("OBS %s PUT at the fence -> %d; set %s; owed by PUTs %s", route.name, stored.status, set1, owed1)
			if stored.status != http.StatusOK || !strings.Contains(set1, "by role [tester=ses-one], by session [tester=ses-one]") || revision1 != revision0+1 {
				t.Errorf("FAIL %s PUT at the fence: %s; set %s -> %s", route.name, stored, set0, set1)
			}
			if owed1 != "check_states_owed 1, merge_window_dispatch_changes 1" {
				t.Errorf("FAIL %s a stored PUT owed %s for %s, want one of each", route.name, owed1, checked)
			}
			if route.revised {
				older := revision1 - 1
				refuse(t, "PUT of other pairs naming an older revision", s.daemonWrite(t, P, http.MethodPut, path, at(epoch), nil, body("ses-two", &older)), "ROLE_HOLDERS_CHANGED", set1, owed1)
				refuse(t, "PUT of the stored pairs naming an older revision", s.daemonWrite(t, P, http.MethodPut, path, at(epoch), nil, body("ses-one", &older)), "ROLE_HOLDERS_CHANGED", set1, owed1)
			}

			holder := lockIssue(t, s.database, recorder)
			checks, fired0 := tMetrics(t, s), fired(t)
			signed := s.daemon.Signed(t, http.MethodPut, servedFenceOrigin+path, servedDaemonToken(P))
			header := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}, tEpochHeader: {at(epoch)}}
			sent := body("ses-cut", nil)
			done := make(chan httpAnswer, 1)
			go func() {
				a, err := p.trySend(http.MethodPut, path, sent, header)
				if err != nil {
					a = httpAnswer{status: -1, body: []byte(err.Error())}
				}
				done <- a
			}()
			storetest.WaitForLockWaiters(t, holder, 1)
			epoch++
			s.raise(t, P, epoch)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			cut := <-done
			d, fired1 := tDelta(checks, tMetrics(t, s)), fired(t)
			t.Logf("OBS %s PUT cut by the raise to %d: counter %v; the log's sequence %d -> %d", route.name, epoch, d, fired0, fired1)
			refuse(t, "PUT cut by a raise before its commit", cut, "STALE_EPOCH", set1, owed1)
			if !tSameDelta(d, map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1}) {
				t.Errorf("FAIL %s PUT cut by a raise moved the counter by %v, want request/passed:1 and transaction/stale_epoch:1", route.name, d)
			}
			if fired1 <= fired0 {
				t.Errorf("INCONCLUSIVE %s the refused transaction ran no owing trigger (the log's sequence stayed at %d)", route.name, fired0)
			}

			exec(t, "an earlier build's statement", `insert into issue_role_holders (issue_key, role, session) values ($1, 'reviewer', 'ses-earlier-build')`, recorder)
			set2, revision2 := set(t), revision(t)
			t.Logf("OBS %s an unmarked insert into issue_role_holders: set %s; owed by PUTs %s, by others %s", route.name, set2, owed(t, true), owed(t, false))
			if revision2 != revision1+1 || !strings.Contains(set2, "reviewer=ses-earlier-build") {
				t.Errorf("FAIL %s an unmarked insert of a pair: set %s -> %s, want the revision one higher and reviewer=ses-earlier-build", route.name, set1, set2)
			}
		})
	}
}

func deref(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// TestZZTesterRaisedAt reads what raised_at holds for a raise that waited at the gate: the route's
// description says it is when the raise committed.
func TestZZTesterRaisedAt(t *testing.T) {
	s := tStart(t, nil)
	const P = servedFenceA
	s.process.createProject(t, P, "Tester's project "+P)
	ctx := context.Background()
	holder, err := s.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`, int32(0x46454E43), P); err != nil {
		t.Fatal(err)
	}
	sent := time.Now()
	done := make(chan httpAnswer, 1)
	go func() {
		signed := s.daemon.Signed(t, http.MethodPut, servedFenceOrigin+"/api/v1/projects/"+P+"/legion/fence", servedDaemonToken(P))
		h := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
		a, _ := s.process.trySend(http.MethodPut, "/api/v1/projects/"+P+"/legion/fence", `{"epoch":1}`, h)
		done <- a
	}()
	time.Sleep(3 * time.Second)
	released := time.Now()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	a := <-done
	answered := time.Now()
	var ans struct {
		Epoch    int64     `json:"epoch"`
		RaisedAt time.Time `json:"raised_at"`
	}
	_ = json.Unmarshal(a.body, &ans)
	t.Logf("OBS raise sent %s, gate released %s, answered %s: %d epoch %d raised_at %s (raised_at - sent = %s, released - raised_at = %s)",
		sent.UTC().Format(time.RFC3339Nano), released.UTC().Format(time.RFC3339Nano), answered.UTC().Format(time.RFC3339Nano),
		a.status, ans.Epoch, ans.RaisedAt.UTC().Format(time.RFC3339Nano), ans.RaisedAt.Sub(sent), released.Sub(ans.RaisedAt))
	if a.status != 200 || ans.Epoch != 1 {
		t.Fatalf("raise answered %s", a)
	}
	if ans.RaisedAt.Before(released.Add(-500 * time.Millisecond)) {
		t.Errorf("FINDING raised_at %s is %s before the gate let the raise commit (released %s): it is the raise transaction's start, not its commit",
			ans.RaisedAt.UTC().Format(time.RFC3339Nano), released.Sub(ans.RaisedAt), released.UTC().Format(time.RFC3339Nano))
	}
}

// TestZZTesterRaise drives the raise and the read on the served binary, beside c-raise's Job tests.
func TestZZTesterRaise(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P, Q, R = servedFenceA, servedFenceB, servedFenceC
	for _, project := range []string{P, Q, R} {
		p.createProject(t, project, "Tester's project "+project)
	}
	fencePath := func(v, project string) string { return "/api/" + v + "/projects/" + project + "/legion/fence" }
	type fenceAns struct {
		Project  string  `json:"project"`
		Epoch    int64   `json:"epoch"`
		RaisedAt *string `json:"raised_at"`
		RaisedBy *string `json:"raised_by"`
	}
	get := func(t *testing.T, project string) (httpAnswer, fenceAns) {
		a := p.send(t, http.MethodGet, fencePath("v1", project), "", asUser(dispatchTestLogin))
		var f fenceAns
		_ = json.Unmarshal(a.body, &f)
		return a, f
	}
	stored := func(project string) string {
		var row string
		if err := s.database.Pool.QueryRow(context.Background(), `select coalesce((select epoch::text||' by '||raised_by from legion_fences where project_key=$1),'none')`, project).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	a, f := get(t, R)
	t.Logf("OBS GET fence of R before any raise -> %d %s", a.status, a.body)
	if a.status != 200 || f.Epoch != 0 || f.RaisedAt != nil || f.RaisedBy != nil || f.Project != R {
		t.Errorf("FAIL GET of an unraised fence: %s", a)
	}
	// Callers other than P's daemon.
	person := p.send(t, http.MethodPut, fencePath("v1", P), `{"epoch":1}`, asUser(dispatchTestLogin))
	t.Logf("OBS person raises P -> %d %s; stored %s", person.status, person.code(), stored(P))
	if person.status != 403 || person.code() != "FENCE_WRITER" || stored(P) != "none" {
		t.Errorf("FAIL person's raise: %s", person)
	}
	other := s.daemonWrite(t, Q, http.MethodPut, fencePath("v1", P), "", nil, `{"epoch":1}`)
	t.Logf("OBS Q's daemon raises P -> %d %s; stored %s", other.status, other.code(), stored(P))
	if other.status != 403 || other.code() != "FENCE_WRITER" || stored(P) != "none" {
		t.Errorf("FAIL Q's daemon raising P: %s", other)
	}
	for _, body := range []string{`{"epoch":0}`, `{"epoch":-1}`, `{"epoch":1.5}`, `{"epoch":"x"}`, `{"epoch":"1"}`, `{}`, `{"epoch":9223372036854775808}`} {
		for _, v := range []string{"v1", "v2"} {
			h := http.Header{}
			if v == "v2" {
				h.Set("Idempotency-Key", "tester-input-"+strconv.Itoa(len(body))+body)
			}
			a := s.daemonWrite(t, P, http.MethodPut, fencePath(v, P), "", h, body)
			t.Logf("OBS P's daemon raise %s %s -> %d %s", v, body, a.status, a.code())
			if a.status != 400 || a.code() != "FENCE_INPUT" {
				t.Errorf("FAIL raise %s %s: %s", v, body, a)
			}
		}
	}
	if st := stored(P); st != "none" {
		t.Errorf("FAIL refused raises stored %s", st)
	}
	raise := func(v string, epoch int64, key string) (httpAnswer, fenceAns) {
		h := http.Header{}
		if key != "" {
			h.Set("Idempotency-Key", key)
		}
		a := s.daemonWrite(t, P, http.MethodPut, fencePath(v, P), "", h, fmt.Sprintf(`{"epoch":%d}`, epoch))
		var f fenceAns
		_ = json.Unmarshal(a.body, &f)
		return a, f
	}
	stepIndex := 0
	for _, step := range []struct {
		v     string
		epoch int64
		key   string
		want  int64
	}{{"v1", 3, "", 3}, {"v1", 2, "", 3}, {"v1", 3, "", 3}, {"v2", 4, "tester-raise-k1", 4}, {"v2", 5, "tester-raise-k2", 5}, {"v2", 4, "tester-raise-k1", 4}} {
		stepIndex++
		a, f := raise(step.v, step.epoch, step.key)
		_, g := get(t, P)
		t.Logf("OBS P's daemon raise %s to %d key %q -> %d epoch %d (raised_by %v); GET %d; stored %s", step.v, step.epoch, step.key, a.status, f.Epoch, deref2(f.RaisedBy), g.Epoch, stored(P))
		if a.status != 200 || f.Epoch != step.want {
			t.Errorf("FAIL raise %s to %d key %q: %s, want epoch %d", step.v, step.epoch, step.key, a, step.want)
		}
		// The fifth step raises to 5, and the sixth repeats the first keyed raise: the fence stays 5.
		if stepIndex >= 5 {
			if g.Epoch != 5 || stored(P) != "5 by legion-daemon:"+P {
				t.Errorf("FAIL after %s the fence reads GET %d, stored %s, want 5", step.key, g.Epoch, stored(P))
			}
		}
	}
	qa := s.daemonWrite(t, Q, http.MethodPut, fencePath("v1", Q), "", nil, `{"epoch":9}`)
	_, pf := get(t, P)
	t.Logf("OBS Q's daemon raises Q to 9 -> %d; P's fence reads %d", qa.status, pf.Epoch)
	if qa.status != 200 || pf.Epoch != 5 {
		t.Errorf("FAIL Q's raise moved P's fence or failed: %s, P %d", qa, pf.Epoch)
	}
}

func deref2(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// TestZZTesterCloseCut lands a raise between a close PATCH's settlement of its spec and the close's
// own transaction, on the served binary: the settled version stays, the close is refused 409
// STALE_EPOCH, and the issue stays open. The issue's owner lock, which each of the two
// transactions takes, orders them: a second holder queued behind the settlement takes the lock
// next, so the close's transaction waits behind it while the raise lands.
func TestZZTesterCloseCut(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	issue, spec := p.createIssueIn(t, P, "Tester: a close cut by a raise", "draft")
	editor := tRole(s, "rooms").openEditor(t, spec, "draft\n")
	waitForSettlementOwed(t, s.database, spec, true)
	marked := settlementMarkedAt(t, s.database, spec)
	replaceText(t, editor, "draft", "edited-live")
	waitForSettlementMarkedAfter(t, s.database, spec, marked)
	s.raise(t, P, 2)
	v0, md0, _ := latestVersion(t, s.database, spec)
	open0 := s.issueStatus(t, issue)
	t.Logf("OBS before: issue %s status %s, spec version %d %q, settlement owed %v", issue, open0, v0, strings.TrimSpace(md0), settlementOwed(t, s.database, spec))
	ctx := context.Background()
	first := lockIssue(t, s.database, issue)
	done := make(chan httpAnswer, 1)
	go func() {
		path := "/api/v1/issues/" + issue
		signed := s.daemon.Signed(t, http.MethodPatch, servedFenceOrigin+path, servedDaemonToken(P))
		h := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}, tEpochHeader: {P + "/2"}}
		a, err := p.trySend(http.MethodPatch, path, tJSON(t, map[string]any{"status": "done", "actor": servedDaemonActor(P)}), h)
		if err != nil {
			a = httpAnswer{status: -1, body: []byte(err.Error())}
		}
		done <- a
	}()
	storetest.WaitForLockWaiters(t, first, 1)
	vA, _, _ := latestVersion(t, s.database, spec)
	var lastHolder pgx.Tx
	if vA != v0 {
		t.Logf("OBS the settlement committed without waiting on the issue lock (version %d); the waiter is the close's own transaction", vA)
		lastHolder = first
	} else {
		second, err := s.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = second.Rollback(ctx) })
		locked := make(chan error, 1)
		go func() { locked <- store.LockOwner(ctx, second, store.IssueOwner(issue)) }()
		storetest.WaitForLockWaiters(t, first, 2)
		if err := first.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-locked; err != nil {
			t.Fatal(err)
		}
		storetest.WaitForLockWaiters(t, second, 1)
		lastHolder = second
	}
	v1, md1, _ := latestVersion(t, s.database, spec)
	owed1 := settlementOwed(t, s.database, spec)
	t.Logf("OBS with the close's own transaction waiting on the issue lock: spec version %d %q, settlement owed %v, status %s", v1, strings.TrimSpace(md1), owed1, s.issueStatus(t, issue))
	if v1 != v0+1 || owed1 {
		t.Errorf("FAIL the settlement did not commit before the close's own transaction: version %d owed %v", v1, owed1)
	}
	s.raise(t, P, 3)
	t.Logf("OBS raised P to 3 between the settlement and the close")
	if err := lastHolder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	a := <-done
	v2, md2, _ := latestVersion(t, s.database, spec)
	status := s.issueStatus(t, issue)
	t.Logf("OBS the close -> %d %s; status %s; spec version %d %q; settlement owed %v", a.status, a.code(), status, v2, strings.TrimSpace(md2), settlementOwed(t, s.database, spec))
	if a.status != 409 || a.code() != "STALE_EPOCH" || status != open0 || v2 != v1 || strings.TrimSpace(md2) != "edited-live" {
		t.Errorf("FAIL the close cut by a raise: %s; status %s (want %s); version %d %q (want %d edited-live)", a, status, open0, v2, md2, v1)
	}
}

// TestZZTesterPrivateFenceRead reads a private project's fence as callers that may not read the
// project, beside another read of that project, at /api/v1 and /api/v2.
func TestZZTesterPrivateFenceRead(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P, Q, X = servedFenceA, servedFenceB, "FENCEX"
	for _, project := range []string{P, Q, X} {
		p.createProject(t, project, "Tester's project "+project)
	}
	if _, err := s.database.Pool.Exec(context.Background(), `update projects set owner = $2, visibility = 'private' where key = $1`, X, dispatchTestLogin); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"v1", "v2"} {
		fence := "/api/" + v + "/projects/" + X + "/legion/fence"
		// The project's documents are a read of the project that refuses a caller who may not read
		// it; the project's Legion daemon read is logged beside it, not judged (it is not this
		// change's route).
		others := []string{"/api/" + v + "/projects/" + X + "/artifacts"}
		daemonRead := "/api/" + v + "/projects/" + X + "/legion/daemon"
		missing := p.send(t, http.MethodGet, "/api/"+v+"/projects/NOPE/legion/fence", "", asUser("bob"))
		owner := p.send(t, http.MethodGet, fence, "", asUser(dispatchTestLogin))
		ownerDaemon := p.send(t, http.MethodGet, daemonRead, "", asUser(dispatchTestLogin))
		t.Logf("OBS %s owner reads %s -> %d %s", v, daemonRead, ownerDaemon.status, tShort(string(ownerDaemon.body)))
		if os.Getenv("TESTER_JUDGE_DAEMON_READ") != "" && ownerDaemon.status != 200 {
			t.Errorf("FAIL %s: the owner's read of the private project's Legion daemon answered %s", v, ownerDaemon)
		}
		t.Logf("OBS %s owner reads the private fence -> %d %s; a missing project's fence -> %d %s", v, owner.status, tShort(string(owner.body)), missing.status, missing.code())
		if owner.status != 200 {
			t.Errorf("FAIL %s: the owner's read of the private project's fence answered %s", v, owner)
		}
		for _, other := range others {
			o := p.send(t, http.MethodGet, other, "", asUser(dispatchTestLogin))
			t.Logf("OBS %s owner reads %s -> %d", v, other, o.status)
			if o.status != 200 {
				t.Errorf("FAIL %s: the owner's read of %s answered %s, so it is no read of the project to compare with", v, other, o)
			}
		}
		for _, caller := range []struct {
			name string
			read func(path string) httpAnswer
		}{
			{"another person (bob)", func(path string) httpAnswer { return p.send(t, http.MethodGet, path, "", asUser("bob")) }},
			{"Q's daemon", func(path string) httpAnswer { return s.daemonWrite(t, Q, http.MethodGet, path, "", nil, "") }},
		} {
			f := caller.read(fence)
			d := caller.read(daemonRead)
			t.Logf("OBS %s %s: %s -> %d %s %s", v, caller.name, daemonRead, d.status, d.code(), tShort(string(d.body)))
			if os.Getenv("TESTER_JUDGE_DAEMON_READ") != "" && (d.status != http.StatusNotFound || d.code() != "PROJECT_NOT_FOUND") {
				t.Errorf("FAIL %s %s: the private project's Legion daemon read answered %s, want 404 PROJECT_NOT_FOUND as its fence and its documents answer", v, caller.name, d)
			}
			for _, other := range others {
				o := caller.read(other)
				t.Logf("OBS %s %s: fence read -> %d %s; %s -> %d %s", v, caller.name, f.status, f.code(), other, o.status, o.code())
				if f.status != o.status || f.code() != o.code() || f.status < 400 {
					t.Errorf("FAIL %s %s: the fence read answered %s, the project's read %s answered %s", v, caller.name, f, other, o)
				}
			}
		}
	}
}

// TestZZTesterUnfencedCut: a daemon write with no header while its project's fence is 0 passes
// the first check (unfenced); held behind the issue's owner lock, it sees the project's first raise
// to 1 land, and its own transaction is then refused 409 STALE_EPOCH, storing nothing.
func TestZZTesterUnfencedCut(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const R = servedFenceC
	p.createProject(t, R, "Tester's project "+R)
	issue, _ := p.createIssueIn(t, R, "Tester: an unfenced write cut by the first raise", "Body.\n")
	open0 := s.issueStatus(t, issue)
	ctx := context.Background()
	holder := lockIssue(t, s.database, issue)
	m := tMetrics(t, s)
	done := make(chan httpAnswer, 1)
	go func() {
		path := "/api/v1/issues/" + issue
		signed := s.daemon.Signed(t, http.MethodPatch, servedFenceOrigin+path, servedDaemonToken(R))
		h := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
		a, err := p.trySend(http.MethodPatch, path, tJSON(t, map[string]any{"status": "in_progress", "actor": servedDaemonActor(R)}), h)
		if err != nil {
			a = httpAnswer{status: -1, body: []byte(err.Error())}
		}
		done <- a
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	before := tSnap(t, s.database)
	s.raise(t, R, 1)
	t.Logf("OBS raised %s from 0 to 1 while its daemon's write with no header waits on the issue lock", R)
	afterRaise := tSnap(t, s.database)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	a := <-done
	d := tDelta(m, tMetrics(t, s))
	judged, background, detail := tDiff(afterRaise, tSnap(t, s.database))
	raised, _, _ := tDiff(before, afterRaise)
	t.Logf("OBS the unfenced write -> %d %s; counter %v; status %s; judged tables changed by the write %v (background %v); the raise changed %v", a.status, a.code(), d, s.issueStatus(t, issue), judged, background, raised)
	if a.status != 409 || a.code() != "STALE_EPOCH" || s.issueStatus(t, issue) != open0 || len(judged) != 0 ||
		!tSameDelta(d, map[string]int64{"request/unfenced": 1, "transaction/stale_epoch": 1}) {
		t.Errorf("FAIL the unfenced write cut by the first raise: %s counter %v judged %v\n%s", a, d, judged, detail)
	}
}

// TestZZTesterRaiseBusy: with the project's gate held shared by another transaction, a raise to a
// higher epoch gives up after its 5 s wait, 503 FENCE_BUSY with Retry-After 1, and the fence stays.
func TestZZTesterRaiseBusy(t *testing.T) {
	s := tStart(t, nil)
	const P = servedFenceA
	s.process.createProject(t, P, "Tester's project "+P)
	s.raise(t, P, 1)
	ctx := context.Background()
	holder, err := s.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`, int32(0x46454E43), P); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"v1", "v2"} {
		h := http.Header{}
		if v == "v2" {
			h.Set("Idempotency-Key", "tester-busy-raise")
		}
		start := time.Now()
		a := s.daemonWrite(t, P, http.MethodPut, "/api/"+v+"/projects/"+P+"/legion/fence", "", h, `{"epoch":2}`)
		took := time.Since(start)
		var epoch int64
		if err := s.database.Pool.QueryRow(ctx, `select epoch from legion_fences where project_key = $1`, P).Scan(&epoch); err != nil {
			t.Fatal(err)
		}
		t.Logf("OBS %s raise to 2 with the gate held -> %d %s Retry-After %q after %s; fence %d", v, a.status, a.code(), a.header.Get("Retry-After"), took.Round(time.Millisecond), epoch)
		if a.status != 503 || a.code() != "FENCE_BUSY" || a.header.Get("Retry-After") != "1" || epoch != 1 || took < 5*time.Second || took > 7*time.Second {
			t.Errorf("FAIL %s busy raise: %s after %s, fence %d; want 503 FENCE_BUSY, Retry-After 1, after 5 s to 7 s, fence 1", v, a, took, epoch)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	a := s.daemonWrite(t, P, http.MethodPut, "/api/v2/projects/"+P+"/legion/fence", "", http.Header{"Idempotency-Key": {"tester-busy-raise"}}, `{"epoch":2}`)
	t.Logf("OBS the v2 raise repeated under the same key once the gate is free -> %d %s", a.status, tShort(string(a.body)))
	if a.status != 200 {
		t.Errorf("FAIL the repeat of a busy raise under its key: %s, want it run again and 200", a)
	}
}

// TestZZTesterCrossProjectCut: P's daemon writes an issue of Q, held behind that issue's owner lock
// after its first check. A raise of P lands: the write's transaction is refused 409 STALE_EPOCH. A
// raise of Q alone lands instead: the write is stored. So the second check reads the writer's
// fence, not the fence of the issue's project.
func TestZZTesterCrossProjectCut(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P, Q = servedFenceA, servedFenceB
	p.createProject(t, P, "Tester's project "+P)
	p.createProject(t, Q, "Tester's project "+Q)
	s.raise(t, P, 2)
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		raise   func()
		want    int
		code    string
		counted map[string]int64
	}{
		{"P raised to 3", func() { s.raise(t, P, 3) }, 409, "STALE_EPOCH", map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1}},
		{"Q raised to 5, P unchanged", func() { s.raise(t, Q, 5) }, 200, "", map[string]int64{"request/passed": 1, "transaction/passed": 1}},
	} {
		issue, _ := p.createIssueIn(t, Q, "Tester: Q's issue written by P's daemon, "+c.name, "Body.\n")
		open0 := s.issueStatus(t, issue)
		var epoch int64
		if err := s.database.Pool.QueryRow(ctx, `select coalesce((select epoch from legion_fences where project_key = $1), 0)`, P).Scan(&epoch); err != nil {
			t.Fatal(err)
		}
		holder := lockIssue(t, s.database, issue)
		m := tMetrics(t, s)
		done := make(chan httpAnswer, 1)
		go func() {
			path := "/api/v1/issues/" + issue
			signed := s.daemon.Signed(t, http.MethodPatch, servedFenceOrigin+path, servedDaemonToken(P))
			h := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}, tEpochHeader: {fmt.Sprintf("%s/%d", P, epoch)}}
			a, err := p.trySend(http.MethodPatch, path, tJSON(t, map[string]any{"status": "in_progress", "actor": servedDaemonActor(P)}), h)
			if err != nil {
				a = httpAnswer{status: -1, body: []byte(err.Error())}
			}
			done <- a
		}()
		storetest.WaitForLockWaiters(t, holder, 1)
		c.raise()
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		a := <-done
		d := tDelta(m, tMetrics(t, s))
		status := s.issueStatus(t, issue)
		t.Logf("OBS P's daemon at %s/%d writing Q's issue, %s while it waits -> %d %s; counter %v; status %s (was %s)", P, epoch, c.name, a.status, a.code(), d, status, open0)
		stored := status == "in_progress"
		if a.status != c.want || a.code() != c.code || !tSameDelta(d, c.counted) || stored != (c.want == 200) {
			t.Errorf("FAIL %s: %s counter %v status %s", c.name, a, d, status)
		}
	}
}

// TestZZTesterMalformedHeaderIgnored: a person's write and a daemon's read that carry a Legion-Epoch
// that does not parse are served as today; the person's write is counted ignored, the read nowhere.
func TestZZTesterMalformedHeaderIgnored(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	s.raise(t, P, 2)
	issue, _ := p.createIssueIn(t, P, "Tester: a person's write with a bad header", "Body.\n")
	for _, bad := range []string{"garbage", "FENCEB/0", P + "/2, " + P + "/2"} {
		h := asUser(dispatchTestLogin)
		h.Set(tEpochHeader, bad)
		m := tMetrics(t, s)
		a := p.send(t, http.MethodPatch, "/api/v1/issues/"+issue, tJSON(t, map[string]any{"title": "Retitled with header " + bad}), h)
		d := tDelta(m, tMetrics(t, s))
		t.Logf("OBS person's PATCH with Legion-Epoch %q -> %d %s; counter %v", bad, a.status, a.code(), d)
		if a.status != 200 || !tSameDelta(d, map[string]int64{"request/ignored": 1}) {
			t.Errorf("FAIL person's write with %q: %s counter %v", bad, a, d)
		}
		m = tMetrics(t, s)
		g := s.daemonWrite(t, P, http.MethodGet, "/api/v1/issues/"+issue, bad, nil, "")
		d = tDelta(m, tMetrics(t, s))
		t.Logf("OBS daemon GET with Legion-Epoch %q -> %d %s; counter %v", bad, g.status, g.code(), d)
		if g.status != 200 || len(d) != 0 {
			t.Errorf("FAIL daemon read with %q: %s counter %v", bad, g, d)
		}
	}
}

// TestZZTesterPublicFenceRead: a public project's fence is answered to callers other than its
// creator who may read it: another person, and another project's daemon.
func TestZZTesterPublicFenceRead(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P, Q = servedFenceA, servedFenceB
	p.createProject(t, P, "Tester's project "+P)
	p.createProject(t, Q, "Tester's project "+Q)
	s.raise(t, P, 4)
	for _, v := range []string{"v1", "v2"} {
		path := "/api/" + v + "/projects/" + P + "/legion/fence"
		for _, caller := range []struct {
			name string
			read func() httpAnswer
		}{
			{"another person (bob)", func() httpAnswer { return p.send(t, http.MethodGet, path, "", asUser("bob")) }},
			{"Q's daemon", func() httpAnswer { return s.daemonWrite(t, Q, http.MethodGet, path, "", nil, "") }},
		} {
			a := caller.read()
			var f struct {
				Project  string  `json:"project"`
				Epoch    int64   `json:"epoch"`
				RaisedBy *string `json:"raised_by"`
			}
			_ = json.Unmarshal(a.body, &f)
			t.Logf("OBS %s %s reads the public project's fence -> %d %s", v, caller.name, a.status, tShort(string(a.body)))
			if a.status != 200 || f.Project != P || f.Epoch != 4 || f.RaisedBy == nil || *f.RaisedBy != "legion-daemon:"+P {
				t.Errorf("FAIL %s %s reading the public fence: %s", v, caller.name, a)
			}
		}
	}
}

// TestZZTesterRecordsAfterRaise drives the records an issue create writes after its commit, each in
// a transaction of its own: the near-copy gate's near_copy_checks row and the related-item check's
// related_checks row (each tried once more in the background when its first attempt runs out of
// time), and its write_suggestions rows. A table lock holds the record back until a raise of the
// daemon's project has returned; then it must not commit (R1: after a raise returns, no transaction
// of an older epoch commits). The same steps for a person's create, and for the daemon's create at
// the raised epoch with no raise between, must land every record: they show that the lock and the
// timing leave the record able to land, so a missing row is the fence's doing.
func TestZZTesterRecordsAfterRaise(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	ctx := context.Background()
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	const words = "Quillwort zymurgy gyroscope"
	var seeds []string
	for i, extra := range []string{"harbour ledger", "orchard census", "lantern survey"} {
		k, _ := p.createIssueIn(t, P, fmt.Sprintf("%s %s %d", words, extra, i), words+" "+extra+" notes.\n")
		seeds = append(seeds, k)
	}
	deadline := time.Now().Add(90 * time.Second)
	for {
		var n int
		if err := s.database.Pool.QueryRow(ctx, `select count(distinct issue_key) from search_items where issue_key = any($1)`, seeds).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n >= len(seeds) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("search_items holds %d of the %d seeds after 90 s", n, len(seeds))
		}
		time.Sleep(200 * time.Millisecond)
	}
	epoch := int64(2)
	s.raise(t, P, epoch)

	create := func(daemon bool, at int64, title string) httpAnswer {
		body := tJSON(t, map[string]any{"project": P, "title": title, "spec": words + " " + title + " body.\n", "force": true})
		var h http.Header
		if daemon {
			body = tJSON(t, map[string]any{"project": P, "title": title, "spec": words + " " + title + " body.\n", "force": true, "actor": servedDaemonActor(P)})
			signed := s.daemon.Signed(t, http.MethodPost, servedFenceOrigin+"/api/v1/issues", servedDaemonToken(P))
			h = http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}, tEpochHeader: {fmt.Sprintf("%s/%d", P, at)}}
		} else {
			h = asUser(dispatchTestLogin)
		}
		a, err := p.trySend(http.MethodPost, "/api/v1/issues", body, h)
		if err != nil {
			a = httpAnswer{status: -1, body: []byte(err.Error())}
		}
		return a
	}
	keyOf := func(a httpAnswer) string {
		var issue struct {
			Key         string `json:"key"`
			Suggestions struct {
				Related []json.RawMessage `json:"related"`
			} `json:"suggestions"`
		}
		_ = json.Unmarshal(a.body, &issue)
		return issue.Key
	}
	waiting := func(table string) int {
		var n int
		if err := s.database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query ilike '%insert into '||$1||'%'`, table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	rows := func(issue string) (nc, rc, ws int) {
		if err := s.database.Pool.QueryRow(ctx, `select
			(select count(*) from near_copy_checks where issue_key = $1),
			(select count(*) from related_checks where source_issue_key = $1),
			(select count(*) from write_suggestions where source_issue_key = $1)`, issue).Scan(&nc, &rc, &ws); err != nil {
			t.Fatal(err)
		}
		return nc, rc, ws
	}
	settle := func(tables ...string) {
		end := time.Now().Add(40 * time.Second)
		for {
			n := 0
			for _, table := range tables {
				n += waiting(table)
			}
			var active int
			if err := s.database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database()
				and state <> 'idle' and (query ilike '%near_copy_checks%' or query ilike '%related_checks%' or query ilike '%write_suggestions%')
				and pid <> pg_backend_pid()`).Scan(&active); err != nil {
				t.Fatal(err)
			}
			if n == 0 && active == 0 {
				break
			}
			if time.Now().After(end) {
				t.Errorf("records still waiting after 40 s: %d waiters, %d active", n, active)
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		time.Sleep(time.Second)
	}
	lock := func(tables string) pgx.Tx {
		holder, err := s.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holder.Exec(ctx, `lock table `+tables+` in share mode`); err != nil {
			t.Fatal(err)
		}
		return holder
	}

	// Part A: the retried records. Both tables are locked through the create and its answer, so
	// each record's first attempt runs out of its second and is tried again in the background,
	// where it waits on the lock until the raise has returned.
	for i, c := range []struct {
		name   string
		daemon bool
		raise  bool
	}{
		{"the daemon's create, raised past while its records wait", true, true},
		{"a person's create, the project raised while its records wait", false, true},
		{"the daemon's create at the raised epoch, no raise", true, false},
	} {
		holder := lock("near_copy_checks, related_checks")
		at := epoch
		a := create(c.daemon, at, fmt.Sprintf("retried records %d", i))
		key := keyOf(a)
		ncw, rcw := waiting("near_copy_checks"), waiting("related_checks")
		if a.status != 201 || key == "" {
			_ = holder.Rollback(ctx)
			t.Fatalf("FAIL %s: the create answered %s", c.name, a)
		}
		nc0, rc0, ws0 := rows(key)
		raisedAt := ""
		if c.raise {
			epoch++
			start := time.Now()
			s.raise(t, P, epoch)
			raisedAt = fmt.Sprintf("raised %s to %d in %s, ", P, epoch, time.Since(start).Round(time.Millisecond))
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		settle("near_copy_checks", "related_checks")
		nc, rc, ws := rows(key)
		t.Logf("OBS A %s (Legion-Epoch %s/%d where the daemon's): 201 %s; at the answer near_copy_checks waiters %d, related_checks waiters %d, rows %d/%d/%d; %sthen the lock released: near_copy_checks %d, related_checks %d, write_suggestions %d",
			c.name, P, at, key, ncw, rcw, nc0, rc0, ws0, raisedAt, nc, rc, ws)
		if ncw < 1 || rcw < 1 {
			t.Errorf("INCONCLUSIVE A %s: want a waiting retry of each record at the answer, got near_copy_checks %d related_checks %d", c.name, ncw, rcw)
		}
		want := 1
		if c.daemon && c.raise {
			want = 0
		}
		if nc != want || rc != want {
			t.Errorf("FAIL A %s: after the lock released, near_copy_checks %d and related_checks %d rows of %s, want %d each", c.name, nc, rc, key, want)
		}
	}

	// Part B: the suggestions. Only write_suggestions is locked; the moment its insert waits, the
	// project is raised and the lock let go, inside the batch's one second.
	for i, c := range []struct {
		name   string
		daemon bool
		raise  bool
	}{
		{"the daemon's create, raised past while its suggestions wait", true, true},
		{"a person's create, the project raised while its suggestions wait", false, true},
		{"the daemon's create at the raised epoch, no raise", true, false},
	} {
		holder := lock("write_suggestions")
		at := epoch
		done := make(chan httpAnswer, 1)
		go func() { done <- create(c.daemon, at, fmt.Sprintf("suggested records %d", i)) }()
		end := time.Now().Add(60 * time.Second)
		for waiting("write_suggestions") == 0 {
			if time.Now().After(end) {
				_ = holder.Rollback(ctx)
				t.Fatalf("INCONCLUSIVE B %s: no insert into write_suggestions waited within 60 s (answer: %v)", c.name, <-done)
			}
			time.Sleep(2 * time.Millisecond)
		}
		seen := time.Now()
		raisedAt := ""
		if c.raise {
			epoch++
			s.raise(t, P, epoch)
			raisedAt = fmt.Sprintf("raised %s to %d, ", P, epoch)
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		released := time.Since(seen)
		a := <-done
		key := keyOf(a)
		if a.status != 201 || key == "" {
			t.Fatalf("FAIL %s: the create answered %s", c.name, a)
		}
		settle("write_suggestions", "related_checks")
		nc, rc, ws := rows(key)
		related := tRelatedCount(a.body)
		t.Logf("OBS B %s (Legion-Epoch %s/%d where the daemon's): 201 %s offering %d related; %sthe lock released %s after the insert waited; near_copy_checks %d, related_checks %d, write_suggestions %d",
			c.name, P, at, key, related, raisedAt, released.Round(time.Millisecond), nc, rc, ws)
		if released > 900*time.Millisecond {
			t.Errorf("INCONCLUSIVE B %s: the lock let go %s after the insert waited, past the batch's second", c.name, released)
		}
		if related <= 0 {
			t.Errorf("INCONCLUSIVE B %s: the check offered no related item, so no suggestion row is owed", c.name)
		}
		if c.daemon && c.raise {
			if ws != 0 || rc != 0 {
				t.Errorf("FAIL B %s: write_suggestions %d and related_checks %d rows of %s committed after the raise returned, want none", c.name, ws, rc, key)
			}
		} else if ws != related || rc != 1 {
			t.Errorf("FAIL B %s: write_suggestions %d (want %d) and related_checks %d (want 1) rows of %s", c.name, ws, related, rc, key)
		}
	}
}

// tRelatedCount is how many related items a write's answer offers: the length of the "related" list
// of the first "suggestions" object found in it, at any depth (an issue create carries it under
// its advice).
func tRelatedCount(body []byte) int {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return -1
	}
	var find func(v any) int
	find = func(v any) int {
		switch x := v.(type) {
		case map[string]any:
			if sug, ok := x["suggestions"].(map[string]any); ok {
				if rel, ok := sug["related"].([]any); ok {
					return len(rel)
				}
			}
			for _, child := range x {
				if n := find(child); n >= 0 {
					return n
				}
			}
		case []any:
			for _, child := range x {
				if n := find(child); n >= 0 {
					return n
				}
			}
		}
		return -1
	}
	return find(v)
}

// tModelStub is an Anthropic Messages service on loopback over plain HTTP for the command bar's
// model group (DISPATCH_COMMAND_BAR_MODEL_*), which the going run's answerer calls: it answers each
// POST /v1/messages at once with a streamed structured Final that draws no block, and counts them.
type tModelStub struct {
	endpoint, key string
	mu            sync.Mutex
	calls         int
}

func tStartModelStub(t *testing.T) *tModelStub {
	t.Helper()
	m := &tModelStub{}
	final, err := json.Marshal(map[string]any{"answer": "Dispatch holds no answer.", "block": map[string]any{"kind": "none", "title": "", "spec": ""}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/v1/messages") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"not_found_error","message":"the stub serves POST /v1/messages alone"}}`)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		m.mu.Lock()
		m.calls++
		m.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []map[string]any{
			{"type": "message_start", "message": map[string]any{"id": "msg_stub", "type": "message", "role": "assistant", "model": "stub-model",
				"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 10, "output_tokens": 1}}},
			{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
			{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": string(final)}},
			{"type": "content_block_stop", "index": 0},
			{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 20}},
			{"type": "message_stop"},
		} {
			b, _ := json.Marshal(event)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], b)
		}
	}))
	t.Cleanup(server.Close)
	m.endpoint = server.URL
	m.key = writeFile(t, "model-key", "stub-key\n")
	return m
}

// count is how many model calls the stub has answered.
func (m *tModelStub) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

// TestZZTesterGoingRunAfterRaise keeps the run's committed 201 row while a raise refuses its later
// source/post CTE, search record and frame transactions. A share lock on search_records and
// going_request_posts holds the source/post statement and search insert until the raise returns.
// The stale run must finish its refusal path within 60 s, store no source, post, frame or terminal
// row, and leave its going_requests row unchanged. A person's run under the same raise and a
// daemon's run with no intervening raise must store sources, posts, search and a terminal frame.
//
// Since INFRA-1588 S3 (f66e23fd8df, in #6854 through its merge of main) the card's answerer makes
// one search, the server's own seeding search, before its first model call, and offers the model
// no tool; its model group is DISPATCH_COMMAND_BAR_MODEL_*. A held model call has no search behind
// it, so the run's records are what is held.
func TestZZTesterGoingRunAfterRaise(t *testing.T) {
	model := tStartModelStub(t)
	served := newServedFence(t, storetest.Open(t))
	env := served.settings(t)
	for k, v := range map[string]string{
		"DISPATCH_COMMAND_BAR_MODEL_KIND": "anthropic", "DISPATCH_COMMAND_BAR_MODEL_ENDPOINT": model.endpoint,
		"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT": "stub-model", "DISPATCH_COMMAND_BAR_MODEL_KEY_FILE": model.key,
		"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE": "1000000",
	} {
		env[k] = v
	}
	if ctl := os.Getenv("TESTER_CTL"); ctl != "" {
		env["TESTER_CTL"] = ctl
		t.Logf("CONTROL BUILD: TESTER_CTL=%s", ctl)
	}
	tServe(t, served, dispatchOptions{SettleDelay: time.Hour, Env: env})
	s := served
	t.Cleanup(func() {
		if t.Failed() || os.Getenv("TESTER_DUMP") != "" {
			out := s.process.Output.String()
			if len(out) > 20000 {
				out = out[len(out)-20000:]
			}
			t.Logf("Dispatch's output (tail):\n%s", out)
		}
	})
	p := s.process
	ctx := context.Background()
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	const words = "quillwort zymurgy gyroscope"
	issue, _ := p.createIssueIn(t, P, "Quillwort zymurgy gyroscope notes", "Quillwort zymurgy gyroscope.\n")
	for i := 0; i < 3; i++ {
		p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", tJSON(t, map[string]any{"body": fmt.Sprintf("Quillwort zymurgy gyroscope comment %d.", i)}), http.StatusCreated)
	}
	deadline := time.Now().Add(90 * time.Second)
	for {
		var n int
		if err := s.database.Pool.QueryRow(ctx, `select count(*) from search_items where kind = 'comment' and issue_key = $1`, issue).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("search_items holds %d of the 3 comments after 90 s", n)
		}
		time.Sleep(200 * time.Millisecond)
	}
	epoch := int64(2)
	s.raise(t, P, epoch)
	ask := func(daemon bool, at int64) httpAnswer {
		body := tJSON(t, map[string]any{"words": words, "project": P})
		var h http.Header
		if daemon {
			signed := s.daemon.Signed(t, http.MethodPost, servedFenceOrigin+"/api/v2/going-requests", servedDaemonToken(P))
			h = http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}, tEpochHeader: {fmt.Sprintf("%s/%d", P, at)}}
		} else {
			h = asUser(dispatchTestLogin)
		}
		a, err := p.trySend(http.MethodPost, "/api/v2/going-requests", body, h)
		if err != nil {
			a = httpAnswer{status: -1, body: []byte(err.Error())}
		}
		return a
	}
	count := func(q string, args ...any) int {
		var n int
		if err := s.database.Pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	waiting := func(table string) int {
		return count(`select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query ilike '%insert into '||$1||'%'`, table)
	}
	ending := func(id string) string {
		var end string
		if err := s.database.Pool.QueryRow(ctx, `select coalesce(string_agg(name || ' ' || data::text, ', '), '')
			from going_events where request_id = $1::uuid and name in ('end', 'error')`, id).Scan(&end); err != nil {
			t.Fatal(err)
		}
		return end
	}
	requestRow := func(id string) string {
		var row string
		if err := s.database.Pool.QueryRow(ctx, `select r::text from going_requests r where id = $1::uuid`, id).Scan(&row); err != nil {
			t.Fatalf("read the committed going_requests row %s: %v", id, err)
		}
		return row
	}
	finished := func(id string) bool {
		for _, line := range strings.Split(p.Output.String(), "\n") {
			var record struct {
				Message string `json:"msg"`
				Aid     string `json:"aid"`
				Run     string `json:"run"`
			}
			if json.Unmarshal([]byte(line), &record) == nil && record.Message == "dispatch: model aid run" && record.Aid == "bar-card" && record.Run == id {
				return true
			}
			if strings.Contains(line, "dispatch: model aid run") && strings.Contains(line, "aid=bar-card") && strings.Contains(line, "run="+id) {
				return true
			}
		}
		return false
	}
	for _, c := range []struct {
		name   string
		daemon bool
		raise  bool
	}{
		{"the daemon's run, raised past while its records wait", true, true},
		{"a person's run, the project raised while its records wait", false, true},
		{"the daemon's run at the raised epoch, no raise", true, false},
	} {
		holder, err := s.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holder.Exec(ctx, `lock table search_records, going_request_posts in share mode`); err != nil {
			t.Fatal(err)
		}
		records0 := count(`select count(*) from search_records`)
		calls0 := model.count()
		at := epoch
		a := ask(c.daemon, at)
		var run struct {
			ID        string    `json:"id"`
			Project   string    `json:"project"`
			Words     string    `json:"words"`
			CreatedAt time.Time `json:"created_at"`
			EndsAt    time.Time `json:"ends_at"`
		}
		if a.status != 201 || json.Unmarshal(a.body, &run) != nil || run.ID == "" || run.Project != P || run.Words != words || run.CreatedAt.IsZero() || !run.EndsAt.After(run.CreatedAt) {
			_ = holder.Rollback(ctx)
			t.Fatalf("FAIL %s: the going request answered %s", c.name, a)
		}
		request0 := requestRow(run.ID)
		if n := count(`select count(*) from going_requests where id = $1::uuid and project = $2 and words = $3`, run.ID, P, words); n != 1 {
			_ = holder.Rollback(ctx)
			t.Fatalf("INCONCLUSIVE %s: the 201 did not commit its going_requests row", c.name)
		}
		var sourcesWaiting, postsWaiting, recordsWaiting int
		for end := time.Now().Add(60 * time.Second); ; {
			sourcesWaiting, postsWaiting, recordsWaiting = waiting("going_request_sources"), waiting("going_request_posts"), waiting("search_records")
			if sourcesWaiting >= 1 && postsWaiting >= 1 && recordsWaiting >= 1 {
				break
			}
			if time.Now().After(end) {
				_ = holder.Rollback(ctx)
				t.Fatalf("INCONCLUSIVE %s: 60 s after the 201, %d inserts into going_request_sources, %d into going_request_posts and %d into search_records wait on the lock, want one of each (run ending %q)",
					c.name, sourcesWaiting, postsWaiting, recordsWaiting, ending(run.ID))
			}
			time.Sleep(5 * time.Millisecond)
		}
		posts0 := count(`select count(*) from going_request_posts where request_id = $1::uuid`, run.ID)
		sources0 := count(`select count(*) from going_request_sources where request_id = $1::uuid`, run.ID)
		recordsHeld := count(`select count(*) from search_records`)
		frames0 := count(`select count(*) from going_events where request_id = $1::uuid`, run.ID)
		if sources0 != 0 || posts0 != 0 || frames0 != 0 {
			_ = holder.Rollback(ctx)
			t.Fatalf("INCONCLUSIVE %s: the barrier left sources %d, posts %d and frames %d, want zero", c.name, sources0, posts0, frames0)
		}
		checks0 := tMetrics(t, s)
		raised := ""
		if c.raise {
			epoch++
			start := time.Now()
			s.raise(t, P, epoch)
			raised = fmt.Sprintf("raised %s to %d in %s, ", P, epoch, time.Since(start).Round(time.Millisecond))
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(60 * time.Second); ; {
			drained := waiting("going_request_sources")+waiting("going_request_posts")+waiting("search_records") == 0
			complete := ending(run.ID) != ""
			if c.daemon && c.raise {
				complete = finished(run.ID) && tDelta(checks0, tMetrics(t, s))["transaction/stale_epoch"] >= 2
			}
			if drained && complete {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("INCONCLUSIVE %s: 60 s after the lock was let go the run did not finish its expected terminal/refusal path or a business record still waits (finished %v, ending %q, counter %v)",
					c.name, finished(run.ID), ending(run.ID), tDelta(checks0, tMetrics(t, s)))
			}
			time.Sleep(50 * time.Millisecond)
		}
		time.Sleep(2 * time.Second) // the seeding search's detached record settles
		posts1 := count(`select count(*) from going_request_posts where request_id = $1::uuid`, run.ID)
		sources1 := count(`select count(*) from going_request_sources where request_id = $1::uuid`, run.ID)
		records1 := count(`select count(*) from search_records`)
		frames1 := count(`select count(*) from going_events where request_id = $1::uuid`, run.ID)
		calls := model.count() - calls0
		t.Logf("OBS %s (Legion-Epoch %s/%d where the daemon's): 201 run %s; records held: sources/posts/search waiting %d/%d/%d; rows sources/posts/search %d/%d/%d (%d search at the ask), frames %d; %sthen the lock released: sources/posts/search %d/%d/%d, frames %d, model calls %d, finished %v, ending %s, counter %v",
			c.name, P, at, run.ID, sourcesWaiting, postsWaiting, recordsWaiting, sources0, posts0, recordsHeld, records0, frames0, raised, sources1, posts1, records1, frames1, calls, finished(run.ID), tShort(ending(run.ID)), tDelta(checks0, tMetrics(t, s)))
		if request1 := requestRow(run.ID); request1 != request0 {
			t.Errorf("FAIL %s: the 201's committed going_requests row changed: %s -> %s", c.name, request0, request1)
		}
		if c.daemon && c.raise {
			if sources1 != sources0 || posts1 != posts0 || records1 != records0 || frames1 != frames0 || ending(run.ID) != "" || calls != 0 {
				t.Errorf("FAIL %s: after the raise returned, sources %d -> %d, posts %d -> %d, search %d -> %d, frames %d -> %d, ending %q, model calls %d; want no post-raise business write or model call", c.name, sources0, sources1, posts0, posts1, records0, records1, frames0, frames1, ending(run.ID), calls)
			}
		} else if sources1 <= sources0 || posts1 <= posts0 || records1 != records0+1 || calls == 0 || ending(run.ID) == "" {
			t.Errorf("FAIL %s: sources %d -> %d and posts %d -> %d (want more of both), search %d -> %d (want one more), model calls %d (want some), ending %q (want terminal)", c.name, sources0, sources1, posts0, posts1, records0, records1, calls, ending(run.ID))
		}
	}
}

// TestZZTesterRoleHolderDrift is the tester's drive of R4 over a drifted set: a session in the
// by-session set with no row in issue_role_holders, the state a roll leaves. The routes answer the
// by-session fold, so a write that clears it changes the answered set: the revision must rise by
// one, and a later write naming the old revision must be refused.
func TestZZTesterRoleHolderDrift(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	actor := servedDaemonActor(P)
	for _, route := range []struct{ version, path string }{{"v1", "/api/v1/issues/%s/role-holders"}, {"v2", "/api/v2/issues/%s/role-holder-set"}} {
		t.Run(route.version, func(t *testing.T) {
			issue, _ := p.createIssueIn(t, P, "Tester drift "+route.version, "Body.\n")
			path := fmt.Sprintf(route.path, issue)
			read := func(t *testing.T) (int64, string) {
				t.Helper()
				a := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
				var set tRH
				if err := json.Unmarshal(a.body, &set); err != nil || a.status != 200 || set.Revision == nil {
					t.Fatalf("read %s: %s (%v)", path, a, err)
				}
				return *set.Revision, tPairs(set)
			}
			put := func(t *testing.T, expected int64) (httpAnswer, *int64, string) {
				t.Helper()
				body := map[string]any{"holders": []map[string]string{}, "actor": actor, "expected_revision": expected}
				a := s.daemonWrite(t, P, http.MethodPut, path, "", nil, tJSON(t, body))
				var set tRH
				_ = json.Unmarshal(a.body, &set)
				return a, set.Revision, tPairs(set)
			}
			if _, err := s.database.Pool.Exec(context.Background(), `
				insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at)
				values ($1, 'tester', 'ses-o', '', false, now())`, issue); err != nil {
				t.Fatalf("drift: %v", err)
			}
			var legacy int
			if err := s.database.Pool.QueryRow(context.Background(), `select count(*) from issue_role_holders where issue_key = $1`, issue).Scan(&legacy); err != nil {
				t.Fatal(err)
			}
			r0, p0 := read(t)
			t.Logf("OBS %s drifted set: legacy rows %d, read revision %d pairs %q", route.version, legacy, r0, p0)
			if legacy != 0 || p0 != "tester=ses-o" {
				t.Fatalf("INCONCLUSIVE the drift did not hold: legacy %d, read %q", legacy, p0)
			}
			a, ar, ap := put(t, r0)
			r1, p1 := read(t)
			t.Logf("OBS %s PUT of no holder naming %d over the drifted set -> %d answer revision %v pairs %q; read %d %q", route.version, r0, a.status, deref(ar), ap, r1, p1)
			if a.status != 200 || ar == nil || *ar != r0+1 || r1 != r0+1 || p1 != "" {
				t.Errorf("FAIL %s the answered set changed (%q -> %q) and the revision went %d -> %d (answer %v), want %d", route.version, p0, p1, r0, r1, deref(ar), r0+1)
			}
			b, _, _ := put(t, r0)
			r2, p2 := read(t)
			t.Logf("OBS %s PUT of no holder naming the old revision %d -> %d %s; read %d %q", route.version, r0, b.status, b.code(), r2, p2)
			if b.status != http.StatusConflict || b.code() != "ROLE_HOLDERS_CHANGED" || r2 != r1 {
				t.Errorf("FAIL %s a PUT naming the revision before the clearing answered %s, want 409 ROLE_HOLDERS_CHANGED and nothing stored", route.version, b)
			}
		})
	}
}

// TestZZTesterRoleHolderDriftRepair is the tester's drive of R4's "no other write" over a drifted
// set: a session in the by-session set with no row in issue_role_holders. A PUT that names the
// answered set again repairs the stored copy and changes no answered pair, so the revision must
// stay, and a second PUT naming it must be taken. An unmarked write of issue_role_holders, as an
// earlier build makes, then changes the set through the mirror and must raise it by one.
func TestZZTesterRoleHolderDriftRepair(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	actor := servedDaemonActor(P)
	for _, route := range []struct{ version, path string }{{"v1", "/api/v1/issues/%s/role-holders"}, {"v2", "/api/v2/issues/%s/role-holder-set"}} {
		t.Run(route.version, func(t *testing.T) {
			issue, _ := p.createIssueIn(t, P, "Tester drift repair "+route.version, "Body.\n")
			path := fmt.Sprintf(route.path, issue)
			read := func(t *testing.T) (int64, string) {
				t.Helper()
				a := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
				var set tRH
				if err := json.Unmarshal(a.body, &set); err != nil || a.status != 200 || set.Revision == nil {
					t.Fatalf("read %s: %s (%v)", path, a, err)
				}
				return *set.Revision, tPairs(set)
			}
			legacyRows := func(t *testing.T) string {
				t.Helper()
				rows, err := s.database.Pool.Query(context.Background(), `select role || '=' || session from issue_role_holders where issue_key = $1 order by role`, issue)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var out []string
				for rows.Next() {
					var v string
					if err := rows.Scan(&v); err != nil {
						t.Fatal(err)
					}
					out = append(out, v)
				}
				return strings.Join(out, ",")
			}
			put := func(t *testing.T, expected int64) (httpAnswer, *int64, string) {
				t.Helper()
				body := map[string]any{"holders": []map[string]string{{"role": "tester", "session": "ses-o"}}, "actor": actor, "expected_revision": expected}
				a := s.daemonWrite(t, P, http.MethodPut, path, "", nil, tJSON(t, body))
				var set tRH
				_ = json.Unmarshal(a.body, &set)
				return a, set.Revision, tPairs(set)
			}
			if _, err := s.database.Pool.Exec(context.Background(), `
				insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at)
				values ($1, 'tester', 'ses-o', '', false, now())`, issue); err != nil {
				t.Fatalf("drift: %v", err)
			}
			l0 := legacyRows(t)
			r0, p0 := read(t)
			t.Logf("OBS %s drifted set: legacy rows %q, read revision %d pairs %q", route.version, l0, r0, p0)
			if l0 != "" || p0 != "tester=ses-o" {
				t.Fatalf("INCONCLUSIVE the drift did not hold: legacy %q, read %q", l0, p0)
			}
			a, ar, ap := put(t, r0)
			r1, p1 := read(t)
			l1 := legacyRows(t)
			t.Logf("OBS %s PUT of the answered set tester=ses-o naming %d over the drifted set -> %d answer revision %v pairs %q; read %d %q; legacy rows %q", route.version, r0, a.status, deref(ar), ap, r1, p1, l1)
			if a.status != 200 || ar == nil || *ar != r0 || r1 != r0 || p1 != p0 {
				t.Errorf("FAIL %s a PUT that keeps the answered set %q (stored copy %q -> %q) answered %d with revision %v and left it at %d, want 200 and the revision unchanged at %d", route.version, p0, l0, l1, a.status, deref(ar), r1, r0)
			}
			b, br, _ := put(t, r0)
			r2, p2 := read(t)
			t.Logf("OBS %s second PUT of the same set naming %d -> %d %s answer revision %v; read %d %q", route.version, r0, b.status, b.code(), deref(br), r2, p2)
			if b.status != 200 || r2 != r1 || p2 != p0 {
				t.Errorf("FAIL %s a second PUT of the unchanged set naming revision %d answered %s and left revision %d, want 200 and revision %d", route.version, r0, b, r2, r1)
			}
			if _, err := s.database.Pool.Exec(context.Background(), `insert into issue_role_holders (issue_key, role, session) values ($1, 'reviewer', 'ses-x-earlier-build')`, issue); err != nil {
				t.Fatalf("an earlier build's write: %v", err)
			}
			r3, p3 := read(t)
			t.Logf("OBS %s an unmarked insert into issue_role_holders (reviewer=ses-x-earlier-build) -> read %d %q (was %d %q)", route.version, r3, p3, r2, p2)
			if r3 != r2+1 || !strings.Contains(p3, "reviewer=ses-x-earlier-build") {
				t.Errorf("FAIL %s an earlier build's unmarked write changed the set to %q and the revision %d -> %d, want %d", route.version, p3, r2, r3, r2+1)
			}
		})
	}
}

// TestZZTesterRoleHolderSessionTrigger is the tester's drive of R4 for writes of the by-session
// set that carry no mark of this build, as an earlier build's do: over a drifted set (a session in
// the by-session set with no row in issue_role_holders), an update of a holder's claim alone and a
// reset of its works_step change no answered pair and must raise nothing; a publication of [] by
// such a build, a delete of the by-session rows, clears the answered set and must raise it once.
func TestZZTesterRoleHolderSessionTrigger(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	for _, route := range []struct{ version, path string }{{"v1", "/api/v1/issues/%s/role-holders"}, {"v2", "/api/v2/issues/%s/role-holder-set"}} {
		t.Run(route.version, func(t *testing.T) {
			issue, _ := p.createIssueIn(t, P, "Tester session trigger "+route.version, "Body.\n")
			path := fmt.Sprintf(route.path, issue)
			read := func(t *testing.T) (int64, string) {
				t.Helper()
				a := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
				var set tRH
				if err := json.Unmarshal(a.body, &set); err != nil || a.status != 200 || set.Revision == nil {
					t.Fatalf("read %s: %s (%v)", path, a, err)
				}
				return *set.Revision, tPairs(set)
			}
			exec := func(t *testing.T, what, sql string) {
				t.Helper()
				tag, err := s.database.Pool.Exec(context.Background(), sql, issue)
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				if tag.RowsAffected() != 1 {
					t.Fatalf("INCONCLUSIVE %s changed %d rows, want 1", what, tag.RowsAffected())
				}
			}
			exec(t, "drift", `insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at)
				values ($1, 'tester', 'ses-o', 'claim-0', true, now())`)
			r0, p0 := read(t)
			t.Logf("OBS %s drifted set: read revision %d pairs %q", route.version, r0, p0)
			if p0 != "tester=ses-o" {
				t.Fatalf("INCONCLUSIVE the drift did not hold: read %q", p0)
			}
			exec(t, "claim-only update", `update issue_role_session_holders set claim = 'claim-1' where issue_key = $1 and session = 'ses-o'`)
			r1, p1 := read(t)
			t.Logf("OBS %s an unmarked claim-only update -> read %d %q (was %d)", route.version, r1, p1, r0)
			if r1 != r0 || p1 != p0 {
				t.Errorf("FAIL %s an update of a holder's claim alone moved the revision %d -> %d (pairs %q), want it unchanged", route.version, r0, r1, p1)
			}
			exec(t, "works_step reset", `update issue_role_session_holders set works_step = false where issue_key = $1 and session = 'ses-o'`)
			r2, p2 := read(t)
			t.Logf("OBS %s an unmarked works_step reset -> read %d %q (was %d)", route.version, r2, p2, r1)
			if r2 != r1 || p2 != p1 {
				t.Errorf("FAIL %s a reset of a holder's works_step moved the revision %d -> %d (pairs %q), want it unchanged", route.version, r1, r2, p2)
			}
			exec(t, "an earlier build's publication of []", `delete from issue_role_session_holders where issue_key = $1`)
			r3, p3 := read(t)
			t.Logf("OBS %s an unmarked delete of the by-session set -> read %d %q (was %d %q)", route.version, r3, p3, r2, p2)
			if r3 != r2+1 || p3 != "" {
				t.Errorf("FAIL %s an earlier build's publication of [] over the drifted set left the set %q at revision %d (was %d), want it empty at %d", route.version, p3, r3, r2, r2+1)
			}
		})
	}
}

// TestZZTesterCloseRefusedAtCommit drives a deposed daemon's close whose own settlement is refused
// at its commit: the settlement passes the fence's first check, waits on a lock of
// artifact_versions, the project is raised past the close's epoch, and the lock is released. The
// close must answer 409 STALE_EPOCH and store nothing: no new spec version, the issue still open.
// The second case gives the room a block with no id, so the settlement stamps it into the room
// before its commit, and its refusal fails the room: the close must still answer 409.
func TestZZTesterCloseRefusedAtCommit(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	for _, tc := range []struct {
		name, project string
		unstamped     bool
	}{{"plain", servedFenceA, false}, {"a block with no id", servedFenceB, true}} {
		t.Run(tc.name, func(t *testing.T) {
			P := tc.project
			p.createProject(t, P, "Tester's project "+P)
			issue, spec := p.createIssueIn(t, P, "Tester: a close refused at its commit", "draft")
			editor := tRole(s, "rooms").openEditor(t, spec, "draft\n")
			waitForSettlementOwed(t, s.database, spec, true)
			marked := settlementMarkedAt(t, s.database, spec)
			if tc.unstamped {
				tAppendParagraphWithNoID(t, editor, "draft", "edited-live", "no-id")
			} else {
				replaceText(t, editor, "draft", "edited-live")
			}
			waitForSettlementMarkedAfter(t, s.database, spec, marked)
			s.raise(t, P, 2)
			v0, md0, _ := latestVersion(t, s.database, spec)
			open0 := s.issueStatus(t, issue)
			ctx := context.Background()
			holder, err := s.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Rollback(ctx) })
			if _, err := holder.Exec(ctx, `lock table artifact_versions in share mode`); err != nil {
				t.Fatal(err)
			}
			m := tMetrics(t, s)
			done := make(chan httpAnswer, 1)
			go func() {
				path := "/api/v1/issues/" + issue
				signed := s.daemon.Signed(t, http.MethodPatch, servedFenceOrigin+path, servedDaemonToken(P))
				h := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}, tEpochHeader: {P + "/2"}}
				a, err := p.trySend(http.MethodPatch, path, tJSON(t, map[string]any{"status": "done", "actor": servedDaemonActor(P)}), h)
				if err != nil {
					a = httpAnswer{status: -1, body: []byte(err.Error())}
				}
				done <- a
			}()
			storetest.WaitForLockWaiters(t, holder, 1)
			s.raise(t, P, 3)
			t.Logf("OBS %s: raised %s to 3 while the close's settlement waits on artifact_versions", tc.name, P)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			a := <-done
			d := tDelta(m, tMetrics(t, s))
			v1, md1, _ := latestVersion(t, s.database, spec)
			status := s.issueStatus(t, issue)
			t.Logf("OBS %s: the close -> %d %s %s; counter %v; status %s (was %s); spec version %d %q (was %d %q); settlement owed %v; editor's copy %q",
				tc.name, a.status, a.code(), tShort(string(a.body)), d, status, open0, v1, strings.TrimSpace(md1), v0, strings.TrimSpace(md0),
				settlementOwed(t, s.database, spec), strings.TrimSpace(markdown(editor)))
			if a.status != http.StatusConflict || a.code() != "STALE_EPOCH" || status != open0 || v1 != v0 {
				t.Errorf("FAIL %s: the close refused at its commit answered %s; status %s (want %s); version %d (want %d)", tc.name, a, status, open0, v1, v0)
			}
		})
	}
}

// tAppendParagraphWithNoID types replacement over the first paragraph's text, old, and appends a
// paragraph holding extra with no block id, in one transaction, as a browser can leave a block.
func tAppendParagraphWithNoID(t *testing.T, editor *docstest.Peer, old, replacement, extra string) {
	t.Helper()
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := editor.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		if len(tree.Children) == 0 || len(tree.Children[0].Children) != 1 || tree.Children[0].Children[0].Text != old {
			changeErr = errors.New("the document's first paragraph does not hold only " + old)
			return
		}
		tree.Children[0].Children[0].Text = replacement
		first := tree.Children[0]
		tree.Children = append(tree.Children, &pmdoc.Node{Type: first.Type, Children: []*pmdoc.Node{{Type: first.Children[0].Type, Text: extra}}})
		changeErr = pmdoc.Update(txn, fragment, tree)
	}); err != nil || changeErr != nil {
		t.Fatalf("the editor's edit: %v %v", err, changeErr)
	}
}

// TestZZTesterControllerRuleRoutesFenced is the tester's drive of the fence on the settings writes
// that name the controller rule (routeDecl.OAuthAlternative): the scope gate lets a credential that
// proves a session past them without the settings scope, so a deposed daemon's write must meet the
// fence there, before the controller rule answers. At a stale epoch, or with no header once the fence
// stands, each answers 409 STALE_EPOCH; at the fence's own epoch it passes the fence and the rule
// refuses it, since the daemon's session is not the project's controller; none stores anything.
func TestZZTesterControllerRuleRoutesFenced(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	s.raise(t, P, 2)
	actor := servedDaemonActor(P)
	writes := []struct {
		name, method, path, body string
	}{
		{"v1 PUT proven-sessions", http.MethodPut, "/api/v1/projects/" + P + "/proven-sessions", tJSON(t, map[string]any{"actor": actor})},
		{"v1 DELETE proven-sessions", http.MethodDelete, "/api/v1/projects/" + P + "/proven-sessions", ""},
		{"v1 PUT default-assignee", http.MethodPut, "/api/v1/projects/" + P + "/default-assignee", tJSON(t, map[string]any{"assignee": "tester@example.com"})},
		{"v1 PUT spec-sources", http.MethodPut, "/api/v1/projects/" + P + "/spec-sources/tester/repo", tJSON(t, map[string]any{"branch": "main", "actor": actor})},
		{"v2 PUT architecture-sources", http.MethodPut, "/api/v2/projects/" + P + "/architecture-sources/tester/repo", tJSON(t, map[string]any{"branch": "main", "actor": actor})},
		{"v2 DELETE architecture-sources", http.MethodDelete, "/api/v2/projects/" + P + "/architecture-sources/tester/repo", ""},
	}
	cases := []struct {
		label, epoch, code, outcome string
		status                      int
	}{
		{"P/1", P + "/1", "STALE_EPOCH", "stale_epoch", 409},
		{"no header", "", "STALE_EPOCH", "stale_epoch", 409},
		{"P/2", P + "/2", "OAUTH_SCOPE_REQUIRED", "passed", 403},
	}
	for _, w := range writes {
		for _, c := range cases {
			before := tSettled(t, s.database)
			m := tMetrics(t, s)
			answer := s.daemonWrite(t, P, w.method, w.path, c.epoch, nil, w.body)
			d := tDelta(m, tMetrics(t, s))
			judged, background, detail := tDiff(before, tSnap(t, s.database))
			ok := answer.status == c.status && answer.code() == c.code && tSameDelta(d, map[string]int64{"request/" + c.outcome: 1}) && len(judged) == 0
			t.Logf("OBS %-32s at %-9s -> %d %-20s counter %v judged-changed %v background-changed %v ok=%v", w.name, c.label, answer.status, answer.code(), d, judged, background, ok)
			if !ok {
				t.Errorf("FAIL %s at %s: answered %s, counter delta %v (want request/%s:1), judged tables changed %v, want %d %s and nothing stored\n%s",
					w.name, c.label, answer, d, c.outcome, judged, c.status, c.code, detail)
			}
		}
	}
}

// TestZZTesterConditionalEditFenced is the tester's drive of the fence on the conditional edit
// queue's admission (docs.Service.admitConditionalEdit), a bookkeeping transaction of the daemon's
// own request: a daemon's edit with a precondition, which passes the first check at epoch 2 and then
// waits on the document's queue lock while P's fence is raised to 3, must be refused 409
// STALE_EPOCH at that admission, before its main transaction begins, and store nothing: no queue
// row, no version. The request's main transaction waits on the issue's lock, held here too, so an
// admission that committed is seen by its queue row while the request waits.
func TestZZTesterConditionalEditFenced(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	ctx := context.Background()
	p.createProject(t, P, "Tester's project "+P)
	s.raise(t, P, 2)
	issue, spec := p.createIssueIn(t, P, "Tester: a conditional edit by P's daemon", "draft line\n")
	token := func() string {
		a := p.send(t, http.MethodGet, "/api/v1/artifacts/"+spec+"/text", "", asUser(dispatchTestLogin))
		var text struct {
			Token string `json:"token"`
		}
		if a.status != 200 || json.Unmarshal(a.body, &text) != nil || text.Token == "" {
			t.Fatalf("read the spec's token: %s", a)
		}
		return text.Token
	}
	queueRows := func() int {
		var n int
		if err := s.database.Pool.QueryRow(ctx, `select count(*) from doc_conditional_edit_queue where artifact_id = $1 and queued > 0`, spec).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	edit := func(epoch, with, tok string) httpAnswer {
		return s.daemonWrite(t, P, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", epoch, nil, tJSON(t, map[string]any{
			"ops":          []map[string]any{{"op": "replace", "find": "draft line", "with": with}},
			"summary":      "tester's conditional edit",
			"precondition": map[string]string{"document": tok},
			"actor":        servedDaemonActor(P),
		}))
	}
	v0, md0, _ := latestVersion(t, s.database, spec)
	tok := token()

	queueHolder, err := s.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = queueHolder.Rollback(ctx) })
	if _, err := queueHolder.Exec(ctx, `select pg_advisory_xact_lock($1, hashtext($2))`, int32(0x51554555), spec); err != nil {
		t.Fatalf("hold the document's conditional edit queue lock: %v", err)
	}
	issueHolder := lockIssue(t, s.database, issue)
	m := tMetrics(t, s)
	done := make(chan httpAnswer, 1)
	go func() { done <- edit(P+"/2", "edited at 2", tok) }()
	storetest.WaitForLockWaiters(t, queueHolder, 1)
	s.raise(t, P, 3)
	if err := queueHolder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var answer httpAnswer
	answered, committed := false, 0
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline) && !answered && committed == 0; {
		select {
		case answer = <-done:
			answered = true
		case <-time.After(100 * time.Millisecond):
			committed = queueRows()
		}
	}
	if committed > 0 {
		t.Errorf("FAIL the admission of the daemon's epoch-2 edit committed its queue row after P's fence was raised to 3 (%d rows), and the request went on to its main transaction", committed)
	}
	if err := issueHolder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !answered {
		answer = <-done
	}
	d := tDelta(m, tMetrics(t, s))
	v1, md1, _ := latestVersion(t, s.database, spec)
	rows := queueRows()
	t.Logf("OBS daemon's conditional edit at P/2, raised to 3 while its admission waits -> %d %s; counter %v; versions %d -> %d; queue rows %d; seen committed while held %d",
		answer.status, answer.code(), d, v0, v1, rows, committed)
	if answer.status != 409 || answer.code() != "STALE_EPOCH" || v1 != v0 || md1 != md0 || rows != 0 ||
		!tSameDelta(d, map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1}) {
		t.Errorf("FAIL the held edit answered %s with counter %v, versions %d -> %d, queue rows %d; want 409 STALE_EPOCH, request/passed:1 and transaction/stale_epoch:1, no version and no queue row", answer, d, v0, v1, rows)
	}

	// The same edit at the raised epoch is the daemon's own and is stored.
	m = tMetrics(t, s)
	ok := edit(P+"/3", "edited at 3", token())
	d = tDelta(m, tMetrics(t, s))
	v2, md2, _ := latestVersion(t, s.database, spec)
	t.Logf("OBS the same edit at P/3 -> %d %s; counter %v; versions %d -> %d; text holds it %v", ok.status, ok.code(), d, v1, v2, strings.Contains(md2, "edited at 3"))
	if ok.status != 200 || v2 != v1+1 || !strings.Contains(md2, "edited at 3") {
		t.Errorf("FAIL the edit at P/3 answered %s, versions %d -> %d; want 200 and one new version holding it", ok, v1, v2)
	}
}
