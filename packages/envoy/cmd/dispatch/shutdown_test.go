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
	"path/filepath"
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

	"github.com/sjawhar/envoy/dispatchlog"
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

const promptShutdown = 3 * time.Second

const stagedPastTheRun = 24 * time.Hour

const quickHTTPDrain = 200 * time.Millisecond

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
	service := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	deadline, err := serveUntilStopped(ctx, stop, server, startServing(stop, server, listener), service, database.Pool,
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
		if !gws.IsCloseError(ended.err, gws.CloseServiceRestart) {
			t.Errorf("%s ended with %v, want the server to close it with 1012", name, ended.err)
		}
	}
	if process.logged(logLine("dispatch: shutdown")) || strings.Contains(process.Output.String(), "requests still in flight") {
		t.Errorf("HTTP shutdown did not drain before the document service started")
	}
	process.checkSettledAtShutdown(t, database, artifactID)
}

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
		_, _ = process.renameIssue(key, "Renamed")
	}()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	titlePID := waitForRenameBehind(t, database, holder)
	t.Logf("the title change queued behind the issue lock %v after the edit", time.Since(edited))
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
	process.awaitLog(t, logLine("dispatch: settle documents with requests still in flight"))
	t.Logf("the document service started with the request in flight %v after SIGTERM", time.Since(signalled))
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
	process.awaitLog(t, logLine("dispatch: settle documents with requests still in flight"))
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
					return
				}
			}
			_, _ = w.Write([]byte(`{"event_id":"envelope-` + sessionID + `","recipient":"` + sessionID + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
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
					return
				}
			}
			_, _ = w.Write([]byte(`{"event_id":"envelope-` + request.TargetSession + `","recipient":"` + request.TargetSession + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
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
	documentService := docs.New(docs.Deps{Store: database, Events: broker})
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
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		releaseOnce()
		testwait.Receive(t, "shutdown to return once the row let its delivery work end", done)
	})
	go func() {
		defer close(done)
		shutdown(clock.Real(), server.Config, documentService, database.Pool, func() {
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
	documentService := docs.New(docs.Deps{Store: database, Events: broker})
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

	outboxPool, err := database.Pool.Outbox()
	if err != nil {
		t.Fatalf("open the outbox's pool: %v", err)
	}
	publisher := &stallingPublisher{entered: make(chan struct{}), release: make(chan struct{})}
	released := sync.OnceFunc(func() { close(publisher.release) })
	defer released()
	box := outbox.New(outbox.Deps{Store: &store.Store{Pool: outboxPool}, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener})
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
	began := time.Date(2026, time.November, 17, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve)
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(fake, server.Config, documentService, database.Pool, background.Wait, func() {}, func() {}, outboxStopped, httpDrainBeforeDocuments, exitDeadline, shutdownProbes(0))
	}()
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
	documentService := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	began := time.Date(2026, time.November, 17, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve - time.Second)
	outboxStopped := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(fake, server.Config, documentService, database.Pool, func() {}, func() {}, func() {}, outboxStopped, httpDrainBeforeDocuments, exitDeadline, shutdownProbes(0))
	}()
	fake.AwaitArmedAt(t, "shutdown's wait for the outbox at the earlier exit deadline", exitDeadline)
	select {
	case <-done:
		t.Fatal("shutdown returned before its wait for the outbox reached the exit deadline, with the outbox not stopped")
	default:
	}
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

func intakeLeasesOf(t *testing.T, pool *store.Pool) delivery.IntakeLeases {
	t.Helper()
	callers, err := pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	return leases
}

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
	documentService := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	served := make(chan error, 1)
	go func() {
		server := &http.Server{Handler: http.NotFoundHandler()}
		_, err := serveUntilStopped(ctx, cancel, server, startServing(cancel, server, listener), documentService,
			database.Pool, func(time.Time) {}, func() {}, stopIntakes, func() {}, nil, nil, httpDrainBeforeDocuments, shutdownProbes(0))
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

func waitForRenameBehind(t *testing.T, database *store.Store, holder pgx.Tx) uint32 {
	t.Helper()
	return storetest.WaitForSessionBehind(t, database, holder, api.IssuePatchApplicationName, store.OwnerLockStatement)
}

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
	for _, line := range process.serverLines() {
		if room, _ := line.Field("room"); room == artifactID {
			t.Logf("Dispatch logged: %s", line.Raw)
		}
	}
}

const quickFillRelease = 90 * time.Millisecond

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

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if _, err := holder.Exec(ctx, `select 1 from projects where key = 'STOP' for no key update`); err != nil {
		t.Fatalf("lock the project: %v", err)
	}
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
	if !process.logged(logLine("dispatch: settle documents with requests still in flight")) {
		t.Errorf("the issue create was not in flight when the document service started")
	}
	if !strings.Contains(process.Output.String(), "once the database stopped answering") {
		t.Errorf("Dispatch did not say it exited because the database stopped answering")
	}
	for _, line := range process.serverLines() {
		if line.Level == "WARNING" {
			t.Logf("Dispatch logged: %s", line.Raw)
		}
	}
	requireShutdownDecidesByTheExitDeadline(t)
}

