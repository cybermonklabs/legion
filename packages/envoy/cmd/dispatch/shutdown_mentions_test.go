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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const deliverySweepInterval = api.MaintenanceSweepInterval

const sweepMargin = deliverySweepInterval + 15*time.Second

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

func (p *dispatchProcess) mention(t *testing.T, key, body string, targets ...string) string {
	t.Helper()
	id, err := p.postMention(key, body, targets...)
	if err != nil {
		t.Fatalf("create the comment: %v", err)
	}
	return id
}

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

type handover struct{ session, key string }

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

func (l *handoverListener) awaitSends(t *testing.T, process *dispatchProcess, n int) {
	t.Helper()
	for range n {
		select {
		case <-l.arrived:
		case <-testwait.Context(t).Done():
			t.Fatalf("the mention's sends never all reached the listener:\n%s", process.Output.String())
		}
	}
}

type receipt struct{ comment, session string }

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

func (l *handoverListener) lastSend() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}

func waitForSent(t *testing.T, database *store.Store, process *dispatchProcess, comments []string, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the %d attempts of %v to be sent (the count sent)", want, comments), func() (withOutput[int], bool) {
		var settled int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from comment_deliveries where comment_id = any($1) and state = 'sent'
		`, comments).Scan(&settled); err != nil {
			t.Fatalf("read the attempts: %v", err)
		}
		return readWith(settled, process.Output), settled == want
	})
}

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

	waitForSent(t, database, next, []string{inFlight, queued}, 4)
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

const (
	rollingOldApplication       = "dispatch-rolling-old"
	rollingSuccessorApplication = "dispatch-rolling-successor"
)

// These background passes can otherwise queue on the same owner-lock statement as the comment.
var rollingQuietLeases = []string{docs.BlockIndexLease, docs.RefsFormsLease, docs.EditNoticesLease}

func holdLeases(t *testing.T, database *store.Store, names ...string) (release func()) {
	t.Helper()
	done := make(chan struct{})
	held := make([]chan struct{}, 0, len(names))
	var once sync.Once
	release = func() {
		once.Do(func() { close(done) })
		for _, finished := range held {
			<-finished
		}
	}
	t.Cleanup(release)
	for _, name := range names {
		leases := storetest.Leases(t, database.Pool)
		var finished chan struct{}
		testwait.Until(t, fmt.Sprintf("the test's pass to take the lease %s (the last try)", name), func() (string, bool) {
			entered, ended := make(chan struct{}), make(chan struct{})
			finished = ended
			go func() {
				defer close(ended)
				duty.Exclusive(context.Background(), nil, leases, name, time.Time{}, 0, func(context.Context) {
					close(entered)
					<-done
				})
			}()
			select {
			case <-entered:
				return "taken", true
			case <-ended:
				return "skipped: a process's pass holds it", false
			}
		})
		held = append(held, finished)
	}
	return release
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // as at the base: it runs its old process and its successor in two reserved Dispatch slots.
func TestARollingUpdatesSuccessorHandsEachMentionTheOldProcessLeftOnce(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	listener := newHandoverListener(t)
	database := storetest.Open(t)
	options := dispatchOptions{SigningKey: "rolling-update-mentions-key", Env: map[string]string{"ENVOY_URL": listener.url}}
	oldOptions, successorOptions := options, options
	oldOptions.Env = namedApplication(options.Env, rollingOldApplication)
	successorOptions.Env = namedApplication(options.Env, rollingSuccessorApplication)
	old := startDispatchProcessWith(t, database.Pool.Config().ConnString(), oldOptions)
	old.waitHealthy(t)
	successor := startDispatchProcessWith(t, database.Pool.Config().ConnString(), successorOptions)
	successor.waitHealthy(t)
	key, artifactID := old.createIssue(t)
	waitForSettlementOwed(t, database, artifactID, false)

	inFlight := old.mention(t, key, "In flight at SIGTERM.", "session:s1")
	listener.awaitSends(t, old, 1)
	queued := old.mention(t, key, "Queued behind it.", "session:s1")
	// Taken before the issue's lock, so a pass that already locked the issue has ended.
	releaseLeases := holdLeases(t, database, rollingQuietLeases...)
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
	// The comment's backend: the old process's, waiting on the issue's lock in the owner-lock
	// statement a comment's write sends first (lockCommentOwner in
	// internal/dispatch/api/comment_create.go). Nothing else of the old process can wait there now.
	// A settlement sends that statement too, but names its transaction
	// docs.SettlementApplicationName while it runs, and the successor's backends carry its own name.
	// The loops that can take the issue's owner lock in that statement with no request of the row's
	// are held off (rollingQuietLeases). The others cannot reach this issue now: the delivery sweep
	// locks the owner of an attempt only once it is owed, undeliverable or superseded, and these are
	// seconds old and claimed; the mention sender only once the listener answers, which it holds;
	// the reference excerpts only for a document that holds a mention, which the issue's spec does
	// not; the issue ask repair and the decision step only for an issue holding asks, which it does
	// not; the task progress pass tries its locks and never waits; the pull request and deploy
	// loops only for an issue with a pull request or a deploy, which it has none of; and the outbox
	// and the GitHub App's loops do not run in a process with no NATS and no App.
	storetest.WaitForSessionBehind(t, database, holder, rollingOldApplication, store.OwnerLockStatement)
	releaseLeases()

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
	case <-testwait.Context(t).Done():
		t.Fatalf("the comment waiting on the lock had no answer once the lock was released:\n%s", old.Output.String())
	}
	listener.letAnswer()
	old.WaitExit(t, "SIGTERM")
	exited := time.Now()

	waitForSent(t, database, successor, []string{inFlight, queued, drained}, 3)
	lastSend := listener.lastSend().Sub(exited)
	t.Logf("the last send reached the listener %v after the old process exited", lastSend)
	if bound := model.DeliveryClaimLapse + deliverySweepInterval + sweepMargin; lastSend > bound {
		t.Errorf("the last send reached the listener %v after the old process exited, want within %v", lastSend, bound)
	}

	want := map[receipt]int{{inFlight, "s1"}: 1, {queued, "s1"}: 1, {drained, "s2"}: 1}
	if got := listener.handedComments(); !maps.Equal(got, want) {
		t.Errorf("comments handed to each recipient = %v, want each of %v once", got, want)
	}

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
