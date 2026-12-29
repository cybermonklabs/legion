package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestAServerWhoseBusHoldsNoStreamExitsNamingIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	dsn := databaseURLOf(t, database)
	previous := startDispatchProcess(t, dsn)
	previous.waitHealthy(t)
	key, _ := previous.createIssue(t)
	previous.Terminate(t)
	previous.WaitExit(t, "leaving its issue event in the outbox with NATS disabled")
	witness := readStreamCheckEvent(t, database, key, "issue.created")
	if witness.published != nil {
		t.Fatal("the process with NATS disabled did not leave the issue event pending")
	}
	for _, tc := range []struct {
		name string
		held bool
		step string
	}{
		{"cannot bind either port", true, "off"},
		{"can serve if it does not refuse", false, "off"},
		{"cannot bind either port with the step on", true, "on"},
		{"can serve if it does not refuse with the step on", false, "on"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			conn, js := streamCheckBus(t, url)
			sub, err := conn.SubscribeSync("notifications.>")
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			writes := testnats.WatchStreamWrites(t, url)
			github := httptest.NewServer(http.NotFoundHandler())
			t.Cleanup(github.Close)
			opts := dispatchOptions{NATSURL: url, SkipProvision: true, Env: githubAppEnv(t, github.URL)}
			opts.Env["DISPATCH_PPROF_PORT"] = "0"
			opts.Env["DISPATCH_MIGRATE_STEP"] = tc.step
			if tc.held {
				opts.BindPort = refusedDispatchPort(t)
				opts.Env["DISPATCH_PPROF_PORT"] = strconv.Itoa(refusedDispatchPort(t))
			}
			p := startDispatchProcessWith(t, dsn, opts)
			if p.healthy(t) == nil {
				t.Errorf("Dispatch served against the empty bus; stream writes: %v\n%s", writes.Take(t), p.Output)
				p.Terminate(t)
			}
			p.WaitExit(t, "the stream check")
			out := p.Output.String()
			const want = "ENVOY_NOTIFICATIONS is missing: restart the hub's session listener (envoy-nats-listener), whose start makes it (nats: stream not found)"
			naming := p.logLines("level=ERROR", bus.Stream)
			if p.Cmd.ProcessState.ExitCode() != 1 || len(naming) != 1 {
				t.Errorf("exit code %d and %d ERROR lines naming %s, want exit 1 and one line, the refused start:\n%s", p.Cmd.ProcessState.ExitCode(), len(naming), bus.Stream, out)
			}
			for _, line := range naming {
				if refusal := logAttributes(line); refusal["msg"] != "dispatch: refusing the start" || refusal["stream"] != bus.Stream || refusal["error"] != want {
					t.Errorf("Dispatch logged the ERROR line\n%s\nwant only its refused start, with msg %q, stream %s and the error\n%s", line, "dispatch: refusing the start", bus.Stream, want)
				}
			}
			for _, forbidden := range []string{"address already in use", "dispatch: listening", "dispatch: pprof listening"} {
				if strings.Contains(out, forbidden) {
					t.Errorf("Dispatch logged %q before refusing the start:\n%s", forbidden, out)
				}
			}
			if tc.held {
				if resp, err := http.Get(p.url("/healthz")); err == nil {
					_ = resp.Body.Close()
					t.Errorf("/healthz answered %s after the refused start", resp.Status)
				}
			}
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			if messages, _, err := sub.Pending(); err != nil || messages != 0 {
				t.Errorf("notifications pending at the subscriber = %d, %v; want none", messages, err)
			}
			for name := range js.StreamNames(natsgo.Context(testnats.Context(t))) {
				t.Errorf("empty NATS server now holds %s", name)
			}
			if got := writes.Take(t); len(got) != 0 {
				t.Errorf("the server asked NATS to write streams: %v", got)
			}
			if got := readStreamCheckEvent(t, database, key, "issue.created"); got.published != nil {
				t.Errorf("the witness event was published: %+v", got)
			}
		})
	}
}

