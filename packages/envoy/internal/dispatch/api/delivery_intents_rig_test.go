package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type intentRig struct {
	*readAsBeforeRig
	served   *server
	listened *listenerLog
}

func newIntentRig(t *testing.T, project string, listener *readAsBeforeListener, fake *clocktest.Fake, options testServerOptions) *intentRig {
	t.Helper()
	listened := newListenerLog(t, listener.url)
	options.envoyURL = listened.url
	if fake == nil {
		options.envoyTimeout = pastAnyRun
	} else {
		listener.calls.on(fake)
		options.clock = fake
	}
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue := createInteractionIssue(t, handler, project, "Deliveries read as before", "before")
	return &intentRig{
		readAsBeforeRig: &readAsBeforeRig{handler: handler, database: database, served: served, listener: listener, clock: fake, issue: issue.Key},
		served:          served,
		listened:        listened,
	}
}

type listenerLog struct {
	url string

	mu       sync.Mutex
	requests []listenerRequest
	gate     chan struct{}
}

type listenerRequest struct {
	method, path         string
	message, session     string
	role, idempotencyKey string
}

func (r listenerRequest) String() string {
	if r.path == "/v1/messages/send" {
		return fmt.Sprintf("%s %s (message %q to session %q role %q, key %q)", r.method, r.path, r.message, r.session, r.role, r.idempotencyKey)
	}
	return r.method + " " + r.path
}

func newListenerLog(t *testing.T, upstream string) *listenerLog {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("parse the stand-in listener's address %q: %v", upstream, err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.Transport = &http.Transport{}
	l := &listenerLog{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := listenerRequest{method: r.Method, path: r.URL.Path}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read a send at the listener's front: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var send listenerwire.SendRequest
			if err := json.Unmarshal(body, &send); err != nil {
				t.Errorf("decode a send at the listener's front: %v", err)
			}
			request.message, request.session, request.role, request.idempotencyKey = send.Message, send.TargetSession, send.Role, send.IdempotencyKey
			r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		}
		l.mu.Lock()
		l.requests = append(l.requests, request)
		gate := l.gate
		l.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		forward.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	l.url = server.URL
	return l
}

func (l *listenerLog) mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.requests)
}

func (l *listenerLog) since(mark int) []listenerRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.requests[mark:])
}

func (l *listenerLog) sendsOf(message string) []listenerRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	var sends []listenerRequest
	for _, request := range l.requests {
		if request.path == "/v1/messages/send" && request.message == message {
			sends = append(sends, request)
		}
	}
	return sends
}

func (l *listenerLog) awaitSendOf(t *testing.T, message string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a send of %q to reach the listener", message), func() (int, bool) {
		sends := len(l.sendsOf(message))
		return sends, sends > 0
	})
}

func (l *listenerLog) hold(t *testing.T) func() {
	t.Helper()
	gate := make(chan struct{})
	l.mu.Lock()
	if l.gate != nil {
		l.mu.Unlock()
		t.Fatal("the listener's front is held already")
	}
	l.gate = gate
	l.mu.Unlock()
	release := sync.OnceFunc(func() {
		l.mu.Lock()
		l.gate = nil
		l.mu.Unlock()
		close(gate)
	})
	testcleanup.Add(t, release)
	return release
}

func relayOf(deps Deps) model.RelayFunc {
	return directServer(deps).background().RelayIntent
}

func strandIntentsOf(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	strandPendingIntents(t, database, "null", posts)
	wakeTheRelay(t, database)
}

func strandIntentsForARetry(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	strandPendingIntents(t, database, "now() + interval '1 hour'", posts)
}

