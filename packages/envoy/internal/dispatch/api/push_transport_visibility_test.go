package api

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/push"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush/webpushtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type pushTransportFixture struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	handler  http.Handler
	served   *server
	cookies  map[string]*http.Cookie
	service  *webpushtest.Service
	device   webpushtest.Subscription
	key      *ecdsa.PrivateKey
	clock    *clocktest.Fake
	id       string
}

func newPushTransportFixture(t *testing.T) *pushTransportFixture {
	t.Helper()
	return newPushTransportFixtureOn(t, storetest.Open(t))
}

func newPushTransportFixtureOn(t *testing.T, database *store.Store) *pushTransportFixture {
	t.Helper()
	seedPeople(t, database, "alice", "bob")
	ctx := testwait.Context(t)
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	pushSQL(t, database, `update people set last_request_at = $1 where email in ('alice', 'bob')`, now)
	pushSQL(t, database, `insert into projects (key, name, default_assignee)
		values ('PUSH', 'Push fixture', 'bob')`)
	pushSQL(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUSH-1', 'PUSH', 1, 'Release plan', '{"kind":"user","id":"alice"}', 'U')`)
	var scalar [32]byte
	scalar[31] = 1
	encryptionKey, key, err := webpush.ParsePrivateKey(base64.RawURLEncoding.EncodeToString(scalar[:]))
	if err != nil {
		t.Fatal(err)
	}
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	cookies := make(map[string]*http.Cookie, 2)
	for _, login := range []string{"alice", "bob"} {
		generation, err := sessions.EnsureSession(ctx, login)
		if err != nil {
			t.Fatal(err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, true))
		if err != nil {
			t.Fatal(err)
		}
		cookies[login] = cookie
	}
	service := webpushtest.New(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, pushPublicKey: webpush.PublicKey(encryptionKey),
		pushEndpointOrigins: []string{service.URL()},
		identity:            identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
	})
	f := &pushTransportFixture{
		t: t, ctx: ctx, database: database, handler: handler, served: served, cookies: cookies,
		service: service, device: service.Subscribe(t), key: key, clock: clocktest.New(now),
	}
	body := pushTestBody(f.device.Endpoint, "Phone")
	body["keys"] = map[string]string{
		"p256dh": base64.RawURLEncoding.EncodeToString(f.device.P256dh),
		"auth":   base64.RawURLEncoding.EncodeToString(f.device.Auth),
	}
	registered := f.call("bob", http.MethodPost, pushSubscriptionsPath, body)
	requirePushAnswer(t, registered, http.StatusOK, "")
	f.id = decodeBody[pushSubscriptionRegistration](t, registered).ID
	if f.id == "" {
		t.Fatal("browser enrollment returned no subscription id")
	}
	return f
}

func (f *pushTransportFixture) enroll(login string) webpushtest.Subscription {
	f.t.Helper()
	device := f.service.Subscribe(f.t)
	body := pushTestBody(device.Endpoint, "Phone")
	body["keys"] = map[string]string{
		"p256dh": base64.RawURLEncoding.EncodeToString(device.P256dh),
		"auth":   base64.RawURLEncoding.EncodeToString(device.Auth),
	}
	registered := f.call(login, http.MethodPost, pushSubscriptionsPath, body)
	requirePushAnswer(f.t, registered, http.StatusOK, "")
	if decodeBody[pushSubscriptionRegistration](f.t, registered).ID == "" {
		f.t.Fatalf("browser enrollment for %s returned no subscription id", login)
	}
	return device
}

func (f *pushTransportFixture) call(login, method, path string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	request := newDispatchRequest(f.t, method, path, body, "")
	request.Header.Set("Origin", testServerURL)
	request.AddCookie(f.cookies[login])
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func (f *pushTransportFixture) config() push.Config {
	return push.Config{
		DB: f.database.Pool, Leases: f.database.Pool, Clock: f.clock,
		WaitingPairs: func(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]push.WaitingPair, error) {
			pairs, err := WaitingPairs(ctx, q, logins, now)
			out := make([]push.WaitingPair, len(pairs))
			for i, pair := range pairs {
				out[i] = push.WaitingPair{
					AskID: pair.AskID, Login: pair.Login, ProjectKey: pair.ProjectKey,
					IssueKey: pair.IssueKey, IssueTitle: pair.IssueTitle,
					DocumentSlug: pair.DocumentSlug, DocumentName: pair.DocumentName,
					Question: pair.Question, AsOf: pair.AsOf,
				}
			}
			return out, err
		},
		Key: f.key, Client: f.service.Client(),
		CanonicalOrigin: testServerURL, EndpointOrigins: []string{f.service.URL()},
	}
}