func refusedDispatchPort(t *testing.T) int {
	t.Helper()
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	number, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	return number
}

func TestAServerWhoseBusDoesNotAnswerServes(t *testing.T) {
	t.Parallel()
	checkDispatchStartsWithoutNATS(t, "nats://"+testport.Refused(t), nil, nil)
}

// heldHandshakeBound bounds each NATS dial and handshake of a test process whose NATS never
// answers a handshake, in place of a deployment's five seconds, which its boot waits out once for
// each connection it makes.
const heldHandshakeBound = time.Second

// heldAttemptLimit tells a held handshake attempt that ended at heldHandshakeBound from one that
// waited a deployment's natsConnectTimeout out: halfway between the two.
const heldAttemptLimit = (heldHandshakeBound + natsConnectTimeout) / 2

// heldAttemptFloor tells a held handshake attempt that waited its bound out from one that ended
// well before it: half of DISPATCH_TEST_NATS_CONNECT_TIMEOUT. A connection whose bound is shorter
// than the setting (a 25 ms dial deadline of the library's own, say) ends under it.
const heldAttemptFloor = heldHandshakeBound / 2

// heldClients are the NATS connections the boot makes, by the name each gives in its CONNECT. The
// hold must hold a handshake of each before the server serves: the publisher
// (startup_message_bus.go), the agent-conversation relay, the private-projects bucket's writer
// (startup_private_projects.go), the Legion and CI intakes (startup_delivery.go), and the CI record
// watch, which the delivery intakes start alone when, as here, the server has no GitHub App key
// (internal/dispatch/delivery/intakes.go).
var heldClients = []string{
	"dispatch",
	"dispatch-agent-stream",
	"dispatch-private-projects",
	"dispatch-ci-record-watch",
	"dispatch-legion-intake",
	"dispatch-ci-intake",
}

func TestAServerWhoseBusHandshakeHangsServesAfterTheBound(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	held := hold.Hold()
	var serving []testnats.HeldAttempt
	checkDispatchStartsWithoutNATS(t, hold.URL(), map[string]string{"DISPATCH_TEST_NATS_CONNECT_TIMEOUT": heldHandshakeBound.String()},
		func(t *testing.T) { serving = requireNoHeldAttemptPastTheBound(t, hold) })
	testwait.Receive(t, "the proxy to hold a NATS handshake", held)
	requireTheServingAttemptsEndedAtTheBound(t, hold, len(serving))
	hold.Release()
}

// requireNoHeldAttemptPastTheBound runs as /healthz first answers, and returns the handshake
// attempts the hold held by then. It fails where an attempt has already lasted heldAttemptLimit,
// where an ended attempt lasted under heldAttemptFloor, and where the hold held none or none has
// ended: the boot waits each connection's first handshake out before it serves, so by then at
// least one attempt has ended at its bound.
func requireNoHeldAttemptPastTheBound(t *testing.T, hold *testnats.HandshakeHold) []testnats.HeldAttempt {
	t.Helper()
	now := time.Now()
	attempts := hold.HeldAttempts()
	ended := 0
	for i, attempt := range attempts {
		end, state := attempt.Ended, "ended"
		if end.IsZero() {
			end, state = now, "still open"
		} else {
			ended++
		}
		lasted := end.Sub(attempt.Began)
		if lasted >= heldAttemptLimit {
			t.Errorf("at the first /healthz, held handshake attempt %d of %d (client %q) had lasted %s (%s), want under %s: a NATS connection waited past DISPATCH_TEST_NATS_CONNECT_TIMEOUT=%s, toward a deployment's %s",
				i+1, len(attempts), attempt.Client, lasted.Round(time.Millisecond), state, heldAttemptLimit, heldHandshakeBound, natsConnectTimeout)
		}
		if state == "ended" && lasted < heldAttemptFloor {
			t.Errorf("at the first /healthz, held handshake attempt %d of %d (client %q) had ended after %s, want at least %s: that NATS connection gave up well inside DISPATCH_TEST_NATS_CONNECT_TIMEOUT=%s, so the case no longer shows the setting bounds the wait",
				i+1, len(attempts), attempt.Client, lasted.Round(time.Millisecond), heldAttemptFloor, heldHandshakeBound)
		}
	}
	if ended == 0 {
		t.Fatalf("/healthz answered with none of the %d held handshake attempts ended: the server served before a held handshake ended at its bound", len(attempts))
	}
	return attempts
}

