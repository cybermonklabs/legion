//go:build requestroletiming

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	requestRoleWarmups = 10
	requestRoleSamples = 100
)

// TestRequestRoleTop20ReadLatency compares mounted GET handlers on one existing scale-1 corpus without migrating it.
//
//nolint:paralleltest // this test measures the clock on an isolated timing Job.
func TestRequestRoleTop20ReadLatency(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	mode, err := requestRoleMode(os.Getenv("DISPATCH_BENCH_MODE"))
	if err != nil {
		t.Fatal(err)
	}
	databaseURL := requestRoleInput(t, benchtime.DatabaseURLEnv)
	inputPath := requestRoleInput(t, "DISPATCH_BENCH_ROWS")
	output := requestRoleInput(t, "DISPATCH_BENCH_OUT")
	revision := requestRoleInput(t, "DISPATCH_BENCH_REVISION")
	if decoded, err := hex.DecodeString(revision); err != nil || len(decoded) != 20 {
		t.Fatal("DISPATCH_BENCH_REVISION must be the measured checkout's full 40-hex commit")
	}
	windowFrom, err := time.Parse(time.RFC3339, requestRoleInput(t, "DISPATCH_BENCH_WINDOW_FROM"))
	if err != nil {
		t.Fatalf("DISPATCH_BENCH_WINDOW_FROM must be RFC3339: %v", err)
	}
	windowTo, err := time.Parse(time.RFC3339, requestRoleInput(t, "DISPATCH_BENCH_WINDOW_TO"))
	if err != nil || !windowTo.After(windowFrom) {
		t.Fatalf("DISPATCH_BENCH_WINDOW_TO must be RFC3339 and later than the start: %v", err)
	}
	getLines, err := strconv.ParseInt(requestRoleInput(t, "DISPATCH_BENCH_GET_LINES"), 10, 64)
	if err != nil || getLines < 1 {
		t.Fatal("DISPATCH_BENCH_GET_LINES must count all GET access-log lines in the complete ranking window")
	}
	input := requestRoleReadFile(t, inputPath)
	rows, err := readRequestRoleRows(bytes.NewReader(input))
	if err != nil {
		t.Fatalf("read production top20 input: %v", err)
	}
	var ranked int64
	for _, row := range rows {
		ranked += row.count
	}
	if ranked > getLines {
		t.Fatalf("top20 counts total %d, above the window's %d GET lines", ranked, getLines)
	}
	if mode == "content" && requestRoleDigest(input) != "c2afede586cfbbff2a02fb9da94a3ecfe8f57def124332e96ed50b6531f8c0da" {
		t.Fatal("content timing requires the pinned complete top20 input, not a replacement ranking")
	}
	if err := os.MkdirAll(output, 0o700); err != nil {
		t.Fatalf("create timing artifact directory: %v", err)
	}
	requestRoleWriteFile(t, output, "top20.tsv", input)
	seedLog := requestRoleReadFile(t, requestRoleInput(t, "DISPATCH_BENCH_SEED_LOG"))
	if !bytes.Contains(seedLog, []byte("dispatch-seed: scale 1,")) || bytes.Contains(seedLog, []byte("dispatch-seed: profile")) {
		t.Fatal("DISPATCH_BENCH_SEED_LOG must be this database's default-profile dispatch-seed --scale 1 output")
	}
	requestRoleWriteFile(t, output, "seed.log", seedLog)

	database := benchtime.OpenStore(t, databaseURL)
	census, projects := requestRoleCorpus(t, database)
	runner := benchtime.Open(t, databaseURL)
	seeded := runner.Subjects()
	fixture := requestRoleContentFixture(t, database, mode, seeded.Project, output)
	if len(seeded.AnswerSessions) < 2 || seeded.AnswerSessions[1].InWindow < 1 {
		t.Fatal("the scale-1 corpus has no populated session-answer window")
	}
	subjects := map[string]string{
		"project": seeded.Project, "issue": seeded.Issue, "artifact": seeded.AnchoredDocument,
		"session": seeded.AnswerSessions[1].Session, "answers_since": seeded.AnswersSince.Format(time.RFC3339Nano),
		"handoff": requestRoleHandoffID,
	}
	var issue string
	if err := database.Pool.QueryRow(t.Context(), `
		select i.key from issues i where i.project_key = $1
		  and exists (select 1 from comments c where c.issue_key = i.key and c.deleted_at is null and c.ask_id is null)
		  and exists (select 1 from asks a where a.issue_key = i.key)
		order by (select count(*) from issues c where c.parent_key = i.key)
		       + (select count(*) from issue_links l where l.issue_key = i.key) desc, i.key
		limit 1`, seeded.Project).Scan(&issue); err != nil {
		t.Fatalf("bind a linked seeded issue with comments and asks: %v", err)
	}
	subjects["issue"] = issue
	var artifact string
	if err := database.Pool.QueryRow(t.Context(), `
		select (anchor->>'artifact_id')::uuid::text from comments
		where anchor is not null and anchor->>'artifact_id' is not null
		group by 1 order by count(*) desc, 1 limit 1`).Scan(&artifact); err != nil {
		t.Fatalf("bind the most-commented document with a deterministic tie break: %v", err)
	}
	subjects["artifact"] = artifact
	var version int
	if err := database.Pool.QueryRow(t.Context(), `select max(number) from artifact_versions where artifact_id = $1`, subjects["artifact"]).Scan(&version); err != nil || version < 1 {
		t.Fatalf("bind a stored document version: number=%d error=%v", version, err)
	}
	subjects["version"] = strconv.Itoa(version)
	var comment string
	if err := database.Pool.QueryRow(t.Context(), `
		select id::text from comments where issue_key = $1 and deleted_at is null
		order by (anchor is null) desc, created_at, id limit 1`, subjects["issue"]).Scan(&comment); err != nil {
		t.Fatalf("bind a comment of the seeded issue: %v", err)
	}
	subjects["comment"] = comment
	var referenceIssue string
	if err := database.Pool.QueryRow(t.Context(), `
		select i.key from issues i
		where i.project_key = $1 and exists (select 1 `+
		fmt.Sprintf(requestRoleCitationFrom, "i.key", "$2")+`)
		order by (select count(*) from issues c where c.parent_key = i.key)
		       + (select count(*) from issue_links l where l.issue_key = i.key) desc,
		         i.key collate "C" limit 1`, seeded.Project, requestRolePerson).Scan(&referenceIssue); err != nil {
		t.Fatalf("bind a separate seeded reference issue with an existing unpublished citing comment: %v", err)
	}
	referenceSource := requestRoleReadReferenceSource(t, database, referenceIssue, requestRolePerson)
	for name, value := range requestRoleReferenceSubjects(referenceSource, 0) {
		subjects[name] = value
	}
	requestRoleJSON(t, output, "reference-subjects.json", map[string]string{
		"issue": subjects["issue"], "reference_issue": referenceIssue,
		"reference_comment": referenceSource.ID, "reference_body_sha256": referenceSource.SHA256,
	})
	rows, err = bindRequestRoleRows(rows, subjects)
	if err != nil {
		t.Fatal(err)
	}
	requestRoleSupplement(t, database, subjects)

	sessions := peoplestore.NewPgSessionStore(database.Pool)
	generation, err := sessions.EnsureSession(t.Context(), requestRolePerson)
	if err != nil {
		t.Fatalf("establish the seeded person's real sign-in session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(requestRolePerson, generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse the seeded person's signed session cookie: %v", err)
	}
	measurementNow := seeded.AnswersSince.Add(72*time.Hour + time.Second)
	clk := requestRoleClock{Clock: clock.Real(), offset: time.Until(measurementNow)}
	roster := []envoy.Session{{SessionID: subjects["session"], Title: "Seeded timing session", State: envoy.StateLive,
		LastSeen: measurementNow.UnixMilli(), Roles: []string{}, Capabilities: []string{}}}
	requestRoleJSON(t, output, "listener-roster.json", roster)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
			http.Error(w, "the timing listener serves only GET /v1/sessions", http.StatusNotFound)
			return
		}
		WriteJSON(w, http.StatusOK, roster)
	}))
	testcleanup.Add(t, listener.Close)
	serverLog := requestRoleCreate(t, output, "server.jsonl")
	arms := requestRoleArms(t, mode, database, sessions, listener.URL, &clk, serverLog, seeded)
	var owner string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_userbyid(relowner) from pg_class where oid = 'issues'::regclass`).Scan(&owner); err != nil {
		t.Fatalf("read the issues table owner: %v", err)
	}
	actualViewers := make(map[string]any, len(arms))
	for _, arm := range arms {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/whoami", nil)
		request.AddCookie(cookie)
		_, actual, resolved, err := arm.server.served.requestViewerOf(withAdmittedCaller(t, arm.server.served, request))
		if err != nil || !resolved || actual.Person != requestRolePerson || !actual.Open || actual.All ||
			!slices.Equal(actual.Sees, projects) || actual.AnyPrivate != (mode == "content") {
			t.Fatalf("%s signed caller's resolved viewer=%+v resolved=%t error=%v", arm.name, actual, resolved, err)
		}
		arm.viewer = store.Viewer{Person: actual.Person, Session: actual.Session, Sees: actual.Sees, HeldTo: actual.HeldTo, Open: actual.Open}
		actualViewers[arm.name] = actual
	}
	viewer := arms[0].viewer
	for index, arm := range arms {
		want := owner
		if index == 1 {
			want = store.RequestRole
		}
		requestRoleCheckRole(t, arm, viewer, want)
		admission := requestRoleRow{pattern: "/api/v1/whoami", target: "/api/v1/whoami"}
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, admission.target, nil)
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		arm.server.handler.ServeHTTP(response, request)
		if err := checkRequestRoleAnswer(admission, response.Code, response.Body.Bytes(), subjects); err != nil {
			t.Fatalf("%s caller admission: %v", arm.name, err)
		}
		arm.server.awaitWork(t)
	}

	referenceReaders := []requestRoleReferenceReader{
		{name: arms[0].name, server: arms[0].server, cookie: cookie},
		{name: arms[1].name, server: arms[1].server, cookie: cookie},
	}
	referenceEvent := requestRolePublishReference(t, database, referenceSource, referenceReaders, output)
	subjects["reference_event"] = strconv.FormatInt(referenceEvent, 10)
	requestRoleJSON(t, output, "reference-subjects.json", map[string]string{
		"issue": subjects["issue"], "reference_issue": referenceIssue,
		"reference_comment": referenceSource.ID, "reference_event": subjects["reference_event"],
		"reference_body_sha256": referenceSource.SHA256,
	})
	for _, arm := range arms {
		arm.server.awaitWork(t)
	}

	var targets bytes.Buffer
	targetWriter := csv.NewWriter(&targets)
	targetWriter.Comma = '\t'
	requestRoleRecord(t, targetWriter, "production_count", "method", "normalized_route", "seeded_target")
	for _, row := range rows {
		requestRoleRecord(t, targetWriter, strconv.FormatInt(row.count, 10), http.MethodGet, row.pattern, row.target)
	}
	targetWriter.Flush()
	if err := targetWriter.Error(); err != nil {
		t.Fatalf("encode seeded targets: %v", err)
	}
	requestRoleWriteFile(t, output, "targets.tsv", targets.Bytes())
	requestRoleJSON(t, output, "subjects.json", subjects)
	fixtureBytes, err := json.Marshal(fixture)
	if err != nil {
		t.Fatalf("encode the fixture digest: %v", err)
	}
	inputDigest, seedDigest := sha256.Sum256(input), sha256.Sum256(seedLog)
	requestRoleJSON(t, output, "run.json", map[string]any{
		"revision": revision, "go": runtime.Version(), "gomaxprocs": runtime.GOMAXPROCS(0),
		"mode": mode, "private_fixture": fixture, "actual_viewers": actualViewers,
		"private_fixture_sha256": requestRoleDigest(fixtureBytes),
		"started_at":             time.Now().UTC(), "warmups_per_arm_route": requestRoleWarmups, "samples_per_arm_route": requestRoleSamples,
		"arm_order":    "owner first on even samples; dispatch_app first on odd samples; serial requests",
		"top20_sha256": hex.EncodeToString(inputDigest[:]), "seed_log_sha256": hex.EncodeToString(seedDigest[:]),
		"production_window_from": windowFrom.UTC(), "production_window_to_exclusive": windowTo.UTC(), "production_get_lines": getLines,
		"corpus_before_fixture": census, "table_owner": owner, "request_role": store.RequestRole,
		"caller": requestRolePerson, "credential": "real signed cookie with database-backed session generation; no credential bytes retained",
		"seed":               "cmd/dispatch-seed --scale 1, default profile; run by the caller before this test",
		"api_clock_at_start": measurementNow, "api_clock": "API time shifted to the seed answer window, advancing at wall-clock rate; real elapsed-time deadlines",
		"supplemental_handoff":  map[string]string{"id": requestRoleHandoffID, "issue": subjects["issue"], "phase": "implement", "body": requestRoleHandoffBody, "created_at": "2025-01-01T00:00:00Z"},
		"reference_publication": map[string]any{"common_issue": subjects["issue"], "reference_issue": referenceIssue, "source_comment": referenceSource.ID, "event_id": referenceEvent, "evidence": "reference-publication.json", "body": "reference-source-body.txt", "body_sha256": referenceSource.SHA256, "timed": false},
		"other_setup_writes":    "one real user_sessions row; one disclosed same-body PATCH of an existing seeded comment through dispatch_app, its genuine comment.edited event, identical replaced body in post_body_history and reference publication stamps; normal route-roster cache and handler read-side bookkeeping",
		"paired_state":          "both roles use separate request pools on one database, not cloned worlds; read-side bookkeeping is shared and awaited between serial requests",
		"surface":               "ServeMux.ServeHTTP wall-clock duration, including auth, handler, SQL, JSON encoding and server logging; excludes client transport and assertions",
		"limits":                []string{"production access logs omit query strings; targets.tsv gives chosen queries", "one deterministic seeded target per production pattern, not a replay of its production parameter distribution", "external listener roster is a deterministic local HTTP stand-in, not production listener latency", "normal warm handler, document and list caches remain enabled", "one serial run on one database; p99 from 100 samples is descriptive, not a confidence bound", "DSN and signed cookie are deliberately not retained", "content mode uses an in-process query embedder returning one real seeded vector; external model latency and semantic quality are excluded", "content mode installs the same dormant SQL capture tracer on both arms; only unmeasured plan requests enable capture", "EXPLAIN ANALYZE reruns the captured search SQL after the timed cells with the same viewer and production scan settings; protected keyword candidate functions are expanded only for visible inner index evidence"},
		"percentiles":           "median averages the central pair; p99 uses nearest rank ceil(0.99*n)",
		"subject_selection":     "largest project; most-linked issue in it with non-ask comments and asks, lexical tie break; separate most-linked reference issue in the same project with an existing unpublished citation from the seeded person's unanchored non-ask issue comment, C lexical issue tie break, then comment creation time, UUID, block position and block ID; most-anchored document, UUID tie break; first unanchored issue comment, chronological and UUID tie break; populated benchmark answer session",
	})
	settingsRows, err := database.Pool.Query(t.Context(), `select name, setting, coalesce(unit, '') from pg_settings
		where name = any($1) order by name`, []string{"server_version", "shared_buffers", "work_mem", "maintenance_work_mem",
		"effective_cache_size", "fsync", "synchronous_commit", "full_page_writes", "random_page_cost", "jit",
		"max_parallel_workers_per_gather", "max_connections", "plan_cache_mode", "default_transaction_isolation", "statement_timeout"})
	if err != nil {
		t.Fatalf("read exact PostgreSQL settings: %v", err)
	}
	settings := make(map[string]string)
	for settingsRows.Next() {
		var name, value, unit string
		if err := settingsRows.Scan(&name, &value, &unit); err != nil {
			settingsRows.Close()
			t.Fatalf("decode PostgreSQL settings: %v", err)
		}
		settings[name] = value + unit
	}
	settingsRows.Close()
	if err := settingsRows.Err(); err != nil {
		t.Fatalf("read PostgreSQL settings: %v", err)
	}
	requestRoleJSON(t, output, "pg-settings.json", settings)

	raw := csv.NewWriter(requestRoleCreate(t, output, "raw.tsv"))
	raw.Comma = '\t'
	defer raw.Flush()
	requestRoleRecord(t, raw, "route", "production_count", "arm", "phase", "sample", "order", "status", "duration_ns", "response_bytes", "db_ms", "db_calls", "db_wait_ms", "roster_wait_ms")
	summary := csv.NewWriter(requestRoleCreate(t, output, "summary.tsv"))
	summary.Comma = '\t'
	defer summary.Flush()
	requestRoleRecord(t, summary, "route", "production_count", "arm", "n", "median_ms", "p99_ms")
	for rowIndex, row := range rows {
		requestRoleMeasureRow(t, row, fmt.Sprintf("response-%02d", rowIndex+1), subjects, arms, cookie, owner, viewer, output, raw, summary)
	}
	raw.Flush()
	summary.Flush()
	if err := raw.Error(); err != nil {
		t.Fatalf("write raw timings: %v", err)
	}
	if err := summary.Error(); err != nil {
		t.Fatalf("write timing summary: %v", err)
	}
	supplemental := 0
	if mode == "content" {
		supplemental = requestRoleMeasureSupplements(t, database, rows, subjects, arms, cookie, owner, seeded, output)
	}
	requestRoleJSON(t, output, "complete.json", map[string]any{
		"revision": revision, "mode": mode, "routes_exercised": len(rows), "measured_requests": len(rows) * 2 * requestRoleSamples,
		"supplemental_cells": supplemental, "supplemental_measured_requests": supplemental * 2 * requestRoleSamples,
		"finished_at": time.Now().UTC(),
	})
}

type requestRoleArm struct {
	name     string
	requests *store.Store
	server   *rlsServer
	logs     *requestRoleLogs
	viewer   store.Viewer
	capture  *requestRoleStatements
}

func newRequestRoleArm(t *testing.T, name string, requests, database *store.Store, sessions *peoplestore.PgSessionStore, listener string, clk clock.Clock, logs *os.File, embedder embed.Embedder) *requestRoleArm {
	t.Helper()
	cache := identity.NewCache(clk)
	caller := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: cache}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Identity: caller, Events: broker, Origins: testOrigins, Settle: time.Hour})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down %s document service: %v", name, err)
		}
	})
	capture := &requestRoleLogs{}
	logger := slog.New(requestRoleLogHandler{Handler: slog.NewJSONHandler(logs, nil).WithAttrs([]slog.Attr{slog.String("timing_arm", name)}), logs: capture})
	deps, err := NewDeps(DepsInput{Store: requests, System: database, Identity: caller, IdentityCache: cache,
		Docs: documents, Events: broker, ServerURL: testServerURL, EnvoyURL: listener, Clock: clk, Logger: logger, Embedder: embedder})
	if err != nil {
		t.Fatalf("build %s API dependencies: %v", name, err)
	}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	served.readWorkers = &duty.Work{}
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	server := &rlsServer{handler: mux, served: served, database: database}
	server.awaitWork(t)
	return &requestRoleArm{name: name, requests: requests, server: server, logs: capture}
}

func requestRoleCheckRole(t *testing.T, arm *requestRoleArm, viewer store.Viewer, want string) {
	t.Helper()
	var role, person, sees, session, held string
	var open bool
	if err := arm.requests.Pool.QueryRow(store.WithViewer(t.Context(), viewer), `
		select current_user::text, current_setting('dispatch.viewer_person'), current_setting('dispatch.viewer_open')::boolean,
		       current_setting('dispatch.viewer_sees'), current_setting('dispatch.viewer_session'), current_setting('dispatch.viewer_project')`,
	).Scan(&role, &person, &open, &sees, &session, &held); err != nil {
		t.Fatalf("check %s's actual request role and viewer: %v", arm.name, err)
	}
	if role != want || person != requestRolePerson || !open || sees != strings.Join(viewer.Sees, ",") ||
		session != viewer.Session || held != viewer.HeldTo || (arm.name == "owner" && store.IsRequestRole(role)) {
		t.Fatalf("%s ran as role=%q person=%q open=%v sees=%q session=%q held=%q, want role=%q viewer=%+v",
			arm.name, role, person, open, sees, session, held, want, viewer)
	}
}

func requestRoleCorpus(t *testing.T, database *store.Store) (map[string]int64, []string) {
	t.Helper()
	counts := make(map[string]int64)
	for _, table := range []struct {
		name string
		want int64
	}{{"projects", 10}, {"issues", 20000}, {"artifacts", 40000}, {"artifact_versions", 200000}, {"asks", 80000}, {"comments", 370000}, {"messages", 60000}} {
		var count int64
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from `+pgx.Identifier{table.name}.Sanitize()).Scan(&count); err != nil {
			t.Fatalf("count seeded %s: %v", table.name, err)
		}
		if count != table.want {
			t.Fatalf("%s has %d rows, want default dispatch-seed --scale 1's %d; the timing test never seeds or migrates", table.name, count, table.want)
		}
		counts[table.name] = count
	}
	var projects []string
	var private int
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(key order by key), count(*) filter (where visibility <> 'public') from projects`).Scan(&projects, &private); err != nil || private != 0 {
		t.Fatalf("require the default seed's ten public projects: private=%d error=%v", private, err)
	}
	var kind string
	if err := database.Pool.QueryRow(t.Context(), `select member_kind from people where email = $1`, requestRolePerson).Scan(&kind); err != nil || kind != "full" {
		t.Fatalf("require the seeded admitted full member: member_kind=%q error=%v", kind, err)
	}
	return counts, projects
}

func requestRoleSupplement(t *testing.T, database *store.Store, subjects map[string]string) {
	t.Helper()
	_, err := database.Pool.Exec(t.Context(), `
		insert into handoffs (id, issue_key, phase, version, body, author, created_at)
		values ($1, $2, 'implement', 1, $3, jsonb_build_object('kind', 'session', 'id', $4::text), '2025-01-01T00:00:00Z')`,
		requestRoleHandoffID, subjects["issue"], requestRoleHandoffBody, subjects["session"])
	if err != nil {
		t.Fatalf("insert the one disclosed supplemental handoff before either arm: %v", err)
	}
}

type requestRoleClock struct {
	clock.Clock
	offset time.Duration
}

func (c requestRoleClock) Now() time.Time { return time.Now().Add(c.offset) }
func (c requestRoleClock) NewTimer(d time.Duration) clock.Timer {
	return requestRoleTimer{Timer: c.Clock.NewTimer(d), clock: c}
}
func (c requestRoleClock) NewTimerAt(at time.Time) clock.Timer { return c.NewTimer(at.Sub(c.Now())) }
func (c requestRoleClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	return requestRoleTimer{Timer: c.Clock.AfterFunc(d, f), clock: c}
}
func (c requestRoleClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return c.WithTimeout(ctx, at.Sub(c.Now()))
}
func (c requestRoleClock) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	return c.WithTimeoutCause(ctx, at.Sub(c.Now()), cause)
}

type requestRoleTimer struct {
	clock.Timer
	clock requestRoleClock
}

func (t requestRoleTimer) ResetAt(at time.Time) bool { return t.Timer.Reset(at.Sub(t.clock.Now())) }

type requestRoleAccess struct {
	route                                 string
	status                                int
	dbMS, dbCalls, dbWaitMS, rosterWaitMS int64
}

type requestRoleLogs struct {
	mu     sync.Mutex
	count  int64
	access requestRoleAccess
}

func (l *requestRoleLogs) last() (int64, requestRoleAccess) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.count, l.access
}

type requestRoleLogHandler struct {
	slog.Handler
	logs *requestRoleLogs
}

func (h requestRoleLogHandler) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == "dispatch: request" {
		var access requestRoleAccess
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "route":
				access.route = attr.Value.String()
			case "status":
				access.status = int(attr.Value.Int64())
			case "db_ms":
				access.dbMS = attr.Value.Int64()
			case "db_calls":
				access.dbCalls = attr.Value.Int64()
			case "db_wait_ms":
				access.dbWaitMS = attr.Value.Int64()
			case "roster_wait_ms":
				access.rosterWaitMS = attr.Value.Int64()
			}
			return true
		})
		h.logs.mu.Lock()
		h.logs.count++
		h.logs.access = access
		h.logs.mu.Unlock()
	}
	return h.Handler.Handle(ctx, record)
}

func (h requestRoleLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return requestRoleLogHandler{Handler: h.Handler.WithAttrs(attrs), logs: h.logs}
}
func (h requestRoleLogHandler) WithGroup(name string) slog.Handler {
	return requestRoleLogHandler{Handler: h.Handler.WithGroup(name), logs: h.logs}
}

func requestRoleInput(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required for the top20 timing run", name)
	}
	return value
}

func requestRoleReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read timing input %s: %v", path, err)
	}
	return data
}

func requestRoleWriteFile(t *testing.T, directory, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, name), data, 0o600); err != nil {
		t.Fatalf("write timing artifact %s: %v", name, err)
	}
}

func requestRoleJSON(t *testing.T, directory, name string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode timing artifact %s: %v", name, err)
	}
	requestRoleWriteFile(t, directory, name, append(data, '\n'))
}

func requestRoleCreate(t *testing.T, directory, name string) *os.File {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(directory, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("create fresh timing artifact %s: %v", name, err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Errorf("close timing artifact %s: %v", name, err)
		}
	})
	return file
}

func requestRoleRecord(t *testing.T, writer *csv.Writer, fields ...string) {
	t.Helper()
	if err := writer.Write(fields); err != nil {
		t.Fatalf("write timing record: %v", err)
	}
}
