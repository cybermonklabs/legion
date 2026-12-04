package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deliverySweepInterval is how often the maintenance loop runs the delivery sweep
// (api.MaintenanceSweepInterval), in whichever process holds its lease for that interval.
const deliverySweepInterval = api.MaintenanceSweepInterval

// sweepMargin is how long past the bound a test states the last send may land: one pass the
// leased loop may skip, because another process held the lease for that interval, plus the boot
// of the process that sends it, its sends and the poll that sees them settled.
const sweepMargin = deliverySweepInterval + 15*time.Second

// A deploy can stop Dispatch with a mention's send in flight - its session's listener still
// answering - and a second comment's send to that same session waiting behind it in the relay's
// lane for that session. Neither comment sends anything behind its request: each commits its
// attempt and its delivery intent, and the outbox's relay is what sends them
// (dispatch://INFRA-7343). A stopping holder gives the publisher hold up and makes no further
// send, so SIGTERM starts no waiting send, and the one in flight may be cut off before the
// listener's answer is recorded. What the stop must not do is lose one: each attempt is left
// settled, or pending with its intent pending under the claim its write wrote, which the next
// holder relays under the same dedupe id - one copy at the recipient's host, however often it
// is sent.
func TestSIGTERMLeavesTheMentionSendInFlightAndTheOneBehindItOwed(t *testing.T) {
	t.Parallel()
	var sends atomic.Int32
	arrived := make(chan struct{}, 2)
	answer := make(chan struct{})
	letAnswer := sync.OnceFunc(func() { close(answer) })
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sends.Add(1)
			arrived <- struct{}{}
			select {
			case <-answer:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	defer letAnswer()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{"ENVOY_URL": listener.URL},
	})
	process.waitHealthy(t)
	key, _ := process.createIssue(t)
	inFlight := process.mention(t, key, "In flight at SIGTERM.", "session:s1")
	testwait.Receive(t, "the mention's send to reach the listener", arrived)
	queued := process.mention(t, key, "Queued behind it.", "session:s1")

	process.Terminate(t)
	process.WaitForOutput(t, `msg="dispatch: shutting down"`)
	letAnswer()
	process.WaitExit(t, "SIGTERM")

	// Read once the process is gone: what it wrote before it exited is all there is.
	attempt := func(commentID string) (state, intent string) {
		t.Helper()
		if err := database.Pool.QueryRow(context.Background(), `
			select d.state,
			       coalesce((select i.state from delivery_intents i
			                 where i.post_kind = 'comment' and i.post_id = d.comment_id
			                   and i.target = d.target and i.attempt = d.attempt), 'none')
			from comment_deliveries d where d.comment_id = $1 and d.attempt = 1
		`, commentID).Scan(&state, &intent); err != nil {
			t.Fatalf("read the attempt of %s: %v", commentID, err)
		}
		return state, intent
	}
	for _, comment := range []struct{ what, id string }{
		{"the send in flight at SIGTERM", inFlight},
		{"the send waiting behind it", queued},
	} {
		state, intent := attempt(comment.id)
		t.Logf("%s left its attempt %s with its intent %s", comment.what, state, intent)
		switch {
		case state == "sent" || state == "queued":
		case state == "pending" && intent == "pending":
		default:
			t.Errorf("%s left its attempt %s with its intent %s, want it settled or pending with a pending "+
				"intent the next holder's relay takes", comment.what, state, intent)
		}
	}
	if got := sends.Load(); got != 1 {
		t.Errorf("the listener took %d sends, want only the one in flight at SIGTERM: a stopping holder starts none", got)
	}
	if t.Failed() {
		t.Logf("Dispatch's output:\n%s", process.Output.String())
	}
}

// mention posts a comment on the issue key mentioning each of targets and returns its id.
func (p *dispatchProcess) mention(t *testing.T, key, body string, targets ...string) string {
	t.Helper()
	id, err := p.postMention(key, body, targets...)
	if err != nil {
		t.Fatalf("create the comment: %v", err)
	}
	return id
}

// postMention posts a comment on the issue key mentioning each of targets and returns its id. It
// reports failures rather than ending the test, so a goroutine can call it.
func (p *dispatchProcess) postMention(key, body string, targets ...string) (string, error) {
	mentions := make([]map[string]string, 0, len(targets))
	for _, target := range targets {
		mentions = append(mentions, map[string]string{"target": target})
	}
	input, err := json.Marshal(map[string]any{"body": body, "mentions": mentions})
	if err != nil {
		return "", fmt.Errorf("encode the comment: %w", err)
	}
	answer, err := p.trySend(http.MethodPost, "/api/v1/issues/"+key+"/comments", string(input), asUser(dispatchTestLogin))
	if err != nil {
		return "", err
	}
	created := answer.body
	if answer.status != http.StatusCreated {
		return "", fmt.Errorf("status %d, want %d: %s", answer.status, http.StatusCreated, created)
	}
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created, &comment); err != nil || comment.ID == "" {
		return "", fmt.Errorf("decode the comment: %v: %s", err, created)
	}
	return comment.ID, nil
}

