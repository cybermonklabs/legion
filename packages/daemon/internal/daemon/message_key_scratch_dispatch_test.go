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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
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
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(base, api.DaemonAPIVersion(), transport), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 1 {
		t.Fatalf("after lost reply: %d rows, want one", got)
	}
	// The real server committed before the proxy hid its event from the retry.
	bodies, err := dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)).NoticeBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0].Body, record.MessageMarker(id)) {
		t.Fatalf("direct read after dropped reply: %q, %v", bodies, err)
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
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(d.base, api.DaemonAPIVersion(), transport), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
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
	if err := testwait.Receive(t, "the first request's answer", done); err != nil {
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
	bodies, err := dispatch.New(d.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.token, nil)).NoticeBodiesSince(context.Background(), issue, now.Add(-2*time.Hour))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0].Body, record.MessageMarker(id)) {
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
// succeed and its log on log, and waits until it has finished the row.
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

// A daemon stopped after its notice's comment landed and before its row settled finds the
// notice's marker in the issue's comment.created event once it starts again, and posts no second
// comment, though a suggestion with no text has come on one of the issue's documents since and the
// row's key has ended in Dispatch, as it does after its 24 hours. The restarted daemon logs the
// kind of event that held the marker. No request the daemon sends Dispatch, through the post and
// the restart, goes to a message route.
func TestANoticePostStoppedBeforeItsRowSettlesPostsOnceAfterARestart(t *testing.T) {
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
	suggestNoText(t, scratch.base, scratch.token, issue)
	endRequestKey(t, scratch, messageKey("LEGION", id))
	var logs syncBuffer
	r.restart(t, id, jsonLogger(&logs))
	if got := markedEvents(t, scratch.base, scratch.token, issue, marker); !slices.Equal(got, []string{"comment.created"}) {
		t.Fatalf("after the restart, the events that carry the notice's marker = %q, want still the one comment.created", got)
	}
	if posts := sentPosts(t, requests); !slices.Equal(posts, []string{"POST /api/v1/issues/" + issue + "/comments"}) {
		t.Errorf("the daemon posted %q, want the notice's one comment and no post after the restart", posts)
	}
	found := loggedMessages(t, logs.String(), "outbox notice found posted already")
	if len(found) != 1 || found[0]["event"] != "comment.created" || found[0]["row"] != float64(id) {
		t.Errorf("the restarted daemon logged %v, want one line naming row %d and the comment.created event that held its marker", found, id)
	}
}

// suggestNoText puts a document on issue and, as a person, a suggestion with no text on it, which
// appends a comment.created event with no body to the issue's log.
func suggestNoText(t *testing.T, baseURL, token, issue string) {
	t.Helper()
	var uploaded struct {
		Artifact struct {
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "notes.md", "content": "Words to strike.\n"}, &uploaded)
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "", "anchor": map[string]string{"artifact": uploaded.Artifact.Slug, "quote": "Words to strike."},
		"suggestion": map[string]string{"replace_with": ""},
	}, nil)
	if !slices.ContainsFunc(postEvents(t, baseURL, token, issue), func(event postEvent) bool {
		return event.Type == "comment.created" && event.Payload.Body == ""
	}) {
		t.Fatalf("the issue's log holds no comment.created event with no body after the suggestion")
	}
}

// endRequestKey deletes key from the scratch Dispatch's request keys, as Dispatch's sweep deletes
// a key after its 24 hours, so a request sent under it again is a new request.
func endRequestKey(t *testing.T, d *scratchDispatch, key string) {
	t.Helper()
	db, err := pgxpool.New(context.Background(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	deleted, err := db.Exec(context.Background(), "delete from request_keys where idempotency_key = $1", key)
	if err != nil || deleted.RowsAffected() != 1 {
		t.Fatalf("delete request key %s: %d rows, %v; want its one row", key, deleted.RowsAffected(), err)
	}
}

// sentPosts is each POST of a comment the daemon sent through requests, and a failure of t for each
// write it sent to a message route. A GET of a message is the whole-body read of a notice an
// earlier daemon posted as a message, which is no write.
func sentPosts(t *testing.T, requests *requestLog) []string {
	t.Helper()
	var posts []string
	for _, request := range requests.all() {
		if strings.Contains(request, "/messages") && !strings.HasPrefix(request, http.MethodGet+" ") {
			t.Errorf("the daemon sent Dispatch %s, a write to a message route", request)
		}
		if strings.HasPrefix(request, http.MethodPost+" ") && strings.HasSuffix(request, "/comments") {
			posts = append(posts, request)
		}
	}
	return posts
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
	direct := dispatch.New(scratch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(scratch.token, nil))
	bodies, err := direct.NoticeBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0].Body, record.MessageMarker(id)) {
		t.Fatalf("before restart: posts=%q, err=%v", bodies, err)
	}
	r.restart(t, id, quietLogger())
	bodies, err = direct.NoticeBodiesSince(context.Background(), issue, now.Add(-time.Second))
	if err != nil || len(bodies) != 1 || !strings.Contains(bodies[0].Body, record.MessageMarker(id)) {
		t.Fatalf("after restart: posts=%q, err=%v; want exactly one", bodies, err)
	}
	proxy.check(t, fmt.Sprintf("legion-LEGION-outbox-%d", id))
}

