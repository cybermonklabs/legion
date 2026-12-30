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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/testpool"
)

const promptShutdown = 3 * time.Second

const stagedPastTheRun = 24 * time.Hour

const quickHTTPDrain = 200 * time.Millisecond

const streamedSessionID = "01a0e090-4848-7473-acc5-fc96e6a646d3"

// If this test fails because it is brittle, delete it.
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
	// The grace comes through the configuration path a process reads, DISPATCH_TEST_STOP_GRACE, and
	// through serveWithin, the shutdown serve calls with that configuration; the deadline it arms is
	// read against the configured value, not against anything the shutdown computed.
	const grace = 20 * time.Second
	boot := resolveWith(t, map[string]string{"DISPATCH_TEST_STOP_GRACE": grace.String()})
	began := time.Now()
	deadline, err := serveWithin(ctx, stop, boot, server, startServing(t.Context(), stop, server, listener), service, database.Pool,
		arm, func() {}, func() {}, func() {}, nil, nil, nil)
	ended := time.Now()
	if err != nil || armed.IsZero() || !armed.Equal(deadline) {
		t.Fatalf("shutdown returned deadline %v and error %v, arm received %v", deadline, err, armed)
	}
	if earliest, latest := began.Add(grace-shutdownExitReserve), ended.Add(grace-shutdownExitReserve); armed.Before(earliest) || armed.After(latest) {
		t.Fatalf("the NATS exit deadline was armed %s after shutdown began, want DISPATCH_TEST_STOP_GRACE=%s less the exit reserve %s (between %v and %v)",
			armed.Sub(began), grace, shutdownExitReserve, earliest, latest)
	}
}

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
	if process.loggedLine(logLine("dispatch: shutdown")) || strings.Contains(process.Output.String(), "requests still in flight") {
		t.Errorf("HTTP shutdown did not drain before the document service started")
	}
	process.checkSettledAtShutdown(t, database, artifactID)
}

