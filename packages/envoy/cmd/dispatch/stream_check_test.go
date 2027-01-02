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

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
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
			naming := p.linesMatching(logLineStarting("").at("ERROR").where("naming "+testnatsstream.NotificationsStream, func(line dispatchlog.Line) bool {
				return strings.Contains(line.Raw, testnatsstream.NotificationsStream)
			}))
			if p.Cmd.ProcessState.ExitCode() != 1 || len(naming) != 1 {
				t.Errorf("exit code %d and %d ERROR lines naming %s, want exit 1 and one line, the refused start:\n%s", p.Cmd.ProcessState.ExitCode(), len(naming), testnatsstream.NotificationsStream, out)
			}
			for _, line := range naming {
				if !logLine("dispatch: refusing the start", "stream", testnatsstream.NotificationsStream, "error", want).holds(line) {
					t.Errorf("Dispatch logged the ERROR line\n%s\nwant only its refused start, with msg %q, stream %s and the error\n%s", line.Raw, "dispatch: refusing the start", testnatsstream.NotificationsStream, want)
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

// The stream is provisioned before the witness starts, and a Dispatch process that connected,
// served and exited asked NATS to write no stream: Dispatch creates and raises no bucket. The
// witness's control is a bucket the test creates on the same account once the process has exited,
// which the same watch must report, so an empty answer is the process's and not a watch that sees
// nothing.
func TestADefaultDispatchStartWritesNoStream(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	writes := testnats.WatchStreamWrites(t, url)
	github := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(github.Close)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		NATSURL: url, SkipProvision: true, Env: githubAppEnv(t, github.URL),
	})
	p.waitHealthy(t)
	waitForStreamHealthAndMetric(t, p, []string{}, 0)
	p.Terminate(t)
	p.WaitExit(t, "serving connected to NATS")
	if got := writes.Take(t); len(got) != 0 {
		t.Fatalf("Dispatch asked NATS to write streams %v, want none", got)
	}
	_, js := streamCheckBus(t, url)
	const control = "dispatch_stream_writes_control"
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: control}); err != nil {
		t.Fatalf("create the control bucket: %v", err)
	}
	if got, want := writes.Take(t), []string{"$JS.API.STREAM.CREATE.KV_" + control}; !slices.Equal(got, want) {
		t.Fatalf("the watch saw %v of the control bucket's create, want %v", got, want)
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
	checkDispatchStartsWithoutNATS(t, "nats://"+testport.Refused(t))
}

func TestAServerWhoseBusHandshakeHangsServesAfterTheBound(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	held, heldAt := hold.Hold(), make(chan time.Time, 1)
	go func() {
		<-held
		heldAt <- time.Now()
	}()
	p := checkDispatchStartsWithoutNATS(t, hold.URL())
	began := testwait.Receive(t, "the proxy to hold a NATS handshake", heldAt)
	hold.Release()
	dialGaveUp := logLine("envoy nats reconnect attempt failed", "name", "dispatch-outbox")
	p.awaitLoggedLine(t, dialGaveUp)
	outbox := p.loggedLineAt(t, dialGaveUp)
	checked := p.loggedLineAt(t, logLineStarting("dispatch: NATS did not answer at start"))
	// The start's own dial and its stream check each take one dial's bound. Side by side with them, the
	// outbox's dial ends with the check at the latest, give or take a little; after them, it ends one
	// bound later, which is half of what the two took.
	if late, took := outbox.Sub(checked), checked.Sub(began); late >= took/4 {
		t.Fatalf("the outbox's first dial gave up %s after the start's stream check, which ended %s after the first dial began: the start waited for the two one after the other", late, took)
	}
}

func checkDispatchStartsWithoutNATS(t *testing.T, url string) *dispatchProcess {
	t.Helper()
	database := storetest.Open(t)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{NATSURL: url, SkipProvision: true})
	p.waitHealthy(t)
	if status, health := p.health(t); status != http.StatusOK || !health.OK || health.NATS == nil || *health.NATS || health.MissingStreams != nil {
		t.Fatalf("/healthz with no NATS answer = %d %+v, want 200, ok true, nats false and missing_streams null", status, health)
	}
	p.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
	if !p.loggedLine(logLine("dispatch: NATS did not answer at start; serving, and the stream is read once it answers").at("INFO")) {
		t.Fatalf("boot did not log the unanswered start check:\n%s", p.Output)
	}
	return p
}

