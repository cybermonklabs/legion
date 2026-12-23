package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/testpool"
)

// promptShutdown bounds a SIGTERM's whole ordered shutdown with a dashboard open. Closing the
// sockets, finishing the requests in flight and settling one small document take milliseconds; a
// connection that held the HTTP drain open would cost httpDrainBeforeDocuments, eleven seconds,
// alone.
const promptShutdown = 3 * time.Second

// stagedPastTheRun is what a row stages a span at, where the row needs it never to end during the
// run: a peer's heartbeat, the expiry of an installation token a GitHub stand-in answers, a
// revocation a stand-in sign-in pool holds back, the life of the listener answer a route-status
// row reads. It is longer than any go test -timeout CI gives this package (the longest, the memory
// job's, is 60 minutes), so no run reaches it. It is staged state, not a wait: no wait of a test
// reads it, and each wait the rows make still ends at the shared wait's give-up (testwait).
const stagedPastTheRun = 24 * time.Hour

// quickHTTPDrain is the HTTP drain (DISPATCH_TEST_HTTP_DRAIN) of a process whose request in flight
// holds the drain for its whole share, in place of httpDrainBeforeDocuments' eleven seconds: the
// order of the shutdown's steps is the same at either length, since each row that sets it holds
// its request until the drain's line and reads that order from the process's lines. Two rows set
// it: TestSIGTERMWhileARequestHoldsHTTPShutdownStillSettlesTheOwedDocument, whose request waits
// behind the issue's lock until the drain's line, and
// TestSIGTERMWithTheDatabaseUnansweringExitsWithinTheShutdownBudget, whose keyword fill's release
// on the frozen database (quickFillRelease) ends inside it, as a deployment's five-second release
// ends inside its eleven-second drain.
const quickHTTPDrain = 200 * time.Millisecond

// streamedSessionID is the session whose conversation the test's agent view watches; an agent
// view names a session uuid.
const streamedSessionID = "01a0e090-4848-7473-acc5-fc96e6a646d3"

func TestDispatchArmsNATSExitBeforeClosingHTTPListener(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	var armed time.Time
	arm := func(deadline time.Time) {
		armed = deadline
		probe, cancel := context.WithTimeout(t.Context(), promptShutdown)
		defer cancel()
		request, err := http.NewRequestWithContext(probe, http.MethodGet, "http://"+listener.Addr().String(), nil)
		if err != nil {
			t.Error(err)
			return
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Errorf("HTTP listener was not serving when the NATS exit deadline was armed: %v", err)
			return
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			t.Errorf("the listener returned %d when the NATS exit deadline was armed", response.StatusCode)
		}
	}
	service := docs.New(docs.Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker()})
	deadline, err := serveUntilStopped(ctx, stop, server, startServing(stop, server, listener), testProcessPools(t, database, service),
		arm, func() {}, func() {}, func() {}, nil, nil, httpDrainBeforeDocuments, shutdownProbes(0))
	if err != nil || armed.IsZero() || !armed.Equal(deadline) {
		t.Fatalf("shutdown returned deadline %v and error %v, arm received %v", deadline, err, armed)
	}
}

// A deploy stops Dispatch while people have the dashboard open: every tab holds a live socket
// subscribed to the event feed, and one on an agent's page holds that conversation's agent view on
// its socket too. SIGTERM closes each socket with 1012, ending every subscription it carries, so
// http.Server.Shutdown returns once the requests in flight have, and the document service settles
// the document an edit has just left owing a settlement. An edit's settlement runs two seconds after
// it (docs.Deps.Settle's default), so a signal sent as soon as the edit answers reaches the document
// service with that settlement still owed, and Shutdown is the one that runs it.
//
//nolint:paralleltest // it holds a step to a wall-clock bound load could break (waitPromptExit's promptShutdown, 3 s).
func TestSIGTERMWithOpenStreamsExitsPromptlyAndSettlesTheOwedDocument(t *testing.T) {
	database := storetest.Open(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	_, artifactID := process.createIssue(t)

	agentPage := process.openLiveEvents(t)
	process.watchAgent(t, agentPage, streamedSessionID)
	sockets := map[string]<-chan streamEnd{
		"the event feed's live socket": socketEnd(process.openLiveEvents(t)),
		"the agent page's live socket": socketEnd(agentPage),
	}
	process.editOwingSettlement(t, database, artifactID)

	signalled := process.Terminate(t)
	process.waitPromptExit(t, signalled)
	for name, socketEnded := range sockets {
		ended := <-socketEnded
		t.Logf("%s ended %v after SIGTERM (%v)", name, ended.at.Sub(signalled), ended.err)
		// A socket the server closed reads its close frame; one the exiting process cut reads as an
		// abnormal closure, which the page also reconnects from, but which says the server held the
		// socket for as long as the process lived.
		if !gws.IsCloseError(ended.err, gws.CloseServiceRestart) {
			t.Errorf("%s ended with %v, want the server to close it with 1012", name, ended.err)
		}
	}
	if output := process.Output.String(); strings.Contains(output, `msg="dispatch: shutdown"`) ||
		strings.Contains(output, "requests still in flight") {
		t.Errorf("HTTP shutdown did not drain before the document service started")
	}
	process.checkSettledAtShutdown(t, database, artifactID)
}

// inFlightSettleDelay is the settle delay (DISPATCH_TEST_SETTLE_DELAY) of the row below. It is
// longer than the row's steps from the edit to taking the issue's lock and seeing the title change
// queued behind it, so the edit's own timer fires behind that lock, and the row waits for the
// timer's settlement to queue there before it signals: Shutdown then finds that settlement in
// flight rather than an armed timer it can stop. A timer that fired before the row took the lock
// would settle the document before the signal, leaving nothing owed at shutdown, and the row fails
// at its wait for that settlement, at once, on the document owing none while the row holds the
// lock. The row waits the delay out before it signals, so the delay is as short as that rule lets
// it be: a build-cluster Job runs the row 20 times and reads, from the row's line "the title
// change queued behind the issue lock ... after the edit", the largest time from the edit to that
// point (read at testwait's pace, so up to 10 ms past it), and the delay is at least five times
// that largest value, 400 ms while it is at most 80 ms. Two Jobs of 20 runs on CI's runner size (4
// CPU) read at most 6.7 ms and 13.6 ms.
const inFlightSettleDelay = 400 * time.Millisecond

// A request in flight can hold the HTTP drain for its whole share of the budget, here a title change
// queued behind another writer's lock on the issue for the drain (quickHTTPDrain). The edit's
// own settlement timer fires inFlightSettleDelay after the edit, and its settlement waits behind
// the same lock before the signal. The document service starts once the drain's share ends and
// finds that timer already fired, so it has no timer to stop: it runs its own settlement of the
// document beside the timer's, joins the timer's, and reports the document settled. The lock is
// released once Shutdown's settlement is queued behind it too, so Shutdown has read the document
// owing its settlement before the timer's settlement can commit. Each of the row's waits goes
// through internal/testwait with no bound of its own: for the title change's backend behind the
// lock; for the timer's settlement beside it, which fails at once if that settlement committed
// before the row took the lock; and for Shutdown's, which fails at once if Shutdown's drain budget
// stopped it short of the lock. The row logs the time from the edit to the title change queued
// behind the lock, which sizes inFlightSettleDelay.
//
//nolint:paralleltest // the test must take the issue's lock before the edit's timer fires, inFlightSettleDelay after the edit, and load could stretch the steps between past that.
func TestSIGTERMWhileARequestHoldsHTTPShutdownStillSettlesTheOwedDocument(t *testing.T) {
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		SettleDelay: inFlightSettleDelay,
		Env:         map[string]string{"DISPATCH_TEST_HTTP_DRAIN": quickHTTPDrain.String()},
	})
	process.waitHealthy(t)
	key, artifactID := process.createIssue(t)
	process.editOwingSettlement(t, database, artifactID)
	edited := time.Now()

	holder := lockIssue(t, database, key)
	go func() {
		// Its answer is not this test's.
		_, _ = process.renameIssue(key, "Renamed")
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	// The edit's settlement queues behind the same lock inFlightSettleDelay after the edit, so a
	// count of waiters could pass with the title change still on its way: watch the title change's
	// own backend.
	titlePID := waitForRenameBehind(t, database, holder)
	t.Logf("the title change queued behind the issue lock %v after the edit", time.Since(edited))
	// The timer's settlement names its own transaction under the test hooks. No other owner-lock
	// waiter can stand in for it. The wait has no bound of its own. A settlement takes the issue's
	// lock before it commits, so none commits while the row holds that lock, and a document that
	// owes no settlement now was settled before the row took it: the edit's timer fired first, and
	// no timer settlement will queue. The row fails at once on that, naming it.
	timer := testwait.Until(t, "the edit's settlement timer to queue its named settlement behind the issue lock beside the title change (its backend PIDs)", func() ([]uint32, bool) {
		pids, err := storetest.SessionsBehind(context.Background(), database, holder, docs.SettlementApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		if len(pids) == 0 && !settlementOwed(t, database, artifactID) {
			number, _, _ := latestVersion(t, database, artifactID)
			t.Fatalf("the edit's settlement timer fired and its settlement committed before the row took the issue's lock: "+
				"the document owes no settlement %v after the edit, its latest version is %d, and no settlement waits on the lock, "+
				"so the signal would find nothing owed (inFlightSettleDelay %v is shorter than the row's steps from the edit to the lock)",
				time.Since(edited), number, inFlightSettleDelay)
		}
		if len(pids) > 1 {
			t.Fatalf("before SIGTERM, settlement backends %v queue behind the issue lock, want exactly the timer's one settlement", pids)
		}
		return pids, len(pids) == 1
	})
	timerPID := timer[0]
	t.Logf("the edit's settlement queued behind the issue lock %v after the edit", time.Since(edited))

	signalled := process.Terminate(t)
	process.WaitForOutput(t, `msg="dispatch: settle documents with requests still in flight"`)
	t.Logf("the document service started with the request in flight %v after SIGTERM", time.Since(signalled))
	// Shutdown's worker for the document reads that it owes a settlement and runs its own, which
	// queues behind the issue's lock on a backend distinct from the timer's: the timer that fired
	// stays registered while its settlement waits there, so Shutdown settles the document as one
	// whose timer was armed, loading its room if need be (settleRoomWithin's mayLoad), and no check
	// between its read and the issue's lock ends that settlement here. Only then is the lock
	// released, so Shutdown has read the document owing its settlement before the timer's can
	// commit. The wait has no bound of its own. Shutdown's drain budget ending before its
	// settlement reaches the lock makes that second settlement impossible, and the process logs
	// it: the row fails at once on that line.
	notTimer := func(pid uint32) bool { return pid != timerPID }
	waiting := testwait.Until(t, "Shutdown's named settlement to queue behind the issue lock on a backend other than the timer's (the settlement backend PIDs)", func() ([]uint32, bool) {
		pids, err := storetest.SessionsBehind(context.Background(), database, holder, docs.SettlementApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		queued := slices.ContainsFunc(pids, notTimer)
		if !queued {
			output := process.Output.String()
			for _, stopped := range []string{"stop document settlement before durable append drain", "document settlement stopped at the shutdown budget"} {
				if strings.Contains(output, stopped) {
					t.Fatalf("Shutdown's drain budget stopped its settlement before it queued behind the issue lock (%q, with settlement backends %v behind the lock)", stopped, pids)
				}
			}
		}
		return pids, queued
	})
	shutdownPID := waiting[slices.IndexFunc(waiting, notTimer)]
	if titlePID == timerPID || titlePID == shutdownPID || timerPID == shutdownPID {
		t.Fatalf("the title change, timer's settlement and Shutdown's settlement must use different backends, got %d, %d and %d", titlePID, timerPID, shutdownPID)
	}
	t.Logf("the title change pid %d", titlePID)
	t.Logf("the timer's settlement pid %d", timerPID)
	t.Logf("Shutdown's settlement pid %d", shutdownPID)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue lock: %v", err)
	}
	process.WaitExit(t, "SIGTERM")
	t.Logf("released the issue lock with settlement backends %v waiting; exited %v after SIGTERM", waiting, time.Since(signalled))
	process.checkSettledAtShutdown(t, database, artifactID)
}

// TestSIGTERMWhileAWriteWaitsOnALockCommitsItAndAnswersBeforeExit holds a title change behind
// another writer for 27 s after SIGTERM, 3 s inside the runtime's kill. This outlasts the HTTP
// drain (11 s), the document budget (14 s), the serving exit deadline (25 s) and delivery's
// intakeStopBudget (15 s). The database is answering: if any of those bounds ends the held write,
// it cannot commit and answer before Dispatch exits.
func TestSIGTERMWhileAWriteWaitsOnALockCommitsItAndAnswersBeforeExit(t *testing.T) {
	t.Parallel()
	const lockHeldAfterSIGTERM = stopGrace - 3*time.Second
	database := storetest.Open(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	key, artifactID := process.createIssue(t)
	// The issue's spec settles on its own timer, which would queue behind the lock too.
	waitForSettlementOwed(t, database, artifactID, false)

	holder := lockIssue(t, database, key)
	type answer struct {
		status int
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		status, err := process.renameIssue(key, "Committed after the lock")
		answered <- answer{status, err}
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	storetest.WaitForLockWaiters(t, holder, 1)

	signalled := process.Terminate(t)
	process.WaitForOutput(t, `msg="dispatch: settle documents with requests still in flight"`)
	testwait.Quiet(t, "Dispatch's exit", process.Exited, time.Until(signalled.Add(lockHeldAfterSIGTERM)),
		"no state shows whether a shutdown bound gives up on the held write. Releasing the lock, the only later action, ends that write")
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue lock: %v", err)
	}
	process.WaitExit(t, "SIGTERM")
	t.Logf("exited %v after SIGTERM", time.Since(signalled))
	got := testwait.Receive(t, "the title change's answer", answered)
	if got.err != nil || got.status != http.StatusOK {
		t.Errorf("the title change answered %d (%v), want 200", got.status, got.err)
	}
	var title string
	if err := database.Pool.QueryRow(context.Background(), `select title from issues where key = $1`, key).Scan(&title); err != nil {
		t.Fatalf("read the issue's title: %v", err)
	}
	if title != "Committed after the lock" {
		t.Errorf("the issue's title is %q, want the write that waited on the lock, %q", title, "Committed after the lock")
	}
	if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}
}

// A deploy can stop Dispatch while a person's send to one session is with the listener. The
// send's request commits its delivery intent and waits up to a second for the relay's outcome,
// so it answers `sent` where the relay settled it in time and `pending` where it did not
// (dispatch://INFRA-7343, spec R5). HTTP shutdown waits for that request, so Dispatch does not
// exit while it runs; a stopping holder, though, gives the publisher hold up and makes no
// further send, so a send the listener answers after the signal may be cut off before its
// outcome is recorded. What the stop must not do is lose it: the attempt is left settled, or
// pending with its intent pending under the claim the write wrote, which the next holder relays
// under the same dedupe id. The page's retry is answered from the send's Idempotency-Key either
// way, holding the message the request wrote.
func TestSIGTERMWithAKeyedSendAtTheListenerLeavesItSentOrOwed(t *testing.T) {
	t.Parallel()
	const sessionID = "s1"
	held, release := make(chan struct{}), make(chan struct{})
	var holding atomic.Bool
	// Dispatch resolves a send's session by id against its record (`/v1/registry/{id}`); the live
	// list answers the same row for anything that still reads it.
	const session = `{"session_id":"` + sessionID + `","title":"planner","capabilities":["aside","btw","steer"],"last_seen":200}`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+sessionID:
			_, _ = w.Write([]byte(session))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte("[" + session + "]"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			if holding.CompareAndSwap(false, true) {
				close(held)
				select {
				case <-release:
				case <-r.Context().Done():
					// Dispatch gave the send up: the listener never answers it.
					return
				}
			}
			_, _ = w.Write([]byte(`{"event_id":"envelope-` + sessionID + `","recipient":"` + sessionID + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
	// Registered after the listener's close, so it runs first and a failed test never leaves the
	// held send blocking that close.
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)

	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{"ENVOY_URL": listener.URL},
	})
	process.waitHealthy(t)
	type answer struct {
		httpAnswer
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		sent, err := process.trySend(http.MethodPost, "/api/v1/agents/"+sessionID+"/messages",
			`{"body":"Ship it once the checks are green.","delivery":"steer"}`, asKeyed(dispatchTestLogin, "press-1"))
		answered <- answer{httpAnswer: sent, err: err}
	}()
	select {
	case <-held:
	case <-testwait.Context(t).Done():
		t.Fatalf("the send never reached the listener:\n%s", process.Output.String())
	}

	signalled := process.Terminate(t)
	testwait.Quiet(t, "Dispatch's exit with the send still at the listener", process.Exited, time.Second,
		"no state shows whether shutdown gives up on this held send; synctest cannot reach the child process, and releasing the listener, the only later action, ends the send")
	releaseOnce()
	t.Logf("the listener answered the send %v after SIGTERM", time.Since(signalled))
	process.WaitExit(t, "the listener's answer")
	t.Logf("exited %v after SIGTERM", time.Since(signalled))
	if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}

	var got answer
	select {
	case got = <-answered:
	case <-testwait.Context(t).Done():
		t.Fatalf("the send had no answer after Dispatch exited:\n%s", process.Output.String())
	}
	var message struct {
		ID         string `json:"id"`
		Deliveries []struct {
			Attempt int    `json:"attempt"`
			State   string `json:"state"`
		} `json:"deliveries"`
	}
	if got.err != nil || got.status != http.StatusCreated || json.Unmarshal(got.body, &message) != nil ||
		len(message.Deliveries) != 1 ||
		(message.Deliveries[0].State != "sent" && message.Deliveries[0].State != "pending") {
		t.Fatalf("the send answered %d %s (%v), want 201 with its one attempt sent or still pending:\n%s",
			got.status, got.body, got.err, process.Output.String())
	}
	// Read once the process is gone: what it wrote before it exited is all there is.
	rows, err := database.Pool.Query(context.Background(), `
		select d.attempt, d.state,
		       coalesce((select i.state from delivery_intents i
		                 where i.post_kind = 'message' and i.post_id = d.message_id and i.attempt = d.attempt), 'none')
		from message_deliveries d where d.message_id = $1 order by d.attempt
	`, message.ID)
	if err != nil {
		t.Fatalf("read the send's attempts: %v", err)
	}
	defer rows.Close()
	var attempts []string
	for rows.Next() {
		var attempt int
		var state, intent string
		if err := rows.Scan(&attempt, &state, &intent); err != nil {
			t.Fatalf("read an attempt: %v", err)
		}
		attempts = append(attempts, strconv.Itoa(attempt)+" "+state+" (intent "+intent+")")
		switch {
		case state == "sent" || state == "queued":
		case state == "pending" && intent == "pending":
		default:
			t.Errorf("attempt %d is %s with its intent %s, want it settled or pending with a pending intent "+
				"the next holder's relay takes", attempt, state, intent)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the send's attempts: %v", err)
	}
	if len(attempts) != 1 {
		t.Fatalf("the send's attempts after exit = %v, want the one it opened", attempts)
	}
	t.Logf("the send's attempts after exit: %v", attempts)
	// The send's Idempotency-Key kept its answer inside the drain, holding its message, so the
	// page's retry against the next process is answered from it rather than sent again.
	var status *int
	var recovered string
	if err := database.Pool.QueryRow(context.Background(),
		`select status, coalesce(recovery ->> 'message_id', '') from request_keys where idempotency_key = 'press-1'`,
	).Scan(&status, &recovered); err != nil || status == nil || *status != http.StatusCreated || recovered != message.ID {
		t.Fatalf("the send's key after exit: status %v, recovery %q (%v), want 201 holding message %s", status, recovered, err, message.ID)
	}
}

// A broadcast answers as soon as its messages and their delivery intents are committed, and the
// outbox's relay sends each copy afterwards (dispatch://INFRA-7343), so a deploy can stop
// Dispatch with a recipient of it still at the listener. A stopping holder gives the publisher
// hold up and makes no further send, so such a copy is left with its attempt and its intent
// pending, under the claim this process wrote, and the next holder relays it under the same
// dedupe id - one copy at the recipient's host, however often it is sent. What the stop must not
// do is lose one: no recipient's attempt is failed, and every one still pending has its intent
// pending for the next process to take.
func TestSIGTERMWithABroadcastAtTheListenerLeavesEveryRecipientSentOrOwed(t *testing.T) {
	t.Parallel()
	const heldSession = "s2"
	// Each selected session is resolved by id against its own record (`/v1/registry/{id}`).
	sessions := map[string]string{
		"s1": `{"session_id":"s1","title":"Planner","capabilities":["btw","steer"],"last_seen":300}`,
		"s2": `{"session_id":"s2","title":"Tester","capabilities":["btw","steer"],"last_seen":200}`,
		"s3": `{"session_id":"s3","title":"Reviewer","capabilities":["btw","steer"],"last_seen":100}`,
	}
	held, release := make(chan struct{}), make(chan struct{})
	var holding atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			row, ok := sessions[strings.TrimPrefix(r.URL.Path, "/v1/registry/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(row))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte("[" + sessions["s1"] + "," + sessions["s2"] + "," + sessions["s3"] + "]"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode the broadcast's send: %v", err)
			}
			if request.TargetSession == heldSession && holding.CompareAndSwap(false, true) {
				close(held)
				select {
				case <-release:
				case <-r.Context().Done():
					// Dispatch gave the recipient up: the listener never answers it.
					return
				}
			}
			_, _ = w.Write([]byte(`{"event_id":"envelope-` + request.TargetSession + `","recipient":"` + request.TargetSession + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
	// Registered after the listener's close, so it runs first and a failed test never leaves the
	// held recipient blocking that close.
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)

	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{"ENVOY_URL": listener.URL},
	})
	process.waitHealthy(t)
	if answer := process.send(t, http.MethodPost, "/api/v1/broadcasts",
		`{"body":"Status before the deploy?","delivery":"btw","session_ids":["s1","s2","s3"]}`,
		asKeyed(dispatchTestLogin, "press-1")); answer.status != http.StatusCreated {
		t.Fatalf("broadcast: status %d, want 201", answer.status)
	}
	select {
	case <-held:
	case <-testwait.Context(t).Done():
		t.Fatalf("the broadcast never reached the listener:\n%s", process.Output.String())
	}

	signalled := process.Terminate(t)
	releaseOnce()
	t.Logf("the listener answered the held recipient %v after SIGTERM", time.Since(signalled))
	process.WaitExit(t, "the listener's answer")
	t.Logf("exited %v after SIGTERM", time.Since(signalled))
	if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}

	// Read once the process is gone: what it wrote before it exited is all there is.
	rows, err := database.Pool.Query(context.Background(), `
		select m.target, d.attempt, d.state,
		       coalesce((select i.state from delivery_intents i
		                 where i.post_kind = 'broadcast' and i.post_id = m.id and i.attempt = d.attempt), 'none')
		from messages m join message_deliveries d on d.message_id = m.id
		where m.broadcast_id is not null
		order by m.target, d.attempt
	`)
	if err != nil {
		t.Fatalf("read the broadcast's attempts: %v", err)
	}
	defer rows.Close()
	var attempts []string
	for rows.Next() {
		var target, state, intent string
		var attempt int
		if err := rows.Scan(&target, &attempt, &state, &intent); err != nil {
			t.Fatalf("read an attempt: %v", err)
		}
		attempts = append(attempts, target+" "+strconv.Itoa(attempt)+" "+state+" (intent "+intent+")")
		switch {
		case state == "sent" || state == "queued":
		case state == "pending" && intent == "pending":
		default:
			t.Errorf("%s attempt %d is %s with its intent %s, want it sent or pending with a pending intent "+
				"the next holder's relay takes", target, attempt, state, intent)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the broadcast's attempts: %v", err)
	}
	if len(attempts) != 3 {
		t.Fatalf("the broadcast's attempts after exit = %v, want one for each of its three recipients", attempts)
	}
	t.Logf("the broadcast's attempts after exit: %v", attempts)
}

