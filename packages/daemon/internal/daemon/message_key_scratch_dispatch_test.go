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

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// messageKeyTransport can drop the reply after a real commit. It records each attempt and replay.
type messageKeyTransport struct {
	base     http.RoundTripper
	mu       sync.Mutex
	keys     []string
	bodies   []string
	statuses []int
	codes    []string
	replayed []string
	drop     bool
}

func (p *messageKeyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/messages") {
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
	bodies := storedDispatchMessageBodies(t, base, issue)
	if len(bodies) != 1 || !strings.Contains(bodies[0], record.MessageMarker(id)) {
		t.Fatalf("direct read after dropped reply: %q", bodies)
	}
	now = now.Add(time.Hour)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("after retry: %d rows, want none", got)
	}
	bodies = storedDispatchMessageBodies(t, base, issue)
	if len(bodies) != 1 || !strings.Contains(bodies[0], record.MessageMarker(id)) {
		t.Fatalf("direct read after retry: %q; want exactly one marked message", bodies)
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
	if _, err := tx.Exec(context.Background(), "lock table messages in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(struct {
		Body  string `json:"body"`
		Actor struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"actor"`
	}{Body: payload.Posted(id), Actor: struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}{Kind: "session", ID: dispatch.DaemonSession(issue)}})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, d.base+"/api/v1/issues/"+issue+"/messages", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+d.token)
	request.Header.Set("Idempotency-Key", key)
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
	bodies := storedDispatchMessageBodies(t, d.base, issue)
	if len(bodies) != 1 || !strings.Contains(bodies[0], record.MessageMarker(id)) {
		t.Fatalf("messages = %q; want exactly one", bodies)
	}
}

func TestAMessagePostStoppedBeforeItsRowSettlesPostsOnceAfterARestart(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	base, token := scratch.base, scratch.token
	issue := createScratchDispatchIssue(t, base)
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &messageKeyTransport{base: http.DefaultTransport}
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
	defer server.Close()
	scratch.acceptProofsAt(server.URL)
	cfg := workflowConfig(t, natsURL)
	cfg.Project = "LEGION"
	cfg.Projects = map[string]config.Project{"LEGION": {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.DispatchURL = server.URL
	cfg.ControllerWakeInterval = time.Hour
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runtime := fake.NewRuntime()
	runtime.InPod = true
	o := fakeRuntime(runtime, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerFirstWake = time.Hour
	o.outboxSweep = 50 * time.Millisecond
	failed := make(chan int64, 1)
	o.failOutboxFinish = func(row record.OutboxRow) error {
		if row.Issue == issue && row.Kind == record.OutboxKindDispatchMessage {
			select {
			case failed <- row.ID:
			default:
			}
			return errors.New("test stops before message settlement")
		}
		return nil
	}
	first := startDaemon(t, cfg, o)
	raw, err := pgxpool.New(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	pool := store.NewPool(raw)
	now := time.Now().UTC()
	enqueueOutbox(t, pool, record.NewStore(), mustOutboxRow(t, issue, record.MessagePost{Body: "Message across a daemon restart."}, now))
	id := testwait.Receive(t, "the message's failed finish", failed)
	first.stop()
	bodies := storedDispatchMessageBodies(t, base, issue)
	if len(bodies) != 1 || !strings.Contains(bodies[0], record.MessageMarker(id)) {
		t.Fatalf("before restart: messages=%q", bodies)
	}
	if _, err := raw.Exec(context.Background(), "update outbox set lease_until = now() - interval '1 minute' where id=$1", id); err != nil {
		t.Fatal(err)
	}
	o.failOutboxFinish = nil
	rebindHeldPorts(t, &cfg)
	startDaemon(t, cfg, o)
	testwait.Eventually(t, "the restarted daemon to finish the message", func() bool {
		var exists bool
		err := raw.QueryRow(context.Background(), "select exists(select 1 from outbox where id=$1)", id).Scan(&exists)
		return err == nil && !exists
	})
	bodies = storedDispatchMessageBodies(t, base, issue)
	if len(bodies) != 1 || !strings.Contains(bodies[0], record.MessageMarker(id)) {
		t.Fatalf("after restart: messages=%q; want exactly one", bodies)
	}
	proxy.check(t, fmt.Sprintf("legion-LEGION-outbox-%d", id))
}

func TestLegacyDispatchMessagesKeepTheirBodyAndKeyAcrossUpgrade(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, base)
	now := time.Now().UTC()
	st, err := testpg.OpenStore(ctx, testdb.Database(t, "legion_message_upgrade"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(all, func(m migrations.Migration) bool {
		return m.Version == 20261223113345
	}))
	const oldBody = "See [the full list](dispatch://LEGION-1/artifact/full-list).\n\n\tCheck β.  \n"
	oldPayload, err := json.Marshal(map[string]any{
		"body": oldBody, "artifact": map[string]string{"name": "full-list", "content": "A full list."},
	})
	if err != nil {
		t.Fatal(err)
	}
	pool := st.Pool()
	for range 2 {
		enqueueOutbox(t, pool, record.NewStore(), record.OutboxRow{
			Kind: record.OutboxKindDispatchMessage, Issue: issue, Payload: oldPayload, CreatedAt: now, NextAt: now,
		})
	}
	var first int64
	if err := pool.QueryRow(ctx, `select min(id) from outbox where kind = 'dispatch_message'`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	posted := oldBody + "\n\n" + record.MessageMarker(first)
	transport := &messageKeyTransport{base: dispatch.BearerTransport(token, nil), drop: true}
	client := dispatch.New(base, api.DaemonAPIVersion(), transport)
	direct := dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	key := messageKey("LEGION", first)
	if err := client.PostMessage(ctx, issue, posted, key); err == nil || !strings.Contains(err.Error(), "test dropped the committed reply") {
		t.Fatalf("lost legacy reply: %v", err)
	}
	var refusal *dispatch.Error
	if err := direct.PostMessage(ctx, issue, posted+"\nA full list.", key); !errors.As(err, &refusal) || refusal.Code != dispatch.IdempotencyKeyReused {
		t.Fatalf("rewritten legacy payload did not hit the key-reuse control: %v", err)
	}
	for _, want := range []int{1, 0} {
		if applied, err := st.Migrate(ctx); err != nil || applied != want {
			t.Fatalf("migration applied %d steps, error %v; want %d", applied, err, want)
		}
	}
	var keptBody string
	var artifacts int
	if err := pool.QueryRow(ctx, `select min(payload->>'body'), count(*) filter (where payload ? 'artifact')
		from outbox where kind = 'dispatch_message'`).Scan(&keptBody, &artifacts); err != nil ||
		keptBody != oldBody || artifacts != 0 {
		t.Fatalf("migrated payload body %q, artifacts %d, error %v", keptBody, artifacts, err)
	}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: record.NewStore(), dispatch: client,
		log: quietLogger(), now: func() time.Time { return now }, coreNow: func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("after replay and first delivery: %d rows, want none", got)
	}
	bodies := storedDispatchMessageBodies(t, base, issue)
	if len(bodies) != 2 || !slices.Contains(bodies, posted) ||
		!slices.Contains(bodies, oldBody+"\n\n"+record.MessageMarker(first+1)) {
		t.Fatalf("Dispatch messages = %q; want one exact message for each stored row", bodies)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.keys) != 3 || transport.keys[0] != key || transport.keys[1] != key ||
		transport.keys[2] != messageKey("LEGION", first+1) || transport.replayed[1] != "?1" ||
		transport.bodies[0] != transport.bodies[1] {
		t.Fatalf("keys %q, replay headers %q, post bodies %q", transport.keys, transport.replayed, transport.bodies)
	}
}

func storedDispatchMessageBodies(t *testing.T, base, issue string) []string {
	t.Helper()
	code, wire := dispatchAnswerAs(t, base, http.MethodGet, "/api/v1/issues/"+url.PathEscape(issue)+"/messages", nil, asPerson)
	if code != http.StatusOK {
		t.Fatalf("read stored Dispatch messages: HTTP %d: %s", code, wire)
	}
	var threads []struct {
		Message struct {
			Body string `json:"body"`
		} `json:"message"`
	}
	if err := json.Unmarshal(wire, &threads); err != nil || threads == nil {
		t.Fatalf("read Dispatch message threads: %s (%v)", wire, err)
	}
	bodies := make([]string, 0, len(threads))
	for _, thread := range threads {
		bodies = append(bodies, thread.Message.Body)
	}
	return bodies
}