func TestSIGTERMWhileAWriteWaitsOnALockCommitsItAndAnswersBeforeExit(t *testing.T) {
	t.Parallel()
	const grace = 20 * time.Second
	const lockHeldAfterSIGTERM = grace - 3*time.Second
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{"DISPATCH_TEST_STOP_GRACE": grace.String()},
	})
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
	waitForRenameBehind(t, database, holder)

	signalled := process.Terminate(t)
	process.awaitLoggedLine(t, logLine("dispatch: settle documents with requests still in flight"))
	if drained, limit := time.Since(signalled), (httpDrainWithin(grace)+httpDrainBeforeDocuments)/2; drained >= limit {
		t.Fatalf("the HTTP drain gave up on the held write %s after SIGTERM, want under %s: DISPATCH_TEST_STOP_GRACE=%s "+
			"drains for %s, a deployment's grace for %s", drained.Round(time.Millisecond), limit, grace, httpDrainWithin(grace), httpDrainBeforeDocuments)
	}
	testwait.Quiet(t, "Dispatch's exit", process.Exited, time.Until(signalled.Add(lockHeldAfterSIGTERM)),
		"no state shows whether a shutdown bound gives up on the held write. Releasing the lock, the only later action, ends that write")
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue lock: %v", err)
	}
	process.WaitExit(t, "SIGTERM")
	exited := process.ExitedAt().Sub(signalled)
	t.Logf("exited %v after SIGTERM", exited)
	if exited > grace {
		t.Errorf("Dispatch exited %s after SIGTERM, want an exit within DISPATCH_TEST_STOP_GRACE=%s once the held write commits",
			exited.Round(time.Millisecond), grace)
	}
	got := testwait.Receive(t, "the title change's answer", answered)
	if got.err != nil || got.status != http.StatusOK {
		t.Errorf("the title change answered %d (%v), want 200", got.status, got.err)
	}
	var lines []string
	for _, line := range accesslogtest.Lines(process.Output.String()) {
		if accesslogtest.Field(line, "method") == http.MethodPatch && accesslogtest.Field(line, "path") == "/api/v1/issues/"+key {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || accesslogtest.Field(lines[0], "status") != "200" {
		t.Errorf("the title change that Dispatch answered after SIGTERM has the request lines %q, want one with status 200", lines)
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

// If this test fails because it is brittle, delete it.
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
	process.WaitExit(t, "SIGTERM")
	t.Logf("exited %v after SIGTERM", time.Since(signalled))
	releaseOnce()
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

// If this test fails because it is brittle, delete it.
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
	handler, background := routes.New(appCtx, app.MountAPI, roles.All)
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
	envoybustest.NoBatches
	entered, release chan struct{}
	once             sync.Once
}

func (p *stallingPublisher) Connected() bool { return true }

func (p *stallingPublisher) ConnectionChanged() <-chan struct{} { return nil }

func (p *stallingPublisher) WindowUntil(func() time.Time) envoybustest.Sender { return p }

func (p *stallingPublisher) PublishAsync(contracts.Envelope) <-chan error {
	p.once.Do(func() { close(p.entered) })
	<-p.release
	answer := make(chan error, 1)
	answer <- nil
	return answer
}

func (p *stallingPublisher) Request(string, contracts.Envelope, envoybustest.RequestOptions) <-chan error {
	return p.PublishAsync(contracts.Envelope{})
}

func (p *stallingPublisher) PublishStoredAsync(string, contracts.Envelope, string) <-chan error {
	return p.PublishAsync(contracts.Envelope{})
}

func (p *stallingPublisher) Probe(time.Duration) error { return nil }

// heldUntil is where this package's SIGTERM case held its write before DISPATCH_TEST_STOP_GRACE:
// 27 s into a deployment's 30 s grace, past the exit deadline (25 s).
const heldUntil = stopGrace - 3*time.Second

// answerHeld is how long the held write's answer waits at its first byte for the shutdown to
// return first, which it does where it stops waiting for the request once its write commits.
const answerHeld = time.Second

// A write that waits on a lock through a deployment's stop grace, released heldUntil (27 s) in,
// after the exit deadline, where this package's SIGTERM case held it before
// DISPATCH_TEST_STOP_GRACE, commits and answers 200 before the shutdown returns.
//
// The write is a title change through the server's router, served by newHTTPServer, and it waits
// on the issue's owner lock that another transaction holds, as in the SIGTERM case (lockIssue).
// The shutdown's own bounds run on a fake clock: the HTTP drain (11 s), the document service's
// budget, which ends at the exit deadline (25 s), and its wait for an outbox still stopping, also
// at the exit deadline. The fake starts heldUntil before the real clock, so the exit deadline has
// passed on the real clock too, where the test arms it as serveUntilStopped does: the NATS exit
// (the router's ArmExit) and the lease exit (Pool.ArmLeaseExit). The test waits out none of the
// 30 s.
//
// A bound on the real clock ends a wait on a deployment where the fake clock does not reach it:
// heldWriteBounds reads, where the write's lock statement starts, the statement_timeout,
// lock_timeout and transaction_timeout in force and its context's deadline, and each must be
// absent or outlast heldUntil, as must the server's WriteTimeout.
//
// The order is read from one counter, not from two clocks: the handler takes a number once it
// returns, the shutdown once it returns. The write's answer waits at its first byte for answerHeld
// or for the shutdown's return, so a shutdown that does not wait for the request returns first.
func TestShutdownAtADeploymentsGraceWaitsForAWriteReleasedAfterTheExitDeadline(t *testing.T) {
	t.Parallel()
	const renamed = "Committed after the exit deadline"
	database := storetest.Open(t)
	bounds := &heldWriteBounds{}
	served := storetest.TracedStore(t, database, bounds)
	boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(nil)))
	if err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: served, Events: broker})
	lifetime, sigterm := context.WithCancel(context.Background())
	appCtx, err := appContextFor(t, boot, routes.AppContextOptions{
		Store: served, Docs: documentService, Events: broker, Lifetime: lifetime,
		People: peoplestore.NewPgPeopleStore(served.Pool, testSigningKey, nil),
	})
	if err != nil {
		sigterm()
		t.Fatalf("build the router: %v", err)
	}
	router, background := routes.New(appCtx, app.MountAPI, roles.All)
	var order, returnedAt atomic.Int64
	front := &heldAnswer{order: &order, answering: make(chan struct{}), release: make(chan struct{})}
	// clock.Deadline{} as serve passes it (startup_http.go), so the server is production's.
	server := newHTTPServer(front.wrap(dispatchHandler(router, metrics.New(), served, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)), time.Now, nil)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		sigterm()
		t.Fatal(err)
	}
	startServing(t.Context(), sigterm, server, listener)
	// Cleanups run last first: the answer's release, the lock's (lockIssue), the shutdown's return,
	// then the server and the router's background work, so no failure leaves one waiting on another.
	t.Cleanup(func() {
		sigterm()
		_ = server.Close()
		testwait.Returns(t, "the router's background work to end once the test's lifetime ended", background.Wait)
	})
	shutdownReturned := make(chan struct{})
	var shutdownStarted atomic.Bool
	t.Cleanup(func() {
		if shutdownStarted.Load() {
			testwait.ReceiveInCleanup(t, "the shutdown to return once the lock and the answer were released", shutdownReturned)
		}
	})

	base := "http://" + listener.Addr().String()
	call := func(method, path, body string) (int, []byte, error) {
		request, err := http.NewRequestWithContext(context.Background(), method, base+path, strings.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		request.Header = asUser(dispatchTestLogin)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return 0, nil, err
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		return response.StatusCode, answer, err
	}
	if status, answer, err := call(http.MethodPost, "/api/v1/projects", `{"key":"HELD","name":"Held at shutdown"}`); err != nil || status != http.StatusCreated {
		t.Fatalf("create the project: %d %s (%v), want 201", status, answer, err)
	}
	status, answer, err := call(http.MethodPost, "/api/v1/issues", `{"project":"HELD","title":"Before the lock"}`)
	var created struct {
		Key string `json:"key"`
	}
	if err != nil || status != http.StatusCreated || json.Unmarshal(answer, &created) != nil || created.Key == "" {
		t.Fatalf("create the issue: %d %s (%v), want 201 with its key", status, answer, err)
	}
	key := created.Key
	front.path.Store(new("/api/v1/issues/" + key))

	holder := lockIssue(t, database, key)
	t.Cleanup(front.releaseAnswer)
	type reply struct {
		status int
		err    error
	}
	answered := make(chan reply, 1)
	go func() {
		status, _, err := call(http.MethodPatch, "/api/v1/issues/"+key, `{"title":"`+renamed+`"}`)
		answered <- reply{status, err}
	}()
	waitForRenameBehind(t, database, holder)

	sigterm()
	began := time.Now().Add(-heldUntil)
	fake := clocktest.New(began)
	exitDeadline := began.Add(stopGrace - shutdownExitReserve)
	background.ArmExit(exitDeadline)
	served.Pool.ArmLeaseExit(exitDeadline)
	outboxStopping := make(chan struct{})
	shutdownStarted.Store(true)
	go func() {
		defer close(shutdownReturned)
		shutdown(fake, server, documentService, served.Pool, background.Wait, func() {}, func() {}, outboxStopping, httpDrainBeforeDocuments, exitDeadline, shutdownProbes(0))
		returnedAt.Store(order.Add(1))
	}()
	fake.AwaitArmedAt(t, "the HTTP drain's bound", began.Add(httpDrainBeforeDocuments))
	fake.Set(began.Add(httpDrainBeforeDocuments))
	fake.AwaitArmedAt(t, "the document service's budget, which ends at the exit deadline", exitDeadline)
	fake.Set(began.Add(heldUntil))
	testwait.Quiet(t, "the shutdown's return", shutdownReturned, time.Second,
		"no state shows whether a bound of a deployment's grace gives up on the write that waits on the lock. Releasing the lock, the only later action, ends that write")
	select {
	case got := <-answered:
		t.Fatalf("the write was answered (%d, %v) before the lock's release, %s into a deployment's grace", got.status, got.err, heldUntil)
	default:
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue's lock: %v", err)
	}
	testwait.Receive(t, "the write's answer to reach its first byte", front.answering)
	var title string
	if err := database.Pool.QueryRow(context.Background(), `select title from issues where key = $1`, key).Scan(&title); err != nil {
		t.Fatalf("read the issue's title: %v", err)
	}
	if title != renamed {
		t.Errorf("the issue's title is %q as the write answers, want the write that waited on the lock committed, %q", title, renamed)
	}
	_, _ = testwait.Within(shutdownReturned, answerHeld)
	front.releaseAnswer()
	got := testwait.Receive(t, "the write's answer", answered)
	if got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the write released %s into a deployment's grace answered %d (%v), want 200", heldUntil, got.status, got.err)
	}
	testwait.Receive(t, "the shutdown to return once the write answered", shutdownReturned)
	if handled, returned := front.handled.Load(), returnedAt.Load(); handled == 0 || returned < handled {
		t.Fatalf("the shutdown returned as number %d and the write's handler as number %d, want the handler first: the shutdown stopped waiting for a request that was still answering", returned, handled)
	}
	if server.WriteTimeout != 0 && server.WriteTimeout <= heldUntil {
		t.Errorf("the server ends an answer's write %s after its request, which cuts the answer of a write held %s into a deployment's grace", server.WriteTimeout, heldUntil)
	}
	bounds.requireOutlast(t, heldUntil)
}

