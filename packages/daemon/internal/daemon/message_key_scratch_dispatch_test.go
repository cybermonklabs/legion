package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type messageKeyTransport struct {
	base            http.RoundTripper
	mu              sync.Mutex
	keys            []string
	bodies          []string
	statuses        []int
	codes           []string
	replayed        []string
	drop            bool
	refuseArtifact  bool
	artifactRefused bool
}

func (p *messageKeyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/artifacts") {
		p.mu.Lock()
		refuse := p.refuseArtifact && len(p.keys) == 1
		if refuse {
			p.artifactRefused = true
		}
		p.mu.Unlock()
		if refuse {
			return &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":"CAP_EXCEEDED","error":"test refusal"}`)), Request: req}, nil
		}
	}
	if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/events") && req.URL.Query().Get("sort") == "-seq" {
		p.mu.Lock()
		hide := len(p.keys) < 2
		p.mu.Unlock()
		if hide {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(dispatchtest.RawPage([]byte("[]")))), Request: req}, nil
		}
	}
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/comments") && !strings.HasSuffix(req.URL.Path, "/notices") {
		return p.base.RoundTrip(req)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(strings.NewReader(string(body)))
	p.mu.Lock()
	p.keys = append(p.keys, req.Header.Get("Idempotency-Key"))
	p.bodies = append(p.bodies, string(body))
	first := len(p.keys) == 1
	p.mu.Unlock()
	response, err := p.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	answer, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(answer))
	var decoded struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(answer, &decoded)
	p.mu.Lock()
	p.replayed = append(p.replayed, response.Header.Get("Idempotency-Replayed"))
	p.statuses = append(p.statuses, response.StatusCode)
	p.codes = append(p.codes, decoded.Code)
	p.mu.Unlock()
	if first && p.drop {
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		return nil, errors.New("test dropped the committed reply")
	}
	return response, nil
}

func (p *messageKeyTransport) check(t *testing.T, want string) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.keys) != 2 || p.keys[0] != want || p.keys[1] != want || p.bodies[0] != p.bodies[1] {
		t.Fatalf("posts: keys=%q bodies=%q, want two identical requests under %q", p.keys, p.bodies, want)
	}
	var body struct {
		Actor struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
	}
	if err := json.Unmarshal([]byte(p.bodies[0]), &body); err != nil || body.Actor.Kind != "session" || body.Actor.ID != "legion-daemon:LEGION" {
		t.Fatalf("post actor = %+v, decode error %v", body.Actor, err)
	}
	if len(p.replayed) != 2 || p.replayed[1] != "?1" {
		t.Fatalf("replay headers = %q, want the second post replayed", p.replayed)
	}
}

func TestALostMessageReplyPostsOnce(t *testing.T) {
	t.Parallel()
	base, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, base)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.MessagePost{Body: "A durable message."}, now))
	var id int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where "+notStateRows).Scan(&id); err != nil {
		t.Fatal(err)
	}
	transport := &messageKeyTransport{base: signedScratchDaemonTransport(t, "LEGION", nil), drop: true}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(base, api.DaemonAPIVersion(), transport), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 1 {
		t.Fatalf("after lost reply: %d rows, want one", got)
	}
	bodies, err := dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)).NoticeBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0].Body, record.MessageMarker(id)) {
		t.Fatalf("direct read after dropped reply: %+v, %v", bodies, err)
	}
	now = now.Add(time.Hour)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("after retry: %d rows, want none", got)
	}
	bodies, err = dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)).NoticeBodiesSince(context.Background(), issue, now.Add(-2*time.Hour))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0].Body, record.MessageMarker(id)) {
		t.Fatalf("direct read after retry: %+v, %v; want exactly one marked message", bodies, err)
	}
	transport.check(t, fmt.Sprintf("legion-LEGION-outbox-%d", id))
}