// A live socket is hijacked from net/http, so HTTP shutdown does not wait for it. Production
// shutdown must wait for the socket handler and the delivery hub after cancelling Lifetime, before
// it closes the database pool they use.
func TestShutdownWaitsForDeliveryWorkBeforeClosingThePool(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: broker})
	// Its pools close after t ends where the shutdown below has not closed them (closePool).
	t.Cleanup(documentService.ClosePools)
	lifetime, stop := context.WithCancel(context.Background())
	defer stop()
	appCtx, err := appContextFor(t, resolveWith(t, nil), routes.AppContextOptions{
		Store: database, Docs: documentService, Events: broker, Lifetime: lifetime,
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler, background := routes.New(appCtx)
	server := httptest.NewServer(handler)
	defer server.Close()
	conn, response, err := gws.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live", http.Header{
		"Authorization": {"Bearer agent-token"},
	})
	if err != nil {
		t.Fatalf("open the live socket: %v (%v)", err, response)
	}
	defer conn.Close()
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": "pipeline", "view": map[string]string{"kind": "pipeline"}}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	// The reads below wait under the shared wait's deadline, so a socket that answers nothing
	// fails the test rather than hangs it.
	deadline, _ := testwait.GiveUpAt(t)
	_ = conn.SetReadDeadline(deadline)
	var refusal struct {
		Type, Sub, Code string
	}
	for refusal.Type != "error" {
		if err := conn.ReadJSON(&refusal); err != nil {
			t.Fatalf("read the delivery hub's answer: %v", err)
		}
	}
	if refusal.Sub != "pipeline" || refusal.Code != "DELIVERY_NOT_CONFIGURED" {
		t.Fatalf("delivery hub answer = %+v, want DELIVERY_NOT_CONFIGURED for pipeline", refusal)
	}

	stop()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	// Released on every path out of the row, a failure included, and shutdown waited for after
	// it, so a failure below never leaves shutdown parked in the hook while the row's database
	// is dropped.
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		releaseOnce()
		testwait.Receive(t, "shutdown to return once the row let its delivery work end", done)
	})
	go func() {
		defer close(done)
		shutdown(clock.Real(), server.Config, testProcessPools(t, database, documentService), func() {
			close(entered)
			<-release
			background.Wait()
		}, func() {}, func() {}, nil, httpDrainBeforeDocuments, time.Time{}, shutdownProbes(0))
	}()
	testwait.Receive(t, "shutdown to wait for delivery work", entered)
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err != nil {
		t.Fatalf("the pool closed while shutdown waited for delivery work: %v", err)
	}
	releaseOnce()
	testwait.Receive(t, "shutdown to return once delivery work ended", done)
	if _, _, err := conn.ReadMessage(); !gws.IsCloseError(err, gws.CloseServiceRestart) {
		t.Fatalf("the live socket ended with %v, want 1012", err)
	}
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err == nil {
		t.Fatal("shutdown left the pool open")
	}
}

// stallingPublisher is an outbox publisher whose first send does not return until release is
// closed, so the outbox is inside its batch, holding no database connection, when the process
// context ends. It is always connected, so its connection never changes.
type stallingPublisher struct {
	entered, release chan struct{}
	once             sync.Once
}

func (p *stallingPublisher) Connected() bool { return true }

func (p *stallingPublisher) ConnectionChanged() <-chan struct{} { return nil }

func (p *stallingPublisher) WindowUntil(func() time.Time) bus.Sender { return p }

func (p *stallingPublisher) PublishAsync(contracts.Envelope) <-chan error {
	p.once.Do(func() { close(p.entered) })
	<-p.release
	answer := make(chan error, 1)
	answer <- nil
	return answer
}