func requireShutdownDecidesByTheExitDeadline(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	pool, relay := relayedPool(t)
	if _, err := pool.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("open a shared connection through the relay: %v", err)
	}
	documentService := docs.New(docs.Deps{Store: &store.Store{Pool: pool}, Events: events.NewBroker()})
	relay.freeze()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the request in flight: %v", err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = pool.Exec(r.Context(), "select 1")
	})}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	go func() {
		if response, err := http.Post("http://"+listener.Addr().String()+"/", "text/plain", nil); err == nil {
			_ = response.Body.Close()
		}
	}()
	waitForAConnectionInUse(t, pool, "the request in flight taking the shared connection")

	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	began := time.Date(2026, time.November, 17, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve)
	probes := shutdownProbes(0)
	probes.clock = fake
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(fake, server, documentService, pool, func() {}, func() {}, func() {}, nil, httpDrainBeforeDocuments, exitDeadline, probes)
	}()
	step := func(what string, at time.Time) {
		t.Helper()
		if awaitArmedUnlessReturned(t, fake, done, fmt.Sprintf("the shutdown to arm %s, %v after it began, on the fake clock", what, at.Sub(began)), at) {
			t.Fatalf("the shutdown returned %v after it began, before it armed %s", fake.Now().Sub(began), what)
		}
		fake.Set(at)
	}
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

func waitForAConnectionInUse(t *testing.T, pool *store.Pool, what string) {
	t.Helper()
	testwait.Until(t, what, func() (store.ConnectionUse, bool) {
		use := pool.Use()
		return use, use.InUse > 0
	})
}

func requireSaysTheDatabaseStoppedAnswering(t *testing.T, logged, didNotSay string) {
	t.Helper()
	failedProbes := fmt.Sprintf("failed_probes=%d", silentProbes)
	if !slices.ContainsFunc(strings.Split(logged, "\n"), func(line string) bool {
		return strings.Contains(line, "once the database stopped answering") && strings.Contains(line, failedProbes)
	}) {
		t.Errorf("%s after %d failed probes because the database stopped answering:\n%s", didNotSay, silentProbes, logged)
	}
}

