package api

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"runtime"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The stream's test seams (the block size, the bound, the statement timeout, the buffered control
// and the hold before each fetch) are set through issue_list_stream_seams_test.go, the one file this
// file reads that names what the base commit lacks: fields of the server. The base tree of the Job's
// check-stream mode (base_tree_for_tests, packages/envoy/loadtest/job/issue-list-run.sh) takes this
// file and the issuelistseed package from the head, keeps the base's other test files
// (priority_speed_test.go's trace among them, so this file reads a traced statement by its sql and
// arguments alone), and puts a shim that sets nothing in place of the seams file, so the rest of
// this file compiles and runs at the base to record each test's base verdict.

// splitCursorDeclare reports whether sql is the statement a stream declares its cursor with,
// `declare <cursor> no scroll cursor for <query>` (streamIssues), and returns its query byte for
// byte: the listing's text as the server builds it, which the trace keeps for that statement
// (cursorQuery) and the harness finds among the listing texts.
func splitCursorDeclare(sql string) (query string, ok bool) {
	declared, ok := strings.CutPrefix(sql, "declare ")
	if !ok {
		return "", false
	}
	_, query, ok = strings.Cut(declared, " cursor for ")
	return query, ok
}

// isCursorFetch reports whether sql is a FETCH FORWARD statement on the stream's cursor.
func isCursorFetch(sql string) bool {
	upper := strings.ToUpper(strings.TrimSpace(sql))
	return strings.HasPrefix(upper, "FETCH FORWARD ")
}

