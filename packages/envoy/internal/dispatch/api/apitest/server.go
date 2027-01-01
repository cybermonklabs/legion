//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	sharedwait "github.com/sjawhar/envoy/testwait"
)

const ApiTestParallelism = 8

type refusalPanics struct{ store.Conn }

func (c refusalPanics) CheckContext(ctx context.Context, method string) error {
	if err := c.Conn.CheckContext(ctx, method); err != nil {
		panic(err)
	}
	return nil
}

func PanicOnARefusalAtACut(inner store.Conn) store.Conn { return refusalPanics{Conn: inner} }

// ContentWriteVerdict writes what the run's content-write census judged and returns the exit code it
// calls for.
func ContentWriteVerdict(stderr io.Writer, census ContentWriteCensus) int {
	switch {
	case census.Requested == 0:
		fmt.Fprintln(stderr, "UNKNOWN: no request of this run reached a route declared WritesContent, so it judged no route's declaration")
	case census.Answered == 0:
		fmt.Fprintf(stderr, "UNKNOWN: the %d requests of this run that reached routes declared WritesContent were all refused, so none had to write and no route's declaration was judged\n",
			census.Requested)
	case census.Seen == 0:
		fmt.Fprintf(stderr, "UNKNOWN: the recorder saw no call of the document service's writes, though routes declared WritesContent answered %d of %d requests with a 2xx, so no route's declaration was judged\n",
			census.Answered, census.Requested)
		return 1
	case census.Routed == 0:
		fmt.Fprintf(stderr, "UNKNOWN: the recorder saw %d calls of the document service's writes and named the route of none, so no route's declaration was judged\n",
			census.Seen)
		return 1
	default:
		fmt.Fprintf(stderr, "the recorder counted %d content writes from %d of the %d routes declared WritesContent, which %d requests reached and answered %d with a 2xx; it saw %d calls of the document service's writes, %d under a route\n",
			census.Recorded, census.Writing, census.Declared, census.Requested, census.Answered, census.Seen, census.Routed)
	}
	return 0
}

const defaultLoggerDrainBound = 5 * time.Second

// SendDefaultLoggerToFile sends the default logger's lines to a file through a queue, as a server
// sends its own to stderr. A write logs at its commit, so without the queue one slow write to the
// disk holds up each request of the process that logs. stop writes the lines that are still queued.
func SendDefaultLoggerToFile() (stop func(), err error) {
	file, err := os.CreateTemp(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "dispatch-api-default-logger-*.log")
	if err != nil {
		return nil, fmt.Errorf("make the default logger's file: %w", err)
	}
	fmt.Fprintf(os.Stderr, "dispatch api tests: the default logger writes to %s\n", file.Name())
	return queueDefaultLogger(file), nil
}

func queueDefaultLogger(out io.Writer) (stop func()) {
	lines := accesslog.NewLines(out, slog.NewTextHandler(out, nil), nil, 4096, 8<<20)
	log.SetOutput(lines)
	return func() {
		if left := lines.Close(defaultLoggerDrainBound); left > 0 {
			fmt.Fprintf(os.Stderr, "dispatch api tests: %d lines of the default logger were not written\n", left)
		}
	}
}

func SharedAgentTokens(t testing.TB, setting string) *auth.SharedAgentTokens {
	t.Helper()
	tokens, err := auth.ParseSharedAgentTokens(setting)
	if err != nil {
		t.Fatalf("ParseSharedAgentTokens(%q): %v", setting, err)
	}
	return tokens
}

const TestTakeoverWindow = 750 * time.Millisecond

const TakeOverWaitBound = 2 * time.Second

const TestReferencesClosureBound = PastTheRun

const TestServerURL = "https://dispatch.example"

var TestOrigins = text.NewOrigins(TestServerURL)

var TestSigningKey = auth.SingleSigningKey("signing-key")

func HeaderIdentity(database *store.Store) identity.HeaderIdentity {
	return identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, TestSigningKey, nil)}
}

var TestServerPeople = []string{"alice", "bob"}

func SeedPeople(t testing.TB, database *store.Store, emails ...string) {
	t.Helper()
	people := peoplestore.NewPgPeopleStore(database.Pool, TestSigningKey, nil)
	for _, email := range emails {
		if err := people.Record(context.Background(), email); err != nil {
			t.Fatalf("seed person %q: %v", email, err)
		}
	}
}