func TestAKeyInFlightAnswerIsTriedAgainWithTheSameKey(t *testing.T) {
	t.Parallel()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, d.base)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	payload := record.MessagePost{Body: "A message while its key is held."}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, payload, now))
	var id int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where "+notStateRows).Scan(&id); err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("legion-LEGION-outbox-%d", id)
	db, err := pgxpool.New(context.Background(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(context.Background(), "lock table comments in share mode"); err != nil {
		t.Fatal(err)
	}
	signed := signedScratchDaemonTransport(t, "LEGION", nil)
	firstRequests := &requestLog{base: signed}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(d.base, api.DaemonAPIVersion(), firstRequests), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	requireRetry := func(attempts int, delay time.Duration, cause string) time.Time {
		t.Helper()
		var gotAttempts int
		var nextAt time.Time
		var lastError string
		var leaseUntil *time.Time
		err := pool.QueryRow(t.Context(), "select attempts, next_at, last_error, lease_until from outbox where id=$1", id).
			Scan(&gotAttempts, &nextAt, &lastError, &leaseUntil)
		if want := now.Add(delay); err != nil || gotAttempts != attempts || !nextAt.Equal(want) || leaseUntil != nil || !strings.Contains(lastError, cause) {
			t.Fatalf("after %s: row %d has attempts=%d next_at=%s last_error=%q lease_until=%v, read error %v, want attempts=%d and retry at %s with its lease released",
				cause, id, gotAttempts, nextAt, lastError, leaseUntil, err, attempts, want)
		}
		return nextAt
	}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if keys := firstRequests.noticeKeys(); !slices.Equal(keys, []string{key}) {
		t.Fatalf("the first write used keys %q, want one write under %q", keys, key)
	}
	now = requireRetry(1, time.Second, "context deadline exceeded")
	path := "/api/internal/issues/" + issue + "/notices"
	var login string
	var createdAt time.Time
	if err := db.QueryRow(t.Context(), `
		select login, created_at from request_keys
		where idempotency_key=$1 and method='POST' and path=$2 and attempt=1 and status is null and leased_at is not null
	`, key, path).Scan(&login, &createdAt); err != nil {
		t.Fatalf("read the first write held by Dispatch under %s after the daemon timed out: %v", key, err)
	}
	t.Logf("The first delivery timed out while Dispatch held %s. Row %d remains scheduled for its first retry.", key, id)

	transport := &messageKeyTransport{base: signed}
	runner.dispatch = dispatch.New(d.base, api.DaemonAPIVersion(), transport)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	transport.mu.Lock()
	retryKeys := slices.Clone(transport.keys)
	statuses, codes := append([]int(nil), transport.statuses...), append([]string(nil), transport.codes...)
	transport.mu.Unlock()
	if !slices.Equal(retryKeys, []string{key}) {
		t.Fatalf("the overlapping write used keys %q, want one write under %q", retryKeys, key)
	}
	if len(statuses) != 1 || statuses[0] != http.StatusConflict || codes[0] != dispatch.IdempotencyKeyInFlight {
		t.Fatalf("overlapping answer: statuses=%v codes=%q, want 409 KEY_IN_FLIGHT", statuses, codes)
	}
	retryAt := requireRetry(2, 2*time.Second, dispatch.IdempotencyKeyInFlight)
	t.Logf("Dispatch answered 409 KEY_IN_FLIGHT while the timed-out write was held. Row %d remains due in %s.", id, retryAt.Sub(now))
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	settling, cancel := context.WithTimeout(t.Context(), testwait.Bounded(t, testwait.DefaultSpan, testwait.Margin()))
	defer cancel()
	settleDeadline, _ := settling.Deadline()
	var status int
	var readErr error
	if !testwait.Holds(time.Until(settleDeadline), testwait.Poll, func() bool {
		readErr = db.QueryRow(settling, `
			select coalesce(status, 0) from request_keys
			where login=$1 and idempotency_key=$2 and created_at=$3 and attempt=1
		`, login, key, createdAt).Scan(&status)
		return readErr == nil && status == http.StatusCreated
	}) {
		t.Fatalf("the first write under %s did not settle as HTTP 201 after release: status=%d, read error %v", key, status, readErr)
	}
	now = retryAt
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("after retry: %d rows, want none", got)
	}
	transport.check(t, key)
	transport.mu.Lock()
	statuses = slices.Clone(transport.statuses)
	transport.mu.Unlock()
	if !slices.Equal(statuses, []int{http.StatusConflict, http.StatusCreated}) {
		t.Fatalf("answers = %v, want 409 followed by the replayed HTTP 201", statuses)
	}
	bodies, err := dispatch.New(d.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.token, nil)).NoticeBodiesSince(context.Background(), issue, now.Add(-2*time.Hour))
	if want := fmt.Sprintf("A message while its key is held.\n\n<!-- legion-outbox:%d -->", id); err != nil || len(bodies) != 1 || bodies[0].Body != want {
		t.Fatalf("messages = %+v, %v; want one whole message %q", bodies, err, want)
	}
}

