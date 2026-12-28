package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const fastBatchReplySuffix = ".$FI"

// repliesOf is the reply subject of every send of written's events that sends has heard and no
// earlier call read.
func repliesOf(t *testing.T, admin *natsgo.Conn, sends *natsgo.Subscription, written []model.Event) []string {
	t.Helper()
	if err := admin.Flush(); err != nil {
		t.Fatal(err)
	}
	heard, _, err := sends.Pending()
	if err != nil {
		t.Fatal(err)
	}
	var replies []string
	for range heard {
		msg, err := sends.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(written, func(event model.Event) bool { return fmt.Sprint(event.ID) == item.SourceEventID }) {
			replies = append(replies, msg.Reply)
		}
	}
	return replies
}

func requireNoBatchUnderASharedInbox(t *testing.T, path *bus.ReplyPath) {
	t.Helper()
	items := make([]contracts.Envelope, 3)
	for i := range items {
		id := fmt.Sprintf("shared-inbox-%d", i)
		items[i] = contracts.Envelope{EventID: id, DedupeKey: id, Source: "dispatch", SourceEventID: id,
			Topic: contracts.LegacyDispatchIssueSubject("T-2", "message.created"), Payload: `{}`}
	}
	outcome := testwait.Receive(t, "a batch asked of a shared inbox", path.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome)
	var stopped *bus.BatchStopError
	if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, bus.ErrSharedInboxTakesNoBatch) || outcome.Sent != 0 {
		t.Fatalf("a batch asked of a shared inbox = %+v, want it refused with nothing sent", outcome)
	}
}