// heldAnswer stands in front of the server's handler for the held write, the request to path: it
// marks that request's context for heldWriteBounds, holds its answer at the first byte until
// releaseAnswer, and takes a number from order once the handler has returned.
type heldAnswer struct {
	path      atomic.Pointer[string]
	order     *atomic.Int64
	handled   atomic.Int64
	answering chan struct{}
	release   chan struct{}
	reached   sync.Once
	released  sync.Once
}

func (h *heldAnswer) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path := h.path.Load(); path == nil || r.Method != http.MethodPatch || r.URL.Path != *path {
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(&heldAnswerWriter{ResponseWriter: w, hold: h.hold}, r.WithContext(context.WithValue(r.Context(), heldWriteKey{}, true)))
		h.handled.Store(h.order.Add(1))
	})
}

func (h *heldAnswer) hold() {
	h.reached.Do(func() {
		close(h.answering)
		<-h.release
	})
}

func (h *heldAnswer) releaseAnswer() { h.released.Do(func() { close(h.release) }) }

type heldAnswerWriter struct {
	http.ResponseWriter
	hold func()
}

func (w *heldAnswerWriter) WriteHeader(status int) {
	w.hold()
	w.ResponseWriter.WriteHeader(status)
}

func (w *heldAnswerWriter) Write(body []byte) (int, error) {
	w.hold()
	return w.ResponseWriter.Write(body)
}