// A notice an older daemon posted as a message before its upgrade, its row still open, is found
// in its message.created event by the upgraded daemon, which posts no comment for it: one row whose
// message went under the row's key, which the comment route would answer KEY_REUSED, and one whose
// message went with no key. Each row settles, and the issue holds each notice once, as the message.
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
	requests := &requestLog{base: dispatch.BearerTransport(d.token, nil)}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(d.base, api.DaemonAPIVersion(), requests), log: quietLogger(), now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("after the run: %d rows, want both rows settled", got)
	}
	if posts := sentPosts(t, requests); len(posts) != 0 {
		t.Errorf("the upgraded daemon sent %q, want no post of a notice already on the issue", posts)
	}
	for _, id := range []int64{keyedID, unkeyedID} {
		if got := markedEvents(t, d.base, d.token, issue, record.MessageMarker(id)); !slices.Equal(got, []string{"message.created"}) {
			t.Errorf("the events that carry row %d's marker = %q, want the older daemon's one message.created", id, got)
		}
	}
}

// A notice longer than one event carries, posted as a comment on one issue and as a message on
// another, each under its row's key, which has since ended in Dispatch, is read whole from its
// post by the restarted daemon, which finds the marker that closes it and posts neither again.
func TestALongNoticeIsFoundWholeInEitherEventKind(t *testing.T) {
	t.Parallel()
	d := startScratchDispatchOn(t, scratchDispatchOptions{})
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	// Six paragraphs of 6,665 characters, 40,000 units in all: every block is far under
	// Dispatch's own block bound and the body is far over the 32,000 units one event carries.
	long := record.MessagePost{Body: strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 6665)+"\n\n", 6), "\n\n")}
	issues := map[string]string{}
	first := createScratchDispatchIssue(t, d.base)
	for _, route := range []string{"comments", "messages"} {
		issue := first
		if route == "messages" {
			var created struct {
				Key string `json:"key"`
			}
			dispatchCall(t, d.base, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LEGION", "title": "A second issue"}, &created)
			issue = created.Key
		}
		enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, long, now))
		id := newestRowID(t, pool)
		postAs(t, d, issue, route, long.Posted(id), messageKey("LEGION", id))
		endRequestKey(t, d, messageKey("LEGION", id))
		issues[route] = issue
	}
	requests := &requestLog{base: dispatch.BearerTransport(d.token, nil)}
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

// newestRowID is the id of the outbox row queued last.
func newestRowID(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), "select max(id) from outbox where "+notStateRows).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// postAs posts body on issue's route as the daemon's client does, under key where it names one,
// and requires Dispatch's 201.
func postAs(t *testing.T, d *scratchDispatch, issue, route, body, key string) {
	t.Helper()
	response, err := http.DefaultClient.Do(daemonPostRequest(t, d, issue, route, body, key))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("the post to %s's %s answered %s", issue, route, response.Status)
	}
}

// daemonPostRequest is the request the daemon's client sends to post body on issue under key, to
// the issue's route: its comments, or its messages, where a daemon before comments posted. Its
// body's members stand in the client's order, so Dispatch reads it as the same request under key.
// An empty key sends none.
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
	transport := &messageKeyTransport{base: dispatch.BearerTransport(token, nil), drop: true, refuseArtifact: true}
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
		t.Fatalf("messages = %q, %v; want exactly one marked message", bodies, err)
	}
}