// handover is one send a handoverListener took: the session it was for and its idempotency key.
type handover struct{ session, key string }

// handoverListener is a stand-in Envoy listener for the mention tests that run Dispatch: every
// session it is asked about is live and takes a steer. It takes a send as handed to its recipient
// when it arrives, before it answers, as the real one publishes before it answers; so a resend
// repeats an idempotency key it has seen, and it answers that repeat as a duplicate without
// handing it over again, as the real listener's stream and its hosts drop a repeated Dispatch key.
// No send is answered until the test calls letAnswer. It notes when the last send arrived, by the
// test's clock, so a test that pauses (t.Parallel) still reads when the sends it waits for came.
type handoverListener struct {
	url       string
	letAnswer func()
	arrived   chan struct{}

	mu            sync.Mutex
	sends, handed map[handover]int
	last          time.Time
}

func newHandoverListener(t *testing.T) *handoverListener {
	t.Helper()
	answer := make(chan struct{})
	l := &handoverListener{
		letAnswer: sync.OnceFunc(func() { close(answer) }),
		arrived:   make(chan struct{}, 64),
		sends:     map[handover]int{},
		handed:    map[handover]int{},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch session, lookup := strings.CutPrefix(r.URL.Path, "/v1/registry/"); {
		case r.Method == http.MethodGet && lookup:
			_, _ = fmt.Fprintf(w, `{"session_id":%q,"title":"agent","capabilities":["steer"]}`, session)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession  string `json:"target_session"`
				IdempotencyKey string `json:"idempotency_key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode a mention send: %v", err)
			}
			send := handover{request.TargetSession, request.IdempotencyKey}
			l.mu.Lock()
			l.sends[send]++
			l.last = time.Now()
			duplicate := l.handed[send] > 0
			if !duplicate {
				l.handed[send]++
			}
			l.mu.Unlock()
			l.arrived <- struct{}{}
			select {
			case <-answer:
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprintf(w, `{"event_id":"mention-envelope","recipient":%q,"duplicate":%t}`, request.TargetSession, duplicate)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(l.letAnswer)
	l.url = server.URL
	return l
}

// awaitSends waits up to 10 s for n sends to arrive, and fails the test with process's output when
// they do not.
func (l *handoverListener) awaitSends(t *testing.T, process *dispatchProcess, n int) {
	t.Helper()
	for range n {
		select {
		case <-l.arrived:
		case <-time.After(10 * time.Second):
			t.Fatalf("the mention's sends never all reached the listener:\n%s", process.Output.String())
		}
	}
}

// receipt is one comment handed to one session.
type receipt struct{ comment, session string }

// handedComments counts the times each session was handed each comment, by the comment id that
// leads each idempotency key.
func (l *handoverListener) handedComments() map[receipt]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	got := map[receipt]int{}
	for send, count := range l.handed {
		comment, _, _ := strings.Cut(send.key, ":")
		got[receipt{comment, send.session}] += count
	}
	return got
}

// sendCounts counts the sends the listener took of each comment to each session, repeats included.
func (l *handoverListener) sendCounts() map[receipt]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	got := map[receipt]int{}
	for send, count := range l.sends {
		comment, _, _ := strings.Cut(send.key, ":")
		got[receipt{comment, send.session}] += count
	}
	return got
}

// lastSend is when the last send reached the listener.
func (l *handoverListener) lastSend() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}

// waitForSent waits until all want attempts of comments are sent, polling the database, and fails
// the test with process's output once deadline passes first.
func waitForSent(
	t *testing.T, database *store.Store, process *dispatchProcess, comments []string, want int, deadline time.Time,
) {
	t.Helper()
	for {
		var settled int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from comment_deliveries where comment_id = any($1) and state = 'sent'
		`, comments).Scan(&settled); err != nil {
			t.Fatalf("read the attempts: %v", err)
		}
		if settled == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of the %d attempts were sent by the deadline:\n%s", settled, want, process.Output.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// backDatePendingAttempts moves every pending attempt's claim and creation two minutes back, past
// both ages the delivery sweep judges an attempt owed by (api/delivery_sweep.go,
// owedMessageAttempt): the one-minute claim lease, and the minute a row must have been open for,
// so a row does not wait real minutes for its attempts to be owed.
func backDatePendingAttempts(t *testing.T, database *store.Store) {
	t.Helper()
	for _, table := range []string{"message_deliveries", "comment_deliveries"} {
		if _, err := database.Pool.Exec(context.Background(), `
			update `+table+`
			set claimed_at = claimed_at - interval '2 minutes', created_at = created_at - interval '2 minutes'
			where state = 'pending'
		`); err != nil {
			t.Fatalf("back-date the pending attempts of %s: %v", table, err)
		}
	}
}

// A process killed with mention sends in flight - SIGKILL, an out-of-memory kill, a lost node -
// leaves their attempts pending, each with its delivery intent pending under the claim its write
// wrote, and the comment behind them the same (dispatch://INFRA-7343). A kill releases no
// publisher hold, so the next process on the database waits for the killed one's hold to lapse,
// which it reports within six seconds of that process's last renewal (publisherHoldOptions in
// internal/dispatch/outbox), and its relay then takes every pending intent: an attempt carrying
// the claim its own intent carries is the relay's to take back (intentClaimHeldHere in
// internal/dispatch/api), so nothing here waits a claim lease out or needs a delivery sweep.
// Each comment reaches its recipients within a claim lease and a sweep interval of the kill, the
// outer bound this test holds the deployment to. Each resend repeats an idempotency key the
// listener has seen, so it is answered as a duplicate and not handed over again: every recipient
// is handed each comment exactly once. Both processes take one DISPATCH_SIGNING_KEY, as every
// process of a deployment does: the killed process's registry row is still live when the next
// starts, and a key the next minted in its own data dir would hold its start up to a live window,
// until that row lapsed (processes.Register).
//
// The test runs in parallel from its start and holds one process slot: the killed process has
// exited before the next one starts, and the next waits out the hold's six seconds rather than a
// claim lease, so there is no product minute to pause for
// (dispatchSlots.parallelHoldingItsProcesses).
func TestSIGKILLWithMentionSendsInFlightHandsEachRecipientTheCommentOnce(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	listener := newHandoverListener(t)
	database := storetest.Open(t)
	options := dispatchOptions{SigningKey: "sigkill-mention-sends-key", Env: map[string]string{"ENVOY_URL": listener.url}}
	killed := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	killed.waitHealthy(t)
	key, _ := killed.createIssue(t)
	inFlight := killed.mention(t, key, "In flight when the process was killed.", "session:s1", "session:s2", "session:s3")
	testwait.Until(t, "the three in-flight sends to reach the listener", func() (withOutput[int], bool) {
		select {
		case <-killed.Exited:
			t.Fatalf("the first Dispatch exited (%s) before the in-flight sends arrived:\n%s",
				killed.Cmd.ProcessState, killed.Output.String())
		default:
		}
		arrived := len(listener.arrived)
		return readWith(arrived, killed.Output), arrived >= 3
	})
	queued := killed.mention(t, key, "Queued behind it.", "session:s1")

	if err := killed.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL Dispatch: %v", err)
	}
	<-killed.Exited
	killedAt := time.Now()
	listener.letAnswer()
	next := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	next.waitHealthy(t)

	waitForSent(t, database, next, []string{inFlight, queued}, 4,
		killedAt.Add(model.DeliveryClaimLapse+deliverySweepInterval+sweepMargin))
	lastResend := listener.lastSend().Sub(killedAt)
	t.Logf("the last resend reached the listener %v after the kill", lastResend)
	if bound := model.DeliveryClaimLapse + deliverySweepInterval + sweepMargin; lastResend > bound {
		t.Errorf("the last resend reached the listener %v after the kill, want within %v", lastResend, bound)
	}

	want := map[receipt]int{
		{inFlight, "s1"}: 1, {inFlight, "s2"}: 1, {inFlight, "s3"}: 1, {queued, "s1"}: 1,
	}
	if got := listener.handedComments(); !maps.Equal(got, want) {
		t.Errorf("comments handed to each recipient = %v, want each of %v once", got, want)
	}
	for send, count := range listener.sendCounts() {
		if send.comment == inFlight && count != 2 {
			t.Errorf("the listener took %d sends of %v, want the killed process's and the one resend under its key", count, send)
		}
	}
}

// A rolling update (gcp:Dispatch with more than one replica rolls with maxSurge 1 and
// maxUnavailable 0) starts the successor and waits for it to be ready before it stops the old
// process. The old process gets SIGTERM with a mention's send in flight - its session's listener
// still answering - a second comment's send to that session waiting behind it in the relay's
// lane for that session, and a third comment waiting on another writer's lock on the issue. Each
// comment commits its attempt and its delivery intent and sends nothing behind its request, and
// the outbox's relay is what sends them (dispatch://INFRA-7343). A stopping holder gives the
// publisher hold up and makes no further send, so the old process starts no waiting send and
// relays nothing of the third comment, which commits during the HTTP drain: their intents are
// left pending for the next holder. The successor takes the hold the old process released and
// relays them, within a claim lease and one sweep interval of that exit, and every recipient is
// handed each comment exactly once - a send the stop cut off is made again under the same
// idempotency key, which the listener answers as a duplicate and hands over no second time. Both
// processes take one DISPATCH_SIGNING_KEY, as every process of a deployment does: a live server
// process refuses a successor whose signing keys it does not hold (processes.Register).
//
// The old process and its successor run at once, so the test reserves both slots before its first
// start. It pauses at t.Parallel once the old process has exited (dispatchSlots.parallelHoldingItsProcesses), so
// a pass the successor's outbox needs runs while the serial tests run; the bound is read off
// when the listener took the last send, which a pause does not move.
func TestARollingUpdatesSuccessorHandsEachMentionTheOldProcessLeftOnce(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	listener := newHandoverListener(t)
	database := storetest.Open(t)
	options := dispatchOptions{SigningKey: "rolling-update-mentions-key", Env: map[string]string{"ENVOY_URL": listener.url}}
	old := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	old.waitHealthy(t)
	successor := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	successor.waitHealthy(t)
	key, artifactID := old.createIssue(t)
	// The issue's spec settles on its own timer, which would queue behind the lock too.
	waitForSettlementOwed(t, database, artifactID, false)

	inFlight := old.mention(t, key, "In flight at SIGTERM.", "session:s1")
	listener.awaitSends(t, old, 1)
	queued := old.mention(t, key, "Queued behind it.", "session:s1")
	holder := lockIssue(t, database, key)
	type posted struct {
		id  string
		err error
	}
	answered := make(chan posted, 1)
	go func() {
		id, err := old.postMention(key, "Accepted during the HTTP drain.", "session:s2")
		answered <- posted{id, err}
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the old process's output:\n%s", old.Output.String())
		}
	})
	storetest.WaitForLockWaiters(t, holder, 1)

	old.Terminate(t)
	old.WaitForOutput(t, `msg="dispatch: shutting down"`)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue lock: %v", err)
	}
	var drained string
	select {
	case got := <-answered:
		if got.err != nil {
			t.Fatalf("the comment accepted during the HTTP drain: %v:\n%s", got.err, old.Output.String())
		}
		drained = got.id
	case <-time.After(10 * time.Second):
		t.Fatalf("the comment waiting on the lock had no answer 10s after the lock was released:\n%s", old.Output.String())
	}
	listener.letAnswer()
	old.WaitExit(t, "SIGTERM")
	exited := time.Now()
	dispatchSlots.parallelHoldingItsProcesses(t)

	waitForSent(t, database, successor, []string{inFlight, queued, drained}, 3,
		exited.Add(model.DeliveryClaimLapse+deliverySweepInterval+sweepMargin))
	lastSend := listener.lastSend().Sub(exited)
	t.Logf("the last send reached the listener %v after the old process exited", lastSend)
	if bound := model.DeliveryClaimLapse + deliverySweepInterval + sweepMargin; lastSend > bound {
		t.Errorf("the last send reached the listener %v after the old process exited, want within %v", lastSend, bound)
	}

	want := map[receipt]int{{inFlight, "s1"}: 1, {queued, "s1"}: 1, {drained, "s2"}: 1}
	if got := listener.handedComments(); !maps.Equal(got, want) {
		t.Errorf("comments handed to each recipient = %v, want each of %v once", got, want)
	}

	// The send SIGTERM cut off is made again by the successor, under the key the old process
	// used, which the listener answers as a duplicate and hands over no second time.
	sends := listener.sendCounts()
	t.Logf("the sends the listener took: %v", sends)
	for send, count := range sends {
		bound := 1
		if send.comment == inFlight {
			bound = 2
		}
		if _, wanted := want[send]; !wanted || count > bound {
			t.Errorf("the listener took %d sends of %v, want at most %d of each of %v", count, send, bound, want)
		}
	}
}