func TestAServerWhoseBusAnswersLateWithoutTheStreamReportsIt(t *testing.T) {
	t.Parallel()
	srv, url := testnats.Start(t)
	srv.Stop(t)
	p := checkDispatchStartsWithoutNATS(t, url)
	srv.Start(t)
	waitForStreamHealthAndMetric(t, p, []string{testnatsstream.NotificationsStream}, 1)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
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
	envoybustest.RemoveStream(t, js)
	waitForStreamHealthAndMetric(t, p, []string{testnatsstream.NotificationsStream}, 1)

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
	p.call(t, http.MethodPost, "/api/v2/priorities", `{"id":"stream-check","title":"Stream check"}`, http.StatusCreated)
	p.call(t, http.MethodDelete, "/api/v2/issues/"+key+"/subscribers/planner", "", http.StatusAccepted)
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

	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	waitForStreamHealthAndMetric(t, p, []string{}, 0)
	waitForStreamCheckSettlement(t, database, key, "issue.created")
	wantOneIssueStreamCopy(t, js, key, issue.id)
	waitForStreamCheckSettlement(t, database, key, "subscription.remove_requested")
}

func TestAnEventAnotherStreamWouldStoreStaysPending(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	conn, js := streamCheckBus(t, url)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{NATSURL: url})
	p.waitHealthy(t)
	envoybustest.RemoveStream(t, js)
	testnats.AwaitStreamDeleteCleanups(t)
	const other = "OTHER_DISPATCH_ISSUES"
	envoybustest.TakeSubjectsInto(t, conn, other, []string{"notifications.dispatch.issue.>"})
	key, _ := p.createIssue(t)
	issue := waitForStreamCheckBackoff(t, database, key, "expected stream "+strconv.Quote(testnatsstream.NotificationsStream))
	testwait.Until(t, "the event that stays pending to show its age on /metrics", func() (float64, bool) {
		age := metricSample(t, scrapeMetrics(t, p), outbox.OldestUnsentMetric)
		return age, age > 0
	})
	info, err := js.StreamInfo(other)
	if err != nil || info.State.Msgs != 0 {
		t.Fatalf("read %s after the refused publish: %+v, %v; want no message stored", other, info, err)
	}
	envoybustest.RemoveStreamNamed(t, js, other)
	testnats.AwaitStreamDeleteCleanups(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	waitForStreamCheckSettlement(t, database, key, "issue.created")
	wantOneIssueStreamCopy(t, js, key, issue.id)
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

func provisionStreamsBesideNotifications(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	if err := envoybustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision private-projects bucket: %v", err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatalf("provision CI evidence streams: %v", err)
	}
}

func waitForStreamHealthAndMetric(t *testing.T, p *dispatchProcess, missing []string, gauge int) {
	t.Helper()
	line := fmt.Sprintf("envoy_dispatch_nats_stream_missing{stream=%q} %d\n", testnatsstream.NotificationsStream, gauge)
	testwait.UntilPolling(t, 100*time.Millisecond, fmt.Sprintf("missing_streams = %q and the stream metric = %d", missing, gauge), func() (withOutput[string], bool) {
		status, health := p.health(t)
		if status != http.StatusOK || !health.OK || health.NATS == nil || !*health.NATS || health.MissingStreams == nil || !slices.Equal(*health.MissingStreams, missing) {
			return readWith(fmt.Sprintf("/healthz: %d %+v", status, health), p.Output), false
		}
		body := p.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
		if !strings.Contains(string(body), line) {
			return readWith(fmt.Sprintf("/metrics lacks %q", line), p.Output), false
		}
		return readWith("both", p.Output), true
	})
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
		from event_delivery where coalesce(issue_key, '') = $1 and type = $2`, issue, kind).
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

func wantOneIssueStreamCopy(t *testing.T, js natsgo.JetStreamContext, key string, id int64) {
	t.Helper()
	want := contracts.DispatchIssueSubject("STOP", key, "issue.created")
	eventID := fmt.Sprintf("dispatch-%d", id)
	var got []string
	for _, msg := range readStreamMessagesFrom(t, js, 0) {
		if msg.item.EventID == eventID {
			got = append(got, msg.subject)
		}
	}
	if !slices.Equal(got, []string{want}) {
		t.Fatalf("issue event %d stored on %v, want exactly one copy, on %s", id, got, want)
	}
}