func CountRows(t *testing.T, database *store.Store, statement string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := database.Pool.QueryRow(context.Background(), statement, args...).Scan(&count); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return count
}

func TestEnvoyAccountTokenFile(t testing.TB, envoyURL string) string {
	t.Helper()
	if envoyURL == "" {
		return ""
	}
	path := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(path, []byte(TestEnvoyAccountToken+"\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's test account token: %v", err)
	}
	return path
}

func CleanupsOf(t testing.TB) func(func()) {
	return func(f func()) { testcleanup.Add(t, f) }
}

var processDefaultLogger = slog.Default()

func TestServerLogger(t testing.TB) *slog.Logger {
	handler := testServerHandler{
		output: &testOutput{},
		own:    slog.NewTextHandler(t.Output(), logform.Options(nil)),
		derive: func(handler slog.Handler) slog.Handler { return handler },
	}
	testcleanup.Add(t, handler.output.End)
	return slog.New(handler)
}

type testOutput struct {
	mu    sync.Mutex
	ended atomic.Bool
}

func (o *testOutput) End() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ended.Store(true)
}

type testServerHandler struct {
	output *testOutput
	own    slog.Handler
	derive func(slog.Handler) slog.Handler
}

func (h testServerHandler) toDefault() (slog.Handler, bool) {
	if current := slog.Default(); current != processDefaultLogger || h.output.ended.Load() {
		return h.derive(current.Handler()), true
	}
	return nil, false
}

func (h testServerHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if handler, ok := h.toDefault(); ok {
		return handler.Enabled(ctx, level)
	}
	return h.own.Enabled(ctx, level)
}

func (h testServerHandler) Handle(ctx context.Context, record slog.Record) error {
	h.output.mu.Lock()
	defer h.output.mu.Unlock()
	if handler, ok := h.toDefault(); ok {
		return handler.Handle(ctx, record)
	}
	return h.own.Handle(ctx, record)
}

func (h testServerHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return testServerHandler{
		output: h.output,
		own:    h.own.WithAttrs(attrs),
		derive: func(handler slog.Handler) slog.Handler { return h.derive(handler).WithAttrs(attrs) },
	}
}

func (h testServerHandler) WithGroup(name string) slog.Handler {
	return testServerHandler{
		output: h.output,
		own:    h.own.WithGroup(name),
		derive: func(handler slog.Handler) slog.Handler { return h.derive(handler).WithGroup(name) },
	}
}

func FinishTestServerCleanup(t testing.TB, what string, finish func(context.Context) error) {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		if err := finish(context.Background()); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		return
	}
	began := time.Now()
	share := testwait.CleanupShare()
	deadline := testwait.DeadlineGivingUpAt(end)
	if late := began.Add(share); late.After(end) {
		end = late
	}
	report := share / 2
	if latest := deadline.Add(-share - report); latest.Before(end) {
		end = latest
	}
	waitEnd := end.Add(report)
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- finish(ctx) }()
	err, answered := testwait.Within(finished, time.Until(waitEnd))
	if !answered {
		sharedwait.Fail(t, fmt.Sprintf("testwait: %s: %s did not return within its cleanup allowance", t.Name(), what),
			sharedwait.Wait{What: what, Began: began, End: waitEnd,
				EndDescription: sharedwait.DeadlineLess(deadline.Sub(waitEnd))})
		return
	}
	if err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

func AwaitArmedAt(t *testing.T, fake *clocktest.Fake, what string, at time.Time) {
	t.Helper()
	testwait.Until(t, what+" armed for "+at.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, at.Equal)
	})
}

func AwaitArmedCountAt(t *testing.T, fake *clocktest.Fake, what string, at time.Time, count int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s armed %d times for %s", what, count, at.Format(time.RFC3339Nano)), func() ([]time.Time, bool) {
		armed := fake.Armed()
		n := 0
		for _, deadline := range armed {
			if deadline.Equal(at) {
				n++
			}
		}
		return armed, n >= count
	})
}

func WriteSessionRecord(t *testing.T, w http.ResponseWriter, sessionsJSON, sessionID string) {
	t.Helper()
	WriteSessionRecordAt(t, w, sessionsJSON, sessionID, time.Now())
}