// Three processes take the outbox in turn, on one database and one stream that allows fast batches.
// The first has no ENVOY_MACHINE_ID and runs under a grant that lacks the outbox's own inbox: it
// takes NATS's answers under _INBOX. and sends each publish alone. The grant gets that inbox before
// the second starts, which has the id and sends a lane of 20 events as one fast batch. The third has
// the id and a lane window of 1, as before a rollback of the image, and sends each publish alone.
// Each process leaves two events of the lane, one sent and not marked and a later one not sent, and
// the next stores both once, in order.
func TestTheOutboxKeepsItsOrderAcrossProcessesWithAndWithoutAMachineID(t *testing.T) {
	t.Parallel()
	const machine = "outbox-machine-id"
	server, seed, regrant := outboxInboxServer(t, machine, false)
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`,
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	sends, err := admin.SubscribeSync(bus.NotificationTopicPrefix + ">")
	if err != nil {
		t.Fatal(err)
	}
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	written := laneEvents("T-1", "before", 1)
	appendEvents(t, database, broker, written)
	for index, row := range []struct {
		name, machine string
		window        int
		batched       bool
	}{
		{name: "without the machine id", window: 200},
		{name: "with the machine id", machine: machine, window: 200, batched: true},
		{name: "with the machine id and a lane window of 1", machine: machine, window: 1},
	} {
		if !t.Run(row.name, func(t *testing.T) {
			if row.machine != "" {
				regrant(true)
			}
			proxy := testnats.StartProxy(t, server.URL())
			inbox, window := outboxReplies(row.machine, row.window)
			path, err := dialOutbox([]string{proxy.URL()}, testnats.SeedOnly(seed), inbox, nil)
			if err != nil {
				t.Fatalf("dial the outbox's reply path: %v", err)
			}
			t.Cleanup(path.Close)
			awaitReplyPath(t, path, "the outbox's inbox confirmed", confirmedAndOpen)
			shared := row.machine == ""
			requireOutboxReady(t, database, path, row.name)
			if shared {
				requireNoBatchUnderASharedInbox(t, path)
			}
			startup := runOutboxOn(t, path, sharedClientAs(t, server.URL(), seed), database, broker, window)
			sent := func(what string) {
				t.Helper()
				testwait.Until(t, what, func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
				requireStoredOnceInOrder(t, server.AdminURL, "T-1", written)
			}
			sent("the events that waited at the take sent, so the lane after them commits above the highest id it read")
			lane := laneEvents("T-1", fmt.Sprintf("run-%d", index), 20)
			appendEvents(t, database, broker, lane)
			written = append(written, lane...)
			sent("the lane of 20 events sent")
			replies := repliesOf(t, admin, sends, lane)
			batches := map[string]int{}
			for _, reply := range replies {
				under, ok := strings.CutPrefix(reply, inbox+".")
				if !ok {
					t.Fatalf("a send of the lane is answered on %q, want a reply subject under %s", reply, inbox)
				}
				if strings.HasSuffix(reply, fastBatchReplySuffix) {
					id, _, _ := strings.Cut(under, ".")
					batches[id]++
				}
			}
			response := httptest.NewRecorder()
			startup.met.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			handed := strings.Contains(response.Body.String(), "envoy_dispatch_outbox_windows_total{")
			switch {
			case len(replies) != 40:
				t.Fatalf("the lane went in %d sends, want 40", len(replies))
			case !row.batched && (len(batches) != 0 || handed):
				t.Fatalf("the lane went in batches %v, a run handed to the bus as a batch %t; want each publish alone", batches, handed)
			case row.batched && (!slices.Equal(slices.Collect(maps.Values(batches)), []int{40}) || !handed):
				t.Fatalf("the lane went in batches %v, want one fast batch of 40", batches)
			}
			body := httptest.NewRecorder()
			dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{outbox: path},
				startup.outboxPublisher, nil, "", nil, nil, issuers{}, nil).ServeHTTP(body, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			if want := fmt.Sprintf(`"outbox_one_at_a_time":%t`, !row.batched); !strings.Contains(body.Body.String(), want) {
				t.Fatalf("/healthz %s = %s, want %s", row.name, body.Body, want)
			}
			info, err := js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			answer := proxy.WithholdPublishAck(bus.Stream, info.State.LastSeq+1)
			unmarked, unsent := laneEvents("T-1", fmt.Sprintf("unmarked-%d", index), 1), laneEvents("T-1", fmt.Sprintf("unsent-%d", index), 1)
			appendEvents(t, database, broker, unmarked)
			testwait.Receive(t, "one more event stored with its answer withheld", answer.Held())
			appendEvents(t, database, broker, unsent)
			written = append(written, unmarked[0], unsent[0])
		}) {
			return
		}
		if left := unsentEvents(t, database); left != 2 {
			t.Fatalf("setup: the process %s left %d events unmarked, want one that it had sent and one that it had not", row.name, left)
		}
		stored := streamBySubject(t, server.AdminURL)
		held, after := fmt.Sprint(written[len(written)-2].ID), fmt.Sprint(written[len(written)-1].ID)
		if first := stored[issueSubjectsOf("T-1")[0]]; !slices.Contains(first, held) {
			t.Fatalf("setup: the process %s did not send event %s, whose answer it was to lose", row.name, held)
		}
		for subject, ids := range stored {
			if slices.Contains(ids, after) {
				t.Fatalf("setup: the process %s sent event %s on %s, which was to wait", row.name, after, subject)
			}
		}
	}
}

func TestADispatchWithoutAMachineIDServesUnderAGrantWithoutItsInbox(t *testing.T) {
	t.Parallel()
	server, seed, _ := outboxInboxServer(t, "outbox-whole-start", false)
	_, js := streamCheckBus(t, server.AdminURL)
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`,
	)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: server.URL(), SkipProvision: true, Env: map[string]string{bus.NkeySeedEnvVar: seed},
	})
	process.waitHealthy(t)
	if !process.logged("level=WARN", machineIDSetting+" is unset") {
		t.Fatalf("no Warn line says that %s is unset", machineIDSetting)
	}
	sent := func(what string) {
		t.Helper()
		testwait.Until(t, what, func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
	}
	written := laneEvents("T-1", "before", 1)
	appendEvents(t, database, broker, written)
	sent("the first event sent, so the lane after it commits above the highest id read at the take")
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	sends, err := admin.SubscribeSync(bus.NotificationTopicPrefix + ">")
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatal(err)
	}
	lane := laneEvents("T-1", "lane", 20)
	appendEvents(t, database, broker, lane)
	sent("the lane of 20 events sent")
	requireStoredOnceInOrder(t, server.AdminURL, "T-1", append(written, lane...))
	replies := repliesOf(t, admin, sends, lane)
	if len(replies) != 40 || slices.ContainsFunc(replies, func(reply string) bool {
		return !strings.HasPrefix(reply, natsgo.InboxPrefix) || strings.HasSuffix(reply, fastBatchReplySuffix)
	}) {
		t.Fatalf("the lane was answered on %v, want 40 publishes answered one by one under %s", replies, natsgo.InboxPrefix)
	}
}

