package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const deliverySweepInterval = usecases.MaintenanceSweepInterval

const sweepMargin = deliverySweepInterval + 15*time.Second

func TestSIGTERMLeavesTheMentionSendInFlightAndTheOneBehindItOwed(t *testing.T) {
	t.Parallel()
	var sends atomic.Int32
	arrived := make(chan struct{}, 2)
	answer := make(chan struct{})
	letAnswer := sync.OnceFunc(func() { close(answer) })
	listener := startBusEnvoy(t, envoytest.Live("s1", "planner", "steer"))
	listener.Before(func(ctx context.Context, call envoytest.Call) error {
		if call.Ask != envoytest.AskResolve {
			return nil
		}
		sends.Add(1)
		arrived <- struct{}{}
		select {
		case <-answer:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	defer letAnswer()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: listener.natsURL, Env: listener.env(),
	})
	process.waitHealthy(t)
	key, _ := process.createIssue(t)
	inFlight := process.mention(t, key, "In flight at SIGTERM.", "session:s1")
	testwait.Receive(t, "the mention's send to reach Envoy", arrived)
	queued := process.mention(t, key, "Queued behind it.", "session:s1")

	process.Terminate(t)
	process.awaitLoggedLine(t, logLine("dispatch: shutting down"))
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
		t.Errorf("Envoy was asked about %d sends, want only the one in flight at SIGTERM: a stopping holder starts none", got)
	}
	if t.Failed() {
		t.Logf("Dispatch's output:\n%s", process.Output.String())
	}
}