// countIdleInTransaction returns the number of sessions in the current database standing in
// 'idle in transaction' or 'idle in transaction (aborted)'.
func countIdleInTransaction(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
		select count(*) from pg_stat_activity
		where datname = current_database()
		  and state in ('idle in transaction', 'idle in transaction (aborted)')`).Scan(&n); err != nil {
		t.Fatalf("count idle in transaction backends: %v", err)
	}
	return n
}

// requireStreamPoolClean verifies that no pool connection is left acquired and no database
// backend is left idle in transaction after a stream ends.
func requireStreamPoolClean(t *testing.T, database *store.Store, baseAcquired int32) {
	t.Helper()
	testwait.Until(t, "pool acquired connections to return to baseline", func() (struct{}, bool) {
		return struct{}{}, database.Pool.Stat().AcquiredConns() <= baseAcquired
	})
	testwait.Until(t, "no backend idle in transaction", func() (struct{}, bool) {
		return struct{}{}, countIdleInTransaction(t, database.Pool) == 0
	})
}

// pausingWriter pauses the handler on its first non-empty body write until release is closed.
// Both the base build (after buffering the full list) and the head build (after its first block)
// make that first body write, so tests pausing on it work at both commits.
type pausingWriter struct {
	*httptest.ResponseRecorder
	once    sync.Once
	wrote   chan struct{}
	release chan struct{}
}

func newPausingWriter() *pausingWriter {
	return &pausingWriter{
		ResponseRecorder: httptest.NewRecorder(),
		wrote:            make(chan struct{}),
		release:          make(chan struct{}),
	}
}

func (w *pausingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if len(p) > 0 {
		w.once.Do(func() {
			close(w.wrote)
			<-w.release
		})
	}
	return n, err
}

func (w *pausingWriter) FlushError() error { return nil }

// failingStreamWriter fails a Write with writeErr after failAfterN successful writes, or where
// failWriteAt answers true, fails FlushError with flushErr once failFlush is set, and calls onWrite
// after each write it passes on.
type failingStreamWriter struct {
	*httptest.ResponseRecorder
	mu          sync.Mutex
	writes      int
	failAfterN  int // if > 0, fail Write calls after failAfterN successful writes
	failWriteAt func(n int, body []byte) bool
	writeErr    error
	failFlush   atomic.Bool
	flushErr    error
	onWrite     func(n int, body []byte)
}

func (w *failingStreamWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	n := w.writes
	shouldFail := (w.failAfterN > 0 && n > w.failAfterN) || (w.failWriteAt != nil && w.failWriteAt(n, p))
	cb := w.onWrite
	w.mu.Unlock()
	if shouldFail {
		return 0, w.writeErr
	}
	written, err := w.ResponseRecorder.Write(p)
	if cb != nil {
		cb(n, p)
	}
	return written, err
}

func (w *failingStreamWriter) FlushError() error {
	if w.failFlush.Load() {
		return w.flushErr
	}
	return nil
}

// serveWith serves req through handler into w, recovering http.ErrAbortHandler as net/http's
// server loop does, and answers the one access-log line the request wrote to logged and the panic
// it recovered, if any.
func serveWith(t *testing.T, handler http.Handler, logged *logBuffer, w http.ResponseWriter, req *http.Request) (line string, panicked any) {
	t.Helper()
	mark := logged.Len()
	func() {
		defer func() { panicked = recover() }()
		handler.ServeHTTP(w, req)
	}()
	lines := accesslogtest.Lines(logged.String()[mark:])
	if len(lines) != 1 {
		t.Fatalf("request wrote %d access-log lines, want 1:\n%s", len(lines), logged.String()[mark:])
	}
	return lines[0], panicked
}

// streamFakeListener stands up an HTTP test server backed by roster, self-contained in this file
// so the file compiles unchanged against the base commit tree.
func streamFakeListener(t *testing.T, roster *fakeRoster) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		roster.lookups.Add(1)
		if roster.down.Load() {
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
			return
		}
		if roster.refilling.Load() {
			answerListRefilling(w, "7")
			return
		}
		roster.mu.Lock()
		rows := make([]map[string]any, 0, len(roster.sessions))
		for id, roles := range roster.sessions {
			rows = append(rows, map[string]any{"session_id": id, "title": "worker " + id, "roles": roles})
		}
		roster.mu.Unlock()
		_ = json.NewEncoder(w).Encode(rows)
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

// seedSmallStreamIssues creates project key with count open issues whose titles carry enough text
// that a single small block exceeds compressibleMinimum when gzipped, and returns their keys.
func seedSmallStreamIssues(t *testing.T, database *store.Store, project string, count int) []string {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx,
		`insert into projects (key, name, default_assignee) values ($1, $2, 'alice') on conflict (key) do nothing`,
		project, project+" Stream"); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
	// Make each issue title ~350 bytes so a block of 2 issues plus JSON fields exceeds 1,024 bytes.
	padding := strings.Repeat("stream-payload-segment-", 15)
	keys := make([]string, 0, count)
	for i := 1; i <= count; i++ {
		key := fmt.Sprintf("%s-%d", project, i)
		rank := fmt.Sprintf("%08d", i)
		title := fmt.Sprintf("Issue %d %s", i, padding)
		if _, err := database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, rank, created_by, assignee)
			values ($1, $2, $3, $4, 'todo', $5, '{"kind":"user","id":"alice"}', 'alice')`,
			key, project, i, title, rank); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
		keys = append(keys, key)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set next_number = $2 where key = $1`, project, count+1); err != nil {
		t.Fatalf("update next_number: %v", err)
	}
	return keys
}

// issueListScaleTestsEnv is the variable that runs the five tests over issuelistseed.Scale(7558)
// and Scale(75580): each skips unless it is 1 (requireIssueListScaleTests).
const issueListScaleTestsEnv = "DISPATCH_ISSUE_LIST_SCALE_TESTS"

// requireIssueListScaleTests skips t unless issueListScaleTestsEnv is 1: a test over a Scale
// corpus seeds for minutes, and under the race detector longer than a package's CI timeout.
func requireIssueListScaleTests(t *testing.T) {
	t.Helper()
	if os.Getenv(issueListScaleTestsEnv) != "1" {
		t.Skip(issueListScaleTestsEnv + " is unset: these tests seed 7,558 and 75,580 issues and run in the Job's " +
			"check-stream mode (packages/envoy/loadtest/job/issue-list-run.sh), which sets it; CI never sets it")
	}
}

// scaleCorpusReader is who a scale test reads as: a Scale corpus is all public and names no owner.
var scaleCorpusReader = issuelistseed.Login(0)

// scaleCorpora are the corpora openScaleCorpus seeded, by their count of issues: each is written
// once per test binary, into the template every clone of it copies.
var scaleCorpora = struct {
	sync.Mutex
	byIssues map[int]issuelistseed.Corpus
}{byIssues: map[int]issuelistseed.Corpus{}}

// openScaleCorpus is a database of its own holding issuelistseed.Scale(n), and the corpus Seed
// answered for it. A Scale seed runs for minutes, and the five scale tests read 7,558 issues and
// four of them 75,580 as well, so each n is seeded once per test binary, into a template this
// tree's runner migrates (storetest.OpenFrom), and each test takes a clone of it: a file copy that
// holds its rows, in which what the test writes stays. Seed vacuums nothing, and a clone starts
// with no activity counters that would lead autovacuum to analyze it, so the template is vacuumed
// and analyzed once it is seeded: each clone copies its planner statistics and its visibility map
// with its files, and every listing a scale test reads is planned with statistics.
func openScaleCorpus(t *testing.T, n int) (*store.Store, issuelistseed.Corpus) {
	t.Helper()
	profile := issuelistseed.Scale(n)
	database := storetest.OpenFrom(t, fmt.Sprintf("issuelistseed.Scale(%d)", n), func(databaseURL string) error {
		ctx := t.Context()
		template, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the template of %s: %w", profile, err)
		}
		defer template.Pool.Close()
		if err := template.Migrate(ctx); err != nil {
			return fmt.Errorf("migrate the template of %s: %w", profile, err)
		}
		corpus, err := issuelistseed.Seed(ctx, template.Pool, profile)
		if err != nil {
			return err
		}
		if _, err := template.Pool.Exec(ctx, "vacuum (analyze)"); err != nil {
			return fmt.Errorf("vacuum and analyze the template of %s: %w", profile, err)
		}
		scaleCorpora.Lock()
		defer scaleCorpora.Unlock()
		scaleCorpora.byIssues[n] = corpus
		return nil
	})
	scaleCorpora.Lock()
	defer scaleCorpora.Unlock()
	return database, scaleCorpora.byIssues[n]
}

// issueStreamTestBlockEnv names the block B, in rows, that the first-row test and the heap test
// serve their streamed listings with where it is set (setIssueStreamTestBlock): the Job's
// check-stream mode sets it to each B it measures on the 7,558-issue listing, so one binary reads
// every B. Unset, the stream fetches defaultIssueStreamBlockSize rows.
const issueStreamTestBlockEnv = "DISPATCH_ISSUE_STREAM_TEST_BLOCK"

// setIssueStreamTestBlock sets served's block to the B issueStreamTestBlockEnv names, through the
// test seam setIssueStreamBlockSize, and leaves it alone where the variable is unset.
func setIssueStreamTestBlock(t *testing.T, served *server) {
	t.Helper()
	raw := os.Getenv(issueStreamTestBlockEnv)
	if raw == "" {
		return
	}
	block, err := strconv.Atoi(raw)
	if err != nil || block <= 0 {
		t.Fatalf("%s=%q is not a positive count of rows", issueStreamTestBlockEnv, raw)
	}
	setIssueStreamBlockSize(served, block)
}

// TestTheUnpagedListingWritesItsFirstRowsBeforeItReadsItsLast proves R6's first term over
// Scale(7558) and Scale(75580) through a real HTTP server, with identity and with gzip: a test
// hook holds the stream before its second fetch; the client decodes the first issue while the
// stream is held, SentStatements shows the cursor's DECLARE and first fetch alone, and after
// release the body equals the buffered answer byte for byte.
//
// Scale test: the Job's check-stream mode runs it with DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set; CI
// skips it (requireIssueListScaleTests), and the pod compiles it and never runs it. Where
// DISPATCH_ISSUE_STREAM_TEST_BLOCK is set, its stream fetches that many rows at a time
// (setIssueStreamTestBlock), as the Job's measurement of the block reads it.
// Base verdict: fails at the base commit (the base buffers the whole listing and sends no cursor).
func TestTheUnpagedListingWritesItsFirstRowsBeforeItReadsItsLast(t *testing.T) {
	// Not parallel: measures and holds the process with one large listing at a time.
	requireIssueListScaleTests(t)
	for _, n := range []int{7558, 75580} {
		t.Run(fmt.Sprintf("scale-%d", n), func(t *testing.T) {
			rawDB, corpus := openScaleCorpus(t, n)
			sent := &storetest.SentStatements{}
			sentDB := storetest.SentStore(t, rawDB, sent)
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
				store:    sentDB,
				identity: headerIdentity(sentDB),
			})
			setIssueStreamTestBlock(t, served)
			ts := httptest.NewServer(handler)
			testcleanup.Add(t, ts.Close)

			target := "/api/v1/issues?project=" + corpus.LargestProject
			// Capture the buffered reference bytes once via the buffered seam.
			setIssueStreamBuffered(served, true)
			refResp := dispatchRequest(t, handler, http.MethodGet, target, nil, scaleCorpusReader)
			if refResp.Code != http.StatusOK {
				t.Fatalf("buffered reference: status=%d body=%.200s", refResp.Code, refResp.Body.String())
			}
			wantBytes := refResp.Body.Bytes()
			setIssueStreamBuffered(served, false)

			for _, encoding := range []string{"identity", "gzip"} {
				t.Run(encoding, func(t *testing.T) {
					before := len(sent.Statements())
					held := make(chan struct{})
					release := make(chan struct{})
					var holdOnce sync.Once
					setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, _ pgx.Tx) error {
						if fetch == 2 {
							holdOnce.Do(func() { close(held) })
							select {
							case <-release:
							case <-ctx.Done():
								return ctx.Err()
							}
						}
						return nil
					})
					testcleanup.Add(t, func() {
						select {
						case <-release:
						default:
							close(release)
						}
						setIssueStreamBeforeFetch(served, nil)
					})

					req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+target, nil)
					if err != nil {
						t.Fatalf("new request: %v", err)
					}
					req.Header.Set("X-Dispatch-User", scaleCorpusReader)
					if encoding == "gzip" {
						req.Header.Set("Accept-Encoding", "gzip")
					}
					client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
					resp, err := client.Do(req)
					if err != nil {
						t.Fatalf("GET %s (%s): %v", target, encoding, err)
					}
					defer func() { _ = resp.Body.Close() }()
					if resp.StatusCode != http.StatusOK {
						body, _ := io.ReadAll(resp.Body)
						t.Fatalf("GET %s (%s): status=%d body=%.200s", target, encoding, resp.StatusCode, body)
					}
					if encoding == "gzip" && resp.Header.Get("Content-Encoding") != "gzip" {
						t.Fatalf("gzip request answered Content-Encoding=%q, want gzip", resp.Header.Get("Content-Encoding"))
					}

					// Wait for the stream to reach its hold before fetch 2.
					select {
					case <-held:
					case <-time.After(30 * time.Second):
						t.Fatalf("stream never reached fetch 2 hold (base does not stream with a cursor)")
					}

					// Wrap the wire body to tee every decoded byte so we can compare full bytes after release.
					var fullBuf bytes.Buffer
					var streamReader io.Reader = resp.Body
					if encoding == "gzip" {
						gz, err := gzip.NewReader(resp.Body)
						if err != nil {
							t.Fatalf("open gzip reader while stream held: %v", err)
						}
						defer func() { _ = gz.Close() }()
						streamReader = gz
					}
					tee := io.TeeReader(streamReader, &fullBuf)
					dec := json.NewDecoder(tee)
					tok, err := dec.Token()
					if err != nil || tok != json.Delim('[') {
						t.Fatalf("read opening '[' while held: tok=%v err=%v", tok, err)
					}
					if !dec.More() {
						t.Fatalf("expected at least one issue while held before fetch 2")
					}
					var first displaymodel.IssueSummary
					if err := dec.Decode(&first); err != nil {
						t.Fatalf("decode first issue while held before fetch 2: %v", err)
					}
					if first.Key == "" {
						t.Fatalf("decoded empty issue key while held")
					}

					// Inspect SentStatements while held: must show DECLARE and fetch 1 alone.
					if blind := sent.Blind(); len(blind) > 0 {
						t.Fatalf("SentStatements blind: %v", blind)
					}
					whileHeld := sent.Statements()[before:]
					declares, fetches := 0, 0
					for _, st := range whileHeld {
						if _, ok := splitCursorDeclare(st.SQL); ok {
							declares++
						}
						if isCursorFetch(st.SQL) {
							fetches++
						}
					}
					if declares != 1 || fetches != 1 {
						t.Fatalf("while held before fetch 2: declares=%d fetches=%d, want 1 and 1", declares, fetches)
					}

					// Release the hold and read the rest of the response.
					close(release)
					if _, err := io.Copy(io.Discard, tee); err != nil {
						t.Fatalf("drain remainder of body: %v", err)
					}
					// Also drain any trailing bytes buffered inside json.Decoder.
					if _, err := io.Copy(io.Discard, dec.Buffered()); err != nil {
						t.Fatalf("drain decoder buffer: %v", err)
					}
					// After release, total fetches must be > 1.
					afterRelease := sent.Statements()[before:]
					totalFetches := 0
					for _, st := range afterRelease {
						if isCursorFetch(st.SQL) {
							totalFetches++
						}
					}
					if totalFetches <= 1 {
						t.Fatalf("after release: totalFetches=%d, want > 1", totalFetches)
					}
					if !bytes.Equal(fullBuf.Bytes(), wantBytes) {
						t.Fatalf("streamed (%s) body (%d bytes) differs from buffered (%d bytes)", encoding, fullBuf.Len(), len(wantBytes))
					}
				})
			}
		})
	}
}

// TestAStreamedListingReadsTheListOnce proves R6's first term (c-stream's fifth term) over
// Scale(7558) and Scale(75580): every statement the streamed listing sends, run under
// EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) with its binds (the cursor's declared statement standing
// for its fetches), accesses at most 1.2x the shared buffers of the base's unpaged text for the
// same request (mainListing: main's text frozen in testdata, not this tree's builder, so a head
// whose text reads more than the base's fails); the offset-pages control
// (listingTextsV1.walk.paged at 250/page) exceeds 1.2x.
//
// Scale test: the Job's check-stream mode runs it with DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set; CI
// skips it (requireIssueListScaleTests), and the pod compiles it and never runs it.
// Base verdict: fails at the base commit (base sends no cursor DECLARE/FETCH).
func TestAStreamedListingReadsTheListOnce(t *testing.T) {
	// Not parallel: measures shared buffer counts on large seeded corpora one listing at a time.
	requireIssueListScaleTests(t)
	for _, n := range []int{7558, 75580} {
		t.Run(fmt.Sprintf("scale-%d", n), func(t *testing.T) {
			rawDB, corpus := openScaleCorpus(t, n)
			sent := &storetest.SentStatements{}
			sentDB := storetest.SentStore(t, rawDB, sent)
			trace := &speedTrace{}
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{
				store:    sentDB,
				tracer:   trace,
				identity: headerIdentity(sentDB),
			})

			target := "/api/v1/issues?project=" + corpus.LargestProject
			before := len(sent.Statements())
			trace.take()
			req := httptest.NewRequestWithContext(context.WithValue(context.Background(), countedRead{}, true), http.MethodGet, target, nil)
			req.Header.Set("X-Dispatch-User", scaleCorpusReader)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%.200s", target, rec.Code, rec.Body.String())
			}
			if blind := sent.Blind(); len(blind) > 0 {
				t.Fatalf("SentStatements blind: %v", blind)
			}
			wireStmts := sent.Statements()[before:]
			tracedStmts, _ := trace.take()

			declares, fetches, declared := 0, 0, ""
			for _, ws := range wireStmts {
				if query, ok := splitCursorDeclare(ws.SQL); ok {
					declares++
					declared = query
				}
				if isCursorFetch(ws.SQL) {
					fetches++
				}
			}
			if declares != 1 || fetches < 2 {
				t.Fatalf("stream statements: declares=%d fetches=%d, want 1 declare and >= 2 fetches", declares, fetches)
			}

			// Explain every traced query statement (substituting DECLARE's inner query for DECLARE,
			// skipping FETCH/SET/BEGIN/COMMIT/ROLLBACK because the declared query stands for its fetches).
			conn, err := rawDB.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatalf("acquire explain conn: %v", err)
			}
			defer conn.Release()

			explainBuffers := func(sql string, args []any) float64 {
				t.Helper()
				root := explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, t.Context(), conn, sql, nil, args...))[0]
				return root.SharedHitBlocks + root.SharedReadBlocks
			}

			var streamBuffers float64
			var listing *speedStatement
			for _, st := range tracedStmts {
				text := strings.TrimSpace(st.sql)
				upper := strings.ToUpper(text)
				if strings.HasPrefix(upper, "BEGIN") || strings.HasPrefix(upper, "COMMIT") ||
					strings.HasPrefix(upper, "ROLLBACK") || strings.HasPrefix(upper, "SET ") ||
					strings.HasPrefix(upper, "FETCH ") || strings.HasPrefix(upper, "CLOSE ") ||
					text == storetest.PoolPing {
					continue
				}
				// The declared statement stands for its fetches: the trace keeps the query inside
				// it, the one DECLARE's query, with the DECLARE's arguments.
				if st.sql == declared {
					listing = &st
				}
				streamBuffers += explainBuffers(st.sql, st.arguments)
			}
			if listing == nil {
				t.Fatalf("no DECLARE listing statement found in trace")
			}
			listArgs := listing.arguments

			base := mainListing(t, *listing)
			baseBuffers := explainBuffers(base.sql, base.arguments)
			ratio := streamBuffers / baseBuffers
			t.Logf("Scale(%d): stream=%.0f buffers, base=%.0f buffers, ratio=%.3fx (limit 1.20x)", n, streamBuffers, baseBuffers, ratio)
			if ratio > 1.2 {
				t.Errorf("Scale(%d): streamed listing read %.0f buffers vs base %.0f (%.3fx), want <= 1.20x", n, streamBuffers, baseBuffers, ratio)
			}

			// Control at 7,558: offset pages of listingTextsV1.walk.paged at 250/page must exceed 1.2x.
			if n == 7558 {
				var offsetBuffers float64
				const pageSize = 250
				for offset := 0; offset < n; offset += pageSize {
					pageArgs := append(slices.Clone(listArgs), pageSize, offset)
					offsetBuffers += explainBuffers(listingTextsV1.walk.paged, pageArgs)
				}
				controlRatio := offsetBuffers / baseBuffers
				t.Logf("Scale(%d) control (offset pages of %d): %.0f buffers vs base %.0f (%.2fx)", n, pageSize, offsetBuffers, baseBuffers, controlRatio)
				if controlRatio <= 1.2 {
					t.Fatalf("control: offset pages ratio %.2fx is not above 1.20x, so the check cannot tell them apart", controlRatio)
				}
			}
		})
	}
}

// TestTheUnpagedListingsHeapDoesNotGrowWithTheProject proves R6's first term over Scale(7558) and
// Scale(75580): the peak heap delta (/memory/classes/heap/objects:bytes) added by one streamed
// listing at 75,580 issues is at most twice that at 7,558 issues, while the buffered path control
// grows past twice.
//
// Scale test: the Job's check-stream mode runs it with DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set; CI
// skips it (requireIssueListScaleTests), and the pod compiles it and never runs it. Where
// DISPATCH_ISSUE_STREAM_TEST_BLOCK is set, its streams fetch that many rows at a time
// (setIssueStreamTestBlock), as the Job's measurement of the block reads it.
// Base verdict: fails at the base commit (base buffers the whole listing so heap grows ~10x).
func TestTheUnpagedListingsHeapDoesNotGrowWithTheProject(t *testing.T) {
	// Not parallel: measures process-wide heap bytes with one listing running at a time.
	requireIssueListScaleTests(t)
	readHeapObjects := func() uint64 {
		samples := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		metrics.Read(samples)
		return samples[0].Value.Uint64()
	}

	measurePeakDelta := func(t *testing.T, tsURL, target, user string) uint64 {
		t.Helper()
		runtime.GC()
		runtime.GC()
		idle := readHeapObjects()
		var peak atomic.Uint64
		peak.Store(idle)
		done := make(chan struct{})
		go func() {
			ticker := time.NewTicker(time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ticker.C:
					cur := readHeapObjects()
					for {
						prev := peak.Load()
						if cur <= prev || peak.CompareAndSwap(prev, cur) {
							break
						}
					}
				}
			}
		}()

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tsURL+target, nil)
		if err != nil {
			close(done)
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("X-Dispatch-User", user)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			close(done)
			t.Fatalf("GET %s: %v", target, err)
		}
		_, copyErr := io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		close(done)
		if resp.StatusCode != http.StatusOK || copyErr != nil {
			t.Fatalf("GET %s: status=%d copyErr=%v", target, resp.StatusCode, copyErr)
		}
		p := peak.Load()
		if p <= idle {
			return 0
		}
		return p - idle
	}

	type scaleRig struct {
		n      int
		ts     *httptest.Server
		served *server
		target string
		owner  string
	}
	rigs := make([]scaleRig, 0, 2)
	for _, n := range []int{7558, 75580} {
		db, corpus := openScaleCorpus(t, n)
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
			store:    db,
			identity: headerIdentity(db),
		})
		setIssueStreamTestBlock(t, served)
		ts := httptest.NewServer(handler)
		testcleanup.Add(t, ts.Close)
		rigs = append(rigs, scaleRig{
			n:      n,
			ts:     ts,
			served: served,
			target: "/api/v1/issues?project=" + corpus.LargestProject,
			owner:  scaleCorpusReader,
		})
	}

	streamSmall := measurePeakDelta(t, rigs[0].ts.URL, rigs[0].target, rigs[0].owner)
	streamLarge := measurePeakDelta(t, rigs[1].ts.URL, rigs[1].target, rigs[1].owner)
	t.Logf("streamed heap delta: Scale(7558)=%d bytes, Scale(75580)=%d bytes, ratio=%.2fx",
		streamSmall, streamLarge, float64(streamLarge)/float64(max(streamSmall, 1)))
	if streamLarge > 2*max(streamSmall, 1) {
		t.Errorf("streamed heap delta grew past 2x: Scale(75580)=%d vs Scale(7558)=%d", streamLarge, streamSmall)
	}

	// Control: the buffered path must grow past 2x.
	if setIssueStreamBuffered(rigs[0].served, true) && setIssueStreamBuffered(rigs[1].served, true) {
		bufSmall := measurePeakDelta(t, rigs[0].ts.URL, rigs[0].target, rigs[0].owner)
		bufLarge := measurePeakDelta(t, rigs[1].ts.URL, rigs[1].target, rigs[1].owner)
		t.Logf("buffered control heap delta: Scale(7558)=%d bytes, Scale(75580)=%d bytes, ratio=%.2fx",
			bufSmall, bufLarge, float64(bufLarge)/float64(max(bufSmall, 1)))
		if bufLarge <= 2*max(bufSmall, 1) {
			t.Fatalf("control: buffered heap delta did not grow past 2x (Scale(75580)=%d vs Scale(7558)=%d)", bufLarge, bufSmall)
		}
	}
}

// TestAStalledReaderEndsAtTheStreamsBound proves the stalled-reader row of the state table over
// Scale(7558) (a body larger than OS socket buffers): a client stays connected and stops reading
// after the first bytes; at the stream's bound (2 s), the connection's write deadline ends the
// blocked write (which also cancels r.Context()), the body is cut, the line records aborted=true
// and stream_end=timeout (never 499), and the connection returns to the pool.
//
// Scale test: the Job's check-stream mode runs it with DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set; CI
// skips it (requireIssueListScaleTests), and the pod compiles it and never runs it.
// Base verdict: fails at the base commit (no stream bound, no write deadline, no stream_end=timeout).
func TestAStalledReaderEndsAtTheStreamsBound(t *testing.T) {
	// Not parallel: swaps the default slog logger and holds a real socket buffer full.
	requireIssueListScaleTests(t)
	db, corpus := openScaleCorpus(t, 7558)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store:    db,
		identity: headerIdentity(db),
	})
	setIssueStreamBound(served, 2*time.Second)
	logged := captureLog(t)

	ts := httptest.NewServer(handler)
	testcleanup.Add(t, ts.Close)

	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial test server: %v", err)
	}
	defer func() { _ = conn.Close() }()

	target := "/api/v1/issues?project=" + corpus.LargestProject
	reqText := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nX-Dispatch-User: %s\r\n\r\n",
		target, ts.Listener.Addr().String(), scaleCorpusReader)
	if _, err := io.WriteString(conn, reqText); err != nil {
		t.Fatalf("send request: %v", err)
	}
	// Read the response head and first byte, then stop reading while keeping the socket open.
	reader := bufio.NewReaderSize(conn, 256)
	statusLine, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200") {
		t.Fatalf("status line = %q (%v), want 200", statusLine, err)
	}
	for {
		headerLine, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if headerLine == "\r\n" {
			break
		}
	}
	first := make([]byte, 1)
	if _, err := io.ReadFull(reader, first); err != nil {
		t.Fatalf("read first body byte: %v", err)
	}

	// The server's access-log line arrives once the 2 s bound ends the stream. A build with no
	// bound blocks its write for as long as the reader stalls and writes no line, so the wait gives
	// up at Eventually's minute rather than at the test binary's deadline.
	var line string
	testwait.Eventually(t, "the server's access-log line after the 2 s stream bound", func() bool {
		lines := accesslogtest.Lines(logged.String())
		if len(lines) == 0 {
			return false
		}
		line = lines[0]
		return true
	})

	// Drain the socket: the server dropped the connection, so the chunked body ends with no
	// terminal chunk (`0\r\n\r\n`) and no `]` and newline before it.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	rest, _ := io.ReadAll(reader)
	received := append(slices.Clone(first), rest...)
	if bytes.HasSuffix(received, []byte("0\r\n\r\n")) {
		t.Errorf("stalled reader received a body ended with its terminal chunk (%d bytes), want a body cut before its end", len(received))
	}

	if status, _ := horizontest.Field(line, "status"); status == "499" {
		t.Errorf("stalled reader logged status=499 (client close), want server timeout fault: %s", line)
	}
	if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
		t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
	}
	if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "timeout" {
		t.Errorf("line %q: stream_end=%q (%v), want timeout", line, end, ok)
	}
	requireStreamPoolClean(t, db, 0)
}

// TestABrokenScaleStreamEndsBeforeItsLastByte proves c-stream's third term over Scale(7558) and
// Scale(75580), on the unpaged listing of the corpus's largest project: a database error (its
// backend ended), a statement timeout and a write error that is not the client's close, each made
// to happen before the stream's middle fetch, end the body before its last byte and log the
// request's line with aborted=true and its stream_end, a line the access-log judge counts as a 5xx
// (loadtest's TestTheAccessLogJudgeCountsAnAbortedStreamAsAFault); a client that closes there is
// logged 499, with no early end. After each, the pooled connection is back and no backend stands
// idle in transaction.
//
// Scale test: the Job's check-stream mode runs it with DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set; CI
// skips it (requireIssueListScaleTests), and the pod compiles it and never runs it.
// Base verdict: fails at the base commit (the base buffers the whole listing and runs no hook
// before a fetch, so no fault ends its body early).
func TestABrokenScaleStreamEndsBeforeItsLastByte(t *testing.T) {
	// Not parallel: swaps the default slog logger and holds one large listing at a time.
	requireIssueListScaleTests(t)
	// Set through the seam, so that the fetches of a listing of n issues are known here.
	const block = 500
	for _, n := range []int{7558, 75580} {
		t.Run(fmt.Sprintf("scale-%d", n), func(t *testing.T) {
			database, corpus := openScaleCorpus(t, n)
			target := "/api/v1/issues?project=" + corpus.LargestProject
			// The fault comes before this fetch: after the first block's write, and far from the
			// last row's read.
			middle := n/block/2 + 1
			newRequest := func(ctx context.Context) *http.Request {
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
				req.Header.Set("X-Dispatch-User", scaleCorpusReader)
				return req
			}
			serve := func(t *testing.T, w http.ResponseWriter, req *http.Request, prepare func(served *server)) (string, any, *logBuffer) {
				t.Helper()
				handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, identity: headerIdentity(database)})
				setIssueStreamBlockSize(served, block)
				prepare(served)
				logged := captureLog(t)
				line, panicked := serveWith(t, handler, logged, w, req)
				return line, panicked, logged
			}
			endsEarly := func(t *testing.T, line string, panicked any, body []byte, end string) {
				t.Helper()
				if panicked != http.ErrAbortHandler {
					t.Fatalf("panic=%v, want http.ErrAbortHandler, which cuts the body", panicked)
				}
				requireCutListing(t, body, n, block)
				if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
					t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
				}
				if got, ok := horizontest.Field(line, "stream_end"); !ok || got != end {
					t.Errorf("line %q: stream_end=%q (%v), want %s", line, got, ok, end)
				}
				requireStreamPoolClean(t, database, 0)
			}

			t.Run("database error", func(t *testing.T) {
				rec := httptest.NewRecorder()
				line, panicked, _ := serve(t, rec, newRequest(context.Background()), func(served *server) {
					setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, tx pgx.Tx) error {
						if fetch == middle {
							if _, err := database.Pool.Exec(context.Background(), "select pg_terminate_backend($1)", tx.Conn().PgConn().PID()); err != nil {
								t.Errorf("terminate backend: %v", err)
							}
						}
						return nil
					})
				})
				endsEarly(t, line, panicked, rec.Body.Bytes(), "database")
				if fetches, ok := horizontest.Field(line, "stream_fetches"); !ok || fetches != strconv.Itoa(middle) {
					t.Errorf("line %q: stream_fetches=%q (%v), want %d", line, fetches, ok, middle)
				}
			})

			t.Run("statement timeout", func(t *testing.T) {
				rec := httptest.NewRecorder()
				line, panicked, logged := serve(t, rec, newRequest(context.Background()), func(served *server) {
					// Long enough for the declare and each fetch of 500 rows before the middle one,
					// and short of the sleep of the cursor the middle fetch reads.
					setIssueStreamStatementTimeout(served, 20*time.Second)
					setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, tx pgx.Tx) error {
						if fetch != middle {
							return nil
						}
						// issue_list_stream is the stream's cursor (issueStreamCursor), spelled out so
						// the file compiles unchanged against the base commit tree.
						for _, statement := range []string{
							"close issue_list_stream",
							"declare issue_list_stream no scroll cursor for select pg_sleep(120)",
						} {
							if _, err := tx.Exec(ctx, statement); err != nil {
								return err
							}
						}
						return nil
					})
				})
				endsEarly(t, line, panicked, rec.Body.Bytes(), "database")
				if fetches, ok := horizontest.Field(line, "stream_fetches"); !ok || fetches != strconv.Itoa(middle) {
					t.Errorf("line %q: stream_fetches=%q (%v), want %d", line, fetches, ok, middle)
				}
				if !strings.Contains(logged.String(), "SQLSTATE 57014") {
					t.Errorf("the stream's warning names no statement timeout (SQLSTATE 57014):\n%s", logged.String())
				}
			})

			t.Run("write error with live context", func(t *testing.T) {
				var armed atomic.Bool
				sink := &failingStreamWriter{
					ResponseRecorder: httptest.NewRecorder(),
					writeErr:         errors.New("write reset by peer"),
					failWriteAt:      func(int, []byte) bool { return armed.Load() },
				}
				line, panicked, _ := serve(t, sink, newRequest(context.Background()), func(served *server) {
					setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
						if fetch == middle {
							armed.Store(true)
						}
						return nil
					})
				})
				endsEarly(t, line, panicked, sink.Body.Bytes(), "write")
			})

			t.Run("client closes", func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				rec := httptest.NewRecorder()
				line, panicked, _ := serve(t, rec, newRequest(ctx), func(served *server) {
					setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
						if fetch == middle {
							cancel()
						}
						return nil
					})
				})
				if panicked != http.ErrAbortHandler {
					t.Fatalf("client close: panic=%v, want http.ErrAbortHandler, which cuts the body", panicked)
				}
				requireCutListing(t, rec.Body.Bytes(), n, block)
				if status, _ := horizontest.Field(line, "status"); status != "499" {
					t.Errorf("line %q: status=%q, want 499", line, status)
				}
				if _, ok := horizontest.Field(line, "aborted"); ok {
					t.Errorf("line %q: unexpected aborted on client close", line)
				}
				if _, ok := horizontest.Field(line, "stream_end"); ok {
					t.Errorf("line %q: unexpected stream_end on client close", line)
				}
				requireStreamPoolClean(t, database, 0)
			})
		})
	}
}

// requireCutListing holds body to a listing of n issues cut before its last byte, after its first
// block of block issues: it opens the array, holds at least block whole issues and fewer than n,
// and does not close the array.
func requireCutListing(t *testing.T, body []byte, n, block int) {
	t.Helper()
	if bytes.HasSuffix(body, []byte("]\n")) {
		t.Errorf("the body of %d bytes closes its array, want it cut before its last byte", len(body))
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		t.Fatalf("the body of %d bytes starts with %v (%v), want the listing's [", len(body), tok, err)
	}
	whole := 0
	for dec.More() {
		var issue displaymodel.IssueSummary
		if err := dec.Decode(&issue); err != nil {
			break
		}
		whole++
	}
	if whole < block || whole >= n {
		t.Errorf("the cut body holds %d whole issues, want at least the first block's %d and fewer than the listing's %d", whole, block, n)
	}
}

// TestABrokenStreamEndsItsBodyAndItsLineCountsAsAFault covers every row of the plan's stream state
// table (except the stalled-reader row, which is TestAStalledReaderEndsAtTheStreamsBound) on small
// fixtures with B set small so a short list spans several blocks, and verifies after every row
// that the pooled connection returned and no backend stands idle in transaction.
//
// Base verdict: fails at the base commit (the base buffers the listing, answers 500 on late
// refused rows, ignores gzip trailer errors and final flush errors, and writes no stream fields).
func TestABrokenStreamEndsItsBodyAndItsLineCountsAsAFault(t *testing.T) {
	// Not parallel: swaps the default slog logger and holds one listing at a time.

	// Row 1: before the first write — a database error answers as today (writeHandlerError), no aborted.
	t.Run("before first write: database error", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		seedSmallStreamIssues(t, database, "ERR1", 6)
		setIssueStreamBlockSize(served, 2)
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, tx pgx.Tx) error {
			if fetch == 1 {
				_, _ = database.Pool.Exec(context.Background(), "select pg_terminate_backend($1)", tx.Conn().PgConn().PID())
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		logged := captureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=ERR1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, rec, req)
		if panicked != nil {
			t.Fatalf("pre-write database error panicked with %v, want writeHandlerError 500", panicked)
		}
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status=%d body=%s, want 500", rec.Code, rec.Body.String())
		}
		if status, _ := horizontest.Field(line, "status"); status != "500" {
			t.Errorf("line %q: status=%q, want 500", line, status)
		}
		if aborted, ok := horizontest.Field(line, "aborted"); ok {
			t.Errorf("line %q: unexpected aborted=%q on pre-write failure", line, aborted)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Rows 2a & 2b: first block, before first write — refused rows answer the base's 500 and exact bytes.
	t.Run("first block before first write: chain past IssueDepthCap", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		if _, err := database.Pool.Exec(t.Context(), `
			insert into projects (key, name, default_assignee) values ('CAP1', 'Cap1', 'alice');
			insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
			select 'CAP1-' || n, 'CAP1', n, 'Chain ' || n,
			       case when n = 41 then 'triage' else 'todo' end,
			       case when n = 1 then null else 'CAP1-' || (n - 1) end,
			       '{"kind":"user","id":"alice"}',
			       case when n = 41 then '00000001' else lpad((n+10)::text, 8, '0') end
			from generate_series(1, 41) n order by n;
			update projects set next_number = 42 where key = 'CAP1'`); err != nil {
			t.Fatalf("seed 41-issue chain: %v", err)
		}
		// Base/buffered reference bytes:
		setIssueStreamBuffered(served, true)
		wantRec := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CAP1", nil, "alice")
		if wantRec.Code != http.StatusInternalServerError {
			t.Fatalf("buffered chain-past-cap: status=%d body=%s, want 500", wantRec.Code, wantRec.Body.String())
		}
		setIssueStreamBuffered(served, false)
		setIssueStreamBlockSize(served, 2)

		logged := captureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=CAP1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, rec, req)
		if panicked != nil {
			t.Fatalf("first-block chain-past-cap panicked with %v, want 500", panicked)
		}
		if rec.Code != http.StatusInternalServerError || !bytes.Equal(rec.Body.Bytes(), wantRec.Body.Bytes()) {
			t.Fatalf("status=%d body=%q, want 500 %q", rec.Code, rec.Body.String(), wantRec.Body.String())
		}
		if status, _ := horizontest.Field(line, "status"); status != "500" {
			t.Errorf("line %q: status=%q, want 500", line, status)
		}
		if _, ok := horizontest.Field(line, "aborted"); ok {
			t.Errorf("line %q: unexpected aborted on first-block refusal", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("first block before first write: malformed claim", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		keys := seedSmallStreamIssues(t, database, "CLM1", 4)
		if _, err := database.Pool.Exec(t.Context(),
			`update issues set claimed_by = '[]'::jsonb, claimed_at = now() where key = $1`, keys[0]); err != nil {
			t.Fatalf("write malformed claim: %v", err)
		}
		setIssueStreamBuffered(served, true)
		wantRec := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CLM1", nil, "alice")
		if wantRec.Code != http.StatusInternalServerError {
			t.Fatalf("buffered malformed claim: status=%d body=%s, want 500", wantRec.Code, wantRec.Body.String())
		}
		setIssueStreamBuffered(served, false)
		setIssueStreamBlockSize(served, 2)

		logged := captureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=CLM1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, rec, req)
		if panicked != nil {
			t.Fatalf("first-block malformed claim panicked with %v, want 500", panicked)
		}
		if rec.Code != http.StatusInternalServerError || !bytes.Equal(rec.Body.Bytes(), wantRec.Body.Bytes()) {
			t.Fatalf("status=%d body=%q, want 500 %q", rec.Code, rec.Body.String(), wantRec.Body.String())
		}
		if status, _ := horizontest.Field(line, "status"); status != "500" {
			t.Errorf("line %q: status=%q, want 500", line, status)
		}
		if _, ok := horizontest.Field(line, "aborted"); ok {
			t.Errorf("line %q: unexpected aborted on first-block refusal", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Rows 3a & 3b: after the first write — refused rows cut the body, aborted=true, stream_end=database.
	t.Run("after first write: chain past IssueDepthCap", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		if _, err := database.Pool.Exec(t.Context(), `
			insert into projects (key, name, default_assignee) values ('CAP2', 'Cap2', 'alice');
			insert into issues (key, project_key, number, title, status, parent_key, created_by, rank)
			select 'CAP2-' || n, 'CAP2', n, 'Chain ' || n,
			       case when n <= 33 then 'triage' else 'done' end,
			       case when n = 1 then null else 'CAP2-' || (n - 1) end,
			       '{"kind":"user","id":"alice"}',
			       lpad(n::text, 8, '0')
			from generate_series(1, 41) n order by n;
			update projects set next_number = 42 where key = 'CAP2'`); err != nil {
			t.Fatalf("seed 41-issue chain: %v", err)
		}
		setIssueStreamBlockSize(served, 2)

		logged := captureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=CAP2", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("late chain-past-cap: panic=%v status=%d, want http.ErrAbortHandler", panicked, rec.Code)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "database" {
			t.Errorf("line %q: stream_end=%q (%v), want database", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("after first write: malformed claim", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		keys := seedSmallStreamIssues(t, database, "CLM2", 6)
		// Put the malformed claim on the 5th issue (well past block 1 of B=2).
		if _, err := database.Pool.Exec(t.Context(),
			`update issues set claimed_by = '[]'::jsonb, claimed_at = now() where key = $1`, keys[4]); err != nil {
			t.Fatalf("write malformed claim: %v", err)
		}
		setIssueStreamBlockSize(served, 2)

		logged := captureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=CLM2", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("late malformed claim: panic=%v status=%d, want http.ErrAbortHandler", panicked, rec.Code)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "database" {
			t.Errorf("line %q: stream_end=%q (%v), want database", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Rows 4 & 5: buffered judged route_status with roster unavailable, with and without a routed issue.
	t.Run("buffered: judged route_status, no roster, routed issue listed", func(t *testing.T) {
		roster := &fakeRoster{}
		roster.down.Store(true)
		handler, database := routeStatusServer(t, roster)
		routedIssueKey(t, handler, "role:sre")
		logged := captureLog(t)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=TEST&route_status=live", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, rec, req)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "ENVOY_UNAVAILABLE") {
			t.Fatalf("status=%d body=%s, want 503 ENVOY_UNAVAILABLE", rec.Code, rec.Body.String())
		}
		if status, _ := horizontest.Field(line, "status"); status != "503" {
			t.Errorf("line %q: status=%q, want 503", line, status)
		}
		if _, ok := horizontest.Field(line, "stream_fetches"); ok {
			t.Errorf("judged route_status must stay buffered, but line carries stream_fetches: %s", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	t.Run("buffered: judged route_status, no roster, no routed issue listed", func(t *testing.T) {
		roster := &fakeRoster{}
		roster.down.Store(true)
		handler, database := routeStatusServer(t, roster)
		seedSmallStreamIssues(t, database, "UNRT", 2)
		logged := captureLog(t)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=UNRT&route_status=live", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, rec, req)
		if panicked != nil {
			t.Fatalf("unexpected panic: %v", panicked)
		}
		if rec.Code != http.StatusOK || rec.Body.String() != "[]\n" {
			t.Fatalf("status=%d body=%q, want 200 \"[]\\n\"", rec.Code, rec.Body.String())
		}
		if status, _ := horizontest.Field(line, "status"); status != "200" {
			t.Errorf("line %q: status=%q, want 200", line, status)
		}
		if _, ok := horizontest.Field(line, "stream_fetches"); ok {
			t.Errorf("judged route_status must stay buffered, but line carries stream_fetches: %s", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Row 6: after the first fetch, between fetches — pg_terminate_backend.
	t.Run("after first fetch between fetches: pg_terminate_backend", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		seedSmallStreamIssues(t, database, "TERM", 6)
		setIssueStreamBlockSize(served, 2)
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, tx pgx.Tx) error {
			if fetch == 2 {
				if _, err := database.Pool.Exec(context.Background(), "select pg_terminate_backend($1)", tx.Conn().PgConn().PID()); err != nil {
					t.Errorf("terminate backend: %v", err)
				}
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		logged := captureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=TERM", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("terminated backend: panic=%v status=%d, want http.ErrAbortHandler", panicked, rec.Code)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if status, _ := horizontest.Field(line, "status"); status != "200" {
			t.Errorf("line %q: status=%q, want 200", line, status)
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "database" {
			t.Errorf("line %q: stream_end=%q (%v), want database", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Row 7: between fetches — a fetch over statement_timeout (set short by the test).
	t.Run("between fetches: statement_timeout", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		seedSmallStreamIssues(t, database, "STMT", 6)
		setIssueStreamBlockSize(served, 2)
		// The timeout is long enough for the declare and the first fetch of six rows on a loaded
		// runner, and short of the sleep of the cursor the second fetch reads.
		setIssueStreamStatementTimeout(served, 2*time.Second)
		setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, tx pgx.Tx) error {
			if fetch != 2 {
				return nil
			}
			// The statement that runs past the stream's statement_timeout must be the stream's own
			// FETCH, not one of the hook's: the cursor it reads next sleeps. issue_list_stream is
			// the stream's cursor (issueStreamCursor), spelled out so the file compiles unchanged
			// against the base commit tree.
			for _, statement := range []string{
				"close issue_list_stream",
				"declare issue_list_stream no scroll cursor for select pg_sleep(5)",
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		logged := captureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=STMT", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		mark := logged.Len()
		line, panicked := serveWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("statement_timeout: panic=%v status=%d, want http.ErrAbortHandler", panicked, rec.Code)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "database" {
			t.Errorf("line %q: stream_end=%q (%v), want database", line, end, ok)
		}
		if fetches, ok := horizontest.Field(line, "stream_fetches"); !ok || fetches != "2" {
			t.Errorf("line %q: stream_fetches=%q (%v), want 2", line, fetches, ok)
		}
		if logs := logged.String()[mark:]; !strings.Contains(logs, "SQLSTATE 57014") {
			t.Errorf("the stream's warning names no statement timeout (SQLSTATE 57014):\n%s", logs)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Row 8: between fetches, slow reader — the stream's bound passes (write deadline / idle timeout).
	t.Run("between fetches slow reader: stream bound passes", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		seedSmallStreamIssues(t, database, "BND1", 6)
		setIssueStreamBlockSize(served, 2)
		// The bound is long enough for the declare and the first fetch of six rows on a loaded
		// runner, and short of the hook's wait, which only the second fetch makes.
		setIssueStreamBound(served, 2*time.Second)
		setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, _ pgx.Tx) error {
			if fetch == 2 {
				select {
				case <-ctx.Done():
				case <-time.After(20 * time.Second):
				}
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		logged := captureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=BND1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("stream bound passed: panic=%v status=%d, want http.ErrAbortHandler", panicked, rec.Code)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "timeout" {
			t.Errorf("line %q: stream_end=%q (%v), want timeout", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Row 9: a write fails with a live request context.
	t.Run("write error with live context", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		seedSmallStreamIssues(t, database, "WERR", 6)
		setIssueStreamBlockSize(served, 2)
		logged := captureLog(t)

		sink := &failingStreamWriter{
			ResponseRecorder: httptest.NewRecorder(),
			failAfterN:       1, // first block's write succeeds; next write fails
			writeErr:         errors.New("write reset by peer"),
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=WERR", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, sink, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("write error: panic=%v, want http.ErrAbortHandler", panicked)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(sink.Body.Bytes(), &parsed); err == nil {
			t.Errorf("expected cut JSON body, got valid array of %d issues", len(parsed))
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "write" {
			t.Errorf("line %q: stream_end=%q (%v), want write", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Row 10: after handler returns, gzipped streamed answer — trailer write fails with live context.
	t.Run("after handler returns gzipped: trailer fails with live context", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		seedSmallStreamIssues(t, database, "GZT1", 6)
		setIssueStreamBlockSize(served, 2)
		logged := captureLog(t)

		var trailerArmed atomic.Bool
		sink := &failingStreamWriter{
			ResponseRecorder: httptest.NewRecorder(),
			writeErr:         errors.New("broken pipe on gzip trailer"),
			failWriteAt: func(_ int, _ []byte) bool {
				return trailerArmed.Load()
			},
		}
		// Armed before fetch 4, which reads no row, the failure meets finish's gzip.Close: the
		// stream's last "]\n" stays in gzip.Writer's buffer until then, so the trailer's write fails.
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
			if fetch == 4 {
				trailerArmed.Store(true)
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=GZT1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		req.Header.Set("Accept-Encoding", "gzip")
		line, panicked := serveWith(t, handler, logged, sink, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("gzip trailer failure: panic=%v, want http.ErrAbortHandler", panicked)
		}
		if gz, err := gzip.NewReader(bytes.NewReader(sink.Body.Bytes())); err == nil {
			_, readErr := io.ReadAll(gz)
			closeErr := gz.Close()
			if readErr == nil && closeErr == nil {
				t.Errorf("expected incomplete gzip body without trailer, but gunzip succeeded")
			}
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "write" {
			t.Errorf("line %q: stream_end=%q (%v), want write", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Row 11: after handler returns, gzipped streamed answer — trailer fails and client closed.
	t.Run("after handler returns gzipped: trailer fails with client closed", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		seedSmallStreamIssues(t, database, "GZT2", 6)
		setIssueStreamBlockSize(served, 2)
		logged := captureLog(t)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var trailerArmed atomic.Bool
		sink := &failingStreamWriter{
			ResponseRecorder: httptest.NewRecorder(),
			writeErr:         errors.New("broken pipe on gzip trailer after client close"),
			failWriteAt: func(_ int, _ []byte) bool {
				if trailerArmed.Load() {
					cancel()
					return true
				}
				return false
			},
		}
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
			if fetch == 4 {
				trailerArmed.Store(true)
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/issues?project=GZT2", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		req.Header.Set("Accept-Encoding", "gzip")
		line, panicked := serveWith(t, handler, logged, sink, req)
		if panicked != nil {
			t.Fatalf("gzip trailer with client closed: panic=%v, want nil", panicked)
		}
		if status, _ := horizontest.Field(line, "status"); status != "499" {
			t.Errorf("line %q: status=%q, want 499", line, status)
		}
		if _, ok := horizontest.Field(line, "aborted"); ok {
			t.Errorf("line %q: unexpected aborted on client close", line)
		}
		if _, ok := horizontest.Field(line, "stream_end"); ok {
			t.Errorf("line %q: unexpected stream_end on client close", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Row 12: after handler returns, identity answer — every write succeeded and last flush fails.
	t.Run("after handler returns identity: last flush fails", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		seedSmallStreamIssues(t, database, "FLS1", 6)
		setIssueStreamBlockSize(served, 2)
		logged := captureLog(t)

		sink := &failingStreamWriter{
			ResponseRecorder: httptest.NewRecorder(),
			flushErr:         errors.New("last flush failed"),
		}
		sink.onWrite = func(_ int, body []byte) {
			if bytes.HasSuffix(body, []byte("]\n")) {
				sink.failFlush.Store(true)
			}
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=FLS1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, sink, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("identity last flush failure: panic=%v, want http.ErrAbortHandler", panicked)
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "write" {
			t.Errorf("line %q: stream_end=%q (%v), want write", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Row 13: after handler returns, gzipped answer — trailer succeeded and last flush fails.
	t.Run("after handler returns gzipped: trailer succeeded and last flush fails", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		seedSmallStreamIssues(t, database, "FLS2", 6)
		setIssueStreamBlockSize(served, 2)
		logged := captureLog(t)

		sink := &failingStreamWriter{
			ResponseRecorder: httptest.NewRecorder(),
			flushErr:         errors.New("last flush failed after gzip trailer"),
		}
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
			// On fetch 4 (empty), the stream writes "]\n" without flushing, returns, gzip.Close()
			// writes the trailer (which succeeds because Write never fails), and then serveLogged's
			// final Flush fails.
			if fetch == 4 {
				sink.failFlush.Store(true)
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=FLS2", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		req.Header.Set("Accept-Encoding", "gzip")
		line, panicked := serveWith(t, handler, logged, sink, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("gzip last flush failure: panic=%v, want http.ErrAbortHandler", panicked)
		}
		if aborted, ok := horizontest.Field(line, "aborted"); !ok || aborted != "true" {
			t.Errorf("line %q: aborted=%q (%v), want true", line, aborted, ok)
		}
		if end, ok := horizontest.Field(line, "stream_end"); !ok || end != "write" {
			t.Errorf("line %q: stream_end=%q (%v), want write", line, end, ok)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Row 14: any point after the first write, before the bound — client closes: the body is cut
	// (the stream panics with http.ErrAbortHandler, so a client that only half-closed does not read
	// the array as whole), and the line reads 499 with no aborted.
	t.Run("after first write before bound: client closes", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		seedSmallStreamIssues(t, database, "CLS1", 6)
		setIssueStreamBlockSize(served, 2)
		setIssueStreamBound(served, 30*time.Second)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
			if fetch == 2 {
				cancel()
			}
			return nil
		})
		defer setIssueStreamBeforeFetch(served, nil)

		logged := captureLog(t)
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/issues?project=CLS1", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		line, panicked := serveWith(t, handler, logged, rec, req)
		if panicked != http.ErrAbortHandler {
			t.Fatalf("client close after the first write: panic=%v, want http.ErrAbortHandler, which cuts the body", panicked)
		}
		var parsed []displaymodel.IssueSummary
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err == nil || rec.Body.Len() == 0 {
			t.Errorf("the client's close left a body of %d bytes that is a whole array (%v), want the first block alone, cut", rec.Body.Len(), err)
		}
		if status, _ := horizontest.Field(line, "status"); status != "499" {
			t.Errorf("line %q: status=%q, want 499", line, status)
		}
		if _, ok := horizontest.Field(line, "aborted"); ok {
			t.Errorf("line %q: unexpected aborted on client close", line)
		}
		if _, ok := horizontest.Field(line, "stream_end"); ok {
			t.Errorf("line %q: unexpected stream_end on client close", line)
		}
		requireStreamPoolClean(t, database, 0)
	})

	// Row 15: after the last fetch — commit, whole body, first_byte_ms only for B+1 rows or more,
	// including route_status=unknown dropping rows.
	t.Run("complete streams: empty, B-1, B, B+1 and route_status=unknown", func(t *testing.T) {
		roster := &fakeRoster{}
		roster.set("ses-sre", "sre")
		handler, database, served := cachedRouteStatusServer(t, roster)
		served.rosters.ttl = pastTheRun
		setIssueStreamBlockSize(served, 2)

		seedSmallStreamIssues(t, database, "ZERO", 0)
		seedSmallStreamIssues(t, database, "ONE", 1)
		seedSmallStreamIssues(t, database, "TWO", 2)
		seedSmallStreamIssues(t, database, "THREE", 3)

		// For route_status=unknown: 4 issues routed to role:sre, which ses-sre holds, so none is
		// unknown: the stream drops both full blocks and answers "[]\n" after a third, empty fetch,
		// with no first_byte_ms.
		unkKeys := seedSmallStreamIssues(t, database, "UNK0", 4)
		for _, k := range unkKeys {
			if _, err := database.Pool.Exec(t.Context(), `update issues set route = 'role:sre' where key = $1`, k); err != nil {
				t.Fatalf("route %s: %v", k, err)
			}
		}

		logged := captureLog(t)
		for _, tc := range []struct {
			name          string
			target        string
			wantCount     int
			wantFetches   string
			wantFirstByte bool
		}{
			{"empty", "/api/v1/issues?project=ZERO", 0, "1", false},
			{"B-1 rows", "/api/v1/issues?project=ONE", 1, "1", false},
			{"B rows", "/api/v1/issues?project=TWO", 2, "2", false},
			{"B+1 rows", "/api/v1/issues?project=THREE", 3, "2", true},
			{"route_status=unknown dropping all rows across two full blocks", "/api/v1/issues?project=UNK0&route_status=unknown", 0, "3", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, tc.target, nil)
				req.Header.Set("X-Dispatch-User", "alice")
				line, panicked := serveWith(t, handler, logged, rec, req)
				if panicked != nil {
					t.Fatalf("unexpected panic: %v", panicked)
				}
				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
				}
				if !bytes.HasSuffix(rec.Body.Bytes(), []byte("]\n")) {
					t.Errorf("body does not end with ]\\n: %q", rec.Body.String())
				}
				got := decodeBody[[]displaymodel.IssueSummary](t, rec)
				if len(got) != tc.wantCount {
					t.Fatalf("got %d issues, want %d", len(got), tc.wantCount)
				}
				if fetches, ok := horizontest.Field(line, "stream_fetches"); !ok || fetches != tc.wantFetches {
					t.Errorf("line %q: stream_fetches=%q (%v), want %s", line, fetches, ok, tc.wantFetches)
				}
				if _, ok := horizontest.Field(line, "stream_hold_start_ms"); !ok {
					t.Errorf("line %q: missing stream_hold_start_ms", line)
				}
				if _, ok := horizontest.Field(line, "stream_hold_ms"); !ok {
					t.Errorf("line %q: missing stream_hold_ms", line)
				}
				_, hasFirstByte := horizontest.Field(line, "first_byte_ms")
				if hasFirstByte != tc.wantFirstByte {
					t.Errorf("line %q: has first_byte_ms=%v, want %v", line, hasFirstByte, tc.wantFirstByte)
				}
				if _, ok := horizontest.Field(line, "aborted"); ok {
					t.Errorf("line %q: unexpected aborted", line)
				}
				if _, ok := horizontest.Field(line, "stream_end"); ok {
					t.Errorf("line %q: unexpected stream_end", line)
				}
				requireStreamPoolClean(t, database, 0)
			})
		}
	})
}

// TestAStreamAnswersTheSnapshotItStarted verifies that a streamed listing reads one consistent
// snapshot: a writer pauses the response at its first body write (which both the base and the head
// make) while another connection changes a status, changes a rank, inserts an issue and reparents
// one, and commits; after resuming, the body equals the listing read before the changes.
//
// Base verdict: passes at the base commit (the base reads the whole list before its first write);
// at the head it proves the multi-fetch cursor stays on its repeatable-read snapshot across commits.
func TestAStreamAnswersTheSnapshotItStarted(t *testing.T) {
	// Not parallel: holds one listing open across concurrent writes.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	keys := seedSmallStreamIssues(t, database, "SNAP", 6)
	setIssueStreamBlockSize(served, 2)

	before := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=SNAP", nil, "alice")
	if before.Code != http.StatusOK {
		t.Fatalf("baseline read: status=%d body=%s", before.Code, before.Body.String())
	}

	pw := newPausingWriter()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SNAP", nil)
		req.Header.Set("X-Dispatch-User", "alice")
		handler.ServeHTTP(pw, req)
	}()

	testwait.Receive(t, "stream to make its first body write", pw.wrote)

	// Mutate rows in a separate committed transaction while the stream is paused after fetch 1.
	ctx := t.Context()
	mutate, err := database.Pool.Begin(ctx)
	if err != nil {
		close(pw.release)
		t.Fatalf("begin the writer's transaction: %v", err)
	}
	for _, statement := range []struct {
		sql       string
		arguments []any
	}{
		{`update issues set status = 'done', closed_at = now() where key = $1`, []any{keys[4]}},
		{`update issues set rank = '00000000' where key = $1`, []any{keys[5]}},
		{`update issues set parent_key = $1 where key = $2`, []any{keys[0], keys[3]}},
		{`insert into issues (key, project_key, number, title, status, rank, created_by, assignee)
			values ('SNAP-99', 'SNAP', 99, 'Inserted mid-stream', 'triage', '00000000', '{"kind":"user","id":"alice"}', 'alice')`, nil},
	} {
		if _, err := mutate.Exec(ctx, statement.sql, statement.arguments...); err != nil {
			_ = mutate.Rollback(ctx)
			close(pw.release)
			t.Fatalf("mutate issues mid-stream: %v", err)
		}
	}
	if err := mutate.Commit(ctx); err != nil {
		close(pw.release)
		t.Fatalf("commit the writer's transaction: %v", err)
	}

	close(pw.release)
	testwait.Receive(t, "stream to finish after release", done)

	if pw.Code != http.StatusOK {
		t.Fatalf("streamed status=%d body=%s", pw.Code, pw.Body.String())
	}
	if !bytes.Equal(pw.Body.Bytes(), before.Body.Bytes()) {
		t.Fatalf("streamed body after mid-stream writes differs from pre-write snapshot:\ngot:  %s\nwant: %s",
			pw.Body.String(), before.Body.String())
	}
	requireStreamPoolClean(t, database, 0)
}

// TestAStreamResolvesAStaleRosterBeforeItHoldsAConnection verifies that a streamed listing on a
// 1-connection pool resolves and stores a stale roster BEFORE taking its transaction connection,
// so neither one listing nor two concurrent listings can deadlock waiting for a connection to
// store the refreshed roster, and SentStatements shows the roster write before BEGIN/DECLARE.
//
// Base verdict: fails at the base commit (the base reads the listing before refreshing the roster
// and opens no stream cursor transaction).
func TestAStreamResolvesAStaleRosterBeforeItHoldsAConnection(t *testing.T) {
	// Not parallel: restricts its pool to one connection and inspects exact statement ordering.
	rawDB := storetest.Open(t)
	sent := &storetest.SentStatements{}
	// A 1-connection pool wrapped in SentStore.
	sentDB := storetest.SentStore(t, storetest.SingleConnection(t, rawDB), sent)

	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	listenerURL := streamFakeListener(t, roster)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store:    sentDB,
		envoyURL: listenerURL,
		identity: headerIdentity(sentDB),
	})
	served.rosters.ttl = pastTheRun

	keys := seedSmallStreamIssues(t, rawDB, "ROST", 4)
	for _, k := range keys {
		if _, err := rawDB.Pool.Exec(t.Context(), `update issues set route = 'role:sre' where key = $1`, k); err != nil {
			t.Fatalf("route %s: %v", k, err)
		}
	}
	setIssueStreamBlockSize(served, 2)

	expireRoster := func() {
		if _, err := rawDB.Pool.Exec(t.Context(), `
			insert into route_roster (id, answered, sessions, sent_at, expires_at, reason, reason_sent_at)
			values (true, true, '[]'::jsonb, now() - interval '2 minutes', now() - interval '1 minute', '', now() - interval '2 minutes')
			on conflict (id) do update
			set answered = excluded.answered, sessions = excluded.sessions,
			    sent_at = excluded.sent_at, expires_at = excluded.expires_at,
			    reason = excluded.reason, reason_sent_at = excluded.reason_sent_at`); err != nil {
			t.Fatalf("seed stale route_roster: %v", err)
		}
		served.rosters.mu.Lock()
		served.rosters.builtSent = time.Time{}
		served.rosters.mu.Unlock()
	}

	// Single listing with stale roster on 1-connection pool.
	expireRoster()
	before := len(sent.Statements())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/issues?project=ROST", nil)
	req.Header.Set("X-Dispatch-User", "alice")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("single listing: status=%d body=%s", rec.Code, rec.Body.String())
	}
	listed := decodeBody[[]displaymodel.IssueSummary](t, rec)
	if len(listed) != 4 {
		t.Fatalf("got %d issues, want 4", len(listed))
	}
	for _, item := range listed {
		if item.RouteStatus == nil || *item.RouteStatus != model.RouteLive {
			t.Fatalf("issue %s route_status=%v, want live", item.Key, item.RouteStatus)
		}
	}
	stmts := sent.Statements()[before:]
	rosterStoreIdx, declareIdx := -1, -1
	for i, st := range stmts {
		lower := strings.ToLower(st.SQL)
		if strings.Contains(lower, "insert into route_roster") && rosterStoreIdx < 0 {
			rosterStoreIdx = i
		}
		if _, ok := splitCursorDeclare(st.SQL); ok && declareIdx < 0 {
			declareIdx = i
		}
	}
	if rosterStoreIdx < 0 || declareIdx < 0 {
		t.Fatalf("expected both route_roster store (%d) and cursor DECLARE (%d) in SentStatements", rosterStoreIdx, declareIdx)
	}
	if rosterStoreIdx > declareIdx {
		t.Fatalf("route_roster store (stmt %d) ran after cursor DECLARE (stmt %d), want before", rosterStoreIdx, declareIdx)
	}

	// Two concurrent listings on the same 1-connection pool with a stale roster.
	expireRoster()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cctx, ccancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer ccancel()
			r := httptest.NewRequestWithContext(cctx, http.MethodGet, "/api/v1/issues?project=ROST", nil)
			r.Header.Set("X-Dispatch-User", "alice")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				errs <- fmt.Errorf("reader %d: status=%d body=%s", idx, w.Code, w.Body.String())
				return
			}
			var items []displaymodel.IssueSummary
			if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
				errs <- fmt.Errorf("reader %d: decode: %v", idx, err)
				return
			}
			for _, it := range items {
				if it.RouteStatus == nil || *it.RouteStatus != model.RouteLive {
					errs <- fmt.Errorf("reader %d: %s route_status=%v, want live", idx, it.Key, it.RouteStatus)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	requireStreamPoolClean(t, sentDB, 0)
}

// TestTwoStreamsHoldOneConnectionEachAndGiveItBack verifies that two concurrent streamed listings
// with slow readers raise the pool's acquired count by two while running, give both connections
// back when done with no backend left idle in transaction, and report stream_hold_ms covering
// each stream's hold on its access-log line.
//
// Base verdict: fails at the base commit (the base releases its connection before writing and
// writes no stream_hold_ms).
func TestTwoStreamsHoldOneConnectionEachAndGiveItBack(t *testing.T) {
	// Not parallel: swaps the default slog logger and observes exact pool acquisition counts.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedSmallStreamIssues(t, database, "HOLD", 6)
	setIssueStreamBlockSize(served, 2)
	logged := captureLog(t)

	baseAcquired := database.Pool.Stat().AcquiredConns()
	w1, w2 := newPausingWriter(), newPausingWriter()
	done1, done2 := make(chan struct{}), make(chan struct{})

	start := func(pw *pausingWriter, done chan struct{}) {
		go func() {
			defer close(done)
			req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=HOLD", nil)
			req.Header.Set("X-Dispatch-User", "alice")
			handler.ServeHTTP(pw, req)
		}()
	}
	start(w1, done1)
	start(w2, done2)

	testwait.Receive(t, "first stream to make its first body write", w1.wrote)
	testwait.Receive(t, "second stream to make its first body write", w2.wrote)

	if got := database.Pool.Stat().AcquiredConns(); got != baseAcquired+2 {
		close(w1.release)
		close(w2.release)
		t.Fatalf("while two streams are paused mid-body: AcquiredConns=%d, want %d (base %d + 2)", got, baseAcquired+2, baseAcquired)
	}
	testwait.Span(t, 30*time.Millisecond, "the streams stay paused for 30 ms so that stream_hold_ms, the server's own timing of each hold, has a known lower bound; no state of the server shows how long a hold lasted")

	close(w1.release)
	close(w2.release)
	testwait.Receive(t, "first stream to finish", done1)
	testwait.Receive(t, "second stream to finish", done2)

	if w1.Code != http.StatusOK || w2.Code != http.StatusOK {
		t.Fatalf("stream statuses = %d, %d, want 200, 200", w1.Code, w2.Code)
	}
	requireStreamPoolClean(t, database, baseAcquired)

	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 2 {
		t.Fatalf("got %d access-log lines, want 2:\n%s", len(lines), logged.String())
	}
	for i, line := range lines {
		holdStr, ok := horizontest.Field(line, "stream_hold_ms")
		if !ok {
			t.Errorf("line %d missing stream_hold_ms: %s", i, line)
			continue
		}
		holdMS, err := strconv.ParseInt(holdStr, 10, 64)
		if err != nil || holdMS < 20 {
			t.Errorf("line %d stream_hold_ms=%q, want >= 20 ms covering the 30 ms hold: %s", i, holdStr, line)
		}
		if _, ok := horizontest.Field(line, "stream_hold_start_ms"); !ok {
			t.Errorf("line %d missing stream_hold_start_ms: %s", i, line)
		}
	}
}

// TestEveryUnpagedListingFormStreams is the inventory test over every query key declared on
// issueListQuery (routes_shapes.go): it fails if any key of issueListQuery has no row, verifies
// that every unpaged form at the present streams (writing its first block before its last fetch
// over a list longer than one block), and verifies that paged forms, as_of reads, judged
// route_status states, an after= this server cannot page (400 INVALID_QUERY) and an unpaged
// listing of one priority's issues once the server sends that page its own statement
// (priorityPageSource, after the fills of priority_members) stay buffered.
//
// Base verdict: fails at the base commit (no unpaged form streams at the base).
func TestEveryUnpagedListingFormStreams(t *testing.T) {
	// Not parallel: swaps the default slog logger and traces statements one request at a time.
	rawDB := storetest.Open(t)
	sent := &storetest.SentStatements{}
	sentDB := storetest.SentStore(t, rawDB, sent)
	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	listenerURL := streamFakeListener(t, roster)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store:    sentDB,
		envoyURL: listenerURL,
		identity: headerIdentity(sentDB),
	})
	served.rosters.ttl = pastTheRun
	setIssueStreamBlockSize(served, 2)

	// Seed a small fixture where every filter matches >= 3 issues (more than one block of B=2).
	ctx := t.Context()
	if _, err := rawDB.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('INV', 'Inventory', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	prioID := createTestPriority(t, handler, map[string]any{"id": "inv-prio", "title": "Inventory priority"}, "alice").ID
	parentResp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "INV", "title": "Parent issue", "priority": 1, "labels": []string{"alpha"},
	}, "alice")
	if parentResp.Code != http.StatusCreated {
		t.Fatalf("create parent: %d %s", parentResp.Code, parentResp.Body.String())
	}
	parentKey := decodeBody[model.Issue](t, parentResp).Key

	closedStart := time.Now().UTC().Add(-2 * time.Hour)
	closedEnd := time.Now().UTC().Add(2 * time.Hour)
	updatedStart := time.Now().UTC().Add(-2 * time.Hour)

	for i := range 4 {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "INV", "title": fmt.Sprintf("Open child %d", i), "parent": parentKey,
			"priority": 1, "labels": []string{"alpha"}, "advances": []string{prioID}, "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create open child %d: %d %s", i, created.Code, created.Body.String())
		}
		key := decodeBody[model.Issue](t, created).Key
		if r := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("pin %s: %d %s", key, r.Code, r.Body.String())
		}
		if r := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "backlog"}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("backlog %s: %d %s", key, r.Code, r.Body.String())
		}
		if r := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"route": "role:sre"}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("route %s: %d %s", key, r.Code, r.Body.String())
		}
	}
	// Seed 3 closed issues for closed_since / closed_before.
	for i := range 3 {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "INV", "title": fmt.Sprintf("Closed issue %d", i), "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create closed %d: %d %s", i, created.Code, created.Body.String())
		}
		key := decodeBody[model.Issue](t, created).Key
		if r := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("close %s: %d %s", key, r.Code, r.Body.String())
		}
	}
	// Read a valid as_of cut slightly after seeding.
	cut := time.Now().UTC().Format(time.RFC3339)
	cursor := priorityPageCursorOf(displaymodel.IssueSummary{Key: parentKey, Status: "todo", Rank: "a", CreatedAt: time.Now().UTC()})

	// Build the inventory table covering every query tag of issueListQuery.
	type formRow struct {
		key        string // issueListQuery tag covered ("" for bare or extra rows)
		name       string
		target     string
		wantStream bool
		// wantStatus is the answer's status, 200 where it is zero.
		wantStatus int
		// listenerDown disables the fake listener so route_status=unknown matches >= 3 rows.
		listenerDown bool
		// servedPage runs the fills of priority_members before the row, so the server sends a
		// listing of one priority's issues that page's own statement; it is the last row's.
		servedPage bool
	}
	rows := []formRow{
		{key: "", name: "bare unpaged", target: "/api/v1/issues", wantStream: true},
		{key: "pinned", name: "pinned", target: "/api/v1/issues?pinned=true", wantStream: true},
		{key: "project", name: "project", target: "/api/v1/issues?project=INV", wantStream: true},
		{key: "status", name: "status", target: "/api/v1/issues?status=backlog", wantStream: true},
		{key: "parent", name: "parent", target: "/api/v1/issues?parent=" + parentKey, wantStream: true},
		{key: "label", name: "label", target: "/api/v1/issues?label=alpha", wantStream: true},
		{key: "updated_since", name: "updated_since", target: "/api/v1/issues?updated_since=" + url.QueryEscape(updatedStart.Format(time.RFC3339)), wantStream: true},
		{key: "closed_since", name: "closed_since", target: "/api/v1/issues?closed_since=" + url.QueryEscape(closedStart.Format(time.RFC3339)), wantStream: true},
		{key: "closed_before", name: "closed_before", target: "/api/v1/issues?closed_before=" + url.QueryEscape(closedEnd.Format(time.RFC3339)), wantStream: true},
		{key: "priority", name: "priority", target: "/api/v1/issues?priority=1", wantStream: true},
		{key: "advances", name: "advances", target: "/api/v1/issues?advances=" + prioID, wantStream: true},
		{key: "own", name: "own", target: "/api/v1/issues?advances=" + prioID + "&own=true", wantStream: true},
		{key: "moved", name: "moved", target: "/api/v1/issues?moved=true&status=backlog", wantStream: true},
		{key: "open", name: "open", target: "/api/v1/issues?open=true", wantStream: true},
		{key: "order", name: "order=rank", target: "/api/v1/issues?order=rank", wantStream: true},
		{key: "route_status", name: "route_status=unknown", target: "/api/v1/issues?project=INV&route_status=unknown", wantStream: true, listenerDown: true},
		{key: "", name: "route_status=live (judged, buffered)", target: "/api/v1/issues?project=INV&route_status=live", wantStream: false},
		{key: "", name: "route_status=holder_unresponsive (judged, buffered)", target: "/api/v1/issues?project=INV&route_status=holder_unresponsive", wantStream: false},
		{key: "", name: "route_status=no_holder (judged, buffered)", target: "/api/v1/issues?project=INV&route_status=no_holder", wantStream: false},
		{key: "limit", name: "paged limit (buffered)", target: "/api/v1/issues?project=INV&limit=2", wantStream: false},
		{key: "offset", name: "paged offset (buffered)", target: "/api/v1/issues?project=INV&offset=1", wantStream: false},
		{key: "as_of", name: "as_of cut (buffered)", target: "/api/v1/issues?project=INV&as_of=" + url.QueryEscape(cut), wantStream: false},
		{key: "after", name: "after while the server sends the listing's text (refused, buffered)", target: "/api/v1/issues?advances=" + prioID + "&after=" + url.QueryEscape(cursor), wantStream: false, wantStatus: http.StatusBadRequest},
		{key: "", name: "advances=<id> once its page is served (buffered)", target: "/api/v1/issues?advances=" + prioID, wantStream: false, servedPage: true},
	}

	// Inventory check: every query tag declared on issueListQuery must appear in rows.
	covered := map[string]bool{}
	for _, r := range rows {
		if r.key != "" {
			covered[r.key] = true
		}
	}
	qType := reflect.TypeOf(issueListQuery{})
	declared := map[string]bool{}
	for i := range qType.NumField() {
		tag := qType.Field(i).Tag.Get("query")
		if tag == "" {
			continue
		}
		declared[tag] = true
		if !covered[tag] {
			t.Errorf("issueListQuery declares query key %q which has no row in TestEveryUnpagedListingFormStreams", tag)
		}
	}
	for k := range covered {
		if !declared[k] {
			t.Errorf("TestEveryUnpagedListingFormStreams has row for %q which is not a query key of issueListQuery", k)
		}
	}

	logged := captureLog(t)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if row.servedPage {
				fillPriorityMembers(t, rawDB)
				testwait.Until(t, "the server to send a priority's page its own statement", func() (struct{}, bool) {
					_, served := served.priorityPageSource(ctx)
					return struct{}{}, served
				})
			}
			roster.down.Store(row.listenerDown)
			served.rosters.ttl, served.rosters.silenceTTL = 0, 0

			var wroteBeforeLastFetch atomic.Bool
			var wroteAny atomic.Bool
			setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
				if fetch >= 2 && wroteAny.Load() {
					wroteBeforeLastFetch.Store(true)
				}
				return nil
			})
			defer setIssueStreamBeforeFetch(served, nil)

			before := len(sent.Statements())
			mark := logged.Len()
			sink := &failingStreamWriter{
				ResponseRecorder: httptest.NewRecorder(),
				onWrite: func(_ int, body []byte) {
					if len(body) > 0 {
						wroteAny.Store(true)
					}
				},
			}
			req := httptest.NewRequest(http.MethodGet, row.target, nil)
			req.Header.Set("X-Dispatch-User", "alice")
			handler.ServeHTTP(sink, req)
			if want := cmp.Or(row.wantStatus, http.StatusOK); sink.Code != want {
				t.Fatalf("GET %s: status=%d body=%s, want %d", row.target, sink.Code, sink.Body.String(), want)
			}

			stmts := sent.Statements()[before:]
			declares, fetches := 0, 0
			for _, st := range stmts {
				if _, ok := splitCursorDeclare(st.SQL); ok {
					declares++
				}
				if isCursorFetch(st.SQL) {
					fetches++
				}
			}
			lines := accesslogtest.Lines(logged.String()[mark:])
			if len(lines) != 1 {
				t.Fatalf("GET %s wrote %d access-log lines, want 1", row.target, len(lines))
			}
			line := lines[0]
			_, hasFetches := horizontest.Field(line, "stream_fetches")
			_, hasFirstByte := horizontest.Field(line, "first_byte_ms")

			if row.wantStream {
				if declares != 1 || fetches < 2 {
					t.Errorf("GET %s: declares=%d fetches=%d, want 1 declare and >= 2 fetches", row.target, declares, fetches)
				}
				if !wroteBeforeLastFetch.Load() {
					t.Errorf("GET %s: did not write its first rows before a later fetch", row.target)
				}
				if !hasFetches || !hasFirstByte {
					t.Errorf("GET %s: line missing stream_fetches (%v) or first_byte_ms (%v): %s", row.target, hasFetches, hasFirstByte, line)
				}
			} else {
				if declares != 0 || fetches != 0 {
					t.Errorf("GET %s (buffered): declares=%d fetches=%d, want 0 and 0", row.target, declares, fetches)
				}
				if hasFetches || hasFirstByte {
					t.Errorf("GET %s (buffered): line carries stream fields: %s", row.target, line)
				}
			}
		})
	}
}

// TestEveryStreamedListingAnswersTheUnpagedStatementsBytes proves R6's fourth term (and R3) over
// seedListCorpus with its component attachments and routed issues: every streamed form of the
// inventory answers byte for byte the buffered answer of the same request (through the base path
// readIssueListing + WriteJSON, including the pinned listing text (listingTextsV1) with the
// caller's login for pinned=true), with and without Dispatch-Trees: 1, and for an empty list.
//
// Base verdict: passes at the base commit (both sides run the buffered path when the buffered
// seam is absent); at the head it proves the streamed path is byte-identical to the buffered path.
func TestEveryStreamedListingAnswersTheUnpagedStatementsBytes(t *testing.T) {
	// Not parallel: toggles server.issueStreamBuffered and reads the seeded corpus one request at a time.
	corpus := seedListCorpus(t)
	attachStreamCorpusComponents(t, corpus)

	// Give some issues in PRD02 routes so route_status and reach fields are compared byte for byte.
	if _, err := corpus.database.Pool.Exec(t.Context(), `
		update issues set route = case number % 2 when 0 then 'role:sre' else 'role:unheld' end
		where project_key = 'PRD02' and number <= 20`); err != nil {
		t.Fatalf("seed routes on PRD02: %v", err)
	}

	roster := &fakeRoster{}
	roster.set("ses-sre", "sre")
	listenerURL := streamFakeListener(t, roster)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store:    corpus.database,
		envoyURL: listenerURL,
		identity: headerIdentity(corpus.database),
	})
	served.rosters.ttl, served.rosters.silenceTTL = pastTheRun, pastTheRun
	// The seam answers whether this build has a stream to set: the base commit has none, and its
	// answers are the buffered ones, which the comparison below holds the stream's to.
	stream := setIssueStreamBlockSize(served, 50)
	logged := captureLog(t)

	moment := func(place int) string {
		return url.QueryEscape(corpus.start.Add(time.Duration(place) * time.Minute).Format(time.RFC3339))
	}
	largest := corpus.priorities[0]

	// priorityPage is a listing of one priority's issues and nothing else, which priority_members
	// answers in the listing's order once its fills are done (listPriorityPage), with no stream:
	// R6 measures it to its last byte.
	cases := []struct {
		name         string
		target       string
		listenerDown bool
		priorityPage bool
	}{
		{"project", "/api/v1/issues?project=PRD02", false, false},
		{"status", "/api/v1/issues?project=PRD02&status=in_progress", false, false},
		{"parent", "/api/v1/issues?parent=" + corpus.parents[0], false, false},
		{"label", "/api/v1/issues?project=PRD02&label=alpha", false, false},
		{"updated_since", "/api/v1/issues?project=PRD02&updated_since=" + moment(listCorpusIssues/2), false, false},
		{"closed_since", "/api/v1/issues?project=PRD02&closed_since=" + moment(listCorpusIssues/3), false, false},
		{"closed_before", "/api/v1/issues?project=PRD02&closed_before=" + moment(2*listCorpusIssues/3), false, false},
		{"priority", "/api/v1/issues?project=PRD02&priority=1", false, false},
		{"advances", "/api/v1/issues?advances=" + largest, false, true},
		{"own", "/api/v1/issues?advances=" + largest + "&own=true", false, false},
		{"moved", "/api/v1/issues?project=PRD02&moved=true&status=backlog", false, false},
		{"open", "/api/v1/issues?project=PRD02&open=true", false, false},
		{"pinned", "/api/v1/issues?pinned=true", false, false},
		{"route_status=unknown", "/api/v1/issues?project=PRD02&route_status=unknown", true, false},
		{"empty list", "/api/v1/issues?project=NO_SUCH_PROJECT", false, false},
	}

	read := func(target string, trees bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("X-Dispatch-User", "alice")
		if trees {
			req.Header.Set(displayTreesHeader, "1")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	for _, tc := range cases {
		for _, trees := range []bool{false, true} {
			sub := tc.name
			if trees {
				sub += "+trees"
			}
			t.Run(sub, func(t *testing.T) {
				roster.down.Store(tc.listenerDown)
				// Reset cached roster so toggling down takes effect cleanly for both reads of this case.
				served.rosters.mu.Lock()
				served.rosters.builtSent = time.Time{}
				served.rosters.mu.Unlock()
				if _, err := corpus.database.Pool.Exec(t.Context(), `delete from route_roster`); err != nil {
					t.Fatalf("clear route_roster: %v", err)
				}

				setIssueStreamBuffered(served, false)
				mark := logged.Len()
				streamed := read(tc.target, trees)
				if streamed.Code != http.StatusOK {
					t.Fatalf("streamed GET %s (trees=%v): status=%d body=%.200s", tc.target, trees, streamed.Code, streamed.Body.String())
				}
				streams := stream && !tc.priorityPage
				if lines := accesslogtest.Lines(logged.String()[mark:]); len(lines) != 1 {
					t.Fatalf("the streamed read wrote %d request lines, want one", len(lines))
				} else if _, streamedLine := horizontest.Field(lines[0], "stream_fetches"); streamedLine != streams {
					t.Fatalf("GET %s (trees=%v) wrote a line with stream_fetches %v, want %v (the form %s a stream): %s", tc.target, trees, streamedLine, streams, map[bool]string{true: "is", false: "is not"}[streams], lines[0])
				}

				setIssueStreamBuffered(served, true)
				buffered := read(tc.target, trees)
				setIssueStreamBuffered(served, false)
				if buffered.Code != http.StatusOK {
					t.Fatalf("buffered GET %s (trees=%v): status=%d body=%.200s", tc.target, trees, buffered.Code, buffered.Body.String())
				}

				if gotCT, wantCT := streamed.Header().Get("Content-Type"), buffered.Header().Get("Content-Type"); gotCT != wantCT {
					t.Errorf("Content-Type = %q, want %q", gotCT, wantCT)
				}
				if !bytes.Equal(streamed.Body.Bytes(), buffered.Body.Bytes()) {
					at := 0
					a, b := streamed.Body.Bytes(), buffered.Body.Bytes()
					for at < len(a) && at < len(b) && a[at] == b[at] {
						at++
					}
					t.Fatalf("GET %s (trees=%v): streamed (%d bytes) differs from buffered (%d bytes) at byte %d\nstreamed: %q\nbuffered: %q",
						tc.target, trees, len(a), len(b), at, string(a[max(0, at-40):min(len(a), at+80)]), string(b[max(0, at-40):min(len(b), at+80)]))
				}
			})
		}
	}
}

// attachStreamCorpusComponents gives the corpus's issues the component attachments of
// attachListCorpusComponents (priority_list_equality_test.go), which every fifth issue of a
// project carries and each issue below it inherits, so the streamed and the buffered answers are
// compared over rows whose components resolve. It leaves out that function's check of how the
// database sorts web-ui and webapp, which only the plan comparison of that test needs: the
// streamed and the buffered answer here come from one database and one collation.
func attachStreamCorpusComponents(t *testing.T, corpus listCorpus) {
	t.Helper()
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			select key, 1, 'acme/' || lower(key), 'main', 1, '{"kind":"system","id":"test"}'::jsonb from projects`,
		`insert into architecture_snapshots (project_key, commit, files) select key, 'c1', '{}'::jsonb from projects`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			select s.project_key, c.id, 'Component ' || c.id, '', null, s.id, 1
			from architecture_snapshots s cross join unnest(array['api', 'daemon', 'web-ui', 'webapp']) c(id)`,
		`insert into issue_components (issue_key, mode, reason)
			select key, case when number % 10 = 0 then 'none' else 'explicit' end,
			       case when number % 10 = 0 then 'not architectural' end
			from issues where number % 5 = 0`,
		`insert into issue_component_members (issue_key, project_key, component_id)
			select i.key, i.project_key, c.id
			from issues i join issue_components ic on ic.issue_key = i.key and ic.mode = 'explicit'
			cross join unnest(array['webapp', 'web-ui', 'daemon']) with ordinality c(id, place)
			where c.place <= i.number % 3 + 1 and i.number % 35 <> 0
			union all
			select i.key, i.project_key, 'retired-part'
			from issues i join issue_components ic on ic.issue_key = i.key and ic.mode = 'explicit'
			where i.number % 15 = 0`,
	} {
		if _, err := corpus.database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("write the corpus's component attachments: %v", err)
		}
	}
}