type noticeRestart struct {
	cfg config.Config
	o   overrides
	raw *pgxpool.Pool
}

func startNoticeRestart(t *testing.T, natsURL string, scratch *scratchDispatch, proxy http.RoundTripper) *noticeRestart {
	t.Helper()
	target, err := url.Parse(scratch.base)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Scheme, r.URL.Host, r.Host, r.RequestURI = target.Scheme, target.Host, target.Host, ""
		response, err := proxy.RoundTrip(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		for key, values := range response.Header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	}))
	t.Cleanup(server.Close)
	scratch.acceptProofsAt(server.URL)
	cfg := workflowConfig(t, natsURL)
	cfg.Project = "LEGION"
	cfg.Projects = map[string]config.Project{"LEGION": {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.DispatchURL = server.URL
	cfg.ControllerWakeInterval = time.Hour
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(scratch.token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runtime := fake.NewRuntime()
	runtime.InPod = true
	o := fakeRuntime(runtime, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerFirstWake = time.Hour
	o.outboxSweep = 50 * time.Millisecond
	raw, err := pgxpool.New(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(raw.Close)
	return &noticeRestart{cfg: cfg, o: o, raw: raw}
}

func (r *noticeRestart) postStopped(t *testing.T, issue string, payload record.OutboxPayload) int64 {
	t.Helper()
	failed := make(chan int64, 1)
	r.o.failOutboxFinish = func(row record.OutboxRow) error {
		if row.Issue == issue && row.Kind == record.OutboxKindDispatchMessage {
			select {
			case failed <- row.ID:
			default:
			}
			return errors.New("test stops before the notice's record")
		}
		return nil
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var seededID int64
	if err := r.raw.QueryRow(context.Background(), `insert into outbox(issue,kind,payload,created_at,attempts,next_at,last_error)
		values($1,$2,$3::jsonb,now(),0,now(),'') returning id`, issue, string(payload.OutboxKind()), encoded).Scan(&seededID); err != nil {
		t.Fatal(err)
	}
	first := startDaemon(t, r.cfg, r.o)
	id := testwait.Receive(t, "the notice's failed finish", failed)
	if id != seededID {
		t.Fatalf("the stopped notice is row %d, want the directly seeded legacy row %d", id, seededID)
	}
	first.stop()
	return id
}

func (r *noticeRestart) restart(t *testing.T, id int64, log *slog.Logger) {
	t.Helper()
	if _, err := r.raw.Exec(context.Background(), "update outbox set lease_until = now() - interval '1 minute' where id=$1", id); err != nil {
		t.Fatal(err)
	}
	r.o.failOutboxFinish = nil
	rebindHeldPorts(t, &r.cfg)
	startDaemonLogging(t, r.cfg, r.o, log)
	testwait.Eventually(t, "the restarted daemon to finish the notice", func() bool {
		var exists bool
		err := r.raw.QueryRow(context.Background(), "select exists(select 1 from outbox where id=$1)", id).Scan(&exists)
		return err == nil && !exists
	})
}

type requestLog struct {
	base         http.RoundTripper
	mu           sync.Mutex
	requests     []string
	keys         []string
	ordinaryKeys []string
}

func (l *requestLog) RoundTrip(req *http.Request) (*http.Response, error) {
	l.mu.Lock()
	l.requests = append(l.requests, req.Method+" "+req.URL.Path)
	if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/notices") {
		l.keys = append(l.keys, req.Header.Get("Idempotency-Key"))
	}
	if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/comments") {
		l.ordinaryKeys = append(l.ordinaryKeys, req.Header.Get("Idempotency-Key"))
	}
	l.mu.Unlock()
	return l.base.RoundTrip(req)
}

func (l *requestLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.requests)
}

func (l *requestLog) noticeKeys() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.keys)
}

func (l *requestLog) commentKeys() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.ordinaryKeys)
}

