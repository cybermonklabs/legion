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
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The rig of dispatch://INFRA-7343's tests of the delivery intents (plan v9, W1): a server whose
// writes commit delivery intents, the listener stand-in of TestTheDeliveriesOfACommentAndAMessage
// ReadAsBefore behind a front that records every call the server makes of it, and the outbox's
// relay of those intents run beside the server as cmd/dispatch runs it.

// intentRig is one server the intent tests drive: the rig TestTheDeliveriesOfACommentAndAMessage
// ReadAsBefore drives its outcome rows on (readAsBeforeRig), whose methods write its posts, with
// the server register built for it and the front its listener is reached through.
type intentRig struct {
	*readAsBeforeRig
	served   *server
	listened *listenerLog
}

// newIntentRig builds a server pointed at listener through a listenerLog, as newReadAsBeforeRig
// builds one - its comments' lookups bounded as that rig bounds them, on fake where it is set -
// with options' other settings, and files the issue of project its posts go on.
func newIntentRig(t *testing.T, project string, listener *readAsBeforeListener, fake *clocktest.Fake, options testServerOptions) *intentRig {
	t.Helper()
	listened := newListenerLog(t, listener.url)
	options.envoyURL = listened.url
	options.mentionLookupBound = func(target string) time.Duration {
		if listener.holds(listenerLookupPath(target)) {
			return mentionLookupTimeout
		}
		return pastAnyRun
	}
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

// listenerLog stands in front of a stand-in listener: the server reaches the stand-in through
// it, and it records every call as the call arrives, before the stand-in answers it. A test reads
// what a request asked of the listener while it ran (mark, since), every send that reached it
// (sendsOf), and holds every call at the front until it lets them through (hold).
type listenerLog struct {
	url string

	mu       sync.Mutex
	requests []listenerRequest
	gate     chan struct{}
}

// listenerRequest is one call the server made of the listener: its method and path, and for a
// send (POST /v1/messages/send) the message it carried, the session or role it named and its
// idempotency key.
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
	// A transport of its own, so no other test server's Close reaches the connections it holds
	// (docs/testing.md, "A request on http.DefaultTransport beside other tests' servers").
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
	t.Cleanup(server.Close)
	l.url = server.URL
	return l
}

// mark is where the log stands now, for since.
func (l *listenerLog) mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.requests)
}

// since is every call that arrived after mark, in arrival order.
func (l *listenerLog) since(mark int) []listenerRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.requests[mark:])
}

// sendsOf is every send that carried message, in arrival order.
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

// awaitSendOf waits until a send carrying message has arrived at the front, held there or not.
func (l *listenerLog) awaitSendOf(t *testing.T, message string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a send of %q to reach the listener", message), func() (int, bool) {
		sends := len(l.sendsOf(message))
		return sends, sends > 0
	})
}

// hold holds every call that arrives at the front from now on, and every one held already, until
// the returned release is called, which the test's cleanup calls too; release may be called more
// than once.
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
	t.Cleanup(release)
	return release
}

// runRelayBeside runs the outbox beside the test as cmd/dispatch runs it beside its API, its
// delivery intents relayed through served's own relay (Background.RelayIntent, the outbox's
// Deps.Intents) and its events published to the recorder it answers, until the test ends. A server
// whose Background has no relay gives the outbox none.
func runRelayBeside(t *testing.T, served *server) *recordingOutboxPublisher {
	t.Helper()
	published := &recordingOutboxPublisher{}
	deps := outbox.Deps{
		Store: served.deps.Store, Publisher: published, Broker: events.NewBroker(),
		Listen:     served.deps.Store.Pool.Listener,
		RoleClaims: claimedRole{}, Sessions: claimedRole{},
	}
	if relay := served.background().RelayIntent; relay != nil {
		deps.Intents = outbox.IntentRelayFunc(relay)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(deps).Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	return published
}

// deliveryIntentColumns are the columns of delivery_intents in model.DeliveryIntent's order, as
// scanDeliveryIntent reads them; an intent with no event reads an empty owner and a seq of 0.
const deliveryIntentColumns = `id::text, post_kind, post_id::text, target, attempt, event_id,
	coalesce(event_owner, ''), coalesce(event_seq, 0), addressee, reason, delivery, connected_only,
	dedupe_id, state, attempt_count, next_attempt_at, claimed_at, last_error, created_at, settled_at`

// readDeliveryIntents is every delivery intent db reads under where (SQL over delivery_intents,
// with args), oldest first.
func readDeliveryIntents(ctx context.Context, db queryer, where string, args ...any) ([]model.DeliveryIntent, error) {
	rows, err := db.Query(ctx, `select `+deliveryIntentColumns+` from delivery_intents where `+where+` order by created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.DeliveryIntent, error) {
		var intent model.DeliveryIntent
		err := row.Scan(&intent.ID, &intent.PostKind, &intent.PostID, &intent.Target, &intent.Attempt, &intent.EventID,
			&intent.EventOwner, &intent.EventSeq, &intent.Addressee, &intent.Reason, &intent.Delivery, &intent.ConnectedOnly,
			&intent.DedupeID, &intent.State, &intent.AttemptCount, &intent.NextAttemptAt, &intent.ClaimedAt, &intent.LastError,
			&intent.CreatedAt, &intent.SettledAt)
		return intent, err
	})
}

// intentsOf is every delivery intent of the posts, as the database holds them committed, oldest
// first. A read that fails fails t, naming what reads delivery_intents.
func intentsOf(t *testing.T, database *store.Store, posts ...string) []model.DeliveryIntent {
	t.Helper()
	intents, err := readDeliveryIntents(context.Background(), database.Pool, `post_id = any($1::uuid[])`, posts)
	if err != nil {
		t.Fatalf("read the delivery intents of %v: %v (delivery_intents is the table of dispatch://INFRA-7343's W2, and the writers commit their intents in it from its W3)", posts, err)
	}
	return intents
}

// awaitIntentsSettled waits until every post has a delivery intent and none of them is pending:
// the relay running beside the test has settled them. It answers them, oldest first.
func awaitIntentsSettled(t *testing.T, database *store.Store, posts ...string) []model.DeliveryIntent {
	t.Helper()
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

// awaitIntentOfMessage waits until a message of body holds a delivery intent, committed, and
// answers the message's id and its intents: the write a request running on a goroutine of its own
// makes has committed.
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

// awaitAttemptSettled waits until attempt of the post (a comment's mention of target, or a
// message where target is empty) is no longer pending, and answers the state it settled in.
func awaitAttemptSettled(t *testing.T, database *store.Store, post, target string, attempt int) string {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("attempt %d of %s %s to settle", attempt, post, target), func() (string, bool) {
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