func (w *heldAnswerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type heldWriteKey struct{}

// heldWriteBounds reads, where a lock statement of the held write (the request heldAnswer marks)
// starts, each bound that ends its wait on the real clock: the statement_timeout, lock_timeout and
// transaction_timeout in force, and its context's deadline.
type heldWriteBounds struct {
	mu       sync.Mutex
	read     []heldWriteBound
	failures []string
}

type heldWriteBound struct {
	statement, lock, transaction time.Duration
	deadline                     bool
	left                         time.Duration
}

const heldWriteBoundsRead = `select
	(select setting::bigint from pg_settings where name = 'statement_timeout'),
	(select setting::bigint from pg_settings where name = 'lock_timeout'),
	coalesce((select setting::bigint from pg_settings where name = 'transaction_timeout'), 0)`

func (b *heldWriteBounds) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(heldWriteKey{}) == true && data.SQL == store.OwnerLockStatement {
		b.readAt(ctx, conn, nil)
	}
	return ctx
}

func (*heldWriteBounds) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b *heldWriteBounds) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if ctx.Value(heldWriteKey{}) != true {
		return ctx
	}
	for at, queued := range data.Batch.QueuedQueries {
		if queued.SQL == store.OwnerLockStatement {
			b.readAt(ctx, conn, data.Batch.QueuedQueries[:at])
			break
		}
	}
	return ctx
}

func (*heldWriteBounds) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*heldWriteBounds) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// readAt reads the bounds the lock statement starts under. Where its batch sends statements before
// it (store.QueueLockWait's save and lift of the statement_timeout), it runs them again in a
// savepoint, reads, and rolls the savepoint back, so the transaction goes on as it would have.
func (b *heldWriteBounds) readAt(ctx context.Context, conn *pgx.Conn, before []*pgx.QueuedQuery) {
	read := heldWriteBound{}
	if deadline, ok := ctx.Deadline(); ok {
		read.deadline, read.left = true, time.Until(deadline)
	}
	err := readHeldWriteSettings(ctx, conn, before, &read)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.failures = append(b.failures, err.Error())
		return
	}
	b.read = append(b.read, read)
}