func (f *pushTransportFixture) start(cfg push.Config) func() {
	f.t.Helper()
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		push.NewSender(cfg).Run(ctx)
	}()
	var once sync.Once
	stop := func() {
		f.t.Helper()
		once.Do(func() {
			cancel()
			testwait.Receive(f.t, "push sender stopped", done)
		})
	}
	f.t.Cleanup(stop)
	return stop
}

func (f *pushTransportFixture) requests(want int) []webpushtest.Request {
	f.t.Helper()
	requests := f.service.Requests()
	if len(requests) != want {
		f.t.Fatalf("push receiver got %d requests, want %d", len(requests), want)
	}
	for _, request := range requests {
		if request.Err != nil {
			f.t.Fatalf("push receiver rejected the encrypted request: %v", request.Err)
		}
		if request.Endpoint != f.device.Endpoint {
			f.t.Fatal("push reached an endpoint other than the enrolled browser")
		}
	}
	return requests
}

func requirePushTransportPayload(t *testing.T, request webpushtest.Request, ask, title, question, navigate string, waiting []string) {
	t.Helper()
	var message struct {
		WebPush      int  `json:"web_push"`
		Mutable      bool `json:"mutable"`
		AppBadge     *int `json:"app_badge"`
		Notification struct {
			Title, Body, Navigate, Tag string
			Mutable                    bool
			Data                       struct {
				AskID    string `json:"ask_id"`
				Waiting  []string
				Complete bool
				AsOf     string `json:"as_of"`
				FoundAt  string `json:"found_at"`
				Navigate string
			}
		}
	}
	if err := json.Unmarshal(request.Plaintext, &message); err != nil {
		t.Fatal(err)
	}
	notification, data := message.Notification, message.Notification.Data
	if message.WebPush != 8030 || !message.Mutable || !notification.Mutable ||
		notification.Title != title || notification.Body != question || notification.Navigate != navigate ||
		notification.Tag != "ask-"+ask || data.AskID != ask || data.Navigate != navigate ||
		!data.Complete || !slices.Equal(data.Waiting, waiting) || message.AppBadge == nil || *message.AppBadge != len(waiting) {
		t.Fatalf("notification does not match the current permitted source and waiting set: %s", request.Plaintext)
	}
	if stamp, err := time.Parse("2006-01-02T15:04:05.000Z", data.AsOf); err != nil || stamp.IsZero() {
		t.Fatalf("notification has no waiting snapshot timestamp: %q (%v)", data.AsOf, err)
	}
	if stamp, err := time.Parse(time.RFC3339Nano, data.FoundAt); err != nil || stamp.IsZero() {
		t.Fatalf("notification has no wait start timestamp: %q (%v)", data.FoundAt, err)
	}
}

func publicPushReachesItsReader(t *testing.T, database *store.Store) *server {
	f := newPushTransportFixtureOn(t, database)
	const ask = "70000000-0000-4000-8000-000000000051"
	pushSQL(t, f.database, `insert into asks (id, issue_key, author, question)
		values ($1, 'PUSH-1', '{"kind":"user","id":"alice"}', 'Can we publish the release?')`, ask)
	f.start(f.config())
	f.clock.AwaitArmedAt(t, "the public question compared and sent", f.clock.Now().Add(time.Minute))
	requirePushTransportPayload(t, f.requests(1)[0], ask, "PUSH-1: Release plan", "Can we publish the release?",
		testServerURL+"/issues/PUSH-1/asks/"+ask, []string{ask})
	return f.served
}