func TestANoticePostStoppedBeforeItsRowSettlesPostsOnceAfterARestart(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	issue := createScratchDispatchIssue(t, scratch.base)
	lost := &messageKeyTransport{base: http.DefaultTransport, drop: true}
	requests := &requestLog{base: lost}
	r := startNoticeRestart(t, natsURL, scratch, requests)
	const party = "dispatch://role/a "
	body := strings.Repeat(party, 1760) + "\n\n" + strings.Repeat("x", 12000)
	id := r.postStopped(t, issue, record.MessagePost{Body: body})
	marker := record.MessageMarker(id)
	want := strings.Repeat(`dispatch\://role/a `, 1760) + "\n\n" + strings.Repeat("x", 12000) + "\n\n" + marker
	requireWhole := func() {
		t.Helper()
		var comments wholeList[struct {
			Body string `json:"body"`
		}]
		dispatchCall(t, scratch.base, http.MethodGet, "/api/v2/issues/"+issue+"/comments?limit=200", nil, &comments)
		var marked []string
		for _, comment := range comments {
			if strings.Contains(comment.Body, marker) {
				marked = append(marked, comment.Body)
			}
		}
		if !slices.Equal(marked, []string{want}) {
			t.Errorf("the issue holds %d complete notices for row %d, want one independently expected whole comment", len(marked), id)
		}
	}
	requireWhole()
	if eventBody, truncated := commentCreatedEvent(t, scratch.base, scratch.token, issue); !truncated || strings.Contains(eventBody, marker) {
		t.Fatal("the recovery witness needs a truncated event whose marker appears only in its whole comment")
	}
	suggestNoText(t, scratch.base, scratch.token, issue)
	endRequestKey(t, scratch, messageKey("LEGION", id))
	var logs syncBuffer
	r.restart(t, id, jsonLogger(&logs))
	requireWhole()
	noticeRoute := "POST /api/internal/issues/" + issue + "/notices"
	if posts := sentPosts(t, requests); !slices.Equal(posts, []string{noticeRoute, noticeRoute}) {
		t.Errorf("the daemon posted %q, want the lost answer's identical retry and no post after restart", posts)
	}
	found := loggedMessages(t, logs.String(), "outbox notice found posted already")
	if len(found) != 1 || found[0]["event"] != "comment.created" || found[0]["row"] != float64(id) {
		t.Errorf("the restarted daemon logged %v, want one line naming row %d and the comment.created event that held its marker", found, id)
	}
	lost.check(t, messageKey("LEGION", id))
}

func suggestNoText(t *testing.T, baseURL, token, issue string) {
	t.Helper()
	var uploaded struct {
		Artifact struct {
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	dispatchCall(t, baseURL, http.MethodPost, "/api/v2/artifacts?issue="+issue, map[string]string{"name": "notes.md", "content": "Words to strike.\n"}, &uploaded)
	dispatchCall(t, baseURL, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
		"body": "", "anchor": map[string]string{"artifact": uploaded.Artifact.Slug, "quote": "Words to strike."},
		"suggestion": map[string]string{"replace_with": ""},
	}, nil)
	if !slices.ContainsFunc(postEvents(t, baseURL, token, issue), func(event postEvent) bool {
		return event.Type == "comment.created" && event.Payload.Body == ""
	}) {
		t.Fatalf("the issue's log holds no comment.created event with no body after the suggestion")
	}
}

type scratchKeyRow struct {
	status    int
	committed bool
	expired   bool
}

func readScratchKey(ctx context.Context, database, key string) (scratchKeyRow, error) {
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		return scratchKeyRow{}, fmt.Errorf("connect to Dispatch's database: %w", err)
	}
	defer conn.Close(ctx)
	var row scratchKeyRow
	var status *int
	if err := conn.QueryRow(ctx, `select status, committed_at is not null, created_at < now() - interval '24 hours'
		from request_keys where login = $1 and idempotency_key = $2`, scratchBrokerOperator, key).Scan(&status, &row.committed, &row.expired); err != nil {
		return scratchKeyRow{}, fmt.Errorf("read the row of the key %s: %w", key, err)
	}
	if status != nil {
		row.status = *status
	}
	return row, nil
}