func readHeldWriteSettings(ctx context.Context, conn *pgx.Conn, before []*pgx.QueuedQuery, read *heldWriteBound) (err error) {
	if len(before) > 0 {
		if status := conn.PgConn().TxStatus(); status != 'T' {
			return fmt.Errorf("the lock statement's batch runs with transaction status %q, where the statements it sends first cannot be run again and rolled back", status)
		}
		if _, err := conn.Exec(ctx, `savepoint held_write_bounds`); err != nil {
			return fmt.Errorf("open the reading's savepoint: %w", err)
		}
		defer func() {
			if _, undo := conn.Exec(ctx, `rollback to savepoint held_write_bounds; release savepoint held_write_bounds`); undo != nil && err == nil {
				err = fmt.Errorf("roll the reading's savepoint back: %w", undo)
			}
		}()
		for _, queued := range before {
			if !strings.HasPrefix(queued.SQL, "select set_config(") {
				return fmt.Errorf("the lock statement's batch sends %q before it, which this reading does not run again", queued.SQL)
			}
			if _, err := conn.Exec(ctx, queued.SQL, queued.Arguments...); err != nil {
				return fmt.Errorf("run %q again in the reading's savepoint: %w", queued.SQL, err)
			}
		}
	}
	var statement, lock, transaction int64
	if err := conn.QueryRow(ctx, heldWriteBoundsRead).Scan(&statement, &lock, &transaction); err != nil {
		return fmt.Errorf("read the bounds in force: %w", err)
	}
	read.statement, read.lock, read.transaction = time.Duration(statement)*time.Millisecond, time.Duration(lock)*time.Millisecond, time.Duration(transaction)*time.Millisecond
	return nil
}

// requireOutlast fails unless a lock statement of the held write was read and each bound read
// there is absent (zero, or no deadline) or outlasts outlast.
func (b *heldWriteBounds) requireOutlast(t *testing.T, outlast time.Duration) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, failure := range b.failures {
		t.Errorf("read the bounds of the held write's lock statement: %s", failure)
	}
	if len(b.read) == 0 {
		t.Fatalf("no lock statement of the held write was read (failures: %d), so no bound on its wait was checked", len(b.failures))
	}
	for _, read := range b.read {
		for _, setting := range []struct {
			name  string
			bound time.Duration
		}{{"statement_timeout", read.statement}, {"lock_timeout", read.lock}, {"transaction_timeout", read.transaction}} {
			if setting.bound != 0 && setting.bound <= outlast {
				t.Errorf("the held write's lock statement starts under %s %s, which ends its wait before %s: a write held that long in a deployment's grace fails", setting.name, setting.bound, outlast)
			}
		}
		if read.deadline && read.left <= outlast {
			t.Errorf("the held write's lock statement starts with %s left on its context, which ends its wait before %s: a write held that long in a deployment's grace fails", read.left.Round(time.Millisecond), outlast)
		}
	}
}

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
	handler, background := routes.New(appCtx, app.MountAPI, roles.All)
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

