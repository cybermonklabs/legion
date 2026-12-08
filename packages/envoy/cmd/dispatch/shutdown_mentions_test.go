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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A deploy can find a mention's send in flight - its session's listener still answering - and a
// second comment's send to that same session queued behind it. SIGTERM starts no queued send, so
// the second attempt is left pending with no claim, for the delivery sweep; and
// Dispatch waits for the send in flight to settle before it closes its pool, so the outcome the
// listener answered is recorded rather than lost with the process.
func TestSIGTERMSettlesTheMentionSendInFlightAndLeavesTheQueuedOnePending(t *testing.T) {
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
	select {
	case <-process.Exited:
		t.Fatalf("Dispatch exited with a mention send still in flight:\n%s", process.Output.String())
	default:
	}
	letAnswer()
	process.WaitExit(t, "SIGTERM")

	attempt := func(commentID string) (state string, claimed bool) {
		t.Helper()
		if err := database.Pool.QueryRow(context.Background(), `
			select state, claimed_at is not null from comment_deliveries where comment_id = $1 and attempt = 1
		`, commentID).Scan(&state, &claimed); err != nil {
			t.Fatalf("read the attempt of %s: %v", commentID, err)
		}
		return state, claimed
	}
	if state, _ := attempt(inFlight); state != "sent" {
		t.Errorf("the send in flight at SIGTERM left its attempt %s, want it settled sent before exit", state)
	}
	if state, claimed := attempt(queued); state != "pending" || claimed {
		t.Errorf("the queued send left its attempt %s (claimed %v), want it pending with no claim", state, claimed)
	}
	if got := sends.Load(); got != 1 {
		t.Errorf("the listener took %d sends, want only the one in flight at SIGTERM", got)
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
// test's clock: both mention rows read their bound off lastSend(), when the listener took the last
// send, not when their wait's poll of the database saw the attempts settled.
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

// awaitSends waits for n sends to arrive through the shared wait, and names the process's
// output when the sends never arrive.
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

// sentAttempts counts the delivery attempts of comments that are sent, read from the database on
// ctx: what the SIGKILL and rolling update rows' waits read.
func sentAttempts(ctx context.Context, database *store.Store, comments []string) (int, error) {
	var sent int
	err := database.Pool.QueryRow(ctx, `
		select count(*) from comment_deliveries where comment_id = any($1) and state = 'sent'
	`, comments).Scan(&sent)
	return sent, err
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

// sigkillMentionSweepInterval is the maintenance loop's period (DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL)
// in both processes of the SIGKILL row below, the value the multiprocess rows run at
// (quickMaintenanceSweep, which only the multiprocess build declares), in place of the minute a
// deployment runs it at.
const sigkillMentionSweepInterval = 2 * time.Second

// sigkillMentionSweepMargin is how long past one sigkillMentionSweepInterval the SIGKILL row lets
// its last resend land: one more tick, which next's loop spends when its own pass of that period
// read what was owed before the claims were backdated (one pass per period, duty.Exclusive), and
// 15 s for the pass's sends, each bounded by the listener client's five-second window. It bounds
// when the listener took the last resend.
const sigkillMentionSweepMargin = sigkillMentionSweepInterval + 15*time.Second

// A process killed by SIGKILL, an out-of-memory kill, or a lost node leaves its in-flight and
// queued mention attempts pending under its claim. The test runs in parallel from the start, with
// a two-second sweep in both processes. It first backdates only creation times. A completed sweep
// of the next process must send nothing while the claim still holds. The test then backdates the
// claim instead of waiting a minute for it to lapse. The last resend must arrive within 19 seconds
// of that backdating. Each resend uses the original idempotency key, so the listener drops the
// duplicate and hands each recipient each comment exactly once.
//
// Both processes use the same DISPATCH_SIGNING_KEY, as they do in a deployment. The killed
// process's registry row is still live when the next process starts. If the next process minted
// its own key in its data directory, it would have to wait for that row to lapse (processes.Register).
func TestSIGKILLWithMentionSendsInFlightHandsEachRecipientTheCommentOnceTheClaimLapses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	listener := newHandoverListener(t)
	database := storetest.Open(t)
	options := dispatchOptions{
		SigningKey: "sigkill-mention-sends-key",
		Env: map[string]string{
			"ENVOY_URL": listener.url,
			"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": sigkillMentionSweepInterval.String(),
		},
	}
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
	listener.letAnswer()
	next := startDispatchProcessWith(t, database.Pool.Config().ConnString(), options)
	next.waitHealthy(t)

	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		update comment_deliveries set created_at = created_at - interval '2 minutes' where state = 'pending'
	`); err != nil {
		t.Fatalf("backdate the pending mention attempts' creation times: %v", err)
	}
	createdAgedAt := time.Now()
	testwait.Until(t, "a completed delivery sweep due at or after the creation-time update", func() (fmt.Stringer, bool) {
		select {
		case <-next.Exited:
			t.Fatalf("the next Dispatch exited (%s) before the delivery sweep completed:\n%s",
				next.Cmd.ProcessState, next.Output.String())
		default:
		}
		for line := range strings.Lines(next.Output.String()) {
			if strings.Contains(line, `msg="dispatch: delivery sweep failed"`) {
				t.Fatalf("delivery sweep failed before the qualifying pass: %s", line)
			}
			if !holdsAll(line, `msg="dispatch duty: leased pass ran"`, "lease=suggestion-outcomes") {
				continue
			}
			stamp, _ := horizontest.Field(line, "due")
			due, err := time.Parse(time.RFC3339Nano, stamp)
			// createdAgedAt only selects the pass. The listener's sends decide the verdict.
			if err == nil && !due.Before(createdAgedAt) {
				return next.Output, true
			}
		}
		return next.Output, false
	})
	wantBeforeLapse := map[receipt]int{{inFlight, "s1"}: 1, {inFlight, "s2"}: 1, {inFlight, "s3"}: 1}
	if got := listener.sendCounts(); !maps.Equal(got, wantBeforeLapse) {
		t.Fatalf("sends before the claim lapsed = %v, want only the killed process's sends %v and no resend or queued send", got, wantBeforeLapse)
	}

	backDatePendingAttempts(t, database)
	agedAt := time.Now()
	testwait.Until(t, "all four mention attempts to be marked sent", func() (withOutput[int], bool) {
		settled, err := sentAttempts(ctx, database, []string{inFlight, queued})
		if err != nil {
			t.Fatalf("read the attempts: %v\n%s", err, next.Output.String())
		}
		return readWith(settled, next.Output), settled == 4
	})
	lastResend := listener.lastSend().Sub(agedAt)
	t.Logf("the last resend reached the listener %v after backdating the pending attempts", lastResend)
	if bound := sigkillMentionSweepInterval + sigkillMentionSweepMargin; lastResend > bound {
		t.Errorf("the last resend reached the listener %v after backdating the pending attempts, want within %v", lastResend, bound)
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

// rollingSweep is the maintenance loop's period (DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL) in both
// processes of the rolling update row below, in place of the minute a deployment runs it at. What
// the row is about is that the successor's delivery sweep sends each attempt the old process left
// owed, once; how long its loop sleeps between passes is not, and at production's period the row
// would wait up to two ticks - two minutes - for a hand-over the pass itself makes in
// milliseconds. A quarter second makes those two ticks half a second, while a pass that finds
// nothing owed - a few statements (api.RunMaintenanceSweep) - runs at most four times a second,
// one pass per period across the two processes (duty.Exclusive).
const rollingSweep = 250 * time.Millisecond

// rollingSweepMargin is how long past one rollingSweep the rolling update row lets its last send
// land: one more tick, which the successor's loop spends when the period of its first tick after
// the back-date was already served - by the old process's last pass before it exited, or by the
// successor's own pass that read what was owed before the attempts were back-dated (one pass per
// period across the processes, duty.Exclusive) - and 15 s for the pass itself: its request-key,
// DPoP and going-request sweeps and the sends, each bounded by the listener client's five-second
// window. It bounds when the listener took the last send, which the row reads once its wait for
// the sends, which has no bound of its own, has returned. A send that lands past it waited for a
// sweep that never came, not for a slow one.
const rollingSweepMargin = rollingSweep + 15*time.Second

// rollingSettle is the settle delay (DISPATCH_TEST_SETTLE_DELAY) of both processes of the rolling
// update row, in place of the document service's own 2 s. The row waits for one settlement, the
// new issue's spec's, to run before it takes the issue's lock (waitForSettlementOwed), so that
// settlement does not queue behind the lock beside the comment the row waits for there. Nothing
// the row checks reads how long that settlement waited, so a tenth of the default makes the wait
// a tenth as long and proves the same.
const rollingSettle = 200 * time.Millisecond

// The application_name of the old process and of its successor in the rolling update row
// (namedApplication), so the row reads the old process's backends apart from its successor's.
const (
	rollingOldApplication       = "dispatch-rolling-old"
	rollingSuccessorApplication = "dispatch-rolling-successor"
)

// rollingQuietLeases are the leases of the loops that can take an issue's owner lock in the owner
// lock's read-phase statement (store.OwnerLockStatement) while the rolling update row waits for its
// comment to queue on that lock, with no request of the row's own: the block-index tick
// (docs.BlockIndexLease), which locks the owner of each comment it reads from the event log and of
// each document it windows - the row posts two comments on the issue just before; the reference
// forms drain (docs.RefsFormsLease), which locks the owner of each source it re-indexes; and the
// edit-notice sweep (docs.EditNoticesLease), which locks the owner of each document whose notice is
// due. The row holds them while it waits (holdLeases), so none of those passes runs then.
var rollingQuietLeases = []string{docs.BlockIndexLease, docs.RefsFormsLease, docs.EditNoticesLease}

// holdLeases takes each lease of names in a pass of the test's own, as a process that runs the
// loop holds it, so no process's pass under any of them runs until release is called or the test
// ends. A lease is a session lock of the one database every process serves (duty.Exclusive), so
// one holding keeps every process's pass off. A try the database reports held is a pass of a
// process running now: it is a skip, and the wait tries again until that pass has given the lease
// back, through the shared wait.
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

// A rolling update (gcp:Dispatch with more than one replica rolls with maxSurge 1 and
// maxUnavailable 0) starts the successor and waits for it to be ready before it stops the old
// process. The old process gets SIGTERM with a mention's send in flight - its session's listener
// still answering - a second comment's send to that session queued behind it, and a third comment
// waiting on another writer's lock on the issue. SIGTERM starts no queued send, and the old
// process's sender refuses the third comment's send when the lock is released and the comment
// commits during the HTTP drain: both attempts stay pending with no claim. The successor's
// delivery sweep sends them once they are owed, and every recipient is handed each comment
// exactly once. Both processes take one DISPATCH_SIGNING_KEY, as every process of a deployment
// does: a live server process refuses a successor whose signing keys it does not hold
// (processes.Register).
//
// The row waits out neither the claim lease nor a deployment's minute between sweeps. Once the old
// process has exited, it back-dates the pending attempts past the claim lease and past the minute
// an attempt must have been open for (backDatePendingAttempts), so they are owed at once, and both
// processes sweep every rollingSweep: the successor's next sweep sends them, two ticks at the
// longest, since a tick whose period a pass already served skips (duty.Exclusive). The row waits
// for those sends, reading the attempts from the database, and for the answer to the comment the
// lock held, through internal/testwait with no bound of their own; once the sends are in, it reads
// its bound from the moment the attempts became owed to when the listener took the last of them.
// That the sweep leaves an attempt that is not yet owed is held in the api package
// (TestTheDeliverySweepLeavesWhatIsNotOwed).
//
// The old process and its successor run at once, so the test reserves both slots before its first
// start. It does not call t.Parallel: a successor that sweeps every rollingSweep would load the
// Postgres server beside the parallel tests.
func TestARollingUpdatesSuccessorHandsEachMentionTheOldProcessLeftOnce(t *testing.T) {
	// Not parallel: a successor sweeping every rollingSweep would load Postgres beside the parallel tests.
	dispatchSlots.reserve(t, 2)
	listener := newHandoverListener(t)
	database := storetest.Open(t)
	options := dispatchOptions{SigningKey: "rolling-update-mentions-key", SettleDelay: rollingSettle, Env: map[string]string{
		"ENVOY_URL": listener.url,
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": rollingSweep.String(),
	}}
	// Each process's connections carry a name of their own (namedApplication), so the wait below
	// for the comment held on the issue's lock watches the old process's backends alone.
	oldOptions, successorOptions := options, options
	oldOptions.Env = namedApplication(options.Env, rollingOldApplication)
	successorOptions.Env = namedApplication(options.Env, rollingSuccessorApplication)
	old := startDispatchProcessWith(t, database.Pool.Config().ConnString(), oldOptions)
	old.waitHealthy(t)
	successor := startDispatchProcessWith(t, database.Pool.Config().ConnString(), successorOptions)
	successor.waitHealthy(t)
	key, artifactID := old.createIssue(t)
	// The issue's spec settles on its own timer, which would queue behind the lock too.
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
			t.Logf("the successor's output:\n%s", successor.Output.String())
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
	// The comment waiting on the lock commits once the lock is released, during the HTTP drain, and
	// its request is answered then. The wait has no bound of its own.
	got := testwait.Receive(t, "the answer to the comment that waited on the issue lock, once the lock was released", answered)
	if got.err != nil {
		t.Fatalf("the comment accepted during the HTTP drain: %v:\n%s", got.err, old.Output.String())
	}
	drained := got.id
	old.WaitForOutput(t, "comment mention not sent: the mention sender has stopped")
	listener.letAnswer()
	old.WaitExit(t, "SIGTERM")
	backDatePendingAttempts(t, database)
	owedAt := time.Now()

	// The successor's next delivery sweep sends the three attempts now owed, and each settles sent.
	// The wait reads them from the database and has no bound of its own: a sweep that never sends
	// them fails it naming the count it last read, and how long the sends took is the verdict
	// below, read off when the listener took the last one.
	owed := []string{inFlight, queued, drained}
	testwait.Until(t, "the successor's delivery sweep to send the three attempts the old process left owed (the count sent)", func() (int, bool) {
		sent, err := sentAttempts(context.Background(), database, owed)
		if err != nil {
			t.Fatalf("read the attempts: %v", err)
		}
		return sent, sent == len(owed)
	})
	lastSend := listener.lastSend().Sub(owedAt)
	t.Logf("the last send reached the listener %v after the attempts became owed", lastSend)
	if bound := rollingSweep + rollingSweepMargin; lastSend > bound {
		t.Errorf("the last send reached the listener %v after the attempts became owed, want within %v", lastSend, bound)
	}

	want := map[receipt]int{{inFlight, "s1"}: 1, {queued, "s1"}: 1, {drained, "s2"}: 1}
	if got := listener.handedComments(); !maps.Equal(got, want) {
		t.Errorf("comments handed to each recipient = %v, want each of %v once", got, want)
	}
	if got := listener.sendCounts(); !maps.Equal(got, want) {
		t.Errorf("sends the listener took = %v, want one of each of %v", got, want)
	}
}