func TestAMentionRelayObservesItsSendOnceTheStreamAcknowledges(t *testing.T) {
	t.Parallel()
	listener := newHandoverListener(t)
	defer listener.letAnswer()
	database := storetest.Open(t)
	env := listener.untilGiveUp(listener.env())
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = testwait.PastTheRun.String()
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: listener.natsURL, Env: env})
	process.waitHealthy(t)
	key, _ := process.createIssue(t)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 20*time.Second)
	defer cancel()
	scrape := func() string {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, process.url("/metrics"), nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := dispatchTestClient.Do(request)
		if err != nil {
			t.Fatalf("GET /metrics: %v", err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("GET /metrics: status %d, error %v", response.StatusCode, err)
		}
		return string(body)
	}
	kinds := []string{"session", "task_dependency", "role_forward", "role_kept", "other"}
	countSeries := func(kind string) string {
		return outbox.SendTimeMetric + `_count{destination="` + kind + `"}`
	}
	baseline := scrape()
	for _, kind := range kinds {
		if count := metricSample(t, baseline, countSeries(kind)); count != 0 {
			t.Fatalf("before the mention, %s = %g, want absent or zero", countSeries(kind), count)
		}
	}
	started := time.Now()
	comment := process.mention(t, key, "Time this relay.", "session:s1")
	listener.awaitSends(t, process, 1)
	held := scrape()
	for _, kind := range kinds {
		if got, want := metricSample(t, held, countSeries(kind)), metricSample(t, baseline, countSeries(kind)); got != want {
			t.Fatalf("while Envoy holds its answer, %s = %g, want unchanged %g", countSeries(kind), got, want)
		}
	}
	listener.letAnswer()
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the relay's mention attempt to be sent once Envoy answers", func() bool {
		var state string
		if err := database.Pool.QueryRow(ctx, `select state from comment_deliveries where comment_id = $1 and target = 'session:s1' and attempt = 1`, comment).Scan(&state); err != nil {
			t.Fatalf("read the mention attempt: %v", err)
		}
		return state == "sent"
	})
	if got := listener.handedComments(); !maps.Equal(got, map[receipt]int{firstMention(comment, "s1"): 1}) {
		t.Fatalf("the stream took %v, want the mention for s1 once", got)
	}
	var observed string
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the acknowledged relay send to add one session timing", func() bool {
		observed = scrape()
		series := countSeries("session")
		return strings.Contains("\n"+observed, "\n"+series+" ") &&
			metricSample(t, observed, series) > metricSample(t, baseline, series)
	})
	for _, kind := range kinds {
		want := metricSample(t, baseline, countSeries(kind))
		got := metricSample(t, observed, countSeries(kind))
		if kind == "session" {
			want++
			got = metricSample(t, observed, countSeries(kind))
		}
		if got != want {
			t.Errorf("after the send, %s = %g, want %g", countSeries(kind), got, want)
		}
	}
	heldFor := listener.answeredAfter()
	label := `{destination="session"`
	sum := metricSample(t, observed, outbox.SendTimeMetric+"_sum"+label+"}")
	count := metricSample(t, observed, outbox.SendTimeMetric+"_count"+label+"}")
	finite := metricSample(t, observed, outbox.SendTimeMetric+"_bucket"+label+`,le="60"}`)
	all := metricSample(t, observed, outbox.SendTimeMetric+"_bucket"+label+`,le="+Inf"}`)
	if math.IsNaN(sum) || math.IsInf(sum, 0) || sum < heldFor.Seconds() || sum > time.Since(started).Seconds() || finite != count || all != count {
		t.Errorf("the session send summed %g s, with %g within 60 s and %g total; want one finite timing between %s and %s",
			sum, finite, all, heldFor, time.Since(started))
	}
	select {
	case <-process.Exited:
		t.Fatalf("Dispatch exited before its last scrape:\n%s", process.Output.String())
	default:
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

type handoverListener struct {
	*busEnvoy
	letAnswer func()
	arrived   chan struct{}

	mu   sync.Mutex
	last time.Time
	held time.Duration
}

func newHandoverListener(t *testing.T) *handoverListener {
	t.Helper()
	answer := make(chan struct{})
	l := &handoverListener{
		busEnvoy:  startBusEnvoy(t),
		letAnswer: sync.OnceFunc(func() { close(answer) }),
		arrived:   make(chan struct{}, 1024),
	}
	l.Anyone(func(id string) envoytest.Session { return envoytest.Live(id, "agent", "steer") })
	l.Before(func(ctx context.Context, call envoytest.Call) error {
		if call.Ask != envoytest.AskResolve {
			return nil
		}
		at := time.Now()
		l.mu.Lock()
		l.last = at
		l.mu.Unlock()
		l.arrived <- struct{}{}
		select {
		case <-answer:
		case <-ctx.Done():
			return ctx.Err()
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.held == 0 {
			l.held = time.Since(at)
		}
		return nil
	})
	t.Cleanup(l.letAnswer)
	return l
}

func (l *handoverListener) answeredAfter() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held
}

func (l *handoverListener) awaitSends(t *testing.T, process *dispatchProcess, n int) {
	t.Helper()
	for range n {
		select {
		case <-l.arrived:
		case <-testwait.Context(t).Done():
			t.Fatalf("the mention's sends never all reached Envoy:\n%s", process.Output.String())
		}
	}
}

type receipt struct{ key, session string }

func firstMention(comment, session string) receipt {
	return receipt{model.CommentMentionIdempotencyKey(comment, "session:"+session, "steer", 1), session}
}

func (l *handoverListener) handedComments() map[receipt]int {
	got := map[receipt]int{}
	for _, send := range l.Sends() {
		if !send.Duplicate {
			got[receipt{send.Key, send.Session}]++
		}
	}
	return got
}

func (l *handoverListener) sendCounts() map[receipt]int {
	got := map[receipt]int{}
	for _, asked := range l.Questions() {
		got[receipt{asked.key, asked.session}]++
	}
	return got
}

func (l *handoverListener) sendCountsOfExited(t *testing.T) map[receipt]int {
	t.Helper()
	testwait.Until(t, "the NATS server to read all that the exited process wrote and close its connections (the count open)", func() (int, bool) {
		open := 0
		for _, connection := range l.server.Connections(t) {
			if connection.Name == sessionsConnection && connection.Stop == nil {
				open++
			}
		}
		return open, open == 0
	})
	return l.sendCounts()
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
	options := dispatchOptions{SigningKey: "sigkill-mention-sends-key", NATSURL: listener.natsURL, Env: listener.env()}
	killed := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	killed.waitHealthy(t)
	key, _ := killed.createIssue(t)
	inFlight := killed.mention(t, key, "In flight when the process was killed.", "session:s1", "session:s2", "session:s3")
	testwait.Until(t, "each in-flight recipient's first send to reach Envoy", func() (withOutput[map[receipt]int], bool) {
		select {
		case <-killed.Exited:
			t.Fatalf("the first Dispatch exited (%s) before the in-flight sends arrived:\n%s",
				killed.Cmd.ProcessState, killed.Output.String())
		default:
		}
		counts := listener.sendCounts()
		return readWith(counts, killed.Output), counts[firstMention(inFlight, "s1")] > 0 &&
			counts[firstMention(inFlight, "s2")] > 0 && counts[firstMention(inFlight, "s3")] > 0
	})
	queued := killed.mention(t, key, "Queued behind it.", "session:s1")

	if err := killed.Cmd.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL Dispatch: %v", err)
	}
	<-killed.Exited
	killedAt := time.Now()
	atKill := listener.sendCountsOfExited(t)
	listener.letAnswer()
	next := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	next.waitHealthy(t)

	waitForSent(t, database, next, []string{inFlight, queued}, 4)
	lastResend := listener.lastSend().Sub(killedAt)
	t.Logf("the last resend reached Envoy %v after the kill", lastResend)
	if bound := model.DeliveryClaimLapse + deliverySweepInterval + sweepMargin; lastResend > bound {
		t.Errorf("the last resend reached Envoy %v after the kill, want within %v", lastResend, bound)
	}

	want := map[receipt]int{
		firstMention(inFlight, "s1"): 1, firstMention(inFlight, "s2"): 1, firstMention(inFlight, "s3"): 1, firstMention(queued, "s1"): 1,
	}
	if got := listener.handedComments(); !maps.Equal(got, want) {
		t.Errorf("comments handed to each recipient = %v, want each of %v once", got, want)
	}
	for send, count := range listener.sendCounts() {
		if _, wanted := want[send]; !wanted {
			t.Errorf("Envoy was asked about %d sends of %v, want sends of %v alone", count, send, want)
		} else if send != firstMention(queued, "s1") && count-atKill[send] != 1 {
			t.Errorf("the next process made %d sends of %v, want the one resend under its key (Envoy was asked %d times by the kill)",
				count-atKill[send], send, atKill[send])
		}
	}
}