func (p *stallingPublisher) Request(string, contracts.Envelope, bus.RequestOptions) <-chan error {
	return p.PublishAsync(contracts.Envelope{})
}

func (p *stallingPublisher) PublishStoredAsync(string, contracts.Envelope, string) <-chan error {
	return p.PublishAsync(contracts.Envelope{})
}

func (p *stallingPublisher) Probe(time.Duration) error { return nil }

// A graceful stop of the process that holds the publisher hold waits for its outbox before it
// closes the pool: the outbox, still inside a send when the process context ends, records its
// batch and releases the hold through that pool, so the hold's row is gone when Dispatch exits and
// a standby takes the hold at once rather than when it lapses. The shutdown runs on a fake clock
// the row never moves, so its wait for the outbox, armed for the exit deadline,
// ends only when the outbox stops.
func TestShutdownWaitsForTheOutboxToReleaseThePublisherHold(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	observer := storetest.SecondProcess(t, database)
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: broker})
	// Its pools close after t ends where the shutdown below has not closed them (closePool).
	t.Cleanup(documentService.ClosePools)
	lifetime, stop := context.WithCancel(context.Background())
	defer stop()
	appCtx, err := appContextFor(t, resolveWith(t, nil), routes.AppContextOptions{
		Store: database, Docs: documentService, Events: broker, Lifetime: lifetime,
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler, background := routes.New(appCtx)
	server := httptest.NewServer(handler)
	defer server.Close()

	outboxPool := openOutboxPool(t, database)
	publisher := &stallingPublisher{entered: make(chan struct{}), release: make(chan struct{})}
	released := sync.OnceFunc(func() { close(publisher.release) })
	defer released()
	box := outbox.New(outbox.Deps{Store: &store.Store{Pool: outboxPool}, Publisher: publisher, Broker: broker, Listen: storetest.Listener(t, database.Pool)})
	outboxStopped := make(chan struct{})
	go func() {
		defer close(outboxStopped)
		box.Run(lifetime)
	}()
	testwait.Eventually(t, "the outbox to take the publisher hold", box.Publishing)

	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('TT-1', 'TT', 1, 'Outbox at shutdown', '{"kind":"user","id":"alice"}', 'U')
	`); err != nil {
		t.Fatalf("create issue: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the event's transaction: %v", err)
	}
	if _, err := broker.Append(ctx, tx, model.Event{
		IssueKey: new("TT-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "8f14e45f-ceea-467a-9c1e-000000000001", IssueKey: new("TT-1"), Body: "sent at shutdown"},
	}); err != nil {
		t.Fatalf("append the event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the event: %v", err)
	}
	testwait.Receive(t, "the outbox to send the event", publisher.entered)

	stop()
	// A fixed moment: nothing the shutdown arms on the fake is compared with the wall clock.
	began := time.Date(2026, time.November, 17, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve)
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(fake, server.Config, testProcessPools(t, database, documentService), background.Wait, func() {}, func() {}, outboxStopped, httpDrainBeforeDocuments, exitDeadline, shutdownProbes(0))
	}()
	// The fake stands at the shutdown's start. Once the outbox wait is armed, only the outbox
	// stopping ends that wait while the fake clock is not moved.
	fake.AwaitArmedAt(t, "shutdown's wait for the outbox at the exit deadline", exitDeadline)
	select {
	case <-done:
		t.Fatal("shutdown returned with the outbox still inside its batch")
	default:
	}
	if _, err := database.Pool.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("the pool closed while the outbox was still stopping: %v", err)
	}
	released()
	testwait.Receive(t, "shutdown to return once the outbox stopped", done)
	var holds int
	if err := observer.Pool.QueryRow(ctx, `select count(*) from duty_holds where name = 'dispatch-outbox'`).Scan(&holds); err != nil {
		t.Fatalf("read the publisher hold: %v", err)
	}
	if holds != 0 {
		t.Fatal("the publisher hold's row outlived the shutdown: the outbox did not release it before the pool closed")
	}
	if _, err := database.Pool.Exec(ctx, "select 1"); err == nil {
		t.Fatal("shutdown left the pool open")
	}
}

// A graceful stop waits for the events outbox until the serving exit deadline and no longer,
// even if waiting from a new shutdown start would give it more time. Shutdown reads the
// outbox only through outboxStopped, so one that never closes is an outbox that never stops.
// Once the wait is armed, the fake's wall clock moves past the deadline. Shutdown warns with
// the supplied deadline, closes the pool and returns.
//
//nolint:paralleltest // it swaps the process-wide default logger (logtest.SetDefault).
func TestShutdownGivesUpOnAnOutboxThatNeverStopsByTheExitDeadline(t *testing.T) {
	database := storetest.Open(t)
	documentService := docs.New(docs.Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker()})
	// Its pools close after t ends where the shutdown below has not closed them (closePool).
	t.Cleanup(documentService.ClosePools)
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	// A fixed moment: nothing the shutdown arms on the fake is compared with the wall clock.
	began := time.Date(2026, time.November, 17, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve - time.Second)
	outboxStopped := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(fake, server.Config, testProcessPools(t, database, documentService), func() {}, func() {}, func() {}, outboxStopped, httpDrainBeforeDocuments, exitDeadline, shutdownProbes(0))
	}()
	fake.AwaitArmedAt(t, "shutdown's wait for the outbox at the earlier exit deadline", exitDeadline)
	select {
	case <-done:
		t.Fatal("shutdown returned before its wait for the outbox reached the exit deadline, with the outbox not stopped")
	default:
	}
	// Set fires the timer at its armed moment. Step Now ahead first so even a warning written
	// as the timer fires cannot confuse Now with the configured deadline.
	fake.StepWall(time.Second)
	fake.Set(exitDeadline)
	testwait.Receive(t, "shutdown to return once its wait for the outbox reached the exit deadline", done)
	line := logged.Lines("dispatch: close the pool with the events outbox still stopping")
	var warning struct {
		Deadline time.Time `json:"deadline"`
	}
	if err := json.Unmarshal([]byte(line), &warning); err != nil {
		t.Fatalf("read the outbox shutdown warning: %v\n%s", err, logged.String())
	}
	if !warning.Deadline.Equal(exitDeadline) {
		t.Errorf("outbox shutdown warning deadline = %s, want %s:\n%s", warning.Deadline, exitDeadline, line)
	}
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err == nil {
		t.Fatal("shutdown left the pool open once its wait for the outbox was over")
	}
}

// intakeLeasesOf reserves the intakes' callers of pool's lease pool, as main does while it wires
// the server (delivery.ReserveIntakeLeases).
func intakeLeasesOf(t *testing.T, pool *store.Pool) delivery.IntakeLeases {
	t.Helper()
	callers := storetest.LeaseCallers(t, pool)
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	return leases
}

// testProcessPools are the pools a test hands shutdown as main builds them: database's shared pool,
// documentService's own, and a health pool beside the shared pool (healthPurpose), closed
// after t ends where shutdown has not closed it.
func testProcessPools(t *testing.T, database *store.Store, documentService *docs.Service) processPools {
	t.Helper()
	return processPools{shared: database.Pool, documents: documentService, health: healthProbeOf(t, database)}
}

// healthProbeOf is a health probe beside database's pool (store.HealthProbe), as main declares one,
// closed after t ends.
func healthProbeOf(t testing.TB, database *store.Store) *store.HealthProbe {
	t.Helper()
	health := newHealthProbe(database.Pool)
	t.Cleanup(health.Close)
	return health
}

// openOutboxPool is the events outbox's own pool beside database's, under its decorators, as main
// opens it (outbox.PoolPurpose), closed after t ends.
func openOutboxPool(t testing.TB, database *store.Store) *store.Pool {
	t.Helper()
	purpose := store.NewPurposePool(database.Pool, outbox.PoolPurpose)
	t.Cleanup(purpose.Close)
	opened, err := purpose.Open()
	if err != nil {
		t.Fatalf("open the outbox's pool: %v", err)
	}
	return store.NewPool(opened, store.WithSameDecorators(database.Pool))
}

// githubAnswersAfterSignal is how long into the stop the fake GitHub of
// TestShutdownWaitsForAnIntakeHandlerBeforeClosingThePool holds a merged pull request's fetch.
const githubAnswersAfterSignal = 3 * time.Second

// An intake handler waiting on GitHub when the signal comes holds no database connection, so on an
// otherwise idle server nothing else keeps the pool open. Shutdown waits for the handler before it
// closes the pool: GitHub answers a few seconds into the stop, and the handler's writes land and its
// message is acknowledged, or, given up, the message is handed back for the next process. With the
// pool closed under it, the handler's write failed and its message was acknowledged all the same,
// which left the event to the reconcile minutes later.
func TestShutdownWaitsForAnIntakeHandlerBeforeClosingThePool(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// The fetched pull request's author is outside the population, so the handler deletes any row
	// it has and records the event's time: two writes to the pool once GitHub has answered.
	if _, err := delivery.PutSettings(context.Background(), database.Pool, delivery.DeliverySettings{
		DeployRepo:           "acme/deploy",
		DeployWorkflowPath:   ".github/workflows/deploy.yaml",
		PRChecksWorkflowPath: ".github/workflows/pr.yaml",
		ProductionJobNames:   []string{"production"},
		PopulationAuthors:    []string{"octocat"},
	}, model.Actor{Kind: "user", ID: dispatchTestLogin}); err != nil {
		t.Fatalf("seed the delivery settings: %v", err)
	}
	_, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	publisher := connectEventPublisher(t, natsURL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	var enter sync.Once
	github := http.NewServeMux()
	github.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": 1, "app_slug": "shutdown-test",
			"permissions": map[string]string{"contents": "read", "actions": "read", "pull_requests": "read"},
		})
	})
	github.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_shutdown", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	})
	github.HandleFunc("GET /repos/acme/widgets/pulls/7", func(w http.ResponseWriter, r *http.Request) {
		enter.Do(func() { close(entered) })
		select {
		case <-ctx.Done():
		case <-r.Context().Done():
			return
		}
		select {
		case <-time.After(githubAnswersAfterSignal):
		case <-r.Context().Done():
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 7, "title": "Widgets", "html_url": "https://github.com/acme/widgets/pull/7",
			"user": map[string]any{"login": "someone-else"}, "created_at": "2026-10-01T00:00:00Z",
			"merged_at": time.Now().UTC().Format(time.RFC3339),
		})
	})
	github.HandleFunc("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"sha": "abc", "commit": map[string]any{"author": map[string]any{"date": "2026-10-01T00:00:00Z"}}}})
	})
	githubServer := httptest.NewServer(github)
	t.Cleanup(githubServer.Close)
	app := testGitHubApp(t, githubServer.URL)

	stopIntakes, err := delivery.StartIntakes(ctx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL}, bus.WithName(name))
	}, database.Pool, intakeLeasesOf(t, database.Pool), app, events.NewBroker(), nil, nil, delivery.NewAttributor(), nil, nil, nil)
	if err != nil {
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(stopIntakes)
	consumer := func() *natsgo.ConsumerInfo {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return nil
		}
		return info
	}
	waitUntil(t, 30*time.Second, "the intake's durable to be bound", func() bool {
		info := consumer()
		return info != nil && info.PushBound
	})
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets", "number": "7", "author": "octocat",
	})
	if err != nil {
		t.Fatalf("encode the payload: %v", err)
	}
	if err := publisher.Publish(contracts.Envelope{
		EventID: "shutdown-pr-7", Source: "github", SourceEventID: "shutdown-pr-7", TraceID: "shutdown-pr-7",
		Topic: contracts.GithubResourceSubject("acme", "widgets", "pr", "7"), Payload: string(payload), IssuedAt: time.Now().Unix(),
	}); err != nil {
		t.Fatalf("publish the merged pull request: %v", err)
	}
	testwait.Receive(t, "the intake to fetch the merged pull request", entered)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	documentService := docs.New(docs.Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker()})
	// Its pools close after t ends where the shutdown below has not closed them (closePool).
	t.Cleanup(documentService.ClosePools)
	served := make(chan error, 1)
	go func() {
		// As main does: the stop of the intakes, which begins as ctx is cancelled, is what shutdown
		// waits for beside the delivery sockets.
		server := &http.Server{Handler: http.NotFoundHandler()}
		_, err := serveUntilStopped(ctx, cancel, server, startServing(cancel, server, listener),
			testProcessPools(t, database, documentService), func(time.Time) {}, func() {}, stopIntakes, func() {}, nil, nil, httpDrainBeforeDocuments, shutdownProbes(0))
		served <- err
	}()
	cancel()
	if err := testwait.Receive(t, "the shutdown to end after the intake handler was released", served); err != nil {
		t.Fatalf("serveUntilStopped: %v", err)
	}

	reader, err := pgx.ConnectConfig(context.Background(), database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to read the delivery settings: %v", err)
	}
	defer reader.Close(context.Background())
	var recorded *time.Time
	if err := reader.QueryRow(context.Background(), `select last_event_at from delivery_settings`).Scan(&recorded); err != nil {
		t.Fatalf("read last_event_at: %v", err)
	}
	// GitHub answers well inside the intakes' stop, so the handler finishes rather than being given
	// up. Its acknowledgement is on its way to the server once the stop returns.
	var info *natsgo.ConsumerInfo
	waitUntil(t, 10*time.Second, "the message to be acknowledged", func() bool {
		info = consumer()
		return info != nil && info.AckFloor.Consumer >= 1 && info.NumAckPending == 0
	})
	if recorded == nil {
		t.Fatalf("the message was acknowledged but its handler's writes never landed (last_event_at null): the pool closed "+
			"under the handler; consumer delivered=%d ack_floor=%d", info.Delivered.Consumer, info.AckFloor.Consumer)
	}
}

// testGitHubApp is a GitHub App client signing with a key of the test's own and asking baseURL.
func testGitHubApp(t *testing.T, baseURL string) *githubapp.Client {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate the test App key: %v", err)
	}
	app, err := githubapp.New(&auth.AppConfig{
		ClientID: "Iv1.shutdown",
		PEM:      string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
	}, baseURL)
	if err != nil || app == nil {
		t.Fatalf("build the GitHub App client: %v", err)
	}
	return app
}

// connectEventPublisher is a bus client of the NATS at natsURL for a test that publishes the
// events a Dispatch process takes, as the listener publishes them, closed when the test ends. Such
// an event is the test's setup, not what it measures, so each publish on it waits until the test's
// give-up (clocktest.TimeoutsAtGiveUp), not the bus's own 5 s bound on the wall clock
// (publishBound), which a loaded machine's acknowledgement can pass. Publish and a core publish arm
// that bound on the client's clock, a stored publish on the acknowledgement clock
// (docs/testing/a-product-bound-a-test-does-not-measure.md).
func connectEventPublisher(t *testing.T, natsURL string) *bus.Client {
	t.Helper()
	publisher, err := bus.Connect([]string{natsURL},
		bus.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
		bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("connect the event publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	return publisher
}

// A panic in main once the intakes have started runs main's deferred stop of them on its way out
// (stopIntakesOnExit), and the panic still reaches the runtime, which prints it and ends the
// process. The intakes' Runs return only once the process context ends, and main's only cancel of
// it is deferred before the intakes start, so it runs after their stop: a stop that waited for them
// without cancelling first never returned, and the process hung with the panic unprinted while its
// intake kept consuming.
func TestAPanicAfterTheIntakesStartEndsTheProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	publisher, err := bus.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	githubServer := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(githubServer.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopIntakes, err := delivery.StartIntakes(ctx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL}, bus.WithName(name))
	}, database.Pool, intakeLeasesOf(t, database.Pool), testGitHubApp(t, githubServer.URL), events.NewBroker(), nil, nil, delivery.NewAttributor(), nil, nil, nil)
	if err != nil {
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(stopIntakes)

	const boot = "boot failed after the intakes started"
	recovered := make(chan any, 1)
	go func() {
		defer func() { recovered <- recover() }()
		defer stopIntakesOnExit(cancel, stopIntakes)
		panic(boot)
	}()
	if got := testwait.Receive(t, "a panic after the intakes started to get past their deferred stop, which waits for intakes nothing had stopped", recovered); got != boot {
		t.Fatalf("the panic that reached the top of the stack = %v, want %q", got, boot)
	}
	if ctx.Err() == nil {
		t.Fatal("the deferred stop returned with the process context still live")
	}
}

// lockIssue holds the issue's owner lock (store.LockOwner) in a transaction of the test's own, as
// another writer of the issue would, and rolls it back when the test ends if the test has not.
func lockIssue(t *testing.T, database *store.Store, key string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if err := store.LockOwner(ctx, holder, store.IssueOwner(key)); err != nil {
		t.Fatalf("lock the issue: %v", err)
	}
	return holder
}

// waitForRenameBehind returns the title change's backend PID once it queues behind holder's
// issue lock. Under the test hooks the PATCH names its transaction, so another writer running the
// same owner-lock statement cannot satisfy this wait. The shared wait sets no bound of its own.
func waitForRenameBehind(t *testing.T, database *store.Store, holder pgx.Tx) uint32 {
	t.Helper()
	return storetest.WaitForSessionBehind(t, database, holder, api.IssuePatchApplicationName, store.OwnerLockStatement)
}

// renameIssue changes the issue's title as the test's login and returns the status Dispatch
// answered. It reports failures rather than ending the test, so a goroutine can call it.
func (p *dispatchProcess) renameIssue(key, title string) (int, error) {
	body, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return 0, err
	}
	answer, err := p.trySend(http.MethodPatch, "/api/v1/issues/"+key, string(body), asUser(dispatchTestLogin))
	if err != nil {
		return 0, err
	}
	return answer.status, nil
}

// A deploy usually finds someone with a document open: the spec tab holds the document's websocket,
// so its room is loaded with an editor connected. The test gives its test-only process a longer
// settle delay than its whole shutdown budget, so only Shutdown can version the edit.
func TestSIGTERMWithAnEditorConnectedSettlesItsDocumentBeforeExit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcessWithSettleDelay(t, database.Pool.Config().ConnString(), 5*time.Minute)
	process.waitHealthy(t)
	_, artifactID := process.createIssue(t)
	editor := process.openEditor(t, artifactID, "before\n")
	// The initial spec is already owed. Its row makes the Shutdown settlement load and settle this
	// room, so wait for the editor's durable update to advance that same row before signalling.
	waitForSettlementOwed(t, database, artifactID, true)
	marked := settlementMarkedAt(t, database, artifactID)
	replaceText(t, editor, "before", "after")
	waitForSettlementMarkedAfter(t, database, artifactID, marked)

	signalled := process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	t.Logf("exited %v after SIGTERM", time.Since(signalled))
	select {
	case <-editor.Ended:
		t.Logf("the editor's connection ended %v after SIGTERM", editor.EndedAt().Sub(signalled))
	case <-testwait.Context(t).Done():
		t.Errorf("the editor's connection was still open after Dispatch exited")
	}
	process.checkSettledAtShutdown(t, database, artifactID)
	number, markdown, authors := latestVersion(t, database, artifactID)
	if number != 2 || markdown != "after\n" || !strings.Contains(authors, `"`+dispatchTestLogin+`"`) {
		t.Errorf("the document's latest version is %d holding %q by %s, want version 2 holding the editor's edit, %q, credited to %s",
			number, markdown, authors, "after\n", dispatchTestLogin)
	}
	for _, line := range strings.Split(process.Output.String(), "\n") {
		if strings.Contains(line, "room="+artifactID) {
			t.Logf("Dispatch logged: %s", line)
		}
	}
}

// quickFillRelease bounds the keyword fill's release of its hold as the process stops
// (DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT, textversions.Config.ReleaseTimeout) in the row below,
// in place of the hold's five-second renewal interval: against quickHTTPDrain it keeps a
// deployment's five seconds against its eleven-second drain, 5 : 11, so on the frozen database the
// release ends inside the drain, as it does in a deployment.
const quickFillRelease = 90 * time.Millisecond

// quickShutdownProbe bounds each health probe by which the shutdown learns that the database has
// stopped answering (DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT) in the row below, in place of the
// health probe's two seconds, with shutdownProbes' pause between two: silentProbes failed probes
// in a row decide it at either length.
const quickShutdownProbe = 120 * time.Millisecond

// A database that stops answering - a failover, a partition - holds every connection waiting on it,
// and closing the pool waits for every connection in use. Here that is an issue create's: it waits
// in Postgres on another writer's lock on its project's row when the relay stops forwarding, so
// whatever Postgres answers it never arrives. HTTP shutdown waits for that request, so the
// document service starts one HTTP drain (quickHTTPDrain here) after the signal, with no document
// to settle: the issue it would create has none yet. The keyword fill runs, as in a deployment, and
// its release of its hold on the frozen database (quickFillRelease here) ends inside that drain; the
// shutdown waits for it (waitBackground) before it probes, so a release that never ended would hold
// the exit until the row's wait for it gives up. Dispatch then gives up on the connection when
// silentProbes health probes in a row, each within quickShutdownProbe here and an eighth of it
// apart, have failed with no connection taken back meanwhile, so it exits instead of being killed,
// and says why. The row waits for the process's exit, and logs the signal's time beside the
// process's WARN lines, each with its own time, so a run reads the time from the signal to the
// drain's line, from it to the warning, and from the warning to the exit. It judges none of those
// spans: the exit, the reap and this test's own scheduling all stretch under load, on a correct
// product.
//
// What the row judges is the moment the stop decides to exit, on the product's own clock
// (requireShutdownDecidesByTheExitDeadline): the same stop, run in this process by shutdown on a
// clocktest.Fake with a deployment's drain and probes, decides once silentProbes probes have failed,
// and must decide by the exit deadline, stopGrace less shutdownExitReserve, which leaves the process
// its reserve to close NATS and exit in before the runtime's kill.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, in requireShutdownDecidesByTheExitDeadline).
func TestSIGTERMWithTheDatabaseUnansweringExitsWithinTheShutdownBudget(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	relay := startDatabaseRelay(t, database.Pool.Config().ConnString())
	process := startDispatchProcessWith(t, relay.url, dispatchOptions{
		Env: map[string]string{
			"DISPATCH_TEST_HTTP_DRAIN":                  quickHTTPDrain.String(),
			"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": quickFillRelease.String(),
			"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT":      quickShutdownProbe.String(),
		},
	})
	process.waitHealthy(t)
	process.call(t, http.MethodPost, "/api/v1/projects", `{"key":"STOP","name":"Shutdown"}`, http.StatusCreated)

	// An issue create takes its number from the project's row, so it queues behind this lock.
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if _, err := holder.Exec(ctx, `select 1 from projects where key = 'STOP' for no key update`); err != nil {
		t.Fatalf("lock the project: %v", err)
	}
	// It is never answered: the process exits with it in flight.
	go func() {
		_, _ = process.trySend(http.MethodPost, "/api/v1/issues", `{"project":"STOP","title":"Never answered"}`, asUser(dispatchTestLogin))
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	storetest.WaitForLockWaiters(t, holder, 1)

	relay.freeze()
	signalled := process.Terminate(t)
	process.WaitExit(t, "SIGTERM with the database unanswering")
	t.Logf("SIGTERM at %s; exited %v after it", signalled.Format(time.RFC3339Nano), time.Since(signalled))
	output := process.Output.String()
	if !strings.Contains(output, `msg="dispatch: settle documents with requests still in flight"`) {
		t.Errorf("the issue create was not in flight when the document service started")
	}
	if !strings.Contains(output, "once the database stopped answering") {
		t.Errorf("Dispatch did not say it exited because the database stopped answering")
	}
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "level=WARN") {
			t.Logf("Dispatch logged: %s", line)
		}
	}
	requireShutdownDecidesByTheExitDeadline(t)
}

// requireShutdownDecidesByTheExitDeadline runs the stop of the row above in this process, on a
// clocktest.Fake, and requires it to decide to exit by the exit deadline that serveUntilStopped
// arms, stopGrace less shutdownExitReserve after the stop begins. A request in flight holds the
// HTTP drain and a connection of the pool shutdown watches, through a relay that has frozen
// (relayedPool), as the issue create holds Dispatch's: the pool pings every connection it hands
// out, so the request's connection is held by a ping the frozen database never answers. shutdown
// runs a deployment's drain (httpDrainBeforeDocuments) and probes (shutdownProbes(0)), every wait
// of both on the fake, and the row moves the fake to each deadline once shutdown has armed it: the
// drain's share, then each probe's bound and the pause after each failed probe but the last. It
// never moves the fake to the document service's timeout, which shutdown arms when the drain's
// share ends and holds until it returns: the service has no room to settle, and returns without
// waiting on it. So the moment shutdown returns is the sum of the waits it armed, which no load
// stretches. The row requires that shutdown had not returned before each of those waits was armed,
// that it returned once the last probe failed, that it returned by the exit deadline, and that it
// said why it exits.
func requireShutdownDecidesByTheExitDeadline(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	pools, relay := relayedPool(t)
	pool := pools.shared
	// A shared connection, opened through the relay before it freezes, for the request to take.
	if _, err := pool.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("open a shared connection through the relay: %v", err)
	}
	pools.documents = docs.New(docs.Deps{Store: &store.Store{Pool: pool}, Dedicated: storetest.Dedicated(t, pool), Events: events.NewBroker()})
	relay.freeze()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the request in flight: %v", err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = pool.Exec(r.Context(), "select 1")
	})}
	// Close cleans up even if the row fails before shutdown starts. Unlike httptest.Server.Close,
	// it does not wait for the handler blocked on the frozen database.
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	go func() {
		// This request fails when the row's cleanup closes the server. Its result is not this
		// row's.
		if response, err := http.Post("http://"+listener.Addr().String()+"/", "text/plain", nil); err == nil {
			_ = response.Body.Close()
		}
	}()
	// Nothing else takes a connection of the shared pool, so one in use is the request's.
	waitForAConnectionInUse(t, pool, "the request in flight taking the shared connection")

	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	// A fixed moment: nothing the shutdown arms on the fake is compared with the wall clock.
	began := time.Date(2026, time.November, 17, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve)
	probes := shutdownProbes(0)
	probes.clock = fake
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(fake, server, pools, func() {}, func() {}, func() {}, nil, httpDrainBeforeDocuments, exitDeadline, probes)
	}()
	// step waits until shutdown has armed a wait due at at, what it is, and moves the fake there; a
	// shutdown that returned first fails the row at once.
	step := func(what string, at time.Time) {
		t.Helper()
		if awaitArmedUnlessReturned(t, fake, done, fmt.Sprintf("the shutdown to arm %s, %v after it began, on the fake clock", what, at.Sub(began)), at) {
			t.Fatalf("the shutdown returned %v after it began, before it armed %s", fake.Now().Sub(began), what)
		}
		fake.Set(at)
	}
	// The request holds the drain for its whole share. The first probe follows the document
	// service's return at once; each probe fails at its bound through the frozen relay, and the
	// pause after it precedes the next.
	at := began.Add(httpDrainBeforeDocuments)
	step("the HTTP drain's share", at)
	for probe := 1; probe <= silentProbes; probe++ {
		if probe > 1 {
			at = at.Add(probes.pause)
			step(fmt.Sprintf("the pause after probe %d", probe-1), at)
		}
		at = at.Add(probes.probeTimeout)
		step(fmt.Sprintf("probe %d's bound", probe), at)
	}
	testwait.Receive(t, fmt.Sprintf("the shutdown's return once probe %d failed", silentProbes), done)
	decided := fake.Now().Sub(began)
	t.Logf("the shutdown decided to exit %v after it began, on its clock", decided)
	if bound := exitDeadline.Sub(began); decided > bound {
		t.Errorf("the shutdown decided to exit %v after it began with the database unanswering, want by %v: stopGrace (%v) less shutdownExitReserve (%v), the reserve the process keeps to close NATS and exit in",
			decided, bound, stopGrace, shutdownExitReserve)
	}
	if !strings.Contains(logged.String(), `msg="dispatch: settle documents with requests still in flight"`) {
		t.Errorf("the request was not in flight when the drain's share ended:\n%s", logged.String())
	}
	requireSaysTheDatabaseStoppedAnswering(t, logged.String(), "the shutdown did not say it exits")
}

// awaitArmedUnlessReturned waits until the code under test has armed a wait due at at on fake, what
// it is, or has returned (returned closed), and reports whether it returned. It reads returned after
// it reads what is armed, so a wait it saw armed is one that code still waits on; its caller fails
// the row at once, with its own text, when the code returned first.
func awaitArmedUnlessReturned(t *testing.T, fake *clocktest.Fake, returned <-chan struct{}, what string, at time.Time) bool {
	t.Helper()
	type reading struct {
		armed    []time.Time
		returned bool
	}
	read := testwait.Until(t, what, func() (reading, bool) {
		armed := fake.Armed()
		select {
		case <-returned:
			return reading{armed: armed, returned: true}, true
		default:
		}
		return reading{armed: armed}, slices.ContainsFunc(armed, at.Equal)
	})
	return read.returned
}

// waitForAConnectionInUse waits until a connection of pool is in use, what it is: the caller's
// taker, where nothing else takes a connection of pool.
func waitForAConnectionInUse(t *testing.T, pool *store.Pool, what string) {
	t.Helper()
	testwait.Until(t, what, func() (store.ConnectionUse, bool) {
		use := store.ConnectionUseOf(pool)
		return use, use.InUse > 0
	})
}

// requireSaysTheDatabaseStoppedAnswering requires one line of logged to say that the stop gives up
// because the database stopped answering, after silentProbes failed probes; didNotSay opens the
// failure. Both must be on the same line, so the text is split here: logtest.Buffer.Lines joins
// every line that holds a substring, and would take the count from another line.
func requireSaysTheDatabaseStoppedAnswering(t *testing.T, logged, didNotSay string) {
	t.Helper()
	failedProbes := fmt.Sprintf("failed_probes=%d", silentProbes)
	if !slices.ContainsFunc(strings.Split(logged, "\n"), func(line string) bool {
		return strings.Contains(line, "once the database stopped answering") && strings.Contains(line, failedProbes)
	}) {
		t.Errorf("%s after %d failed probes because the database stopped answering:\n%s", didNotSay, silentProbes, logged)
	}
}

// relayedPool opens a test database and a store.Pool on it through a databaseRelay, with a health
// pool beside it (healthPurpose) as the shared pool and health pool of processPools, and
// answers a health probe through the relay before it returns, so the health pool holds one
// connection open
// and a probe's failure once the relay freezes is the freeze's. That probe is the health pool's
// first read, and pays its cold dial: it waits for the database's answer up to the test's give-up,
// not within the probe's own bound (store.HealthProbeTimeout), which the rows below test on fakes of
// their own. A database that never answers the dial fails the test on the test database URL's own
// connect_timeout (testdb.WithConnectDeadline), and one that answers the dial but never the read on
// the open connection fails it at the probe's deadline, the test's give-up, with the probe's own
// context.DeadlineExceeded. The shared pool pings every connection it hands out, as pgxpool pings
// one idle for over a second, so a shared connection taken once the relay has frozen is held by a
// ping the frozen database never answers without the test waiting out that second; the health pool
// sends no ping when a connection is taken (store.NewHealthProbe) and waits on its own
// probe statement over the frozen connection. The pools close when the test ends, after the relay
// has closed every connection through them (cleanups run last registered first), so a probe still
// held by the frozen relay holds no close; closing them again after closePool's row closed them
// does nothing.
func relayedPool(t *testing.T) (processPools, *databaseRelay) {
	t.Helper()
	database := storetest.Open(t)
	var pools processPools
	t.Cleanup(func() {
		if pools.health != nil {
			pools.health.Close()
		}
		if pools.shared != nil {
			pools.shared.Close()
		}
	})
	relay := startDatabaseRelay(t, database.Pool.Config().ConnString())
	config, err := store.PoolConfig(relay.url)
	if err == nil {
		err = testpool.Size(config)
	}
	if err != nil {
		t.Fatalf("parse the relay's URL: %v", err)
	}
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return true }
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool through the relay: %v", err)
	}
	// The health pool through the relay, as main declares one beside its shared pool.
	pools.shared = store.NewPool(opened)
	pools.health = newHealthProbe(pools.shared)
	if _, err := pools.health.SchemaVersionOnBy(context.Background(), clock.Real(), clock.DeadlineAt(testwait.GiveUpAt(t))); err != nil {
		t.Fatalf("health probe through the relay: %v", err)
	}
	return pools, relay
}

// A health probe over a connection the health pool already holds open, to a database that has
// stopped answering, ends at the probe's own bound (store.HealthProbeTimeout). That is the warm case
// its doc comment names as production's normal state, and the one nothing else bounds: pgxpool's
// two-minute ConnectTimeout floor covers only a dial, and a /healthz request's context carries no
// deadline. TestHealthzAnswersWhilePostgresStopsAnswering holds the cold case, the probe's first
// dial. The row warms the health connection through the relay (relayedPool), freezes the relay, and
// runs the probe on context.Background(), which sets no deadline, through store.HealthProbe.SchemaVersionOn
// on a clocktest.Fake: /healthz calls SchemaVersionOnBy on clock.Real with the end dispatchHandler
// takes, which main leaves at the zero value, the probe's bound, and the shutdown's probe calls
// SchemaVersionOn on its bounds' clock, which shutdownProbes sets to clock.Real in every process, so
// both callers in a deployment run under the bound the fake holds. The row requires the probe to arm
// its bound and nothing else, to be still waiting on the frozen connection a nanosecond before that
// bound, and to fail with context.DeadlineExceeded once the fake reaches it. A probe that bounds only
// the dial (the two seconds moved into the pool's ConnectTimeout, say) arms nothing on the fake and
// fails the row at testwait's deadline. Its verdict reads no clock
// (dispatch://INFRA-3149/comment/1c8db540-4115-4f10-8655-4ef1cfb6d4e3). The probe waits on its
// schema read over the open connection, as /healthz's probe every few seconds does when the database
// stops answering.
func TestAHealthProbeOverAnOpenConnectionToAFrozenDatabaseEndsAtItsOwnBound(t *testing.T) {
	t.Parallel()
	pools, relay := relayedPool(t)
	relay.freeze()
	start := time.Date(2026, time.November, 28, 7, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	answered := make(chan error, 1)
	go func() {
		_, err := pools.health.SchemaVersionOn(context.Background(), fake)
		answered <- err
	}()
	bound := store.HealthProbeTimeout
	due := start.Add(bound)
	fake.AwaitArmedAt(t, "the health probe's bound on the fake", due)
	fake.Advance(bound - time.Nanosecond)
	if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(due) {
		t.Fatalf("a nanosecond before the probe's own bound the fake holds %v; want the probe's bound %s alone, not yet fired", armed, due.Format(time.RFC3339Nano))
	}
	select {
	case err := <-answered:
		t.Fatalf("the health probe over the open connection to the frozen database returned %v a nanosecond before the probe's own bound", err)
	default:
	}
	fake.Advance(time.Nanosecond)
	if err := testwait.Receive(t, "the health probe's answer once the fake reaches the probe's own bound", answered); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the health probe over the open connection to the frozen database answered %v at the probe's own bound; want context.DeadlineExceeded: the caller set no deadline, so only the store's bound gives it", err)
	}
}

// A connection taken after shutdown saw the pools idle - ygo's persistence worker compacting a room
// as it exits takes one with no deadline - is in use when the pool closes, and closing the pool
// waits for it. On a database that has stopped answering it never comes back, so closePool gives up
// on it by waitUntilIdle's rule, silentProbes failed health probes in a row with no connection taken
// back, and says so, instead of waiting on it until the runtime kills Dispatch. closePool runs
// production's probe and pause, shutdownProbes(0)'s store.HealthProbeTimeout and drainPollInterval,
// with its clock replaced by a clocktest.Fake: the row moves the fake to each pause's end and each
// probe's timeout once closePool has armed it, and the frozen relay holds every probe until the
// fake ends its context. It asserts that closePool waits out a pause before each probe and gives
// each probe the probe's own bound, by the deadline each is armed for; that it had not returned after
// the first and the second failed probe, read once the pause after each was armed, when closePool
// waits on it; that it returned once the third failed; that the late taker's connection never came
// back; and that its warning names the cause and the three failed probes. The probe's own bound on
// each probe is armed on the same fake at the same moment (store.HealthProbe.SchemaVersionOn), so no
// bound on the wall clock can end a probe before the row moves the fake. The pool
// (relayedPool) pings every connection it hands out, so the late taker is held by a ping the frozen
// database never answers.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestClosingThePoolGivesUpOnALateConnectionOnceTheDatabaseStopsAnswering(t *testing.T) {
	ctx := context.Background()
	pools, relay := relayedPool(t)
	pool := pools.shared
	if _, err := pool.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("open a shared connection through the relay: %v", err)
	}

	relay.freeze()
	taken := make(chan error, 1)
	go func() {
		conn, err := pool.Acquire(context.Background())
		if err == nil {
			conn.Release()
		}
		taken <- err
	}()
	waitForAConnectionInUse(t, pool, "the late taker taking the idle shared connection")

	logged := capturedLog(t)
	start := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	bounds := shutdownProbes(0)
	bounds.clock = fake
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		closePool(pools, bounds)
	}()
	// awaitArmed waits until closePool has armed a timer due at at on the fake, with failed probes
	// failed so far; a closePool that returned instead fails the row at once, naming how many probes
	// it gave up after.
	awaitArmed := func(what string, at time.Time, failed int) {
		t.Helper()
		if awaitArmedUnlessReturned(t, fake, returned, what+" armed on the fake clock for "+at.Format(time.RFC3339Nano), at) {
			t.Fatalf("closePool returned after %d failed probes, want it to wait until %d had failed", failed, silentProbes)
		}
	}
	// Each probe comes after a pause of bounds.pause and fails at bounds.probeTimeout through the
	// frozen relay, so the fake moves to each deadline in turn. The pause after the first and the
	// second failed probe, seen armed, is the read that closePool had not returned after them.
	at := start
	for failed := range silentProbes {
		at = at.Add(bounds.pause)
		awaitArmed(fmt.Sprintf("the pause before probe %d", failed+1), at, failed)
		fake.Set(at)
		at = at.Add(bounds.probeTimeout)
		awaitArmed(fmt.Sprintf("probe %d's timeout", failed+1), at, failed)
		fake.Set(at)
	}
	testwait.Receive(t, fmt.Sprintf("closePool's return once probe %d failed", silentProbes), returned)
	select {
	case err := <-taken:
		t.Errorf("the late taker's connection came back (%v), want it held by the frozen database", err)
	default:
	}
	requireSaysTheDatabaseStoppedAnswering(t, logged.String(), "closePool did not say it gave up")
}

// closePool keeps the health probe open while the shared pool's close waits for a connection still
// in use, so a probe that fails then retires its connection and the probes after it answer; the
// health probe's close, closePool's last, refuses later probes and joins every retirement, each
// connection's BeforeClose run once and its cleanup done before closePool returns.
//
//nolint:paralleltest // it holds health probes to wall-clock bounds load could break: the held probe must fail at its 250 ms bound, and the probes after it must answer within one second.
func TestClosingThePoolKeepsTheHealthProbeOpenUntilItsOwnCloseJoinsTheRetirements(t *testing.T) {
	const bound = 250 * time.Millisecond
	gate := storetest.NewStatementGate()
	var hookMu sync.Mutex
	beforeCloseCounts := map[*pgx.Conn]int{}
	var observed []*pgx.Conn

	base := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.BeforeClose = func(conn *pgx.Conn) {
			if !isHealthConn(conn) {
				return
			}
			hookMu.Lock()
			beforeCloseCounts[conn]++
			hookMu.Unlock()
		}
		config.AfterConnect = func(_ context.Context, conn *pgx.Conn) error {
			if isHealthConn(conn) {
				hookMu.Lock()
				observed = append(observed, conn)
				hookMu.Unlock()
			}
			return nil
		}
	})
	database, link := storetest.LinkedStore(t, base, gate)
	health := newHealthProbe(database.Pool)
	t.Cleanup(health.Close)
	ctx := context.Background()

	// Warm health and hold a shared connection so the shared pool's close waits for it while
	// health probes remain available: closePool closes the health probe last.
	if err := health.PingWithin(ctx, time.Second); err != nil {
		t.Fatalf("warm health pool: %v", err)
	}
	sharedConn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire shared connection: %v", err)
	}
	var sharedReleased sync.Once
	releaseShared := func() { sharedReleased.Do(sharedConn.Release) }
	t.Cleanup(releaseShared)

	// closePool's probes run on a fake that the row never moves, so closePool returns only once
	// its worker has closed every pool and joined every retirement, never on failed probes.
	closed := make(chan struct{})
	go func() {
		closePool(processPools{shared: database.Pool, health: health},
			silenceBounds{clock: clocktest.New(time.Now()), probeTimeout: store.HealthProbeTimeout, pause: drainPollInterval})
		close(closed)
	}()
	if err := testwait.Until(t, "the shared pool's close to begin refusing statements", func() (error, bool) {
		_, err := database.Pool.Exec(ctx, "select 2")
		return err, err != nil
	}); err == nil {
		t.Fatal("a statement on the shared pool during closePool answered; want it refused")
	}

	// While the shared pool's close waits for sharedConn, trigger a timed-out health probe that
	// retires its connection and verify concurrent probes recover before closePool finishes.
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "select 1" }, func(_ context.Context, conn *pgx.Conn) {
		t.Cleanup(link.Hold(t, conn))
	})
	if err := health.PingWithin(ctx, bound); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held probe during the shared pool's close wait = %v; want deadline exceeded", err)
	}

	var probesWG sync.WaitGroup
	probeErrs := make(chan error, 4)
	for range 4 {
		probesWG.Add(1)
		go func() {
			defer probesWG.Done()
			probeErrs <- health.PingWithin(ctx, time.Second)
		}()
	}
	probesWG.Wait()
	close(probeErrs)
	for probeErr := range probeErrs {
		if probeErr != nil {
			t.Errorf("concurrent health probe while closePool waited on the shared pool: %v; want nil", probeErr)
		}
	}

	// Now let closePool finish closing the shared pool, the health probe and any retirement.
	releaseShared()
	testwait.Receive(t, "closePool to finish closing health and retirements", closed)

	if err := health.PingWithin(ctx, time.Second); !errors.Is(err, store.ErrPoolClosed) {
		t.Fatalf("health probe after closePool = %v; want ErrPoolClosed", err)
	}

	hookMu.Lock()
	defer hookMu.Unlock()
	if len(observed) < 2 {
		t.Fatalf("observed %d health connections; want at least 2 (warm + replacement)", len(observed))
	}
	for _, conn := range observed {
		select {
		case <-conn.PgConn().CleanupDone():
		default:
			t.Errorf("health connection %p did not finish CleanupDone before closePool returned", conn)
		}
		if got := beforeCloseCounts[conn]; got != 1 {
			t.Errorf("BeforeClose ran %d times on health connection %p; want 1", got, conn)
		}
	}
}

// closePool gives up on a health retirement that outlasts its probes. The health probe's close,
// closePool's last, joins each retirement of a failed health connection (store.HealthProbe.Close),
// and a retirement's BeforeClose hook and cleanup run with no bound of their own. The probes the
// closing health pool refuses fail, so after silentProbes of them closePool returns with the
// retirement still held in BeforeClose, as it returns with any close still waiting once the
// database has stopped answering. A closePool that closed the health probe only after its worker
// returned would wait for the retirement, and the row would fail at testwait's deadline.
func TestClosingThePoolGivesUpOnAHealthRetirementThatOutlastsItsProbes(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	entered, release := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	base := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.BeforeClose = func(conn *pgx.Conn) {
			if isHealthConn(conn) && held.CompareAndSwap(false, true) {
				close(entered)
				<-release
			}
		}
	})
	database, link := storetest.LinkedStore(t, base, gate)
	health := newHealthProbe(database.Pool)
	t.Cleanup(health.Close)
	// Registered after the probe, so it runs before the probe's Close, which joins the retirement.
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	ctx := context.Background()
	if err := health.PingWithin(ctx, time.Second); err != nil {
		t.Fatalf("warm the health connection: %v", err)
	}
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "select 1" }, func(_ context.Context, conn *pgx.Conn) {
		t.Cleanup(link.Hold(t, conn))
	})
	if err := health.PingWithin(ctx, 250*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the held probe answered %v; want context.DeadlineExceeded", err)
	}
	testwait.Receive(t, "the failed health connection's retirement to reach its BeforeClose", entered)

	returned := make(chan struct{})
	go func() {
		closePool(processPools{shared: database.Pool, health: health},
			silenceBounds{clock: clock.Real(), probeTimeout: store.HealthProbeTimeout, pause: time.Millisecond})
		close(returned)
	}()
	testwait.Receive(t, "closePool to return while the health retirement is held in BeforeClose", returned)
	if err := health.PingWithin(ctx, time.Second); !errors.Is(err, store.ErrPoolClosed) {
		t.Fatalf("a health probe after closePool returned answered %v; want store.ErrPoolClosed", err)
	}
}

// isHealthConn reports whether conn is a connection of a health pool (healthPurpose).
func isHealthConn(conn *pgx.Conn) bool {
	return conn.Config().RuntimeParams["application_name"] == healthPurpose.ApplicationName
}

// closePool closes every owner's pools at once: while a feature pool's close waits for a
// connection still held, a GitHub GraphQL slot asked for is refused, and closePool returns only
// once that connection is back.
func TestClosingThePoolRefusesEveryOwnersWorkWhileOneCloseWaits(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	feature := store.NewPurposePool(database.Pool, store.Purpose{Name: "held feature", Size: 1})
	t.Cleanup(feature.Close)
	opened, err := feature.Open()
	if err != nil {
		t.Fatal(err)
	}
	held, err := opened.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(held.Release)
	t.Cleanup(release)
	lanes := ratelimit.NewGraphQLLanes(database.Pool, store.Budget{})
	t.Cleanup(lanes.Close)
	pools := processPools{shared: database.Pool, features: []*store.PurposePool{feature}, githubLanes: lanes, health: healthProbeOf(t, database)}
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		closePool(pools, shutdownProbes(0))
	}()
	// A slot asked for as the close begins can open its lane's pool just before and meet the pool's
	// close at its acquire, which refuses it with an error of the pool's own; the next slot is
	// refused at the open (store.ErrPoolClosed).
	var last error
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the last GraphQL slot asked for answered %v", last)
		}
	})
	testwait.Eventually(t, "a GraphQL slot refused with store.ErrPoolClosed while the feature pool's close waits", func() bool {
		slot, err := lanes.TakeGraphQLSlot(ctx, 7, true)
		if err == nil {
			slot()
		}
		last = err
		return errors.Is(err, store.ErrPoolClosed)
	})
	select {
	case <-returned:
		t.Fatal("closePool returned while the feature pool's connection was still held")
	default:
	}
	release()
	testwait.Receive(t, "closePool's return once the feature pool's connection is back", returned)
}

// databaseRelay forwards Dispatch's database connections to the test's Postgres until frozen, and
// then forwards nothing more in either direction while holding every connection open, as a
// database that has stopped answering does.
type databaseRelay struct {
	url    string
	frozen chan struct{}
	once   sync.Once
}

func (r *databaseRelay) freeze() { r.once.Do(func() { close(r.frozen) }) }

// startDatabaseRelay starts a relay to the database databaseURL names and returns it with url, the
// same URL through the relay.
func startDatabaseRelay(t *testing.T, databaseURL string) *databaseRelay {
	t.Helper()
	target, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the database URL does not parse")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the database relay: %v", err)
	}
	relay := &databaseRelay{frozen: make(chan struct{})}
	done := make(chan struct{})
	var conns sync.WaitGroup
	t.Cleanup(func() {
		close(done)
		_ = listener.Close()
		conns.Wait()
	})
	upstream := target.Host
	through := *target
	through.Host = listener.Addr().String()
	relay.url = through.String()
	forward := func(to, from net.Conn) {
		buffer := make([]byte, 32<<10)
		for {
			n, err := from.Read(buffer)
			select {
			case <-relay.frozen:
				<-done
				return
			default:
			}
			if n > 0 {
				if _, writeErr := to.Write(buffer[:n]); writeErr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	// The accept loop holds a count of its own from before it starts, so each Add it makes comes
	// while the count is above zero and may run beside the cleanup's Wait (sync.WaitGroup).
	conns.Add(1)
	go func() {
		defer conns.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", upstream)
			if err != nil {
				_ = client.Close()
				continue
			}
			conns.Add(2)
			go func() {
				defer conns.Done()
				forward(server, client)
			}()
			go func() {
				defer conns.Done()
				forward(client, server)
			}()
			go func() {
				<-done
				_ = client.Close()
				_ = server.Close()
			}()
		}
	}()
	return relay
}

// checkSettledAtShutdown requires the exited process to have stopped in order with the document's
// owed settlement run and confirmed.
func (p *dispatchProcess) checkSettledAtShutdown(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	output := p.Output.String()
	if code := p.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}
	if strings.Contains(output, "settlement unconfirmed") {
		t.Errorf("the document service could not confirm the owed settlement")
	}
	if !strings.Contains(output, `msg="dispatch: document settled before shutdown" room=`+artifactID) {
		t.Errorf("the document service did not settle the owed document before exiting")
	}
	if settlementOwed(t, database, artifactID) {
		t.Errorf("the document still owes its settlement after the shutdown that ran it")
	}
	if t.Failed() {
		t.Logf("Dispatch's output:\n%s", output)
	}
}

// A process that exits before it is healthy fails its test with the reason at the head of the
// failure, before the whole output. An exit for any reason quotes the output's last lines. An exit
// on a connection Postgres refused for too many clients (SQLSTATE 53300) quotes that line instead
// and names the server's max_connections and the client backends open on it then
// (connectionRefusalCause): the start's guard counts only this binary's Dispatch processes
// (dispatchSlots) and reads only the server's settings, not the slots in use, so a server whose
// slots other clients hold passes it, and the process fails later.
//
//nolint:paralleltest // its verdict reads every client backend of the Postgres server.
func TestAProcessThatExitsBeforeItIsHealthySaysWhy(t *testing.T) {
	exited := func(output, databaseURL string) error {
		logged := &cmdtest.LockedBuffer{}
		_, _ = logged.Write([]byte(output))
		done := make(chan struct{})
		close(done)
		process := &dispatchProcess{Process: &cmdtest.Process{Output: logged, Exited: done}, databaseURL: databaseURL}
		return process.healthy(t)
	}
	// cause is what the failure says before the process's whole output.
	cause := func(err error) string {
		if err == nil {
			t.Fatal("a process that exited passed as healthy")
		}
		head, _, found := strings.Cut(err.Error(), "\n"+dispatchOutputHeading+"\n")
		if !found {
			t.Fatalf("the failure does not set the process's output apart under %q:\n%v", dispatchOutputHeading, err)
		}
		return head
	}

	lines := make([]string, 0, exitCauseLines+3)
	for i := range exitCauseLines + 3 {
		lines = append(lines, fmt.Sprintf(`level=INFO msg="dispatch: step %d"`, i+1))
	}
	head := cause(exited(strings.Join(lines, "\n")+"\n", ""))
	for _, line := range lines[len(lines)-exitCauseLines:] {
		if !strings.Contains(head, line) {
			t.Errorf("the failure of a process that exited does not quote %q, one of its last %d lines:\n%s", line, exitCauseLines, head)
		}
	}
	if earlier := lines[len(lines)-exitCauseLines-1]; strings.Contains(head, earlier) {
		t.Errorf("the failure quotes %q, which is not one of the process's last %d lines:\n%s", earlier, exitCauseLines, head)
	}

	database := storetest.Open(t)
	var allowed string
	if err := database.Pool.QueryRow(context.Background(), "select current_setting('max_connections')").Scan(&allowed); err != nil {
		t.Fatalf("read the server's max_connections: %v", err)
	}
	refused := `level=ERROR msg="dispatch: register this server process" error="probe the database: failed to connect to ` +
		"`user=postgres database=dispatch_test_0`: 127.0.0.1:5432 (127.0.0.1): server error: FATAL: sorry, too many clients already (SQLSTATE " + pgerrcode.TooManyConnections + ")\""
	head = cause(exited(`level=INFO msg="dispatch: starting"`+"\n"+refused+"\n"+`level=INFO msg="dispatch duty: leased pass cut short by shutdown"`+"\n",
		database.Pool.Config().ConnString()))
	for _, want := range []string{"exited before it became healthy", refused, "max_connections=" + allowed, "client backends open"} {
		if !strings.Contains(head, want) {
			t.Errorf("the failure of a process Postgres refused for too many clients does not say %q:\n%s", want, head)
		}
	}
}

// A harness that holds the port hands Dispatch the listening socket and sets neither
// DISPATCH_LISTEN_HOST nor DISPATCH_PORT: Dispatch serves on the socket, at the address the kernel
// chose for it, and says that address in its listening line. Without the socket it would bind
// every interface on 8766.
func TestDispatchServesOnTheListenSocketItInheritsWithNoAddressSet(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Without: []string{"DISPATCH_LISTEN_HOST", "DISPATCH_PORT"},
	})
	if environment := strings.Join(process.Cmd.Env, "\n"); strings.Contains(environment, "DISPATCH_PORT=") || strings.Contains(environment, "DISPATCH_LISTEN_HOST=") {
		t.Fatalf("Dispatch was started with DISPATCH_PORT or DISPATCH_LISTEN_HOST set:\n%s", environment)
	}
	// healthy waits for this line and a 200 from /healthz on the held port.
	process.waitHealthy(t)
	if listening := process.listeningLine(); !strings.Contains(process.Output.String(), listening) {
		t.Errorf("Dispatch did not log %q:\n%s", listening, process.Output.String())
	}
}