func TestPushTransportUsesCurrentSourceVisibility(t *testing.T) {
	t.Parallel()
	t.Run("revoked source cannot send or leak through another ask", func(t *testing.T) {
		f := newPushTransportFixture(t)
		const hidden = "70000000-0000-4000-8000-000000000001"
		const visible = "70000000-0000-4000-8000-000000000002"
		pushSQL(t, f.database, `insert into projects (key, name, owner, visibility, default_assignee)
			values ('HUSH', 'Private notes', 'alice', 'private', 'bob')`)
		pushSQL(t, f.database, `insert into project_access (project_key, principal_kind, principal, added_by)
			values ('HUSH', 'person', 'bob', '{"kind":"user","id":"alice"}')`)
		pushSQL(t, f.database, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('HUSH-1', 'HUSH', 1, 'Private release plan', '{"kind":"user","id":"alice"}', 'U')`)
		pushSQL(t, f.database, `insert into asks (id, issue_key, author, question)
			values ($1, 'HUSH-1', '{"kind":"user","id":"alice"}', 'Private release question?'),
			       ($2, 'PUSH-1', '{"kind":"user","id":"alice"}', 'The superseded public question?')`, hidden, visible)
		pushSQL(t, f.database, `update issues set title = 'The superseded public title' where key = 'PUSH-1'`)
		reached, release := make(chan struct{}), make(chan struct{})
		var gate sync.Once
		cfg := f.config()
		read := cfg.WaitingPairs
		reads := 0
		cfg.WaitingPairs = func(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]push.WaitingPair, error) {
			reads++
			if reads == 3 {
				gate.Do(func() {
					close(reached)
					select {
					case <-release:
					case <-ctx.Done():
					}
				})
			}
			return read(ctx, q, logins, now)
		}
		stop := f.start(cfg)
		testwait.Receive(t, "queued private ask reached its final source check", reached)
		var queued []string
		if err := f.database.Pool.QueryRow(f.ctx, `select array_agg(ask_id::text order by ask_id)
			from push_deliveries where login = 'bob' and endpoint = $1 and sent_at is null`, f.device.Endpoint).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(queued, []string{hidden, visible}) {
			t.Fatalf("authorized waiting snapshot queued %v, want both source asks", queued)
		}
		foreign := f.call("alice", http.MethodDelete, pushSubscriptionsPath+"/"+f.id, nil)
		absent := f.call("alice", http.MethodDelete, pushSubscriptionsPath+"/"+pushTestEndpointID, nil)
		requirePushAnswer(t, foreign, http.StatusNotFound, "PUSH_SUBSCRIPTION_NOT_FOUND")
		requirePushAnswer(t, absent, http.StatusNotFound, "PUSH_SUBSCRIPTION_NOT_FOUND")
		if foreign.Body.String() != absent.Body.String() {
			t.Fatalf("foreign and absent browser deletions differ: %s versus %s", foreign.Body.String(), absent.Body.String())
		}
		var subscriptions, deliveries int
		if err := f.database.Pool.QueryRow(f.ctx, `select
			(select count(*) from push_subscriptions where endpoint = $1 and login = 'bob'),
			(select count(*) from push_deliveries where endpoint = $1 and login = 'bob' and sent_at is null)`, f.device.Endpoint).
			Scan(&subscriptions, &deliveries); err != nil || subscriptions != 1 || deliveries != 2 {
			t.Fatalf("foreign browser deletion left %d owner subscriptions and %d queued deliveries (%v), want 1 and 2", subscriptions, deliveries, err)
		}
		pushSQL(t, f.database, `delete from project_access
			where project_key = 'HUSH' and principal_kind = 'person' and principal = 'bob'`)
		pushSQL(t, f.database, `update issues set title = 'Release plan' where key = 'PUSH-1'`)
		pushSQL(t, f.database, `update asks set question = 'Can we **publish** the public release?' where id = $1`, visible)
		close(release)
		f.clock.AwaitArmed(t, "source checks and permitted send finished", 1)
		request := f.requests(1)[0]
		requirePushTransportPayload(t, request, visible, "PUSH-1: Release plan", "Can we publish the public release?",
			testServerURL+"/issues/PUSH-1/asks/"+visible, []string{visible})
		f.clock.AwaitArmedAt(t, "revoked delivery deferred after permitted send", f.clock.Now().Add(2*time.Second))
		for _, secret := range []string{hidden, "HUSH", "Private release plan", "Private release question?", "superseded"} {
			if strings.Contains(string(request.Plaintext), secret) {
				t.Fatalf("permitted notification disclosed stale or hidden source data %q", secret)
			}
		}
		f.clock.Advance(2 * time.Second)
		f.clock.AwaitArmedAt(t, "revoked source remains deferred on retry", f.clock.Now().Add(2*time.Second))
		f.requests(1)
		var sent, pending int
		if err := f.database.Pool.QueryRow(f.ctx, `select
			count(*) filter (where ask_id = $1 and sent_at is not null),
			count(*) filter (where ask_id = $2 and sent_at is null and attempts = 0)
			from push_deliveries where endpoint = $3 and login = 'bob'`, visible, hidden, f.device.Endpoint).
			Scan(&sent, &pending); err != nil || sent != 1 || pending != 1 {
			t.Fatalf("source recheck left %d permitted sends and %d untouched revoked deliveries (%v), want 1 and 1", sent, pending, err)
		}
		stop()
		requirePushAnswer(t, f.call("bob", http.MethodDelete, pushSubscriptionsPath+"/"+f.id, nil), http.StatusNoContent, "")
		if endpoints := pushEndpoints(t, f.database, "bob"); len(endpoints) != 0 {
			t.Fatal("owner browser deletion left its subscription behind")
		}
		if err := f.database.Pool.QueryRow(f.ctx, `select count(*) from push_deliveries where endpoint = $1`, f.device.Endpoint).
			Scan(&deliveries); err != nil || deliveries != 0 {
			t.Fatalf("owner browser deletion left %d deliveries (%v), want none", deliveries, err)
		}
	})

	t.Run("revoking a second waiting project between preparation and final check defers without leaking", func(t *testing.T) {
		f := newPushTransportFixture(t)
		aliceDevice := f.enroll("alice")
		const surviving = "70000000-0000-4000-8000-000000000041"
		const revoked = "70000000-0000-4000-8000-000000000042"
		const alicePublic = "70000000-0000-4000-8000-000000000043"
		const alicePrivate = "70000000-0000-4000-8000-000000000044"
		pushSQL(t, f.database, `update people set member_kind = 'restricted' where email = 'bob'`)
		pushSQL(t, f.database, `insert into projects (key, name, owner, visibility, default_assignee)
			values ('HUSH', 'Private notes', 'alice', 'private', 'bob')`)
		pushSQL(t, f.database, `insert into project_access (project_key, principal_kind, principal, added_by)
			values ('PUSH', 'person', 'bob', '{"kind":"user","id":"alice"}'),
			       ('HUSH', 'person', 'bob', '{"kind":"user","id":"alice"}')`)
		pushSQL(t, f.database, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('HUSH-1', 'HUSH', 1, 'Private release plan', '{"kind":"user","id":"alice"}', 'U')`)
		pushSQL(t, f.database, `insert into asks (id, issue_key, author, question, asked_of)
			values ($1, 'PUSH-1', '{"kind":"user","id":"alice"}', 'Surviving public question?', 'bob'),
			       ($2, 'HUSH-1', '{"kind":"user","id":"alice"}', 'Revoked private question?', 'bob'),
			       ($3, 'PUSH-1', '{"kind":"user","id":"alice"}', 'Alice public question?', 'alice'),
			       ($4, 'HUSH-1', '{"kind":"user","id":"alice"}', 'Alice private question?', 'alice')`,
			surviving, revoked, alicePublic, alicePrivate)
		cfg := f.config()
		read := cfg.WaitingPairs
		revokedAccess := false
		cfg.WaitingPairs = func(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]push.WaitingPair, error) {
			pairs, err := read(ctx, q, logins, now)
			if err == nil && !revokedAccess && len(logins) == 1 && logins[0] == "bob" {
				revokedAccess = true
				if _, execErr := f.database.Pool.Exec(ctx, `delete from project_access
					where project_key = 'HUSH' and principal_kind = 'person' and principal = 'bob'`); execErr != nil {
					return nil, execErr
				}
			}
			return pairs, err
		}
		f.start(cfg)
		comparedAt := f.clock.Now()
		f.clock.AwaitArmedAt(t, "revoked second wait deferred surviving delivery", comparedAt.Add(2*time.Second))
		if !revokedAccess {
			t.Fatal("preparation read for Bob did not run")
		}
		var bobSent, aliceSent []webpushtest.Request
		for _, req := range f.service.Requests() {
			if req.Err != nil {
				t.Fatalf("push receiver rejected encrypted request: %v", req.Err)
			}
			switch req.Endpoint {
			case f.device.Endpoint:
				bobSent = append(bobSent, req)
			case aliceDevice.Endpoint:
				aliceSent = append(aliceSent, req)
			default:
				t.Fatalf("push reached unexpected endpoint %q", req.Endpoint)
			}
		}
		if len(bobSent) != 0 {
			t.Fatalf("Bob received %d stale pushes after losing second project, want 0", len(bobSent))
		}
		if len(aliceSent) != 2 {
			t.Fatalf("authorized reader Alice received %d pushes, want 2", len(aliceSent))
		}
		aliceWant := []string{alicePublic, alicePrivate}
		for _, req := range aliceSent {
			var msg struct {
				Notification struct {
					Data struct {
						AskID string `json:"ask_id"`
					}
				}
			}
			if err := json.Unmarshal(req.Plaintext, &msg); err != nil {
				t.Fatal(err)
			}
			if msg.Notification.Data.AskID == alicePublic {
				requirePushTransportPayload(t, req, alicePublic, "PUSH-1: Release plan", "Alice public question?",
					testServerURL+"/issues/PUSH-1/asks/"+alicePublic, aliceWant)
			} else {
				requirePushTransportPayload(t, req, alicePrivate, "HUSH-1: Private release plan", "Alice private question?",
					testServerURL+"/issues/HUSH-1/asks/"+alicePrivate, aliceWant)
			}
		}
		var pending int
		if err := f.database.Pool.QueryRow(f.ctx, `select count(*) from push_deliveries
			where login = 'bob' and endpoint = $1 and sent_at is null and attempts = 0`, f.device.Endpoint).
			Scan(&pending); err != nil || pending != 2 {
			t.Fatalf("deferred Bob deliveries = %d (%v), want 2", pending, err)
		}
		f.clock.Advance(2 * time.Second)
		f.clock.AwaitArmedAt(t, "next try sent only surviving question", comparedAt.Add(4*time.Second))
		bobSent = nil
		for _, req := range f.service.Requests() {
			if req.Endpoint == f.device.Endpoint {
				bobSent = append(bobSent, req)
			}
		}
		if len(bobSent) != 1 {
			t.Fatalf("Bob received %d pushes on next try, want 1", len(bobSent))
		}
		requirePushTransportPayload(t, bobSent[0], surviving, "PUSH-1: Release plan", "Surviving public question?",
			testServerURL+"/issues/PUSH-1/asks/"+surviving, []string{surviving})
		for _, secret := range []string{revoked, "HUSH", "Private release"} {
			if strings.Contains(string(bobSent[0].Plaintext), secret) {
				t.Fatalf("next-try push disclosed revoked project data %q: %s", secret, bobSent[0].Plaintext)
			}
		}
		var sent, deferred int
		if err := f.database.Pool.QueryRow(f.ctx, `select
			count(*) filter (where ask_id = $1 and sent_at is not null),
			count(*) filter (where ask_id = $2 and sent_at is null and attempts = 0)
			from push_deliveries where endpoint = $3 and login = 'bob'`, surviving, revoked, f.device.Endpoint).
			Scan(&sent, &deferred); err != nil || sent != 1 || deferred != 1 {
			t.Fatalf("next try left %d sent surviving and %d deferred revoked deliveries (%v), want 1 and 1", sent, deferred, err)
		}
	})

	// Dispatch puts no question on a file of an agent's conversation, and an older one belongs to no project.
	t.Run("a question on a conversation file reaches full members alone", func(t *testing.T) {
		f := newPushTransportFixture(t)
		aliceDevice := f.enroll("alice")
		const bobAsk = "70000000-0000-4000-8000-000000000011"
		const aliceAsk = "70000000-0000-4000-8000-000000000012"
		pushSQL(t, f.database, `update people set member_kind = 'restricted' where email = 'bob'`)
		var file string
		if err := f.database.Pool.QueryRow(f.ctx, `insert into artifacts (session_id, slug, name, kind, created_by, last_seq)
			values ($1, 'notes-png', 'notes.png', 'image', '{"kind":"user","id":"bob"}', 2)
			returning id::text`, conversationSession).Scan(&file); err != nil {
			t.Fatal(err)
		}
		pushSQL(t, f.database, `insert into asks (id, artifact_id, author, question, asked_of)
			values ($1, $3, '{"kind":"user","id":"bob"}', 'Can Bob review the notes?', 'bob'),
			       ($2, $3, '{"kind":"user","id":"bob"}', 'Can Alice review the notes?', 'alice')`, bobAsk, aliceAsk, file)
		pushSQL(t, f.database, `insert into events (artifact_id, seq, type, actor, payload, notify, created_at)
			select artifact_id, row_number() over (order by id), 'ask.opened', author, to_jsonb(a), false, created_at
			from asks a where id in ($1, $2)`, bobAsk, aliceAsk)
		f.start(f.config())
		f.clock.AwaitArmedAt(t, "conversation file source comparison and sends finished", f.clock.Now().Add(time.Minute))
		requests := f.service.Requests()
		if len(requests) != 1 || requests[0].Endpoint != aliceDevice.Endpoint {
			t.Fatalf("received %d pushes, want one, for Alice", len(requests))
		}
		requirePushTransportPayload(t, requests[0], aliceAsk, "Agent: notes.png", "Can Alice review the notes?",
			testServerURL+"/?item="+aliceAsk, []string{aliceAsk})
	})

	for _, stage := range []string{"waiting projection", "final recheck"} {
		t.Run("authorization unavailable at "+stage+" recovers through retry", func(t *testing.T) {
			f := newPushTransportFixture(t)
			const ask = "70000000-0000-4000-8000-000000000031"
			pushSQL(t, f.database, `insert into asks (id, issue_key, author, question)
				values ($1, 'PUSH-1', '{"kind":"user","id":"alice"}', 'Can the authorized delivery recover?')`, ask)
			cfg := f.config()
			unavailable := errors.New("source authorization unavailable")
			failRead := 2
			if stage == "final recheck" {
				failRead = 3
			}
			read := cfg.WaitingPairs
			reads := 0
			cfg.WaitingPairs = func(ctx context.Context, q store.Queryer, logins []string, now time.Time) ([]push.WaitingPair, error) {
				reads++
				if reads == failRead {
					return nil, unavailable
				}
				return read(ctx, q, logins, now)
			}
			f.start(cfg)
			comparedAt := f.clock.Now()
			f.clock.AwaitArmedAt(t, "authorization failure retained the due delivery", comparedAt.Add(2*time.Second))
			f.requests(0)
			var pending int
			if err := f.database.Pool.QueryRow(f.ctx, `select count(*) from push_deliveries
				where ask_id = $1 and login = 'bob' and endpoint = $2 and sent_at is null and attempts = 0`, ask, f.device.Endpoint).
				Scan(&pending); err != nil || pending != 1 {
				t.Fatalf("authorization failure retained %d unattempted deliveries (%v), want 1", pending, err)
			}
			f.clock.Advance(2 * time.Second)
			f.clock.AwaitArmedAt(t, "existing sender retry completed after authorization recovered", comparedAt.Add(time.Minute))
			requirePushTransportPayload(t, f.requests(1)[0], ask, "PUSH-1: Release plan", "Can the authorized delivery recover?",
				testServerURL+"/issues/PUSH-1/asks/"+ask, []string{ask})
			var sent int
			if err := f.database.Pool.QueryRow(f.ctx, `select count(*) from push_deliveries
				where ask_id = $1 and login = 'bob' and endpoint = $2 and sent_at is not null`, ask, f.device.Endpoint).
				Scan(&sent); err != nil || sent != 1 {
				t.Fatalf("recovered authorization recorded %d sent deliveries (%v), want 1", sent, err)
			}
		})
	}
}
