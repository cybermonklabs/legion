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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	// No lookup runs in a request any more: the relay resolves each mention when it sends it.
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
// send (POST /v1/messages/send) the message it carried, the session or role it named, its
// idempotency key, its urgency, whether it asked for a running session, and its frame.
type listenerRequest struct {
	method, path         string
	message, session     string
	role, idempotencyKey string
	urgency              string
	connectedOnly        bool
	payload              string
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
			request.connectedOnly = send.ConnectedOnly
			if send.Urgency != nil {
				request.urgency = *send.Urgency
			}
			if send.Payload != nil {
				request.payload = *send.Payload
			}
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
	testcleanup.Add(t, release)
	return release
}

// relayOf is the relay an outbox a test starts itself hands each delivery intent to: the API
// server's own, built on deps as cmd/dispatch wires Background.RelayIntent into Deps.Intents. An
// outbox given none answers every intent of an event it publishes "delivery intent relay is not
// configured", backs that event off and tries it again, so the attempt behind the intent never
// settles (dispatch://INFRA-7343).
func relayOf(deps Deps) model.RelayFunc {
	return directServer(deps).background().RelayIntent
}

// strandIntentsOf puts every delivery intent of the posts whose attempt reads pending back as
// the sender that died between its send and its settle left it: pending, due now, with no
// back-off and no error, and wakes the outbox, which has no notice of a row a test wrote. An
// attempt and its intent are written together (Decision 1), so a test that moves an attempt row
// back to pending moves its intent with it; a pending attempt whose intent reads settled is a
// state no writer of this build leaves, and nothing would send it (dispatch://INFRA-7343).
func strandIntentsOf(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	strandPendingIntents(t, database, "null", posts)
	wakeTheRelay(t, database)
}

// strandIntentsForARetry is strandIntentsOf for a test whose next request is a Retry of that very
// attempt: the intents go back to pending with their next try an hour out and nothing is woken,
// so no pass of the relay takes one of them meanwhile. The Retry clears that next try as it moves
// the intent's claim (insertDeliveryIntentTx), and wakeTheRelay after the request is what sets
// the pass going. A test that stranded them due would race its own Retry: the relay could settle
// the attempt first, and the Retry would then open a second one.
func strandIntentsForARetry(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	strandPendingIntents(t, database, "now() + interval '1 hour'", posts)
}

// strandPendingIntents is the write both make: nextAttemptAt is the SQL for the intent's next try.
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

// runRelayBeside runs the outbox beside the test as cmd/dispatch runs it beside its API, its
// delivery intents relayed through served's own relay (Background.RelayIntent, the outbox's
// Deps.Intents) and its events published to the recorder it answers, until the test ends.
func runRelayBeside(t *testing.T, served *server) *recordingOutboxPublisher {
	t.Helper()
	published := &recordingOutboxPublisher{}
	runRelayBesideThrough(t, served, published)
	return published
}

// runRelayBesideThrough is runRelayBeside publishing through publisher: the one outbox of the
// test's database, so a test that reads what the outbox published reads this publisher rather
// than starting a second outbox, which would stand by while this one holds the publisher hold
// (testServerOptions.outboxPublisher). A server whose Background has no relay gives the outbox
// none.
func runRelayBesideThrough(t *testing.T, served *server, publisher outbox.Publisher) {
	t.Helper()
	runRelayBesideUntil(served, publisher, func(f func()) { testcleanup.Add(t, f) })
}

// runRelayBesideUntil is runRelayBesideThrough stopping the outbox at the step it hands atEnd: a
// stoppable server's stop (newStoppableTestServer) stops the relay beside it, as a process's end
// stops its own outbox.
func runRelayBesideUntil(served *server, publisher outbox.Publisher, atEnd func(func())) {
	runOutboxUntil(relayBesideDeps(served, publisher), atEnd)
}

// relayBesideDeps is the outbox runRelayBeside runs beside served, publishing through publisher.
func relayBesideDeps(served *server, publisher outbox.Publisher) outbox.Deps {
	return outbox.Deps{
		Store: served.deps.Store, Publisher: publisher,
		// The server's own broker, as cmd/dispatch gives the outbox the broker its API writes
		// through: every event the server commits wakes this outbox in the process, so what it
		// relays never waits on a LISTEN notice crossing the database.
		Broker:     served.deps.Events,
		Listen:     served.deps.Store.Pool.Listener,
		RoleClaims: claimedRole{}, Sessions: claimedRole{},
		Intents: served.background().RelayIntent,
	}
}

// runOutboxUntil runs the outbox of deps until the step it hands atEnd.
func runOutboxUntil(deps outbox.Deps, atEnd func(func())) {
	ctx, cancel := context.WithCancel(context.Background())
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

// relaySeededIntents settles every pending delivery intent of the posts through served's own
// relay, one at a time on the test's goroutine and with no outbox at all: its fence is the one
// a process that holds the publisher hold passes, which answers nothing. A test that seeds a
// delivery and then measures something else - the transactions one request runs, the statements
// one connection sends - needs the attempt settled, not a relay running beside its measurement
// (dispatch://INFRA-7343).
//
// It relays each pending intent until none is left, at most tries passes, so an intent the relay
// keeps backing off fails the test by name rather than looping.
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

// deliveryIntentColumns are the columns of delivery_intents in model.DeliveryIntent's order, as
// readDeliveryIntents reads them, first_tried_at among them: these intents are handed to the
// real relay, which counts the listener take-over window from that column, so a reader that
// left it out read every intent as never tried. An intent with no event reads an empty owner
// and a seq of 0.
const deliveryIntentColumns = `id::text, post_kind, post_id::text, target, attempt, event_id,
	coalesce(event_owner, ''), coalesce(event_seq, 0), addressee, reason, delivery, connected_only,
	dedupe_id, state, attempt_count, next_attempt_at, claimed_at, first_tried_at, last_error,
	created_at, settled_at`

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
			&intent.DedupeID, &intent.State, &intent.AttemptCount, &intent.NextAttemptAt, &intent.ClaimedAt,
			&intent.FirstTriedAt, &intent.LastError, &intent.CreatedAt, &intent.SettledAt)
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