// A DISPATCH_LISTEN_FD that names something other than a listening socket refuses startup, naming
// the variable, and Dispatch binds nothing in its place: no DISPATCH_PORT, which here names a port
// the test holds, so a bind would log its failure. The refusal comes before Dispatch reads its
// database, so the test needs none.
func TestDispatchRefusesAListenFDThatIsNotASocketAndBindsNothing(t *testing.T) {
	t.Parallel()
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold the port DISPATCH_PORT names: %v", err)
	}
	t.Cleanup(func() { _ = occupied.Close() })
	notASocket, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cmd := exec.Command(cmdtest.Build(t, "envoy-dispatch", serverTag))
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"DATABASE_URL=postgres://nobody@127.0.0.1:1/never-read",
		"DISPATCH_AGENT_TOKEN=shutdown-test-token",
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_NATS_DISABLED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT=" + strconv.Itoa(occupied.Addr().(*net.TCPAddr).Port),
		"DISPATCH_LISTEN_FD=3",
	}
	cmd.ExtraFiles = []*os.File{notASocket}
	process := cmdtest.Start(t, "Dispatch", cmd)
	process.WaitExit(t, "its start")
	output := process.Output.String()
	if code := cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("Dispatch exited %d, want 1:\n%s", code, output)
	}
	if !strings.Contains(output, `msg="dispatch: resolve boot config"`) || !strings.Contains(output, "DISPATCH_LISTEN_FD=3 is not a socket") {
		t.Errorf("Dispatch did not refuse its boot naming DISPATCH_LISTEN_FD=3 and what is wrong with it:\n%s", output)
	}
	if strings.Contains(output, `msg="dispatch: listen`) {
		t.Errorf("Dispatch bound or served an address in the descriptor's place:\n%s", output)
	}
}