func strandPendingIntents(t *testing.T, database *store.Store, nextAttemptAt string, posts []string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update delivery_intents i
		set state = 'pending', settled_at = null, last_error = null,
		    next_attempt_at = `+nextAttemptAt+`, attempt_count = 0
		where i.post_id = any($1::uuid[])
		  and (exists (
		          select 1 from comment_deliveries c
		          where i.post_kind = 'comment' and c.comment_id = i.post_id and c.target = i.target
		            and c.attempt = i.attempt and c.state = 'pending')
		       or exists (
		          select 1 from message_deliveries d
		          where i.post_kind <> 'comment' and d.message_id = i.post_id
		            and d.attempt = i.attempt and d.state = 'pending'))
	`, posts); err != nil {
		t.Fatalf("strand the delivery intents of %v: %v", posts, err)
	}
}

func runRelayBeside(t *testing.T, served *server) *recordingOutboxPublisher {
	t.Helper()
	published := &recordingOutboxPublisher{}
	runRelayBesideThrough(t, served, published)
	return published
}

func runRelayBesideThrough(t *testing.T, served *server, publisher outbox.Publisher) {
	t.Helper()
	runRelayBesideUntil(served, publisher, func(f func()) { testcleanup.Add(t, f) })
}

func withRecipientAccess(deps outbox.Deps) outbox.Deps {
	deps.RecipientAccessRequired = access.RecipientAccessRequired
	deps.RecipientMayReadStored = access.RecipientMayReadStored
	return deps
}

// receivingRegistrations answers the listener's read of what each session of credentials registered with.
func receivingRegistrations(credentials map[string]listenerwire.SessionCredential) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		credential, registered := credentials[session]
		if !registered || r.URL.Query().Get("view") != listenerwire.SessionAccessView {
			return false
		}
		WriteJSON(w, http.StatusOK, listenerwire.SessionAccessRegistration{
			SessionID: session, Registration: "registration-of-" + session, Credential: &credential,
		})
		return true
	}
}

func runRelayBesideUntil(served *server, publisher outbox.Publisher, atEnd func(func())) {
	deps := withRecipientAccess(outbox.Deps{
		Store: served.deps.System, Publisher: publisher,
		Broker:     served.deps.Events,
		Listen:     served.deps.System.Pool.Listener,
		RoleClaims: claimedRole{}, Sessions: claimedRole{},
		Intents:             served.background().RelayIntent,
		RecipientCredential: served.receivingActor,
	})
	ctx, cancel := context.WithCancel(store.WithSystemWork(context.Background()))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(deps).Run(ctx)
	}()
	atEnd(func() {
		cancel()
		<-stopped
	})
}

func relaySeededIntents(t *testing.T, served *server, database *store.Store, posts ...string) {
	t.Helper()
	requireRelay(t, served)
	relay := served.background().RelayIntent
	ctx := context.Background()
	const tries = 8
	for range tries {
		intents, err := readDeliveryIntents(ctx, database.Pool, `post_id = any($1::uuid[]) and state = 'pending'`, posts)
		if err != nil {
			t.Fatalf("read the pending delivery intents of %v: %v", posts, err)
		}
		if len(intents) == 0 {
			return
		}
		for _, intent := range intents {
			if _, err := relay(ctx, intent, nil, model.Fence{}); err != nil {
				t.Fatalf("relay the delivery intent %s of %s %s: %v", intent.ID, intent.PostKind, intent.PostID, err)
			}
		}
	}
	t.Fatalf("the delivery intents of %v are still pending after %d passes of the relay", posts, tries)
}

const deliveryIntentColumns = `id::text, post_kind, post_id::text, target, attempt, event_id,
	coalesce(event_owner, ''), coalesce(event_seq, 0), addressee, reason, delivery, connected_only,
	dedupe_id, state, attempt_count, next_attempt_at, claimed_at, first_tried_at, last_error,
	created_at, settled_at`

func readDeliveryIntents(ctx context.Context, db queryer, where string, args ...any) ([]model.DeliveryIntent, error) {
	rows, err := db.Query(ctx, `select `+deliveryIntentColumns+` from delivery_intents where `+where+` order by created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.DeliveryIntent, error) {
		var intent model.DeliveryIntent
		err := row.Scan(&intent.ID, &intent.PostKind, &intent.PostID, &intent.Target, &intent.Attempt, &intent.EventID,
			&intent.EventOwner, &intent.EventSeq, &intent.Addressee, &intent.Reason, &intent.Delivery, &intent.ConnectedOnly,
			&intent.DedupeID, &intent.State, &intent.AttemptCount, &intent.NextAttemptAt, &intent.ClaimedAt,
			&intent.FirstTriedAt, &intent.LastError, &intent.CreatedAt, &intent.SettledAt)
		return intent, err
	})
}

func intentsOf(t *testing.T, database *store.Store, posts ...string) []model.DeliveryIntent {
	t.Helper()
	intents, err := readDeliveryIntents(context.Background(), database.Pool, `post_id = any($1::uuid[])`, posts)
	if err != nil {
		t.Fatalf("read the delivery intents of %v: %v (delivery_intents is the table of dispatch://INFRA-7343's W2, and the writers commit their intents in it from its W3)", posts, err)
	}
	return intents
}

func intentShapes(t *testing.T, database *store.Store, posts ...string) []string {
	t.Helper()
	var shapes []string
	for _, intent := range intentsOf(t, database, posts...) {
		shape := fmt.Sprintf("%s %s attempt %d %s", intent.PostKind, intent.Target, intent.Attempt, intent.State)
		if intent.LastError != nil {
			shape += ": " + *intent.LastError
		}
		shapes = append(shapes, shape)
	}
	return shapes
}

func awaitIntentsSettled(t *testing.T, database *store.Store, posts ...string) []model.DeliveryIntent {
	t.Helper()
	relayBesideOnce(t, database)
	return testwait.Until(t, fmt.Sprintf("the relay to settle every delivery intent of %v", posts), func() ([]model.DeliveryIntent, bool) {
		intents := intentsOf(t, database, posts...)
		for _, post := range posts {
			if !slices.ContainsFunc(intents, func(intent model.DeliveryIntent) bool { return intent.PostID == post }) {
				return intents, false
			}
		}
		for _, intent := range intents {
			if intent.State == model.IntentPending {
				return intents, false
			}
		}
		return intents, true
	})
}

