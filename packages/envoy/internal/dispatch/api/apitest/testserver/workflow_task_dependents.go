//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func DependencyEventAfter(t *testing.T, tour *RouteTour, issue, kind string, after int64) int64 {
	t.Helper()
	var ids []int64
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(id order by id), '{}') from events where issue_key = $1 and type = $2 and id > $3
	`, issue, kind, after).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 {
		t.Fatalf("found %d committed %s events for %s after %d, want one (%v)", len(ids), kind, issue, after, ids)
	}
	return ids[0]
}

func RunTaskDependencyOutbox(t *testing.T, tour *RouteTour) *envoybustest.Client {
	t.Helper()
	client, err := envoybustest.ConnectOwningStream([]string{testnats.URL(t)}, envoybustest.WithReplicas(1), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect to the test notification stream: %v", err)
	}
	testcleanup.Add(t, func() { envoybustest.Close(t, client) })
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	wake := hubtest.Wakes(t, tour.Database, events.EventsChannel)[0]
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store:              tour.Database,
			Publisher:          client,
			Broker:             api.ServerDepsForTest(tour.Served).Events,
			Listen:             tour.Database.Pool.Listener,
			Events:             wake,
			RunRankOrders:      api.ServerRunRankOrdersFuncForTest(tour.Served),
			TaskPlanDependents: workflowstore.DependentTaskPlanIssueKeysOfSources,
		}).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the task dependency outbox to stop", stopped)
	})
	return client
}

func AssertTaskDependencyReceipts(t *testing.T, tour *RouteTour, js natsgo.JetStreamContext, id int64, recipients map[string]string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("publication of Dispatch event %d", id), func() (bool, bool) {
		var published bool
		if err := tour.Database.Pool.QueryRow(t.Context(), "select published_at is not null from event_delivery where id = $1", id).Scan(&published); err != nil {
			t.Fatalf("read publication of event %d: %v", id, err)
		}
		return published, published
	})
	const kind = "workflow.task.dependency_changed"
	wants := make(map[string]string, len(recipients))
	for key, project := range recipients {
		topic := contracts.DispatchIssueSubject(project, key, kind)
		wants[topic] = key
	}
	stream, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	if stream.State.Msgs == 0 {
		t.Fatal("the notification stream stored no messages")
	}
	eventID := fmt.Sprintf("dispatch-%d", id)
	seen := make(map[string]int)
	for seq := stream.State.FirstSeq; seq <= stream.State.LastSeq; seq++ {
		message, err := js.GetMsg(testnatsstream.NotificationsStream, seq)
		if err != nil {
			t.Fatalf("read notification stream message %d: %v", seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode notification stream message %d: %v", seq, err)
		}
		if item.EventID != eventID || !strings.HasSuffix(message.Subject, "."+kind) {
			continue
		}
		seen[message.Subject]++
		key, ok := wants[message.Subject]
		if !ok {
			t.Errorf("source event %d woke unexpected recipient %s", id, message.Subject)
			continue
		}
		var payload struct {
			ID       int64                      `json:"id"`
			IssueKey string                     `json:"issue_key"`
			Project  string                     `json:"project"`
			Seq      int64                      `json:"seq"`
			Type     string                     `json:"type"`
			Actor    model.Actor                `json:"actor"`
			Notify   *bool                      `json:"notify"`
			Quiet    bool                       `json:"quiet"`
			Payload  map[string]json.RawMessage `json:"payload"`
		}
		decoder := json.NewDecoder(strings.NewReader(item.Payload))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			t.Fatalf("decode the wake on %s: %v", message.Subject, err)
		}
		if payload.Seq != 1 || payload.Notify == nil || *payload.Notify || payload.Payload == nil {
			t.Errorf("wake on %s carries %s; want seq 1, notify false and an object as payload, which a daemon that does not know the type demands of every event",
				message.Subject, item.Payload)
		}
		if payload.Actor.Kind == "" || !payload.Quiet {
			t.Errorf("wake on %s carries %s; want an actor and quiet true, or a session that follows the issue is shown it", message.Subject, item.Payload)
		}
		if payload.ID != id || payload.IssueKey != key || payload.Project != recipients[key] || payload.Type != kind ||
			item.SourceSession != "" || item.InReplyTo != "" ||
			item.PayloadSummary != key+" task dependency changed" || item.SourceEventID != fmt.Sprint(id) ||
			item.Topic != message.Subject || item.DedupeKey != eventID+":dependency:"+key {
			t.Errorf("wake on %s includes the wrong identity or source evidence: %+v", message.Subject, item)
		}
	}
	receipts := apitest.PublishedDestinations(t, tour.Database, id)
	t.Logf("source event %d JetStream wakes = %v, Postgres receipts = %v", id, seen, receipts)
	for subject := range wants {
		if seen[subject] != 1 || !slices.Contains(receipts, subject) {
			t.Errorf("source event %d has %d JetStream wakes for %s, want exactly one and a Postgres receipt",
				id, seen[subject], subject)
		}
	}
}