func relayedPool(t *testing.T) (*store.Pool, *databaseRelay) {
	t.Helper()
	database := storetest.Open(t)
	var pool *store.Pool
	t.Cleanup(func() {
		if pool != nil {
			pool.Close()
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
	pool = store.NewPool(opened)
	if _, err := pool.HealthyOnBy(context.Background(), clock.Real(), clock.DeadlineAt(testwait.GiveUpAt(t))); err != nil {
		t.Fatalf("health probe through the relay: %v", err)
	}
	return pool, relay
}

// A health probe over a connection the health pool already holds open, to a database that has
// stopped answering, ends at the store's own bound (store.HealthProbeTimeout). That is the warm case
// its doc comment names as production's normal state, and the one nothing else bounds: pgxpool's
// two-minute ConnectTimeout floor covers only a dial, and a /healthz request's context carries no
// deadline. TestHealthzAnswersWhilePostgresStopsAnswering holds the cold case, the probe's first
// dial. The row warms the health connection through the relay (relayedPool), freezes the relay, and
// runs the probe on context.Background(), which sets no deadline, through store.Pool.HealthyOn on a
// clocktest.Fake: /healthz calls HealthyOnBy on clock.Real with the end dispatchHandler takes, which
// main leaves at the zero value, the store's bound, and the shutdown's probe calls HealthyOn on its
// bounds' clock, which shutdownProbes sets to clock.Real in every process, so both callers in a
// deployment run under the bound the fake holds. The row requires the probe to arm the store's
// bound and nothing else, to be still waiting on the frozen connection a nanosecond before that
// bound, and to fail with context.DeadlineExceeded once the fake reaches it. A store that bounds
// only the dial (the two seconds moved into the pool's ConnectTimeout, say) arms nothing on the
// fake and fails the row at testwait's deadline. Its
// verdict reads no clock (dispatch://INFRA-3149/comment/1c8db540-4115-4f10-8655-4ef1cfb6d4e3). The
// probe waits on its schema read over the open connection, as /healthz's probe every few seconds
// does when the database stops answering.
func TestAHealthProbeOverAnOpenConnectionToAFrozenDatabaseEndsAtTheStoresBound(t *testing.T) {
	t.Parallel()
	pool, relay := relayedPool(t)
	relay.freeze()
	start := time.Date(2026, time.November, 28, 7, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	answered := make(chan error, 1)
	go func() {
		_, err := pool.HealthyOn(context.Background(), fake)
		answered <- err
	}()
	bound := store.HealthProbeTimeout
	due := start.Add(bound)
	fake.AwaitArmedAt(t, "the health probe's bound on the fake", due)
	fake.Advance(bound - time.Nanosecond)
	if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(due) {
		t.Fatalf("a nanosecond before the store's bound the fake holds %v; want the probe's bound %s alone, not yet fired", armed, due.Format(time.RFC3339Nano))
	}
	select {
	case err := <-answered:
		t.Fatalf("the health probe over the open connection to the frozen database returned %v a nanosecond before the store's bound", err)
	default:
	}
	fake.Advance(time.Nanosecond)
	if err := testwait.Receive(t, "the health probe's answer once the fake reaches the store's bound", answered); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the health probe over the open connection to the frozen database answered %v at the store's bound; want context.DeadlineExceeded: the caller set no deadline, so only the store's bound gives it", err)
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
// each probe the store's bound, by the deadline each is armed for; that it had not returned after
// the first and the second failed probe, read once the pause after each was armed, when closePool
// waits on it; that it returned once the third failed; that the late taker's connection never came
// back; and that its warning names the cause and the three failed probes. The store's own bound on
// each probe is armed on the same fake at the same moment (store.Pool.HealthyOn), so no bound on
// the wall clock can end a probe before the row moves the fake. The pool
// (relayedPool) pings every connection it hands out, so the late taker is held by a ping the frozen
// database never answers.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestClosingThePoolGivesUpOnALateConnectionOnceTheDatabaseStopsAnswering(t *testing.T) {
	ctx := context.Background()
	pool, relay := relayedPool(t)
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
		closePool(pool, bounds)
	}()
	awaitArmed := func(what string, at time.Time, failed int) {
		t.Helper()
		if awaitArmedUnlessReturned(t, fake, returned, what+" armed on the fake clock for "+at.Format(time.RFC3339Nano), at) {
			t.Fatalf("closePool returned after %d failed probes, want it to wait until %d had failed", failed, silentProbes)
		}
	}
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

type databaseRelay struct {
	url    string
	frozen chan struct{}
	once   sync.Once
}

func (r *databaseRelay) freeze() { r.once.Do(func() { close(r.frozen) }) }

func startDatabaseRelay(t *testing.T, databaseURL string) *databaseRelay {
	t.Helper()
	target, err := url.Parse(databaseURL)
	if err != nil {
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

func (p *dispatchProcess) checkSettledAtShutdown(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	output := p.Output.String()
	if code := p.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("Dispatch exited %d after SIGTERM, want 0", code)
	}
	if strings.Contains(output, "settlement unconfirmed") {
		t.Errorf("the document service could not confirm the owed settlement")
	}
	if !p.logged(logLine("dispatch: document settled before shutdown", "room", artifactID)) {
		t.Errorf("the document service did not settle the owed document before exiting")
	}
	if settlementOwed(t, database, artifactID) {
		t.Errorf("the document still owes its settlement after the shutdown that ran it")
	}
	if t.Failed() {
		t.Logf("Dispatch's output:\n%s", output)
	}
}

func serverLinesFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "logtest", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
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
	process.waitHealthy(t)
	if !process.logged(process.listeningLine()) {
		t.Errorf("Dispatch did not log %s:\n%s", process.listeningLine(), process.Output.String())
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
	process := &dispatchProcess{Process: cmdtest.Start(t, "Dispatch", cmd)}
	process.WaitExit(t, "its start")
	output := process.Output.String()
	if code := cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("Dispatch exited %d, want 1:\n%s", code, output)
	}
	if !process.logged(logLine("dispatch: resolve boot config").holding("error", "DISPATCH_LISTEN_FD=3 is not a socket")) {
		t.Errorf("Dispatch did not refuse its boot naming DISPATCH_LISTEN_FD=3 and what is wrong with it:\n%s", output)
	}
	if process.logged(logLineStarting("dispatch: listen")) {
		t.Errorf("Dispatch bound or served an address in the descriptor's place:\n%s", output)
	}
}

const dispatchTestLogin = "alice"

const dispatchTestAgentToken = "shutdown-test-token"

type dispatchProcess struct {
	*cmdtest.Process
	port         int
	database     string
	databaseURL  string
	budget       int
	earlierBuild bool
}

type outputs []labelledProcess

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

type withOutput[T any] struct {
	read   T
	output fmt.Stringer
}

func readWith[T any](read T, output fmt.Stringer) withOutput[T] {
	return withOutput[T]{read: read, output: output}
}

func (r withOutput[T]) String() string { return fmt.Sprintf("%+v\n%s", r.read, r.output) }

type dispatchOptions struct {
	NATSURL         string
	SkipProvision   bool
	BindPort        int
	SigningKey      string
	SettleDelay     time.Duration
	Binary          string
	EarlierBuild    bool
	Env             map[string]string
	WebDist         string
	OwnProcessGroup bool
	Without         []string
}

func startDispatchProcess(t *testing.T, databaseURL string) *dispatchProcess {
	return startDispatchProcessWith(t, databaseURL, dispatchOptions{})
}

func startDispatchProcessWithSettleDelay(t *testing.T, databaseURL string, settleDelay time.Duration) *dispatchProcess {
	return startDispatchProcessWith(t, databaseURL, dispatchOptions{SettleDelay: settleDelay})
}

func startDispatchProcessWith(t *testing.T, databaseURL string, options dispatchOptions) *dispatchProcess {
	t.Helper()
	releaseSlot := dispatchSlots.take(t)
	releaseConnections, budget := requireConnectionCeiling(t, databaseURL, options.Binary)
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
		"HOME":                              home,
		"XDG_CONFIG_HOME":                   home,
		"XDG_DATA_HOME":                     home,
		"DATABASE_URL":                      databaseURL,
		"DISPATCH_AGENT_TOKEN":              dispatchTestAgentToken,
		"DISPATCH_IDENTITY":                 "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":  "1",
		"DISPATCH_LISTEN_HOST":              "127.0.0.1",
		"DISPATCH_PORT":                     strconv.Itoa(port),
		"DISPATCH_WEB_DIST":                 webDist,
		"DISPATCH_TEST_HOOKS":               "1",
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
	slices.Sort(cmd.Env)
	if options.OwnProcessGroup {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	return &dispatchProcess{Process: cmdtest.StartThen(t, "Dispatch", cmd, func() {
		releaseConnections()
		releaseSlot()
	}), port: port, database: config.Database, databaseURL: databaseURL, budget: budget, earlierBuild: options.EarlierBuild}
}

func (p *dispatchProcess) url(path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(p.port) + path
}

const listeningMessage = "dispatch: listening"

func listeningAddress(output string) (string, bool) {
	end := strings.LastIndexByte(output, '\n')
	if end < 0 {
		return "", false
	}
	for raw := range strings.SplitSeq(output[:end], "\n") {
		if !strings.Contains(raw, listeningMessage) {
			continue
		}
		for _, read := range []func(string) (dispatchlog.Line, error){dispatchlog.TextLine, dispatchlog.CloudLine} {
			if line, err := read(raw); err == nil && line.Message == listeningMessage {
				return line.Field("addr")
			}
		}
	}
	return "", false
}

func (p *dispatchProcess) address() string {
	return "127.0.0.1:" + strconv.Itoa(p.port)
}

func (p *dispatchProcess) listening() bool {
	address, found := listeningAddress(p.Output.String())
	return found && address == p.address()
}

func (p *dispatchProcess) listeningLine() lineWant {
	return logLine(listeningMessage, "addr", p.address())
}

func (p *dispatchProcess) waitHealthy(t *testing.T) {
	t.Helper()
	if err := p.healthy(t); err != nil {
		t.Fatal(err)
	}
}

const exitCauseLines = 5

const dispatchOutputHeading = "Dispatch's output:"

func (p *dispatchProcess) healthyOrGiveUp() error {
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
			listened = p.listening()
		}
		if listened {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url("/healthz"), nil)
			if err != nil {
				failed = err
				return true
			}
			response, err := dispatchTestClient.Do(request)
			if err == nil {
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
	notListening := "no line of " + listening.String() + " yet"
	var failed error
	testwait.Until(t, "Dispatch to serve on its own port", func() (withOutput[string], bool) {
		if exited() {
			failed = fmt.Errorf("Dispatch exited before it became healthy. %s\n%s\n%s", p.exitCause(), dispatchOutputHeading, p.Output.String())
			return withOutput[string]{}, true
		}
		if !p.listening() {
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
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		return readWith("/healthz answered "+response.Status, p.Output), response.StatusCode == http.StatusOK && !exited()
	})
	return failed
}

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

func (p *dispatchProcess) waitPromptExit(t *testing.T, signalled time.Time) {
	t.Helper()
	p.WaitExit(t, "SIGTERM")
	exited := time.Since(signalled)
	t.Logf("exited %v after SIGTERM", exited)
	if exited >= promptShutdown {
		t.Errorf("Dispatch exited %v after SIGTERM, want under %v", exited, promptShutdown)
	}
}

func asUser(login string) http.Header {
	return http.Header{"X-Dispatch-User": {login}}
}

func asKeyed(login, key string) http.Header {
	header := asUser(login)
	header.Set("Idempotency-Key", key)
	return header
}

type httpAnswer struct {
	status int
	header http.Header
	body   []byte
}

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

func (p *dispatchProcess) call(t *testing.T, method, path, body string, status int) []byte {
	t.Helper()
	answer, err := p.tryCall(method, path, body, status)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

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

func (p *dispatchProcess) send(t *testing.T, method, path, body string, header http.Header) httpAnswer {
	t.Helper()
	answer, err := p.trySend(method, path, body, header)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return answer
}

var dispatchTestClient = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}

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

func (p *dispatchProcess) editOwingSettlement(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
		`{"ops":[{"op":"replace","find":"before","with":"after"}]}`, http.StatusOK)
	if !settlementOwed(t, database, artifactID) {
		t.Fatalf("the edit left no pending-settlement row, so the signal would find nothing owed:\n%s", p.Output.String())
	}
}

type streamEnd struct {
	at  time.Time
	err error
}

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

func (p *dispatchProcess) watchAgent(t *testing.T, conn *gws.Conn, session string) {
	t.Helper()
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": "agent", "view": map[string]string{"kind": "agent", "session_id": session}}); err != nil {
		t.Fatalf("subscribe the live socket to the agent view: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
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

func (p *dispatchProcess) openEditor(t *testing.T, artifactID, want string) *docstest.Peer {
	t.Helper()
	return p.openEditorAs(t, dispatchTestLogin, artifactID, want)
}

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

func (p *dispatchProcess) documentURL(artifactID string) string {
	return "ws://127.0.0.1:" + strconv.Itoa(p.port) + "/ws/doc/" + artifactID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
}

func markdown(editor *docstest.Peer) string {
	return renderDocument(editor.Doc)
}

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

func waitForSettlementMarkedAfter(t *testing.T, database *store.Store, artifactID string, before time.Time) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the pending settlement marker for %s to advance past %s", artifactID, before), func() (time.Time, bool) {
		marked := settlementMarkedAt(t, database, artifactID)
		return marked, marked.After(before)
	})
}

func waitForSettlementOwed(t *testing.T, database *store.Store, artifactID string, owed bool) {
	t.Helper()
	testwait.Until(t, "the document's pending-settlement row to be "+map[bool]string{true: "there", false: "gone"}[owed], func() (bool, bool) {
		held := settlementOwed(t, database, artifactID)
		return held, held == owed
	})
}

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