func awaitEveryIntentSettled(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "the relay to settle every delivery intent", func() (int, bool) {
		var pending int
		if err := database.Pool.QueryRow(store.WithSystemWork(context.Background()), `select count(*) from delivery_intents where state = 'pending'`).Scan(&pending); err != nil {
			t.Fatalf("count the pending delivery intents: %v", err)
		}
		return pending, pending == 0
	})
}

func awaitIntentOfMessage(t *testing.T, database *store.Store, body string) (string, []model.DeliveryIntent) {
	t.Helper()
	intents := testwait.Until(t, fmt.Sprintf("the message %q to commit its delivery intent", body), func() ([]model.DeliveryIntent, bool) {
		intents, err := readDeliveryIntents(context.Background(), database.Pool,
			`post_id in (select id from messages where body = $1)`, body)
		if err != nil {
			t.Fatalf("read the delivery intents of the message %q: %v (delivery_intents is the table of dispatch://INFRA-7343's W2, and the writers commit their intents in it from its W3)", body, err)
		}
		return intents, len(intents) > 0
	})
	return intents[0].PostID, intents
}

func awaitAttemptSettled(t *testing.T, database *store.Store, post, target string, attempt int) string {
	t.Helper()
	return awaitAttemptSettledStepping(t, database, post, target, attempt, nil)
}

func awaitAttemptSettledOn(
	t *testing.T, database *store.Store, post, target string, attempt int, fake *clocktest.Fake, calls *listenerCalls,
) string {
	t.Helper()
	return awaitAttemptSettledStepping(t, database, post, target, attempt, func() { stepListenerWaits(fake, calls) })
}

func awaitAttemptSettledStepping(
	t *testing.T, database *store.Store, post, target string, attempt int, step func(),
) string {
	t.Helper()
	relayBesideOnce(t, database)
	return testwait.Until(t, fmt.Sprintf("attempt %d of %s %s to settle", attempt, post, target), func() (string, bool) {
		if step != nil {
			step()
		}
		var state string
		var err error
		if target != "" {
			err = database.Pool.QueryRow(context.Background(), `
				select state from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
			`, post, target, attempt).Scan(&state)
		} else {
			err = database.Pool.QueryRow(context.Background(), `
				select state from message_deliveries where message_id = $1 and attempt = $2
			`, post, attempt).Scan(&state)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read attempt %d of %s %s: %v", attempt, post, target, err)
		}
		return state, state != "" && state != "pending"
	})
}

func relayOutOfItsRetries(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	relayOutOfItsRetriesStepping(t, database, nil, posts...)
}

func relayOutOfItsRetriesOn(
	t *testing.T, database *store.Store, fake *clocktest.Fake, calls *listenerCalls, posts ...string,
) {
	t.Helper()
	relayOutOfItsRetriesStepping(t, database, func() { stepListenerWaits(fake, calls) }, posts...)
}

func relayOutOfItsRetriesStepping(t *testing.T, database *store.Store, step func(), posts ...string) {
	t.Helper()
	relayBesideOnce(t, database)
	testwait.Until(t, fmt.Sprintf("the relay to try every pending delivery intent of %v and back off", posts),
		func() ([]model.DeliveryIntent, bool) {
			if step != nil {
				step()
			}
			intents, err := readDeliveryIntents(context.Background(), database.Pool,
				`post_id = any($1::uuid[]) and state = 'pending'`, posts)
			if err != nil {
				t.Fatalf("read the pending delivery intents of %v: %v", posts, err)
			}
			for _, intent := range intents {
				if intent.AttemptCount == 0 || intent.NextAttemptAt == nil {
					return intents, false
				}
			}
			return intents, true
		})
	if _, err := database.Pool.Exec(context.Background(), `
		with aged as (
			update delivery_intents
			set created_at = case when starts_with(last_error, $2) then created_at
			                      else created_at - interval '25 hours' end,
			    first_tried_at = first_tried_at - interval '25 hours',
			    next_attempt_at = now()
			where post_id = any($1::uuid[]) and state = 'pending'
			returning event_id)
		update events set next_attempt_at = now()
		where id in (select event_id from aged) and published_at is null
	`, posts, contracts.NoLiveSession); err != nil {
		t.Fatalf("age the pending delivery intents of %v past the relay's retries: %v", posts, err)
	}
	wakeTheRelay(t, database)
}

func wakeTheRelay(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		select pg_notify('dispatch_delivery_intents', ''), pg_notify('dispatch_events', '')
	`); err != nil {
		t.Fatalf("wake the outbox's intent pass: %v", err)
	}
}

func relayUntilStopped(t *testing.T, deps Deps) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(store.WithSystemWork(context.Background()))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.System, Broker: deps.Events, Listen: deps.System.Pool.Listener,
			Intents: relayOf(deps),
		}).Run(ctx)
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		testwait.Receive(t, "the relay-only outbox beside the test to stop once cancelled", stopped)
	})
	testcleanup.Add(t, stop)
	return stop
}