func scratchKeyOf(t *testing.T, database, key string) scratchKeyRow {
	t.Helper()
	row, err := readScratchKey(context.Background(), database, key)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func endRequestKey(t *testing.T, d *scratchDispatch, key string) {
	t.Helper()
	db, err := pgxpool.New(context.Background(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	aged, err := db.Exec(context.Background(), "update request_keys set created_at=now()-interval '25 hours' where idempotency_key=$1 and login=$2", key, scratchBrokerOperator)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("age request key %s: %d rows, %v; want its one row", key, aged.RowsAffected(), err)
	}
}

func sentPosts(t *testing.T, requests *requestLog) []string {
	t.Helper()
	var posts []string
	for _, request := range requests.all() {
		if strings.Contains(request, "/messages") && !strings.HasPrefix(request, http.MethodGet+" ") {
			t.Errorf("the daemon sent Dispatch %s, a write to a message route", request)
		}
		if strings.HasPrefix(request, http.MethodPost+" ") && (strings.HasSuffix(request, "/comments") || strings.HasSuffix(request, "/notices")) {
			posts = append(posts, request)
		}
	}
	return posts
}

func TestANoticeStoppedBeforeItsRowSettlesIsReplayedUnderItsKeyAfterARestart(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	issue := createScratchDispatchIssue(t, scratch.base)
	proxy := &messageKeyTransport{base: http.DefaultTransport}
	r := startNoticeRestart(t, natsURL, scratch, proxy)
	now := time.Now().UTC()
	id := r.postStopped(t, issue, record.MessagePost{Body: "A notice across a daemon restart."})
	direct := dispatch.New(scratch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(scratch.token, nil))
	bodies, err := direct.NoticeBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0].Body, record.MessageMarker(id)) {
		t.Fatalf("before restart: posts=%+v, err=%v", bodies, err)
	}
	r.restart(t, id, quietLogger())
	bodies, err = direct.NoticeBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0].Body, record.MessageMarker(id)) {
		t.Fatalf("after restart: posts=%+v, err=%v; want exactly one", bodies, err)
	}
	proxy.check(t, fmt.Sprintf("legion-LEGION-outbox-%d", id))
}

func TestANoticeAnOlderDaemonPostedAsAMessageIsNotPostedAgain(t *testing.T) {
	t.Parallel()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, d.base)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	keyed := record.MessagePost{Body: "A notice the older daemon posted under its row's key."}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, keyed, now))
	keyedID := newestRowID(t, pool)
	unkeyed := record.MessagePost{Body: "A notice the older daemon posted with no key."}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, unkeyed, now))
	unkeyedID := newestRowID(t, pool)
	postAs(t, d, issue, "messages", keyed.Posted(keyedID), messageKey("LEGION", keyedID))
	postAs(t, d, issue, "messages", unkeyed.Posted(unkeyedID), "")
	if saved := scratchKeyOf(t, d.database, messageKey("LEGION", keyedID)); saved.status != http.StatusCreated || !saved.committed || saved.expired {
		t.Fatalf("the older daemon's keyed message has %+v, want a live committed 201 under the upgraded daemon's login", saved)
	}
	requests := &requestLog{base: signedScratchDaemonTransport(t, "LEGION", nil)}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(d.base, api.DaemonAPIVersion(), requests), log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		var retained string
		if err := pool.QueryRow(context.Background(), "select coalesce(string_agg(id::text || ': ' || last_error, '; ' order by id), '') from outbox where "+notStateRows).Scan(&retained); err != nil {
			t.Fatal(err)
		}
		t.Errorf("after the run: %d rows, want both rows settled; retained %s", got, retained)
	}
	if posts := sentPosts(t, requests); len(posts) != 0 {
		t.Errorf("the upgraded daemon sent %q, want no post of a notice already on the issue", posts)
	}
	for _, id := range []int64{keyedID, unkeyedID} {
		if got := markedEvents(t, d.base, d.token, issue, record.MessageMarker(id)); !slices.Equal(got, []string{"comment.created"}) {
			t.Errorf("the events that carry row %d's marker = %q, want the comment that Dispatch keeps of the older daemon's one message", id, got)
		}
	}
}