// A process whose roles leave the outbox out does not depend on it. The server's grant lacks the
// inbox that ENVOY_MACHINE_ID names, and the worker process, which runs the outbox, is refused it and
// answers 503 on both probes. The api process beside it answers 200 on both, with each field of the
// reply path null, and only the worker ever connects as dispatch-outbox.
func TestAnAPIProcessIsReadyUnderAGrantWithoutTheOutboxsInbox(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const machine = "outbox-api-role"
	server, seed, _ := outboxInboxServer(t, machine, false)
	_, js := streamCheckBus(t, server.AdminURL)
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	start := func(role string) *dispatchProcess {
		return startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
			NATSURL: server.URL(), SkipProvision: true,
			Env: map[string]string{"DISPATCH_ROLES": role, machineIDSetting: machine, bus.NkeySeedEnvVar: seed},
		})
	}
	probe := func(process *dispatchProcess, path string) (int, map[string]any) {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, process.url(path), nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return 0, nil
		}
		defer response.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
			t.Fatalf("decode %s (status %d): %v", path, response.StatusCode, err)
		}
		return response.StatusCode, body
	}
	outboxConnections := func() int {
		count := 0
		for _, connection := range server.Connections(t) {
			if connection.Name == "dispatch-outbox" {
				count++
			}
		}
		return count
	}
	requireReady := func(process *dispatchProcess, when string) {
		t.Helper()
		testwait.Until(t, "the api process ready "+when, func() (string, bool) {
			status, body := probe(process, "/readyz")
			return fmt.Sprintf("%d %v", status, body), status == http.StatusOK
		})
		status, body := probe(process, "/healthz")
		if status != http.StatusOK || body["nats"] != true {
			t.Fatalf("the api process's /healthz %s = %d %v, want 200 with nats true", when, status, body)
		}
		for _, field := range []string{"outbox_nats", "outbox_inbox", "outbox_inbox_refused", "outbox_one_at_a_time"} {
			if value, held := body[field]; !held || value != nil {
				t.Fatalf("the api process's /healthz %s holds %s = %v (present %t), want null", when, field, value, held)
			}
		}
	}

	api := start("api")
	api.waitHealthy(t)
	requireReady(api, "alone")
	if count := outboxConnections(); count != 0 {
		t.Fatalf("the api process connected %d times as dispatch-outbox, want never", count)
	}
	worker := start("worker")
	testwait.Until(t, "control: the server's refusal of the worker process's inbox", func() (string, bool) {
		status, body := probe(worker, "/healthz")
		return fmt.Sprintf("%d %v", status, body), status == http.StatusServiceUnavailable && body["outbox_inbox"] == "refused"
	})
	if status, body := probe(worker, "/readyz"); status != http.StatusServiceUnavailable || !slices.Contains(body["missing"].([]any), any("outbox_inbox")) {
		t.Fatalf("control: the worker process's /readyz = %d %v, want 503 naming outbox_inbox", status, body)
	}
	if count := outboxConnections(); count == 0 {
		t.Fatal("control: the worker process never connected as dispatch-outbox")
	}
	requireReady(api, "beside the refused worker")
}