// dispatchTestLogin is the person the test calls the server as, through header identity.
const dispatchTestLogin = "alice"

// dispatchTestAgentToken is the shared agent token (DISPATCH_AGENT_TOKEN) every process a test
// starts trusts: a bearer caller presenting it acts as the session its request body names.
const dispatchTestAgentToken = "shutdown-test-token"

// dispatchProcess is a Dispatch binary a test started, serving on the loopback port port.
type dispatchProcess struct {
	*cmdtest.Process
	port int
	// database is the Postgres database the test gave the process (DATABASE_URL's). The wait
	// for the event feed's events_start needs it to judge a horizon stall, which an event write of
	// that database holds, as the process's own hold past horizontest.OwnHoldBound
	// (live_events_wait_test.go).
	database string
	// databaseURL is the URL the test gave the process (DATABASE_URL). A start that exits before
	// it is healthy reads the server's connection ceiling through it when Postgres refused the
	// process a connection for too many clients (connectionRefusalCause).
	databaseURL string
	// budget is the connection budget the start's guard answered (requireConnectionCeiling), for
	// connectionRefusalCause.
	budget int
}

// outputs is the whole output of each of its processes under the label a failure gives it, read
// when it is printed: a wait that returns it as its reading prints it when it gives up, and no
// attempt copies it.
type outputs []labelledProcess