func WriteSessionRecordAt(t *testing.T, w http.ResponseWriter, sessionsJSON, sessionID string, now time.Time) {
	t.Helper()
	var rows []map[string]any
	if err := json.Unmarshal([]byte(sessionsJSON), &rows); err != nil {
		t.Errorf("decode the stub listener's sessions: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	for _, row := range rows {
		if row["session_id"] != sessionID {
			continue
		}
		if _, named := row["state"]; !named {
			row["state"] = envoy.StateLive
		}
		if _, named := row["last_seen"]; !named {
			row["last_seen"] = now.UnixMilli()
		}
		_ = json.NewEncoder(w).Encode(row)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"no live session ` + sessionID + `"}`))
}

func WaitForDatabaseLocks(t *testing.T, holder pgx.Tx, want int) {
	t.Helper()
	storetest.WaitForLockWaiters(t, holder, want)
}

func AwaitResponse(t *testing.T, responses <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	return testwait.Receive(t, "the concurrent request's answer", responses)
}

// PreconditionRequiredStatus is the status of PRECONDITION_REQUIRED under a version of the API, "v1" or "v2".
func PreconditionRequiredStatus(version string) int {
	if version == "v1" {
		return http.StatusBadRequest
	}
	return http.StatusPreconditionRequired
}

func DispatchRequest(t testing.TB, handler http.Handler, method, target string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, NewDispatchRequest(t, method, target, body, login))
	return response
}

func NewDispatchRequest(t testing.TB, method, target string, body any, login string) *http.Request {
	t.Helper()
	if strings.HasSuffix(target, "/answer") {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode answer request body: %v", err)
		}
		input := map[string]any{}
		if string(data) != "null" {
			if err := json.Unmarshal(data, &input); err != nil {
				t.Fatalf("decode answer request body: %v", err)
			}
		}
		if _, provided := input["expected_edited_at"]; !provided {
			input["expected_edited_at"] = nil
		}
		body = input
	}
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request body: %v", err)
		}
		reader = bytes.NewReader(data)
	}
	request := httptest.NewRequest(method, target, reader)
	request.Header.Set("Content-Type", "application/json")
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	return request
}

func MultipartRequest(t testing.TB, handler http.Handler, target string, fields map[string]string, filename, contentType string, content []byte, login string) *httptest.ResponseRecorder {
	t.Helper()
	body, bodyType, err := MultipartUpload(fields, filename, contentType, content)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, target, body)
	request.Header.Set("Content-Type", bodyType)
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// slotTable is the one table that DatabaseFingerprint hashes by its columns' values, not by its rows'
// text. slotColumns is PostgreSQL's text of the array of its columns, each with its type and
// nullability: the only columns that hash covers.
const (
	slotTable   = "search_upkeep_window_slots"
	slotColumns = `{"slot integer not null","touched bigint not null"}`
)

// eventsUnhashed are the columns of events that the publisher writes after a request: the
// fingerprint leaves them out.
var eventsUnhashed = []string{"published_at", "published_destinations", "refused_destinations",
	"attempt_count", "next_attempt_at", "publish_error", "owed_keys", "owed_seq"}

func DatabaseFingerprint(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	ctx := context.Background()
	// Each row names a table. The row of events also names every column of events but
	// eventsUnhashed, in order, as e.<column>.
	rows, err := database.Pool.Query(ctx, `
		select t.tablename, case when t.tablename = 'events' then (
			select string_agg('e.' || quote_ident(a.attname), ', ' order by a.attnum) from pg_attribute a
			where a.attrelid = pg_catalog.to_regclass('public.events') and a.attnum > 0 and not a.attisdropped
			  and a.attname <> all($1::text[])) end
		from pg_tables t
		where t.schemaname = 'public'
		  and t.tablename not in ('duty_holds', 'duty_lease_generations', 'event_recipients_catch_up',
		    'event_delivery_state', 'event_delivery_queue', 'event_delivery_publications', 'event_delivery_rollout')
	`, eventsUnhashed)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var tables []string
	var eventColumns *string
	var name string
	var columns *string
	if _, err := pgx.ForEachRow(rows, []any{&name, &columns}, func() error {
		tables = append(tables, name)
		if name == "events" {
			eventColumns = columns
		}
		return nil
	}); err != nil {
		t.Fatalf("read table names: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("the schema has no tables; a fingerprint of it proves nothing")
	}
	digests := make([]string, len(tables), len(tables)+1)
	slots := false
	for index, table := range tables {
		rows := DatabaseFingerprintRows(table)
		switch table {
		case "events":
			// Each row's digest is the hash of the text of its columns but eventsUnhashed. That
			// text tells two rows apart as the text of the same columns made into jsonb does, and
			// it costs about a third as much on events of the size these tests write.
			if eventColumns == nil {
				t.Fatal("events has no column outside the publisher's; a fingerprint of it proves nothing")
			}
			digests[index] = `(select count(*) || ':' || coalesce(sum(hashtextextended(row(` + *eventColumns + `)::text, 0)), 0)
				from public.events e)`
			continue
		case slotTable:
			// Its 65,536 seeded rows make it the dearest table to hash as text. A hash of each row's
			// slot keyed by its touch count is a 64-bit hash of the whole row, as the hash of its text
			// is, in about a sixth of the time. The last digest holds the table's columns, and a column
			// that this hash leaves out fails the fingerprint below.
			digests[index] = `(select count(*) || ':' || coalesce(sum(hashint8extended(t.slot, t.touched)), 0)
				from public.search_upkeep_window_slots t)`
			slots = true
			continue
		}
		digests[index] = fmt.Sprintf(`(select count(*) || ':' || coalesce(sum(hashtextextended(t::text, 0)), 0) from %s)`, rows)
	}
	if slots {
		digests = append(digests, `(select array_agg(format('%s %s %s', attname, format_type(atttypid, atttypmod),
			case when attnotnull then 'not null' else 'null' end) order by attnum)::text
			from pg_attribute where attrelid = 'public.search_upkeep_window_slots'::regclass and attnum > 0 and not attisdropped)`)
	}
	var values []string
	if err := database.Pool.QueryRow(ctx, "select array["+strings.Join(digests, ", ")+"]").Scan(&values); err != nil {
		t.Fatalf("fingerprint the tables: %v", err)
	}
	if slots && values[len(tables)] != slotColumns {
		t.Fatalf("%s holds the columns %s; its fingerprint hashes %s alone, so hash every column", slotTable, values[len(tables)], slotColumns)
	}
	fingerprint := make(map[string]string, len(tables))
	for index, table := range tables {
		fingerprint[table] = values[index]
	}
	return fingerprint
}

// DatabaseFingerprintRows is the FROM item, named t, of the rows of table without what the background
// senders write in them after a request.
func DatabaseFingerprintRows(table string) string {
	stored := pgx.Identifier{"public", table}.Sanitize()
	switch table {
	case "events", "event_delivery_state":
		return `(select to_jsonb(e) - array['` + strings.Join(eventsUnhashed, "', '") + `'] as written from ` + stored + ` e) t`
	case "comment_deliveries", "message_deliveries":
		return `(select case when d.state = 'pending' then to_jsonb(d) - 'claimed_at' else to_jsonb(d) end as written
				from ` + stored + ` d) t`
	case "delivery_intents":
		return `(select case when i.state = 'pending' then to_jsonb(i) - array['claimed_at', 'first_tried_at', 'attempt_count', 'last_error', 'holder_at_send',
				'holder_epoch_at_send', 'next_attempt_at'] else to_jsonb(i) end as written from ` + stored + ` i) t`
	default:
		return stored + " t"
	}
}

func AssertUnchanged(t *testing.T, request string, before, after map[string]string) {
	t.Helper()
	tables := map[string]string{}
	maps.Copy(tables, before)
	maps.Copy(tables, after)
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		if before[table] != after[table] {
			t.Errorf("%s changed table %s", request, table)
		}
	}
}

func AssertRefusal(t *testing.T, request string, status int, body []byte, code, field string) {
	t.Helper()
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &refusal)
	if status != http.StatusBadRequest || refusal.Code != code || !strings.HasPrefix(refusal.Error, field+" holds a ") {
		t.Errorf("%s = %d %s %q, want 400 %s naming %s", request, status, refusal.Code, refusal.Error, code, field)
	}
}

func DecodeBody[T any](t testing.TB, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode response body %q: %v", response.Body.String(), err)
	}
	return value
}

func DecodeAnswer[T any](t *testing.T, body []byte) T {
	t.Helper()
	var decoded T
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return decoded
}

func OverCapCases(limit int) map[string]struct {
	Text   string
	Length int
} {
	return map[string]struct {
		Text   string
		Length int
	}{
		"one character over":      {strings.Repeat("a", limit+1), limit + 1},
		"counted in UTF-16 units": {strings.Repeat("😀", limit/2+1), limit + 2},
	}
}

type FailingLoadStore struct {
	docs.VersionedStore
}

func (FailingLoadStore) Load(context.Context, string) (persistence.LoadResult, error) {
	return persistence.LoadResult{}, errors.New("persistence unavailable")
}

func (FailingLoadStore) LoadRoom(context.Context, string) (docs.StoredLoad, error) {
	return docs.StoredLoad{}, errors.New("persistence unavailable")
}

func (FailingLoadStore) DocumentStamp(context.Context, string) (docs.DocumentStamp, error) {
	return docs.DocumentStamp{}, errors.New("persistence unavailable")
}

func (FailingLoadStore) DocumentStamps(context.Context, []string) ([]docs.DocumentStamp, error) {
	return nil, errors.New("persistence unavailable")
}

func (FailingLoadStore) LoadDocument(context.Context, string) (docs.LoadedDocument, error) {
	return docs.LoadedDocument{}, errors.New("persistence unavailable")
}

func (FailingLoadStore) LoadForEdit(context.Context, string, crdt.ClientID) (docs.LoadedDocument, error) {
	return docs.LoadedDocument{}, errors.New("persistence unavailable")
}

type SwitchedLoadStore struct {
	docs.VersionedStore
	Down *atomic.Bool
}

func (s SwitchedLoadStore) loads() docs.VersionedStore {
	if s.Down.Load() {
		return FailingLoadStore{VersionedStore: s.VersionedStore}
	}
	return s.VersionedStore
}

func (s SwitchedLoadStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	return s.loads().Load(ctx, room)
}

func (s SwitchedLoadStore) LoadRoom(ctx context.Context, room string) (docs.StoredLoad, error) {
	return s.loads().LoadRoom(ctx, room)
}

func (s SwitchedLoadStore) DocumentStamp(ctx context.Context, room string) (docs.DocumentStamp, error) {
	return s.loads().DocumentStamp(ctx, room)
}

func (s SwitchedLoadStore) DocumentStamps(ctx context.Context, rooms []string) ([]docs.DocumentStamp, error) {
	return s.loads().DocumentStamps(ctx, rooms)
}

func (s SwitchedLoadStore) LoadDocument(ctx context.Context, room string) (docs.LoadedDocument, error) {
	return s.loads().LoadDocument(ctx, room)
}

func (s SwitchedLoadStore) LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (docs.LoadedDocument, error) {
	return s.loads().LoadForEdit(ctx, room, client)
}

func AgentRequest(t *testing.T, handler http.Handler, method, target string, body any, token string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, NewAgentRequest(t, method, target, body, token))
	return response
}

func NewAgentRequest(t testing.TB, method, target string, body any, token string) *http.Request {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode agent request body: %v", err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	return request
}

type SocketStandIn func(http.ResponseWriter, *http.Request)

func (serve SocketStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) { serve(w, r) }

func (SocketStandIn) RefuseHiddenDocument(w http.ResponseWriter) {
	http.Error(w, "document not found", http.StatusNotFound)
}

func (SocketStandIn) RefuseSignIn(w http.ResponseWriter, _ error) {
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

type CookieRequest func(method, target string, body any) *httptest.ResponseRecorder

const DocumentSettleReach = docs.DefaultSettle

type settleReading[T any] struct {
	Read  T
	Ahead [][]time.Duration
}

func AwaitSettledOn[T any](t testing.TB, what string, read func() (T, bool), clocks ...*clocktest.Fake) T {
	t.Helper()
	if len(clocks) == 0 {
		return testwait.Until(t, what, read)
	}
	last := testwait.Until(t, what+", with no deadline left within reach on the document services' clocks", func() (settleReading[T], bool) {
		value, holds := read()
		reading := settleReading[T]{Read: value, Ahead: make([][]time.Duration, len(clocks))}
		moved := false
		for index, fake := range clocks {
			_, moves := fake.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				if len(armed) == 0 {
					return time.Time{}, false
				}
				ahead := make([]time.Duration, len(armed))
				for i, at := range armed {
					ahead[i] = at.Sub(now)
				}
				reading.Ahead[index] = ahead
				return armed[0], ahead[0] <= DocumentSettleReach
			})
			moved = moved || moves
		}
		return reading, holds && !moved
	})
	return last.Read
}

func WorkRunning(work *duty.Work) bool {
	if work == nil {
		return false
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return work.WaitContext(ended) != nil
}

func Scrape(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return response.Body.String()
}
