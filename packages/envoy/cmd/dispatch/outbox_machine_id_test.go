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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

const fastBatchReplySuffix = ".$FI"

// repliesOf is the reply subject of every send of written's events that sends has heard and no
// earlier call read. A fast batch that waits long for an answer asks for it with an empty message.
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
		if len(msg.Data) == 0 {
			continue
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

func fastBatchesOf(t *testing.T, inbox string, replies []string) map[string]int {
	t.Helper()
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
	return batches
}

func requireNoBatchUnderASharedInbox(t *testing.T, path *envoybustest.ReplyPath) {
	t.Helper()
	items := make([]envoybustest.BatchItem, 3)
	for i := range items {
		id := fmt.Sprintf("shared-inbox-%d", i)
		item := contracts.Envelope{EventID: id, DedupeKey: id, Source: "dispatch", SourceEventID: id,
			Topic: contracts.LegacyDispatchIssueSubject("T-2", "message.created"), Payload: `{}`}
		items[i] = envoybustest.BatchItem{Subject: item.Topic, Item: item, MsgID: envoybustest.StoredMsgID(item)}
	}
	outcome := testwait.Receive(t, "a batch asked of a shared inbox", path.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome)
	var stopped *envoybustest.BatchStopError
	if !errors.As(outcome.Err, &stopped) || !errors.Is(stopped.Cause, envoybustest.ErrSharedInboxTakesNoBatch) || outcome.Sent != 0 {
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
	sends, err := admin.SubscribeSync(envoybustest.NotificationTopicPrefix + ">")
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
			path, err := dialOutbox([]string{proxy.URL()}, testnats.SeedOnly(seed), natscred.EnvironmentCredential(testnats.SeedOnly(seed)), inbox, nil, envoybustest.WithLogger(envoybustest.Logger(t)))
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
			batches := fastBatchesOf(t, inbox, replies)
			counted := func() (bool, bool) {
				response := httptest.NewRecorder()
				startup.met.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
				found := strings.Contains(response.Body.String(), "envoy_dispatch_outbox_windows_total{")
				return found, found
			}
			handed, _ := counted()
			if row.batched {
				testwait.Until(t, "the run handed to the bus as a batch counted, which follows the mark of its last event", counted)
			}
			switch {
			case len(replies) != 40:
				t.Fatalf("the lane went in %d sends, want 40", len(replies))
			case !row.batched && (len(batches) != 0 || handed):
				t.Fatalf("the lane went in batches %v, a run handed to the bus as a batch %t; want each publish alone", batches, handed)
			case row.batched && !slices.Equal(slices.Collect(maps.Values(batches)), []int{40}):
				t.Fatalf("the lane went in batches %v, want one fast batch of 40", batches)
			}
			body := httptest.NewRecorder()
			dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{outbox: path},
				startup.outboxPublisher, nil, "", nil, issuers{}, nil).ServeHTTP(body, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			if want := fmt.Sprintf(`"outbox_one_at_a_time":%t`, !row.batched); !strings.Contains(body.Body.String(), want) {
				t.Fatalf("/healthz %s = %s, want %s", row.name, body.Body, want)
			}
			info, err := js.StreamInfo(testnatsstream.NotificationsStream)
			if err != nil {
				t.Fatal(err)
			}
			answer := proxy.WithholdPublishAck(testnatsstream.NotificationsStream, info.State.LastSeq+1)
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
	provisionStreamsBesideNotifications(t, js)
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`,
	)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: server.URL(), SkipProvision: true, Env: map[string]string{natscred.NkeySeedEnvVar: seed},
	})
	process.waitHealthy(t)
	if !process.loggedLine(logLineStarting("dispatch: " + machineIDSetting + " is unset").at("WARNING")) {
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
	sends, err := admin.SubscribeSync(envoybustest.NotificationTopicPrefix + ">")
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