// requireTheServingAttemptsEndedAtTheBound waits for every handshake attempt the hold held before
// the server served to end, with the hold still holding, and requires each to have lasted at least
// heldAttemptFloor and under heldAttemptLimit, and every client of heldClients to be among them.
// An attempt still open at the first /healthz ends here, so one connection that kept a
// deployment's five seconds cannot pass as an attempt that was merely young.
func requireTheServingAttemptsEndedAtTheBound(t *testing.T, hold *testnats.HandshakeHold, serving int) {
	t.Helper()
	if serving == 0 {
		t.Fatal("the hold held no handshake attempt before the server served")
	}
	attempts := testwait.Until(t, fmt.Sprintf("each of the %d handshake attempts held before the server served to end", serving),
		func() ([]testnats.HeldAttempt, bool) {
			held := hold.HeldAttempts()
			if len(held) < serving {
				return held, false
			}
			held = held[:serving]
			for _, attempt := range held {
				if attempt.Ended.IsZero() {
					return held, false
				}
			}
			return held, true
		})
	clients := make([]string, 0, len(attempts))
	for i, attempt := range attempts {
		clients = append(clients, attempt.Client)
		lasted := attempt.Ended.Sub(attempt.Began)
		if lasted >= heldAttemptLimit {
			t.Errorf("held handshake attempt %d of %d (client %q), held before the server served, lasted %s, want under %s: that NATS connection waited past DISPATCH_TEST_NATS_CONNECT_TIMEOUT=%s, toward a deployment's %s",
				i+1, len(attempts), attempt.Client, lasted.Round(time.Millisecond), heldAttemptLimit, heldHandshakeBound, natsConnectTimeout)
		}
		if lasted < heldAttemptFloor {
			t.Errorf("held handshake attempt %d of %d (client %q), held before the server served, lasted %s, want at least %s: that NATS connection gave up well inside DISPATCH_TEST_NATS_CONNECT_TIMEOUT=%s, so the case no longer shows the setting bounds the wait",
				i+1, len(attempts), attempt.Client, lasted.Round(time.Millisecond), heldAttemptFloor, heldHandshakeBound)
		}
	}
	for _, client := range heldClients {
		if !slices.Contains(clients, client) {
			t.Errorf("the hold held no handshake of %q before the server served; it held %q. Each connection of heldClients waits its bound out at boot, so one missing means that connection did not reach the hold, or gave its CONNECT another name",
				client, clients)
		}
	}
}

// checkDispatchStartsWithoutNATS starts a server whose NATS does not answer and checks that it
// serves. healthy, when not nil, runs as soon as /healthz first answers.
func checkDispatchStartsWithoutNATS(t *testing.T, url string, env map[string]string, healthy func(*testing.T)) *dispatchProcess {
	t.Helper()
	database := storetest.Open(t)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{NATSURL: url, SkipProvision: true, Env: env})
	p.waitHealthy(t)
	if healthy != nil {
		healthy(t)
	}
	if status, health := p.health(t); status != http.StatusOK || !health.OK || health.NATS == nil || *health.NATS || health.MissingStreams != nil {
		t.Fatalf("/healthz with no NATS answer = %d %+v, want 200, ok true, nats false and missing_streams null", status, health)
	}
	p.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
	if !p.logged("level=INFO", "dispatch: NATS did not answer at start; serving, and the stream is read once it answers") {
		t.Fatalf("boot did not log the unanswered start check:\n%s", p.Output)
	}
	return p
}

