package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// messageKeyTransport hides the notice's event until a retry reaches Dispatch. It drops the first
// committed post's reply when drop is set, while retaining the real server's replay header.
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
	if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/events") && req.URL.Query().Get("order") == "desc" {
		p.mu.Lock()
		hide := len(p.keys) < 2
		p.mu.Unlock()
		if hide {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
		}
	}
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/comments") {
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
	transport := &messageKeyTransport{base: dispatch.BearerTransport(token, nil), drop: true}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(base, transport), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 1 {
		t.Fatalf("after lost reply: %d rows, want one", got)
	}
	// The real server committed before the proxy hid its event from the retry.
	bodies, err := dispatch.New(base, dispatch.BearerTransport(token, nil)).PostBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0], record.MessageMarker(id)) {
		t.Fatalf("direct read after dropped reply: %q, %v", bodies, err)
	}
	now = now.Add(time.Hour)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("after retry: %d rows, want none", got)
	}
	bodies, err = dispatch.New(base, dispatch.BearerTransport(token, nil)).PostBodiesSince(context.Background(), issue, now.Add(-2*time.Hour))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0], record.MessageMarker(id)) {
		t.Fatalf("direct read after retry: %q, %v; want exactly one marked message", bodies, err)
	}
	transport.check(t, fmt.Sprintf("legion-LEGION-outbox-%d", id))
}

// A real Dispatch has claimed the request key but its first message insert is held by a table
// lock. The outbox must retry that in-flight answer, then replay the same committed request.
func TestAKeyInFlightAnswerIsTriedAgainWithTheSameKey(t *testing.T) {
	t.Parallel()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, d.base)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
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
	if _, err := tx.Exec(context.Background(), "lock table comments in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	request := daemonPostRequest(t, d, issue, "comments", payload.Posted(id), key)
	done := make(chan error, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			response.Body.Close()
			if response.StatusCode != http.StatusCreated {
				err = fmt.Errorf("first request answered %s", response.Status)
			}
		}
		done <- err
	}()
	if !testwait.Holds(15*time.Second, 20*time.Millisecond, func() bool {
		var found bool
		err := db.QueryRow(context.Background(), "select exists(select 1 from request_keys where idempotency_key=$1 and status is null and leased_at is not null)", key).Scan(&found)
		return err == nil && found
	}) {
		t.Fatal("the first request did not claim its key")
	}
	transport := &messageKeyTransport{base: dispatch.BearerTransport(d.token, nil)}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(d.base, transport), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	transport.mu.Lock()
	statuses, codes := append([]int(nil), transport.statuses...), append([]string(nil), transport.codes...)
	transport.mu.Unlock()
	if len(statuses) != 1 || statuses[0] != http.StatusConflict || codes[0] != dispatch.IdempotencyKeyInFlight {
		t.Fatalf("first answer: statuses=%v codes=%q; want 409 KEY_IN_FLIGHT", statuses, codes)
	}
	var attempts int
	if err := pool.QueryRow(context.Background(), "select attempts from outbox where id=$1", id).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("after KEY_IN_FLIGHT: attempts=%d, err=%v; want one retained retry", attempts, err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("after retry: %d rows, want none", got)
	}
	transport.check(t, key)
	bodies, err := dispatch.New(d.base, dispatch.BearerTransport(d.token, nil)).PostBodiesSince(context.Background(), issue, now.Add(-2*time.Hour))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0], record.MessageMarker(id)) {
		t.Fatalf("messages = %q, %v; want exactly one", bodies, err)
	}
}

// noticeRestart is a daemon whose Dispatch is a scratch server reached through a proxy that sends
// each request through a transport of the test's, so the test reads every request the daemon
// sends Dispatch, across a restart of the daemon.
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

// postStopped starts the daemon with an outbox that fails the finish of issue's notice row, queues
// payload on issue, and stops the daemon once that row was posted and its finish failed: the daemon
// stops between the notice's post and its record. It answers the row's id.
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
	first := startDaemon(t, r.cfg, r.o)
	enqueueOutbox(t, store.NewPool(r.raw), record.NewStore(), mustOutboxRow(t, issue, payload, time.Now().UTC()))
	id := testwait.Receive(t, "the notice's failed finish", failed)
	first.stop()
	return id
}

// restart expires the lease of row id, starts the daemon again with an outbox whose finishes
// succeed, and waits until it has finished the row.
func (r *noticeRestart) restart(t *testing.T, id int64) {
	t.Helper()
	if _, err := r.raw.Exec(context.Background(), "update outbox set lease_until = now() - interval '1 minute' where id=$1", id); err != nil {
		t.Fatal(err)
	}
	r.o.failOutboxFinish = nil
	rebindHeldPorts(t, &r.cfg)
	startDaemon(t, r.cfg, r.o)
	testwait.Eventually(t, "the restarted daemon to finish the notice", func() bool {
		var exists bool
		err := r.raw.QueryRow(context.Background(), "select exists(select 1 from outbox where id=$1)", id).Scan(&exists)
		return err == nil && !exists
	})
}

// requestLog sends each request on through base and records its method and path.
type requestLog struct {
	base     http.RoundTripper
	mu       sync.Mutex
	requests []string
}

func (l *requestLog) RoundTrip(req *http.Request) (*http.Response, error) {
	l.mu.Lock()
	l.requests = append(l.requests, req.Method+" "+req.URL.Path)
	l.mu.Unlock()
	return l.base.RoundTrip(req)
}