const (
	rollingOldApplication       = "dispatch-rolling-old"
	rollingSuccessorApplication = "dispatch-rolling-successor"
)

var rollingQuietLeases = []string{docs.BlockIndexLease, docs.ObjectNodesLease, docs.RefsFormsLease, docs.EditNoticesLease}

func holdLeases(t *testing.T, database *store.Store, names ...string) (release func()) {
	t.Helper()
	done := make(chan struct{})
	held := make([]chan struct{}, 0, len(names))
	release = sync.OnceFunc(func() { close(done) })
	t.Cleanup(func() {
		release()
		for _, finished := range held {
			testwait.ReceiveInCleanup(t, "the test's lease pass to end", finished)
		}
	})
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
	options := dispatchOptions{SigningKey: "rolling-update-mentions-key", NATSURL: listener.natsURL, Env: listener.env()}
	oldOptions, successorOptions := options, options
	oldOptions.Env = namedApplication(options.Env, rollingOldApplication)
	successorOptions.Env = namedApplication(options.Env, rollingSuccessorApplication)
	old := startDispatchProcessWith(t, database.Pool.Config().ConnString(), oldOptions)
	old.waitHealthy(t)
	successor := startDispatchProcessWith(t, database.Pool.Config().ConnString(), successorOptions)
	successor.waitHealthy(t)
	key, artifactID := old.createIssue(t)
	waitForSettlementOwed(t, database, artifactID, false)

	releaseLeases := holdLeases(t, database, rollingQuietLeases...)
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
	storetest.WaitForSessionBehind(t, database, holder, rollingOldApplication, store.OwnerLockStatement)
	releaseLeases()

	old.Terminate(t)
	old.awaitLoggedLine(t, logLine("dispatch: shutting down"))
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
	t.Logf("the last send reached Envoy %v after the old process exited", lastSend)
	if bound := model.DeliveryClaimLapse + deliverySweepInterval + sweepMargin; lastSend > bound {
		t.Errorf("the last send reached Envoy %v after the old process exited, want within %v", lastSend, bound)
	}

	want := map[receipt]int{firstMention(inFlight, "s1"): 1, firstMention(queued, "s1"): 1, firstMention(drained, "s2"): 1}
	if got := listener.handedComments(); !maps.Equal(got, want) {
		t.Errorf("comments handed to each recipient = %v, want each of %v once", got, want)
	}

	sends := listener.sendCounts()
	t.Logf("the sends that Envoy was asked about: %v", sends)
	for send, count := range sends {
		bound := 1
		if send == firstMention(inFlight, "s1") {
			bound = 2
		}
		if _, wanted := want[send]; !wanted || count > bound {
			t.Errorf("Envoy was asked about %d sends of %v, want at most %d of each of %v", count, send, bound, want)
		}
	}
}