// labelledProcess is one process of outputs and what a failure calls it.
type labelledProcess struct {
	label   string
	process *dispatchProcess
}

func (o outputs) String() string {
	var text strings.Builder
	for i, one := range o {
		if i > 0 {
			text.WriteString("\n")
		}
		fmt.Fprintf(&text, "%s:\n%s", one.label, one.process.Output.String())
	}
	return text.String()
}

// withOutput is a wait's reading and, after it, the output its failure prints: a process's
// Output, or a pair's buffers. testwait.Until formats its last reading only when it gives up, so
// the output is read once, then, and no attempt of the wait copies it.
type withOutput[T any] struct {
	read   T
	output fmt.Stringer
}

// readWith is read, with output after it, as a wait's reading (withOutput).
func readWith[T any](read T, output fmt.Stringer) withOutput[T] {
	return withOutput[T]{read: read, output: output}
}

func (r withOutput[T]) String() string { return fmt.Sprintf("%+v\n%s", r.read, r.output) }

// dispatchOptions is what a test varies about the Dispatch process it starts. Its zero value is
// the shutdown tests' process: no NATS, no DISPATCH_SIGNING_KEY, the default settle delay.
type dispatchOptions struct {
	// NATSURL is the NATS server the process publishes to and reads its durables from. Empty
	// sets DISPATCH_NATS_DISABLED=1 instead, which is what every test but the multiprocess
	// ones wants: they have no NATS to reach.
	NATSURL string
	// SkipProvision skips the harness's stream and private-projects provisioning.
	SkipProvision bool
	// BindPort makes Dispatch bind this port itself instead of inheriting a listening socket.
	BindPort int
	// SigningKey is DISPATCH_SIGNING_KEY, the HMAC key session cookies are signed with. Empty
	// leaves it unset, so the process writes one of its own into its data dir.
	SigningKey string
	// SettleDelay is DISPATCH_TEST_SETTLE_DELAY; zero leaves the server's own default.
	SettleDelay time.Duration
	// Binary is the envoy-dispatch binary to run. Empty builds the command's own, unstamped
	// (cmdtest.Build); a row whose processes serve given builds builds each once with
	// cmdtest.BuildStamped and runs it here, and the two-build test names an earlier build's
	// binary here (twobuild_test.go).
	Binary string
	// Env overrides and adds to the rows below, by name: a row the caller names wins over the
	// one here, and a name not here is added. It is how a test gives the process a GitHub App,
	// a sign-in issuer or cookie identity without every other test growing those rows.
	Env map[string]string
	// WebDist is DISPATCH_WEB_DIST, the web app the process serves. Empty serves the process's own
	// empty home, which is all a test that loads no page needs.
	WebDist string
	// OwnProcessGroup starts the process in a process group of its own, so a test can stop it
	// with SIGSTOP and resume it without the stop reaching the test's own process group: a
	// kernel that hangs up an orphaned process group holding a stopped process (gVisor does)
	// would otherwise end the test with it.
	OwnProcessGroup bool
	// Without names rows below the process does not get at all, as a deployment that leaves
	// them unset.
	Without []string
}