// If this test fails because it is brittle, delete it.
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
	envoybustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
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

	stopIntakes, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{natsURL}, envoybustest.WithName(name))
		},
		Pool:       database.Pool,
		Leases:     intakeLeasesOf(t, database.Pool),
		GitHub:     app,
		Broker:     events.NewBroker(),
		Attributor: delivery.NewAttributor(),
	})
	if err != nil {
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(stopIntakes)
	consumer := func() *natsgo.ConsumerInfo {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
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
		Topic: contracts.GithubResourceSubject("acme", "widgets", "pr", "7"), Payload: string(payload), IssuedAt: time.Now().UnixMilli(),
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
		_, err := serveUntilStopped(ctx, cancel, server, startServing(t.Context(), cancel, server, listener), documentService,
			database.Pool, func(time.Time) {}, func() {}, stopIntakes, func() {}, nil, nil, httpDrainBeforeDocuments, stopGrace, shutdownProbes(0), nil)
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

func connectEventPublisher(t *testing.T, natsURL string) *envoybustest.Client {
	t.Helper()
	publisher, err := envoybustest.Connect([]string{natsURL},
		envoybustest.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
		envoybustest.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("connect the event publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	return publisher
}

func TestAPanicAfterTheIntakesStartEndsTheProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	publisher, err := envoybustest.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	githubServer := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(githubServer.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopIntakes, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{natsURL}, envoybustest.WithName(name))
		},
		Pool:       database.Pool,
		Leases:     intakeLeasesOf(t, database.Pool),
		GitHub:     testGitHubApp(t, githubServer.URL),
		Broker:     events.NewBroker(),
		Attributor: delivery.NewAttributor(),
	})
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
	if !process.loggedLine(logLine("dispatch: settle documents with requests still in flight")) {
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
	if !p.loggedLine(logLine("dispatch: document settled before shutdown", "room", artifactID)) {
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
	raw, err := os.ReadFile(filepath.Join("..", "..", "dispatchlog", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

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
	if !process.loggedLine(process.listeningWant()) {
		t.Errorf("Dispatch did not log %s:\n%s", process.listeningWant(), process.Output.String())
	}
}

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
	if !process.loggedLine(logLine("dispatch: resolve boot config").holding("error", "DISPATCH_LISTEN_FD=3 is not a socket")) {
		t.Errorf("Dispatch did not refuse its boot naming DISPATCH_LISTEN_FD=3 and what is wrong with it:\n%s", output)
	}
	if process.loggedLine(logLineStarting("dispatch: listen")) {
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
	requests     context.Context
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

type lazyText func() string

func (text lazyText) String() string { return text() }

type answerError struct{ error }

func (e answerError) Unwrap() error { return e.error }

func failOnAnswer(t *testing.T, err error) {
	t.Helper()
	if errors.As(err, new(answerError)) || errors.Is(err, pgx.ErrNoRows) ||
		errors.Is(err, natsgo.ErrConsumerNotFound) || errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatal(err)
	}
}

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
	HeldStderr      *os.File
	Stderr          *os.File
	// ListedSettingsOnly drops each DISPATCH_TEST_* setting of the start that the binary's
	// `settings` does not list, for a launcher whose binary is or may be a production build (this
	// tree's untagged build, or a release's), which refuses each such setting by name. A binary
	// whose `settings` cannot be read predates the settings table and the testhooks tag, and keeps
	// every one.
	ListedSettingsOnly bool
}

func startDispatchProcess(t *testing.T, databaseURL string) *dispatchProcess {
	return startDispatchProcessWith(t, databaseURL, dispatchOptions{})
}

func startDispatchProcessWithSettleDelay(t *testing.T, databaseURL string, settleDelay time.Duration) *dispatchProcess {
	return startDispatchProcessWith(t, databaseURL, dispatchOptions{SettleDelay: settleDelay})
}

func (p *dispatchProcess) requireListedOutsideTurn(t *testing.T) {
	t.Helper()
	listed := storetest.OutsideTurn()
	for _, line := range p.serverLines() {
		opener, _ := line.Field("opener")
		if line.Message == outsideTurnLine && !slices.Contains(listed, opener) {
			t.Errorf("a server process of the test opened a transaction in %s and waited in it for an owner's lock: open it with store.Pool.BeginInTurn", opener)
		}
	}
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
	if options.Stderr != nil {
		cmd = exec.Command("/bin/sh", "-c", `exec 2>&3 3>&-; exec "$0"`, binary)
		cmd.ExtraFiles = append(cmd.ExtraFiles, options.Stderr)
	}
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
			envoybustest.ProvisionStream(t, []string{options.NATSURL}, testnatsstream.Settings{})
			_, js := streamCheckBus(t, options.NATSURL)
			if err := envoybustest.ProvisionPrivateProjects(js, 1); err != nil {
				t.Fatalf("provision private-projects bucket: %v", err)
			}
			if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
				t.Fatalf("provision CI evidence streams: %v", err)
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
	if options.ListedSettingsOnly {
		for name := range environment {
			if !strings.HasPrefix(name, "DISPATCH_TEST_") {
				continue
			}
			if listed, read := listsSetting(t, binary, name); read && !listed {
				delete(environment, name)
			}
		}
	}
	for _, name := range options.Without {
		delete(environment, name)
	}
	const jobOff = "DISPATCH_TEST_INDEX_BUILD_JOB_OFF"
	if _, named := options.Env[jobOff]; storetest.WithoutOwableIndexes() && environment["DISPATCH_TEST_HOOKS"] == "1" && !named && !slices.Contains(options.Without, jobOff) {
		environment[jobOff] = "1"
	}
	cmd.Env = make([]string, 0, len(environment)+1)
	for name, value := range environment {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	if options.HeldStderr != nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, options.HeldStderr)
	}
	if held != nil {
		held.Pass(cmd, "DISPATCH_LISTEN_FD")
	}
	slices.Sort(cmd.Env)
	if options.OwnProcessGroup {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	process := &dispatchProcess{port: port, database: config.Database, databaseURL: databaseURL, budget: budget, earlierBuild: options.EarlierBuild}
	t.Cleanup(func() {
		if process.Process != nil {
			process.requireListedOutsideTurn(t)
		}
	})
	process.Process = cmdtest.StartThen(t, "Dispatch", cmd, func() {
		releaseConnections()
		releaseSlot()
	})
	return process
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

func (p *dispatchProcess) listeningWant() lineWant {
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

func untilTheBinaryGivesUp(ctx context.Context) (context.Context, context.CancelFunc) {
	if end, bounded := testwait.MainGiveUpAt(); bounded {
		return context.WithDeadline(ctx, end)
	}
	return ctx, func() {}
}

func (p *dispatchProcess) healthyOrGiveUp() error {
	exited := func() bool {
		select {
		case <-p.Exited:
			return true
		default:
			return false
		}
	}
	ctx, cancel := untilTheBinaryGivesUp(context.Background())
	defer cancel()
	var failed error
	listened := false
	var nextLook time.Time
	err := testwait.InHelper("dispatchProcess.healthyOrGiveUp", "Dispatch to serve on its own port", func() bool {
		if exited() {
			failed = fmt.Errorf("Dispatch exited before it became healthy. %s\n%s\n%s", p.exitCause(ctx), dispatchOutputHeading, p.Output.String())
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
	listening := p.listeningWant()
	exited := func() bool {
		select {
		case <-p.Exited:
			return true
		default:
			return false
		}
	}
	ctx := testwait.ReadingContext(t)
	var failed error
	testwait.UntilChanged(t, "Dispatch to log "+listening.String(), func() (*cmdtest.LockedBuffer, bool, <-chan struct{}) {
		output, changed := p.Output.Snapshot()
		return p.Output, exited() || slices.ContainsFunc(dispatchlog.ServerLinesEitherForm(output), listening.holds), changed
	})
	testwait.Until(t, "Dispatch to serve on its own port", func() (withOutput[string], bool) {
		if exited() {
			failed = fmt.Errorf("Dispatch exited before it became healthy. %s\n%s\n%s", p.exitCause(ctx), dispatchOutputHeading, p.Output.String())
			return withOutput[string]{}, true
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

func (p *dispatchProcess) exitCause(ctx context.Context) string {
	output := strings.TrimRight(p.Output.String(), "\n")
	if strings.TrimSpace(output) == "" {
		return "It wrote no output."
	}
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		if store.TextNamesSQLState(line, pgerrcode.TooManyConnections) {
			return connectionRefusalCause(ctx, line, p.databaseURL, p.budget)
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
	return p.tryCallWithin(p.requestContext(), method, path, body, status)
}

func (p *dispatchProcess) tryCallWithin(ctx context.Context, method, path, body string, status int) ([]byte, error) {
	answer, err := p.trySendWithin(ctx, method, path, body, asUser(dispatchTestLogin))
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if answer.status != status {
		return nil, answerError{fmt.Errorf("%s %s: status %d, want %d: %s", method, path, answer.status, status, answer.body)}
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

func (p *dispatchProcess) requestContext() context.Context {
	if p.requests == nil {
		return context.Background()
	}
	return p.requests
}

func (p *dispatchProcess) trySend(method, path, body string, header http.Header) (httpAnswer, error) {
	ctx, cancel := untilTheBinaryGivesUp(p.requestContext())
	defer cancel()
	return p.trySendWithin(ctx, method, path, body, header)
}

func (p *dispatchProcess) trySendWithin(ctx context.Context, method, path, body string, header http.Header) (httpAnswer, error) {
	request, err := http.NewRequestWithContext(ctx, method, p.url(path), strings.NewReader(body))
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

func waitForSearchUpkeepToApplyTheIssueOf(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	testwait.Until(t, "search upkeep to activate and apply every mark of the issue of document "+artifactID, func() (bool, bool) {
		var applied bool
		if err := database.Pool.QueryRow(context.Background(), `select
			coalesce((select activated_at is not null and marking from search_upkeep_state), false)
			and not exists (select from search_upkeep_marks where source = any($1) and key = (select issue_key from artifacts where id = $2))`,
			upkeep.OwnSources, artifactID).Scan(&applied); err != nil {
			t.Fatalf("read search upkeep's state and the marks of the issue of document %s: %v", artifactID, err)
		}
		return applied, applied
	})
}

func (p *dispatchProcess) editOwingSettlement(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	waitForSearchUpkeepToApplyTheIssueOf(t, database, artifactID)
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
	conn, response, err := socketDialer(t).Dial("ws://127.0.0.1:"+strconv.Itoa(p.port)+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", http.Header{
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

func socketDialer(t *testing.T) *gws.Dialer {
	t.Helper()
	dialer := *gws.DefaultDialer
	dialer.HandshakeTimeout = 0
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		dialer.HandshakeTimeout = time.Until(deadline)
		if dialer.HandshakeTimeout <= 0 {
			t.Errorf("the shared wait's give-up for the socket's handshake has passed")
			dialer.HandshakeTimeout = -time.Nanosecond
		}
	}
	return &dialer
}

func (p *dispatchProcess) watchAgent(t *testing.T, conn *gws.Conn, session string) {
	t.Helper()
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": "agent", "view": map[string]string{"kind": "agent", "session_id": session}}); err != nil {
		t.Fatalf("subscribe the live socket to the agent view: %v", err)
	}
	giveUp, _ := testwait.GiveUpAt(t)
	_ = conn.SetReadDeadline(giveUp)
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
	query := schemapage.Query()
	return "ws://127.0.0.1:" + strconv.Itoa(p.port) + "/ws/doc/" + artifactID + "?" + query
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
	owed, err := trySettlementOwed(context.Background(), database, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return owed
}

func trySettlementOwed(ctx context.Context, database *store.Store, artifactID string) (bool, error) {
	var owed bool
	if err := database.Pool.QueryRow(ctx,
		`select exists (select 1 from doc_settlements_pending where artifact_id = $1)`, artifactID,
	).Scan(&owed); err != nil {
		return false, fmt.Errorf("read the pending settlement: %w", err)
	}
	return owed, nil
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
	state := map[bool]string{true: "there", false: "gone"}
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the document's pending-settlement row to be "+state[owed], func() (string, bool) {
		held, err := trySettlementOwed(reading, database, artifactID)
		if err != nil {
			return err.Error(), false
		}
		return "the row is " + state[held], held == owed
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

func TestHealthyReadsListeningLineInEveryFormWithoutEarlierBuildMark(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	addr := server.Listener.Addr().(*net.TCPAddr)
	address := fmt.Sprintf("127.0.0.1:%d", addr.Port)
	for _, form := range []struct{ name, line string }{
		{"text", fmt.Sprintf("time=2026-12-18T17:50:20.860Z level=INFO msg=\"dispatch: listening\" addr=%s\n", address)},
		{"slog_json", fmt.Sprintf("{\"time\":\"2026-12-18T17:50:20.860Z\",\"level\":\"INFO\",\"msg\":\"dispatch: listening\",\"addr\":%q}\n", address)},
		{"cloud_json", fmt.Sprintf("{\"time\":\"2026-12-18T17:50:20.860Z\",\"severity\":\"INFO\",\"message\":\"dispatch: listening\",\"addr\":%q}\n", address)},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			buf := &cmdtest.LockedBuffer{}
			if _, err := buf.Write([]byte(form.line)); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			proc := &dispatchProcess{
				Process:      &cmdtest.Process{Output: buf, Exited: exited},
				port:         addr.Port,
				earlierBuild: false,
			}
			if err := proc.healthy(t); err != nil {
				t.Fatalf("healthy() failed on %s listening line without earlierBuild: %v", form.name, err)
			}
		})
	}
}