func TestAServerWhoseBusAnswersLateWithoutTheStreamReportsIt(t *testing.T) {
	t.Parallel()
	srv, url := testnats.Start(t)
	srv.Stop(t)
	p := checkDispatchStartsWithoutNATS(t, url, nil, nil)
	srv.Start(t)
	waitForStreamHealthAndMetric(t, p, []string{bus.Stream}, 1)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	waitForStreamHealthAndMetric(t, p, []string{}, 0)
	p.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
}

func TestALostStreamShowsByNameAndItsEventWaitsInTheOutbox(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	conn, js := streamCheckBus(t, url)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/interests/planner":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"session_id":"planner","topics":["notifications.dispatch.issue.STOP-1.>"]}`)
		case "POST /v1/interests/unsubscribe":
			http.Error(w, "the session's interest is still present", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(listener.Close)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		NATSURL: url, Env: map[string]string{"ENVOY_URL": listener.URL},
	})
	p.waitHealthy(t)
	if status, health := p.health(t); status != http.StatusOK || !health.OK || health.NATS == nil || !*health.NATS || health.MissingStreams == nil || len(*health.MissingStreams) != 0 {
		t.Fatalf("/healthz after a good start = %d %+v, want 200, ok true, nats true and missing_streams []", status, health)
	}
	bustest.RemoveStream(t, js)
	waitForStreamHealthAndMetric(t, p, []string{bus.Stream}, 1)

	key, _ := p.createIssue(t)
	issue := waitForStreamCheckBackoff(t, database, key, "no responders")
	observed, err := conn.SubscribeSync("notifications.>")
	if err != nil {
		t.Fatal(err)
	}
	readCtx := testnats.Context(t)
	if err := conn.FlushWithContext(readCtx); err != nil {
		t.Fatal(err)
	}
	p.call(t, http.MethodPost, "/api/v1/priorities", `{"id":"stream-check","title":"Stream check"}`, http.StatusCreated)
	p.call(t, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", "", http.StatusAccepted)
	priority := waitForStreamCheckSettlement(t, database, "", "priority.updated")
	if priority.attempts != 0 || priority.failure != nil {
		t.Errorf("priority was not settled without a send: %+v", priority)
	}
	if request := readStreamCheckEvent(t, database, key, "subscription.remove_requested"); request.pending || request.published != nil {
		t.Fatalf("the unsubscribe request does not wait in the outbox behind its issue's event: %+v", request)
	}
	if err := conn.FlushWithContext(readCtx); err != nil {
		t.Fatal(err)
	}
	count, _, err := observed.Pending()
	if err != nil {
		t.Fatal(err)
	}
	priorityID := fmt.Sprintf("dispatch-%d", priority.id)
	for range count {
		msg, err := observed.NextMsgWithContext(readCtx)
		if err != nil {
			t.Fatal(err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err == nil && envelope.EventID == priorityID {
			t.Errorf("the ownerless priority was sent on %s", msg.Subject)
		}
	}
	if err := observed.Unsubscribe(); err != nil {
		t.Fatal(err)
	}

	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	waitForStreamHealthAndMetric(t, p, []string{}, 0)
	waitForStreamCheckSettlement(t, database, key, "issue.created")
	wantBothIssueStreamCopies(t, js, key, issue.id)
	waitForStreamCheckSettlement(t, database, key, "subscription.remove_requested")
}

func TestAnEventAnotherStreamWouldStoreStaysPending(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	conn, js := streamCheckBus(t, url)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{NATSURL: url})
	p.waitHealthy(t)
	bustest.RemoveStream(t, js)
	testnats.AwaitStreamDeleteCleanups(t)
	const other = "OTHER_DISPATCH_ISSUES"
	bustest.TakeSubjectsInto(t, conn, other, []string{"notifications.dispatch.issue.>"})
	key, _ := p.createIssue(t)
	issue := waitForStreamCheckBackoff(t, database, key, "expected stream "+strconv.Quote(bus.Stream))
	testwait.Until(t, "the event that stays pending to show its age on /metrics", func() (float64, bool) {
		age := metricSample(t, scrapeMetrics(t, p), outbox.OldestUnsentMetric)
		return age, age > 0
	})
	info, err := js.StreamInfo(other)
	if err != nil || info.State.Msgs != 0 {
		t.Fatalf("read %s after the refused publish: %+v, %v; want no message stored", other, info, err)
	}
	bustest.RemoveStreamNamed(t, js, other)
	testnats.AwaitStreamDeleteCleanups(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	waitForStreamCheckSettlement(t, database, key, "issue.created")
	wantBothIssueStreamCopies(t, js, key, issue.id)
}

func streamCheckBus(t *testing.T, url string) (*natsgo.Conn, natsgo.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return conn, js
}

func waitForStreamHealthAndMetric(t *testing.T, p *dispatchProcess, missing []string, gauge int) {
	t.Helper()
	line := fmt.Sprintf("envoy_dispatch_nats_stream_missing{stream=%q} %d\n", bus.Stream, gauge)
	var last string
	if !testwait.Holds(15*time.Second, 100*time.Millisecond, func() bool {
		status, health := p.health(t)
		if status != http.StatusOK || !health.OK || health.NATS == nil || !*health.NATS || health.MissingStreams == nil || !slices.Equal(*health.MissingStreams, missing) {
			last = fmt.Sprintf("/healthz: %d %+v", status, health)
			return false
		}
		body := p.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
		if !strings.Contains(string(body), line) {
			last = fmt.Sprintf("/metrics lacks %q", line)
			return false
		}
		return true
	}) {
		t.Fatalf("missing_streams = %q and stream metric = %d did not appear within 15 s; last %s:\n%s", missing, gauge, last, p.Output)
	}
}

type streamCheckEvent struct {
	id        int64
	published *time.Time
	attempts  int
	failure   *string
	pending   bool
}

func readStreamCheckEvent(t *testing.T, database *store.Store, issue, kind string) streamCheckEvent {
	t.Helper()
	var row streamCheckEvent
	if err := database.Pool.QueryRow(t.Context(), `
		select id, published_at, attempt_count, publish_error, coalesce((payload ->> 'pending')::boolean, false)
		from events where coalesce(issue_key, '') = $1 and type = $2`, issue, kind).
		Scan(&row.id, &row.published, &row.attempts, &row.failure, &row.pending); err != nil {
		t.Fatalf("read %s event for %q: %v", kind, issue, err)
	}
	return row
}

func waitForStreamCheckBackoff(t *testing.T, database *store.Store, issue, cause string) streamCheckEvent {
	t.Helper()
	return testwait.UntilPolling(t, 100*time.Millisecond, "the issue event to count an attempt and record "+cause, func() (streamCheckEvent, bool) {
		row := readStreamCheckEvent(t, database, issue, "issue.created")
		if row.published != nil {
			t.Fatalf("the issue's event was marked published without the notification stream: %+v", row)
		}
		return row, row.attempts > 0 && row.failure != nil && strings.Contains(*row.failure, cause)
	})
}

func waitForStreamCheckSettlement(t *testing.T, database *store.Store, issue, kind string) streamCheckEvent {
	t.Helper()
	var row streamCheckEvent
	testwait.WithinPolling(t, retry.MaxDelay+15*time.Second, 100*time.Millisecond, kind+" to settle as published", func() bool {
		row = readStreamCheckEvent(t, database, issue, kind)
		return row.published != nil
	})
	return row
}

func wantBothIssueStreamCopies(t *testing.T, js natsgo.JetStreamContext, key string, id int64) {
	t.Helper()
	forms := contracts.TopicForms(contracts.LegacyDispatchIssueSubject(key, "issue.created"))
	eventID := fmt.Sprintf("dispatch-%d", id)
	var got []string
	for _, msg := range readStreamMessagesFrom(t, js, 0) {
		if msg.item.EventID == eventID {
			got = append(got, msg.subject)
		}
	}
	slices.Sort(got)
	slices.Sort(forms)
	if len(forms) != 2 || !slices.Equal(got, forms) {
		t.Fatalf("issue event %d stored on %v, want exactly one copy on each issue subject %v", id, got, forms)
	}
}