// startDispatchProcess builds Dispatch and starts it on a loopback port it holds against
// databaseURL, with no NATS and nothing from the caller's environment or home, and kills it when the
// test ends if it still runs. DISPATCH_TEST_HOOKS serves the agent conversation relay in-process,
// as the browser harness does, since there is no NATS to relay it from.
func startDispatchProcess(t *testing.T, databaseURL string) *dispatchProcess {
	return startDispatchProcessWith(t, databaseURL, dispatchOptions{})
}

func startDispatchProcessWithSettleDelay(t *testing.T, databaseURL string, settleDelay time.Duration) *dispatchProcess {
	return startDispatchProcessWith(t, databaseURL, dispatchOptions{SettleDelay: settleDelay})
}

// startDispatchProcessWith starts Dispatch under options: a home of its own, nothing from the
// caller's environment, and a loopback port the kernel chose and the test holds from that moment,
// which the process inherits as DISPATCH_LISTEN_FD and serves on, so no other program can take the
// port before it serves. DISPATCH_PORT names the same port, which Dispatch checks against the socket.
// BindPort instead lets a test prove the process never tries to bind.
// A process whose Env names ENVOY_URL and neither of Dispatch's identity settings presents an
// identity of its own at that listener, as a deployment does: without one Dispatch refuses every
// send (envoy.ErrNoListenerIdentity). Its ENVOY_ACCOUNT_TOKEN_FILE holds any token, since the
// tests' stand-in listeners check no bearer.
func startDispatchProcessWith(t *testing.T, databaseURL string, options dispatchOptions) *dispatchProcess {
	t.Helper()
	// A slot of the lane's server first (dispatchSlots.take): a parallel test waits here for another
	// test's process to exit rather than running more processes than the server is sized for.
	releaseSlot := dispatchSlots.take(t)
	// The server must allow what this process and every other Dispatch process this test binary
	// runs may open (connection_ceiling_test.go), since a server that allows fewer fails later and
	// elsewhere.
	releaseConnections, budget := requireConnectionCeiling(t, databaseURL, options.Binary)
	// The process's own database, for the events_start wait; a URL it cannot serve against is
	// the test's own mistake, not a stall to wait out.
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse the database URL the process is given: %v", err)
	}
	home := t.TempDir()
	binary := options.Binary
	if binary == "" {
		binary = cmdtest.Build(t, "envoy-dispatch", serverTag)
	}
	webDist := options.WebDist
	if webDist == "" {
		webDist = home
	}
	cmd := exec.Command(binary)
	port := options.BindPort
	var held *cmdtest.HeldPort
	if port == 0 {
		held = cmdtest.HoldPort(t)
		port = held.Port
	}
	cmd.Dir = home
	environment := map[string]string{
		"HOME":                             home,
		"XDG_CONFIG_HOME":                  home,
		"XDG_DATA_HOME":                    home,
		"DATABASE_URL":                     databaseURL,
		"DISPATCH_AGENT_TOKEN":             dispatchTestAgentToken,
		"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
		"DISPATCH_LISTEN_HOST":             "127.0.0.1",
		"DISPATCH_PORT":                    strconv.Itoa(port),
		"DISPATCH_WEB_DIST":                webDist,
		"DISPATCH_TEST_HOOKS":              "1",
		// Both thresholds, so the stall warning arrives and repeats inside a test's patience
		// (horizontest.StallWarning, which the events_start wait keys on).
		"DISPATCH_TEST_HORIZON_STALL_AFTER": horizontest.StallWarning.String(),
		"DISPATCH_TEST_HORIZON_WARN_EVERY":  horizontest.StallWarning.String(),
	}
	if options.NATSURL == "" {
		environment["DISPATCH_NATS_DISABLED"] = "1"
	} else {
		environment["NATS_URLS"] = options.NATSURL
		if !options.SkipProvision {
			bustest.ProvisionStream(t, []string{options.NATSURL}, testnatsstream.Settings{})
			_, js := streamCheckBus(t, options.NATSURL)
			if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
				t.Fatalf("provision private-projects bucket: %v", err)
			}
		}
	}
	if options.SigningKey != "" {
		environment["DISPATCH_SIGNING_KEY"] = options.SigningKey
	}
	if options.SettleDelay > 0 {
		environment["DISPATCH_TEST_SETTLE_DELAY"] = options.SettleDelay.String()
	}
	if budget > 0 {
		environment["DISPATCH_TEST_POOL_BUDGET"] = strconv.Itoa(budget)
	}
	_, tokenFile := options.Env["ENVOY_ACCOUNT_TOKEN_FILE"]
	_, googleAudience := options.Env["ENVOY_ACCOUNT_GOOGLE_AUDIENCE"]
	if options.Env["ENVOY_URL"] != "" && !tokenFile && !googleAudience {
		environment["ENVOY_ACCOUNT_TOKEN_FILE"] = writeFile(t, "envoy-account-token", "dispatch-test-account-token\n")
	}
	maps.Copy(environment, options.Env)
	for _, name := range options.Without {
		delete(environment, name)
	}
	cmd.Env = make([]string, 0, len(environment)+1)
	for name, value := range environment {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	if held != nil {
		held.Pass(cmd, "DISPATCH_LISTEN_FD")
	}
	// Sorted, so a failure's process listing and a test's own log read the same whichever run
	// printed them: Go's map iteration order is not.
	slices.Sort(cmd.Env)
	if options.OwnProcessGroup {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	// The process leaves the count and gives back its slot once it has exited and before Exited
	// closes, so a test that waits on Exited and starts another process is counted with this one
	// gone: a row that restarts a process one after another holds one slot at a time, not one per
	// start. A start that fails leaves both at the test's cleanup.
	return &dispatchProcess{Process: cmdtest.StartThen(t, "Dispatch", cmd, func() {
		releaseConnections()
		releaseSlot()
	}), port: port, database: config.Database, databaseURL: databaseURL, budget: budget}
}

func (p *dispatchProcess) url(path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(p.port) + path
}

// listeningLine is the line the process writes once it serves on its own port (shutdown.go), as
// a reader of its output matches it: the message and the address, which is the port this test
// holds.
func (p *dispatchProcess) listeningLine() string {
	return `msg="dispatch: listening" addr=127.0.0.1:` + strconv.Itoa(p.port)
}

// waitHealthy waits for the process to be healthy (healthy), and fails the test when it is not.
func (p *dispatchProcess) waitHealthy(t *testing.T) {
	t.Helper()
	if err := p.healthy(t); err != nil {
		t.Fatal(err)
	}
}

// exitCauseLines is how many of its last output lines the failure of a process that exited before
// it was healthy quotes as the reason, when no line of it is a refusal for too many clients.
const exitCauseLines = 5

// dispatchOutputHeading sets a process's whole output apart from the reason its failure gives.
const dispatchOutputHeading = "Dispatch's output:"

// healthyOrGiveUp is healthy for a caller that writes its own failure: it returns the wait's
// give-up as an error (testwait.InHelper), where healthy fails the test. It waits for the process
// to log that it serves on its own port and for /healthz there to answer 200 while it still runs.
// A failure includes the process's output; for a process that exited, the reason its output gives
// comes first (exitCause). The socket the process inherited is not readiness: the kernel queues
// connections on it from before the process starts, and only the process's listening line says it
// serves them. Nor is an answer once the process has exited, which released the port to whatever
// took it next. The process serves after the SIGTERM handler is installed, so a server that
// answers is one a signal stops in order.
func (p *dispatchProcess) healthyOrGiveUp() error {
	listening := p.listeningLine()
	exited := func() bool {
		select {
		case <-p.Exited:
			return true
		default:
			return false
		}
	}
	ctx := context.Background()
	if deadline, bounded := testwait.MainGiveUpAt(); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	var failed error
	// Each look for the listening line copies the whole output, which a start at scale grows for
	// minutes before it listens, so it looks every 200 ms rather than at the shared wait's pace,
	// and stops looking once it has found the line.
	listened := false
	var nextLook time.Time
	err := testwait.InHelper("dispatchProcess.healthyOrGiveUp", "Dispatch to serve on its own port", func() bool {
		if exited() {
			failed = fmt.Errorf("Dispatch exited before it became healthy. %s\n%s\n%s", p.exitCause(), dispatchOutputHeading, p.Output.String())
			return true
		}
		if !listened {
			now := time.Now()
			if now.Before(nextLook) {
				return false
			}
			nextLook = now.Add(200 * time.Millisecond)
			listened = strings.Contains(p.Output.String(), listening)
		}
		if listened {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url("/healthz"), nil)
			if err != nil {
				failed = err
				return true
			}
			response, err := dispatchTestClient.Do(request)
			if err == nil {
				// A body read to its end puts its connection back in the client's pool before the
				// caller's next request asks for one. Closed unread, Go's transport drains it after
				// Close returns (since Go 1.27), so a request sent at once dials a second
				// connection and is then handed the first: the second joins the pool and never
				// carries a request. Server.Shutdown counts a connection that has sent nothing as
				// busy until it is more than 5 s old, so that one would hold a SIGTERM's HTTP
				// drain for 5 to 6 s.
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
				if response.StatusCode == http.StatusOK && !exited() {
					return true
				}
			}
		}
		return false
	})
	if err != nil {
		return fmt.Errorf("%w\n%s\n%s", err, dispatchOutputHeading, p.Output.String())
	}
	return failed
}