func (l *requestLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.requests)
}

// A daemon stopped between its notice's post and the row's record finds the notice's marker in
// the issue's comment.created event after its restart, and posts no second notice. No request it
// sends Dispatch, through the post and the restart, goes to a message route.
func TestARestartFindsItsNoticeInItsCommentAndPostsItOnce(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	issue := createScratchDispatchIssue(t, scratch.base)
	requests := &requestLog{base: http.DefaultTransport}
	r := startNoticeRestart(t, natsURL, scratch, requests)
	id := r.postStopped(t, issue, record.MessagePost{Body: "A notice across a daemon restart."})
	marker := record.MessageMarker(id)
	if got := markedEvents(t, scratch.base, scratch.token, issue, marker); !slices.Equal(got, []string{"comment.created"}) {
		t.Fatalf("before the restart, the events that carry the notice's marker = %q, want the notice's one comment.created", got)
	}
	r.restart(t, id)
	if got := markedEvents(t, scratch.base, scratch.token, issue, marker); !slices.Equal(got, []string{"comment.created"}) {
		t.Fatalf("after the restart, the events that carry the notice's marker = %q, want still the one comment.created", got)
	}
	var posts []string
	for _, request := range requests.all() {
		if strings.Contains(request, "/messages") {
			t.Errorf("the daemon sent Dispatch %s, a message route", request)
		}
		if strings.HasPrefix(request, http.MethodPost+" ") && strings.HasSuffix(request, "/comments") {
			posts = append(posts, request)
		}
	}
	if want := []string{"POST /api/v1/issues/" + issue + "/comments"}; !slices.Equal(posts, want) {
		t.Errorf("the daemon posted %q, want the notice's one comment and no post after the restart", posts)
	}
}

// A notice whose event the restarted daemon does not read yet is posted again under its row's
// key, which Dispatch answers from the first post: the issue holds the notice once.
func TestANoticeStoppedBeforeItsRowSettlesIsReplayedUnderItsKeyAfterARestart(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	issue := createScratchDispatchIssue(t, scratch.base)
	proxy := &messageKeyTransport{base: http.DefaultTransport}
	r := startNoticeRestart(t, natsURL, scratch, proxy)
	now := time.Now().UTC()
	id := r.postStopped(t, issue, record.MessagePost{Body: "A notice across a daemon restart."})
	direct := dispatch.New(scratch.base, dispatch.BearerTransport(scratch.token, nil))
	bodies, err := direct.PostBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0], record.MessageMarker(id)) {
		t.Fatalf("before restart: posts=%q, err=%v", bodies, err)
	}
	r.restart(t, id)
	bodies, err = direct.PostBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0], record.MessageMarker(id)) {
		t.Fatalf("after restart: posts=%q, err=%v; want exactly one", bodies, err)
	}
	proxy.check(t, fmt.Sprintf("legion-LEGION-outbox-%d", id))
}

// A notice the daemon posted as a message just before its upgrade, its row not yet recorded, is
// found in its message.created event by the upgraded daemon, which posts no comment for it.
func TestANoticePostedAsAMessageBeforeTheUpgradeIsNotPostedAgain(t *testing.T) {
	t.Parallel()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, d.base)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	payload := record.MessagePost{Body: "A notice the daemon posted before its upgrade."}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, payload, now))
	var id int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where "+notStateRows).Scan(&id); err != nil {
		t.Fatal(err)
	}
	key := messageKey("LEGION", id)
	response, err := http.DefaultClient.Do(daemonPostRequest(t, d, issue, "messages", payload.Posted(id), key))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("the earlier daemon's post answered %s", response.Status)
	}
	requests := &requestLog{base: dispatch.BearerTransport(d.token, nil)}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(d.base, requests), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("after the run: %d rows, want the row finished", got)
	}
	for _, request := range requests.all() {
		if strings.HasPrefix(request, http.MethodPost+" ") {
			t.Errorf("the upgraded daemon sent %s, want no post of a notice already on the issue", request)
		}
	}
	if got := markedEvents(t, d.base, d.token, issue, record.MessageMarker(id)); !slices.Equal(got, []string{"message.created"}) {
		t.Fatalf("the events that carry the notice's marker = %q, want the earlier daemon's one message.created", got)
	}
}

// daemonPostRequest is the request the daemon's client sends to post body on issue under key, to
// the issue's route: its comments, or its messages, where a daemon before comments posted. Its
// body's members stand in the client's order, so Dispatch reads it as the same request under key.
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
	request, err := http.NewRequest(http.MethodPost, d.base+"/api/v1/issues/"+issue+"/"+route, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+d.token)
	request.Header.Set("Idempotency-Key", key)
	return request
}

func TestAKeyReusedAnswerIsSettledByTheNextTrysMarkerRead(t *testing.T) {
	t.Parallel()
	base, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, base)
	now := time.Now().UTC()
	row := record.OutboxRow{ID: 42, Issue: issue, Kind: record.OutboxKindDispatchMessage, CreatedAt: now}
	transport := &messageKeyTransport{base: dispatch.BearerTransport(token, nil), drop: true, refuseArtifact: true}
	runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(base, transport), log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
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
	bodies, err := dispatch.New(base, dispatch.BearerTransport(token, nil)).PostBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0], record.MessageMarker(row.ID)) {
		t.Fatalf("messages = %q, %v; want exactly one marked message", bodies, err)
	}
}