// intentShapes names each delivery intent of the posts as "<post kind> attempt <n> <state>", with
// its last error where it has one: what a wait prints when it gives up on a relay that has not
// sent what a test expected.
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

// awaitIntentsSettled waits until every post has a delivery intent and none of them is pending:
// the relay beside the test has settled them, started beside the server first where none runs
// (relayBesideOnce). It answers them, oldest first.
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

// awaitIntentOfMessage waits until a message of body - the comment a message route wrote, or the
// comment the mirror carried a base message into - holds a delivery intent, committed, and answers
// the post's id and its intents: the write a request running on a goroutine of its own makes has
// committed.
func awaitIntentOfMessage(t *testing.T, database *store.Store, body string) (string, []model.DeliveryIntent) {
	t.Helper()
	intents := testwait.Until(t, fmt.Sprintf("the message %q to commit its delivery intent", body), func() ([]model.DeliveryIntent, bool) {
		intents, err := readDeliveryIntents(context.Background(), database.Pool,
			`post_id in (select id from comments where body = $1)`, body)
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
	return awaitAttemptSettledStepping(t, database, post, target, attempt, nil)
}

// awaitAttemptSettledOn is awaitAttemptSettled for a server on a fake clock whose stand-in
// listener holds calls it never answers: each pass of the wait first moves that clock through
// the waits the relay's send is in - each held call's window, and the take-over's backoff
// between two tries - so the attempt settles without any of it costing wall clock, as
// settledCommentDeliveriesOn does for a comment's attempts.
func awaitAttemptSettledOn(
	t *testing.T, database *store.Store, post, target string, attempt int, fake *clocktest.Fake, calls *listenerCalls,
) string {
	t.Helper()
	return awaitAttemptSettledStepping(t, database, post, target, attempt, func() { stepListenerWaits(fake, calls) })
}

// awaitAttemptSettledStepping is the wait both of those make: step, when it is set, runs on each
// pass before the attempt is read. The relay settles the attempt, so the wait starts it beside the
// server first where none runs (relayBesideOnce).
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
				select state from comment_deliveries where comment_id = $1 and attempt = $2
			`, post, attempt).Scan(&state)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read attempt %d of %s %s: %v", attempt, post, target, err)
		}
		return state, state != "" && state != "pending"
	})
}

// relayOutOfItsRetries makes a backed-off intent due and wakes the outbox. For "no live session",
// it ages the first try past the listener take-over window but leaves the intent young enough
// for another try. That try can queue the message if the session is still missing. For transport
// failures it expires the intent, which records the last failure without trying again.
//
// It waits first until the relay has tried each of those intents and backed off, since the
// take-over's bound is counted from that first try, and ages nothing for a post whose intents
// have all settled.
func relayOutOfItsRetries(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	relayOutOfItsRetriesStepping(t, database, nil, posts...)
}

// relayOutOfItsRetriesOn is relayOutOfItsRetries for a server on a fake clock whose stand-in
// listener holds the calls the relay's sends make: each pass of its wait for the first try moves
// that clock through the window of each held call (awaitAttemptSettledOn does the same for the
// wait that follows). calls must be on fake (listenerCalls.on).
func relayOutOfItsRetriesOn(
	t *testing.T, database *store.Store, fake *clocktest.Fake, calls *listenerCalls, posts ...string,
) {
	t.Helper()
	relayOutOfItsRetriesStepping(t, database, func() { stepListenerWaits(fake, calls) }, posts...)
}

// relayOutOfItsRetriesStepping is the pass both of those make: step, when it is set, runs on each
// pass of the wait for the relay's first try. The relay is what tries, so the pass starts it
// beside the server first where none runs (relayBesideOnce).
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

// wakeTheRelay wakes the outbox's loops as an insert of a delivery intent and of an event wake
// them (W2's trigger, the events trigger): a test that writes those rows itself, or that makes
// one due by moving its back-off, sends no notice of its own, and the pass of a deployment that
// nothing else writes to would wait on its own timer.
func wakeTheRelay(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		select pg_notify('dispatch_delivery_intents', ''), pg_notify('dispatch_events', '')
	`); err != nil {
		t.Fatalf("wake the outbox's intent pass: %v", err)
	}
}

// relayUntilStopped runs the relay-only outbox beside a test's server - outbox.Deps.Publisher
// nil, which is the hold and the intent pass alone, no event publish (plan v9, W4) - so the
// writes of a test whose server has no relay beside it (no testServerOptions.relay) are sent as
// this build sends them (dispatch://INFRA-7343). It answers the stop, which the test calls
// before it runs an outbox of its own, since this one holds the publisher hold while it runs;
// the test's cleanup calls it too, and a second call does nothing.
func relayUntilStopped(t *testing.T, deps Deps) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Broker: deps.Events, Listen: deps.Store.Pool.Listener,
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