// healthy waits for the process to log that it serves on its own port and for /healthz there to
// answer 200 while the process still runs, and says why it did not, with the process's output;
// for a process that exited, the reason its output gives comes first (exitCause). The socket the
// process inherited is not readiness: the kernel queues connections on it from before the process
// starts, and only the process's listening line says it serves them. Nor is an answer once the
// process has exited, which released the port to whatever took it next. The process serves after
// the SIGTERM handler is installed, so a server that answers is one a signal stops in order. A
// process that exits first ends the wait with that error, which is what the rows about a process
// that never serves read.
func (p *dispatchProcess) healthy(t *testing.T) error {
	t.Helper()
	listening := p.listeningLine()
	exited := func() bool {
		select {
		case <-p.Exited:
			return true
		default:
			return false
		}
	}
	ctx := testwait.Context(t)
	notListening := "no line " + strconv.Quote(listening) + " yet"
	var failed error
	testwait.Until(t, "Dispatch to serve on its own port", func() (withOutput[string], bool) {
		if exited() {
			failed = fmt.Errorf("Dispatch exited before it became healthy. %s\n%s\n%s", p.exitCause(), dispatchOutputHeading, p.Output.String())
			return withOutput[string]{}, true
		}
		if !strings.Contains(p.Output.String(), listening) {
			return readWith(notListening, p.Output), false
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url("/healthz"), nil)
		if err != nil {
			failed = err
			return withOutput[string]{}, true
		}
		response, err := dispatchTestClient.Do(request)
		if err != nil {
			return readWith("GET /healthz: "+err.Error(), p.Output), false
		}
		// A body read to its end puts its connection back in the client's pool before the
		// caller's next request asks for one. Closed unread, Go's transport drains it after
		// Close returns (since Go 1.27), so a request sent at once dials a second connection
		// and is then handed the first: the second joins the pool and never carries a request.
		// Server.Shutdown counts a connection that has sent nothing as busy until it is more
		// than 5 s old, so that one would hold a SIGTERM's HTTP drain for 5 to 6 s.
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		return readWith("/healthz answered "+response.Status, p.Output), response.StatusCode == http.StatusOK && !exited()
	})
	return failed
}

// exitCause is the reason a process that exited before it was healthy gives in its output: the
// first line where Postgres refused it a connection for too many clients, with what the server
// says of its connections now (connectionRefusalCause), or else its last exitCauseLines lines.
func (p *dispatchProcess) exitCause() string {
	output := strings.TrimRight(p.Output.String(), "\n")
	if strings.TrimSpace(output) == "" {
		return "It wrote no output."
	}
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		if store.TextNamesSQLState(line, pgerrcode.TooManyConnections) {
			return connectionRefusalCause(line, p.databaseURL, p.budget)
		}
	}
	last := lines[max(0, len(lines)-exitCauseLines):]
	return fmt.Sprintf("Its last %d line(s):\n%s", len(last), strings.Join(last, "\n"))
}

// waitPromptExit waits for Dispatch to exit after the SIGTERM sent at signalled, and requires it to
// have exited within promptShutdown.
func (p *dispatchProcess) waitPromptExit(t *testing.T, signalled time.Time) {
	t.Helper()
	p.WaitExit(t, "SIGTERM")
	exited := time.Since(signalled)
	t.Logf("exited %v after SIGTERM", exited)
	if exited >= promptShutdown {
		t.Errorf("Dispatch exited %v after SIGTERM, want under %v", exited, promptShutdown)
	}
}

// asUser is the header a signed-in person's request carries (X-Dispatch-User, which these
// processes trust).
func asUser(login string) http.Header {
	return http.Header{"X-Dispatch-User": {login}}
}

// asKeyed is login's header for a write sent under an idempotency key, as the dashboard sends
// one.
func asKeyed(login, key string) http.Header {
	header := asUser(login)
	header.Set("Idempotency-Key", key)
	return header
}

// httpAnswer is one answer of a process's API.
type httpAnswer struct {
	status int
	header http.Header
	body   []byte
}

// code is the answer's error code ({"code": ...}), or "" for an answer that names none.
func (a httpAnswer) code() string {
	var coded struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(a.body, &coded)
	return coded.Code
}

func (a httpAnswer) String() string {
	return fmt.Sprintf("%d %s", a.status, strings.TrimSpace(string(a.body)))
}

// call sends body as the test's login and requires status, returning the response body.
func (p *dispatchProcess) call(t *testing.T, method, path, body string, status int) []byte {
	t.Helper()
	answer, err := p.tryCall(method, path, body, status)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

// tryCall is call for a goroutine other than the test's: it answers a transport error, or a status
// other than status with the body, as its error, and never fails the test.
func (p *dispatchProcess) tryCall(method, path, body string, status int) ([]byte, error) {
	answer, err := p.trySend(method, path, body, asUser(dispatchTestLogin))
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if answer.status != status {
		return nil, fmt.Errorf("%s %s: status %d, want %d: %s", method, path, answer.status, status, answer.body)
	}
	return answer.body, nil
}

// send is trySend on the test's goroutine: a process it cannot reach fails the test.
func (p *dispatchProcess) send(t *testing.T, method, path, body string, header http.Header) httpAnswer {
	t.Helper()
	answer, err := p.trySend(method, path, body, header)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return answer
}

// dispatchTestClient sends the package's shared requests to the Dispatch processes its tests start
// (dispatchProcess's health waits and trySend, the merge bot proof's own requests) on a transport of
// its own. httptest.Server.Close closes http.DefaultTransport's idle connections, and the package's
// parallel tests close their servers beside these requests, which an answer with no body would meet
// as "CloseIdleConnections called"
// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md). Its transport is a
// clone of the default, made before TestMain runs.
var dispatchTestClient = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}

// trySend sends body to path as JSON, under header, and answers whatever the process answers. It
// never fails the test, so a goroutine may call it.
func (p *dispatchProcess) trySend(method, path, body string, header http.Header) (httpAnswer, error) {
	request, err := http.NewRequest(method, p.url(path), strings.NewReader(body))
	if err != nil {
		return httpAnswer{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	for name, values := range header {
		request.Header[name] = values
	}
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return httpAnswer{}, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return httpAnswer{}, err
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: answer}, nil
}

// createIssue creates a project and an issue whose spec is one word, returning the issue's key and
// its spec document's id.
func (p *dispatchProcess) createIssue(t *testing.T) (key, artifactID string) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/projects", `{"key":"STOP","name":"Shutdown"}`, http.StatusCreated)
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	created := p.call(t, http.MethodPost, "/api/v1/issues", `{"project":"STOP","title":"Settle at shutdown","spec":"before"}`, http.StatusCreated)
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" || issue.PrimaryArtifactID == "" {
		t.Fatalf("create issue: %v: %s", err, created)
	}
	return issue.Key, issue.PrimaryArtifactID
}

// editOwingSettlement edits the document and requires the edit to have left it owing a settlement.
func (p *dispatchProcess) editOwingSettlement(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
		`{"ops":[{"op":"replace","find":"before","with":"after"}]}`, http.StatusOK)
	if !settlementOwed(t, database, artifactID) {
		t.Fatalf("the edit left no pending-settlement row, so the signal would find nothing owed:\n%s", p.Output.String())
	}
}

// streamEnd is when a socket stopped and the read error that stopped it.
type streamEnd struct {
	at  time.Time
	err error
}

// openLiveEvents opens GET /ws/live as a signed-in tab does and subscribes it to the event feed,
// from the head, returning once Dispatch has started the subscription (its events_start frame) with
// the socket the feed's frames arrive on. The frame is behind the event horizon, so the wait for it
// is the server's own stall warning rather than a deadline (live_events_wait_test.go). The socket
// closes when the test ends.
func (p *dispatchProcess) openLiveEvents(t *testing.T) *gws.Conn {
	t.Helper()
	conn, response, err := gws.DefaultDialer.Dial("ws://127.0.0.1:"+strconv.Itoa(p.port)+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", http.Header{
		"X-Dispatch-User": {dispatchTestLogin},
	})
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open the live socket: %v (%s)", err, status)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": "events", "view": map[string]string{"kind": "events"}}); err != nil {
		t.Fatalf("subscribe the live socket to the event feed: %v", err)
	}
	p.waitEventsStart(t, conn, "events")
	return conn
}

// watchAgent subscribes conn, a live socket, to session's agent view, as an agent's page does,
// returning once Dispatch has answered whether the session is responding (the view's first frame).
func (p *dispatchProcess) watchAgent(t *testing.T, conn *gws.Conn, session string) {
	t.Helper()
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": "agent", "view": map[string]string{"kind": "agent", "session_id": session}}); err != nil {
		t.Fatalf("subscribe the live socket to the agent view: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		// An event frame's event is an object, an agent frame's a string, so it is read raw.
		var frame struct {
			Type, Sub string
			Event     json.RawMessage
		}
		if err := conn.ReadJSON(&frame); err != nil {
			t.Fatalf("read the agent view's responder: %v\n%s", err, p.Output.String())
		}
		if frame.Type == "agent" && frame.Sub == "agent" && string(frame.Event) == `"responder"` {
			break
		}
		if frame.Type != "heartbeat" && frame.Type != "event" {
			t.Fatalf("the live socket answered the agent view's subscribe with a %s frame, want its responder", frame.Type)
		}
	}
	_ = conn.SetReadDeadline(time.Time{})
}

// socketEnd reads conn until it ends, reporting when and how on the returned channel.
func socketEnd(conn *gws.Conn) <-chan streamEnd {
	ended := make(chan streamEnd, 1)
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				ended <- streamEnd{at: time.Now(), err: err}
				return
			}
		}
	}()
	return ended
}

// openEditor connects a signed-in spec tab to the document at the schema version the dashboard
// presents, so the room takes its edits, and returns once the editor's copy renders want.
func (p *dispatchProcess) openEditor(t *testing.T, artifactID, want string) *docstest.Peer {
	t.Helper()
	return p.openEditorAs(t, dispatchTestLogin, artifactID, want)
}

// openEditorAs is openEditor for login, the person the tab is signed in as (X-Dispatch-User, the
// identity these processes trust).
func (p *dispatchProcess) openEditorAs(t *testing.T, login, artifactID, want string) *docstest.Peer {
	t.Helper()
	editor := docstest.Dial(t, p.documentURL(artifactID), http.Header{"X-Dispatch-User": []string{login}}, artifactID, crdt.New())
	if _, err := editor.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
		t.Fatalf("authenticate %s's editor: %v:\n%s", login, err, p.Output.String())
	}
	if err := editor.AwaitText(t, markdown, want); err != nil {
		t.Fatalf("%v:\n%s", err, p.Output.String())
	}
	return editor
}

// documentURL is the address of the document's socket on this process, at the schema version the
// dashboard presents.
func (p *dispatchProcess) documentURL(artifactID string) string {
	return "ws://127.0.0.1:" + strconv.Itoa(p.port) + "/ws/doc/" + artifactID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
}

// markdown renders the editor's copy of the document, read under its lock while the room's updates
// apply, or "" while the copy holds no document it can render.
func markdown(editor *docstest.Peer) string {
	return renderDocument(editor.Doc)
}

// renderDocument renders doc's Proof document, read under its lock, or "" while doc holds no
// document it can render.
func renderDocument(doc *crdt.Doc) string {
	fragment := doc.GetXmlFragment("prosemirror")
	var rendered string
	doc.Transact(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			return
		}
		rendered, _ = pmdoc.Render(tree)
	}, nil)
	return rendered
}

// replaceText types replacement over the first paragraph's text, old, in one keystroke's
// transaction, and sends the room the update it made.
func replaceText(t *testing.T, editor *docstest.Peer, old, replacement string) {
	t.Helper()
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := editor.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		if len(tree.Children) == 0 || len(tree.Children[0].Children) != 1 || tree.Children[0].Children[0].Text != old {
			changeErr = errors.New("the document's first paragraph does not hold only " + old)
			return
		}
		tree.Children[0].Children[0].Text = replacement
		changeErr = pmdoc.Update(txn, fragment, tree)
	}); err != nil || changeErr != nil {
		t.Fatalf("the editor's edit: %v %v", err, changeErr)
	}
}

// settlementOwed reports whether the document's pending-settlement row is there.
func settlementOwed(t *testing.T, database *store.Store, artifactID string) bool {
	t.Helper()
	var owed bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from doc_settlements_pending where artifact_id = $1)`, artifactID,
	).Scan(&owed); err != nil {
		t.Fatalf("read the pending settlement: %v", err)
	}
	return owed
}

func settlementMarkedAt(t *testing.T, database *store.Store, artifactID string) time.Time {
	t.Helper()
	var marked time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select marked_at from doc_settlements_pending where artifact_id = $1`, artifactID,
	).Scan(&marked); err != nil {
		t.Fatalf("read the pending settlement marker: %v", err)
	}
	return marked
}

// waitForSettlementMarkedAfter waits for the editor's durable update to advance the pending
// settlement marker past before. On failure it reports the last marker read.
func waitForSettlementMarkedAfter(t *testing.T, database *store.Store, artifactID string, before time.Time) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the pending settlement marker for %s to advance past %s", artifactID, before), func() (time.Time, bool) {
		marked := settlementMarkedAt(t, database, artifactID)
		return marked, marked.After(before)
	})
}

// waitForSettlementOwed waits for the document's pending-settlement row to be there, or gone.
func waitForSettlementOwed(t *testing.T, database *store.Store, artifactID string, owed bool) {
	t.Helper()
	testwait.Until(t, "the document's pending-settlement row to be "+map[bool]string{true: "there", false: "gone"}[owed], func() (bool, bool) {
		held := settlementOwed(t, database, artifactID)
		return held, held == owed
	})
}

// latestVersion is the number, markdown and authors (JSON) of the document's latest version.
func latestVersion(t *testing.T, database *store.Store, artifactID string) (int, string, string) {
	t.Helper()
	var number int
	var markdown, authors string
	if err := database.Pool.QueryRow(context.Background(), `
		select number, coalesce(markdown, ''), authors::text
		from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&number, &markdown, &authors); err != nil {
		t.Fatalf("read the document's latest version: %v", err)
	}
	return number, markdown, authors
}