func TestALongNoticeIsFoundWholeInEitherEventKind(t *testing.T) {
	t.Parallel()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	long := record.MessagePost{Body: strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 6665)+"\n\n", 6), "\n\n")}
	issues := map[string]string{}
	first := createScratchDispatchIssue(t, d.base)
	for _, route := range []string{"comments", "messages"} {
		issue := first
		if route == "messages" {
			var created struct {
				Key string `json:"key"`
			}
			dispatchCall(t, d.base, http.MethodPost, "/api/v2/issues", map[string]any{"force": true, "project": "LEGION", "title": "A second issue"}, &created)
			issue = created.Key
		}
		enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, long, now))
		id := newestRowID(t, pool)
		postAs(t, d, issue, route, long.Posted(id), messageKey("LEGION", id))
		if saved := scratchKeyOf(t, d.database, messageKey("LEGION", id)); saved.status != http.StatusCreated || !saved.committed || saved.expired {
			t.Fatalf("%s's key before expiry = %+v, want the upgraded daemon's live committed 201", route, saved)
		}
		endRequestKey(t, d, messageKey("LEGION", id))
		if saved := scratchKeyOf(t, d.database, messageKey("LEGION", id)); !saved.expired {
			t.Fatalf("%s's original key did not expire under the upgraded daemon's login: %+v", route, saved)
		}
		issues[route] = issue
	}
	requests := &requestLog{base: signedScratchDaemonTransport(t, "LEGION", nil)}
	restarted := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(d.base, api.DaemonAPIVersion(), requests), log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := restarted.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("after the run: %d rows, want both rows settled", got)
	}
	if posts := sentPosts(t, requests); len(posts) != 0 {
		t.Errorf("the restarted daemon sent %q, want no post of a notice already on its issue", posts)
	}
	for route, issue := range issues {
		var posts []postEvent
		for _, event := range postEvents(t, d.base, d.token, issue) {
			if event.Type == "comment.created" || event.Type == "message.created" {
				posts = append(posts, event)
			}
		}
		if len(posts) != 1 || !posts[0].Payload.BodyTruncated {
			t.Errorf("%s holds the posts %+v, want the one notice posted to its %s, its event's body cut", issue, posts, route)
		}
	}
}

func newestRowID(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), "select max(id) from outbox where "+notStateRows).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func postAs(t *testing.T, d *scratchDispatch, issue, route, body, key string) {
	t.Helper()
	client := &http.Client{Transport: signedScratchDaemonTransport(t, "LEGION", nil)}
	response, err := client.Do(daemonPostRequest(t, d, issue, route, body, key))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("the post to %s's %s answered %s", issue, route, response.Status)
	}
}

func daemonPostRequest(t *testing.T, d *scratchDispatch, issue, route, body, key string) *http.Request {
	t.Helper()
	type actor struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	encoded, err := json.Marshal(struct {
		Body  string `json:"body"`
		Actor actor  `json:"actor"`
	}{Body: body, Actor: actor{Kind: "session", ID: dispatch.DaemonSession(issue)}})
	if err != nil {
		t.Fatal(err)
	}
	version := "/api/v1"
	if route == "notices" {
		version = "/api/internal"
	}
	request, err := http.NewRequest(http.MethodPost, d.base+version+"/issues/"+issue+"/"+route, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	return request
}

func TestAKeyReusedAnswerIsSettledByTheNextTrysMarkerRead(t *testing.T) {
	t.Parallel()
	base, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, base)
	now := time.Now().UTC()
	row := record.OutboxRow{ID: 42, Issue: issue, Kind: record.OutboxKindDispatchMessage, CreatedAt: now}
	transport := &messageKeyTransport{base: signedScratchDaemonTransport(t, "LEGION", nil), drop: true, refuseArtifact: true}
	runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(base, api.DaemonAPIVersion(), transport), log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	payload := record.MessagePost{Body: "Original message.", Artifact: &record.MessageArtifact{Name: "full-list", Content: "A full list."}}
	if err := runner.message(context.Background(), row, payload); err == nil {
		t.Fatal("the first reply was not dropped")
	}
	err := runner.message(context.Background(), row, payload)
	if err == nil || !strings.Contains(err.Error(), "KEY_REUSED") || permanentRefusal(row, err) {
		t.Fatalf("KEY_REUSED must leave the row retryable, got %v", err)
	}
	if err := runner.message(context.Background(), row, payload); err != nil {
		t.Fatalf("the next marker read should settle the row: %v", err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if !transport.artifactRefused {
		t.Fatal("the retry did not meet the artifact read refusal")
	}
	if len(transport.keys) != 2 || transport.keys[0] != transport.keys[1] || transport.keys[0] != "legion-LEGION-outbox-42" || transport.bodies[0] == transport.bodies[1] {
		t.Fatalf("posts: keys=%q bodies=%q; want two different bodies under the same key", transport.keys, transport.bodies)
	}
	bodies, err := dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)).NoticeBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0].Body, record.MessageMarker(row.ID)) {
		t.Fatalf("messages = %+v, %v; want exactly one marked message", bodies, err)
	}
}

type unlistedUploadTransport struct {
	base      http.RoundTripper
	loseReply bool
	keys      []string
}

func (p *unlistedUploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(req.URL.Path, "/artifacts") {
		return p.base.RoundTrip(req)
	}
	if req.Method == http.MethodGet && !req.URL.Query().Has("include") {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(dispatchtest.RawPage([]byte("[]")))), Request: req}, nil
	}
	if req.Method == http.MethodGet {
		return p.base.RoundTrip(req)
	}
	p.keys = append(p.keys, req.Header.Get(dispatch.IdempotencyKeyHeader))
	response, err := p.base.RoundTrip(req)
	if err != nil || !p.loseReply {
		return response, err
	}
	p.loseReply = false
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	return nil, errors.New("test dropped the reply to the upload")
}

func TestAnUploadTheListDoesNotShowNeverReplacesADocument(t *testing.T) {
	t.Parallel()
	base, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, base)
	direct := dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		document  string
		row       int64
		loseReply bool
		held      string
		uploads   int
		refusal   string
	}{
		{name: "its own document, whose reply was lost", document: "own-list", row: 42, loseReply: true, uploads: 2},
		{name: "its own document, which an upload to another address made", document: "moved-list", row: 44, held: "A full list.", uploads: 1},
		{name: "another writer's document", document: "others-list", row: 43, held: "Another writer's list.", uploads: 1, refusal: "with status 428 and code PRECONDITION_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.held != "" {
				dispatchCall(t, base, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": tc.document, "content": tc.held}, nil)
			}
			now := time.Now().UTC()
			row := record.OutboxRow{ID: tc.row, Issue: issue, Kind: record.OutboxKindDispatchMessage, CreatedAt: now}
			payload := record.MessagePost{Body: "The full list is a document of this issue.", Artifact: &record.MessageArtifact{Name: tc.document, Content: "A full list."}}
			transport := &unlistedUploadTransport{base: signedScratchDaemonTransport(t, "LEGION", nil), loseReply: tc.loseReply}
			runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(base, api.DaemonAPIVersion(), transport), log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if tc.loseReply {
				if err := runner.message(ctx, row, payload); err == nil || permanentRefusal(row, err) {
					t.Fatalf("the run whose upload lost its reply = %v, want a failure the row runs again on", err)
				}
			}
			if err := runner.message(ctx, row, payload); err != nil {
				t.Fatalf("message: %v, want the comment posted", err)
			}

			documents, err := direct.Artifacts(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			held := slices.DeleteFunc(documents, func(document dispatch.Artifact) bool { return document.Slug != tc.document })
			if len(held) != 1 || held[0].LatestVersion != 1 {
				t.Errorf("the issue holds %+v as %s, want one document at version 1", held, tc.document)
			}
			bodies, err := direct.NoticeBodiesSince(ctx, issue, now.Add(-time.Second))
			bodies = slices.DeleteFunc(bodies, func(body dispatch.NoticeBody) bool {
				return !strings.Contains(body.Body, record.MessageMarker(tc.row))
			})
			if err != nil || len(bodies) != 1 {
				t.Fatalf("the row's comments = %+v, %v; want one", bodies, err)
			}
			if said := strings.Contains(bodies[0].Body, "Dispatch refused"); said != (tc.refusal != "") || !strings.Contains(bodies[0].Body, tc.refusal) {
				t.Errorf("the comment reads %q, want it to state the refusal %q", bodies[0].Body, tc.refusal)
			}
			if want := slices.Repeat([]string{fmt.Sprintf("legion-LEGION-outbox-%d-document", tc.row)}, tc.uploads); !slices.Equal(transport.keys, want) {
				t.Errorf("uploads were sent under the keys %q, want %q", transport.keys, want)
			}
		})
	}
}
