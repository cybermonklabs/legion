//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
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
	client, err := envoybustest.ConnectOwningStream([]string{testnats.URL(t)}, envoybustest.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect to the test notification stream: %v", err)
	}
	testcleanup.Add(t, func() { envoybustest.Close(t, client) })
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store:              tour.Database,
			Publisher:          client,
			Broker:             api.ServerDepsForTest(tour.Served).Events,
			Listen:             tour.Database.Pool.Listener,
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
		if err := tour.Database.Pool.QueryRow(t.Context(), "select published_at is not null from events where id = $1", id).Scan(&published); err != nil {
			t.Fatalf("read publication of event %d: %v", id, err)
		}
		return published, published
	})
	const kind = "workflow.task.dependency_changed"
	var sourceProject, sourceVisibility string
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select i.project_key, p.visibility from events e join issues i on i.key = coalesce(e.issue_key, e.payload->>'issue')
		join projects p on p.key = i.project_key where e.id = $1
	`, id).Scan(&sourceProject, &sourceVisibility); err != nil {
		t.Fatal(err)
	}
	type wantedWake struct {
		key     string
		id      int64
		created time.Time
	}
	wants := make(map[string]wantedWake, len(recipients))
	eventIDs := map[string]bool{events.EnvelopeEventID(id): true}
	for key, project := range recipients {
		topic := contracts.DispatchIssueSubject(project, key, kind)
		var targetVisibility string
		if err := tour.Database.Pool.QueryRow(t.Context(), `select visibility from projects where key = $1`, project).Scan(&targetVisibility); err != nil {
			t.Fatal(err)
		}
		if targetVisibility == model.ProjectPrivate {
			topic = contracts.PrivateSubject(project, topic)
		}
		wake := wantedWake{key: key}
		var published bool
		if err := tour.Database.Pool.QueryRow(t.Context(), `
			select coalesce(r.target_event_id, e.id), coalesce(target.created_at, e.created_at),
				coalesce(target.published_at, case when r.target_event_id is null then e.published_at end) is not null
			from events e left join outbox_task_reconciliations r on r.source_event_id = e.id and r.target_issue = $2
			left join events target on target.id = r.target_event_id where e.id = $1
		`, id, key).Scan(&wake.id, &wake.created, &published); err != nil {
			t.Fatal(err)
		}
		if hidden := sourceVisibility == model.ProjectPrivate && sourceProject != project; hidden != (wake.id != id) {
			t.Fatalf("source %d in %s (%s) target %s in %s has wrong receipt owner %d", id, sourceProject, sourceVisibility, key, project, wake.id)
		}
		if !published {
			testwait.Until(t, fmt.Sprintf("publication of target reconciliation %d", wake.id), func() (bool, bool) {
				if err := tour.Database.Pool.QueryRow(t.Context(), `select published_at is not null from events where id = $1`, wake.id).Scan(&published); err != nil {
					t.Fatal(err)
				}
				return published, published
			})
		}
		wants[topic] = wake
		eventIDs[events.EnvelopeEventID(wake.id)] = true
	}
	rows, err := tour.Database.Pool.Query(t.Context(), `select target_event_id from outbox_task_reconciliations where source_event_id = $1 and target_event_id is not null`, id)
	if err != nil {
		t.Fatal(err)
	}
	targetIDs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	for _, targetID := range targetIDs {
		eventIDs[events.EnvelopeEventID(targetID)] = true
	}
	stream, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	if stream.State.Msgs == 0 {
		t.Fatal("the notification stream stored no messages")
	}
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
		if !eventIDs[item.EventID] || !strings.HasSuffix(message.Subject, "."+kind) {
			continue
		}
		seen[message.Subject]++
		wake, ok := wants[message.Subject]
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
		eventID := events.EnvelopeEventID(wake.id)
		if payload.Seq != 1 || payload.Notify == nil || *payload.Notify || payload.Payload == nil {
			t.Errorf("wake on %s carries %s; want seq 1, notify false and an object as payload, which a daemon that does not know the type demands of every event",
				message.Subject, item.Payload)
		}
		if payload.Actor.Kind == "" || !payload.Quiet {
			t.Errorf("wake on %s carries %s; want an actor and quiet true, or a session that follows the issue is shown it", message.Subject, item.Payload)
		}
		if payload.ID != wake.id || payload.IssueKey != wake.key || payload.Project != recipients[wake.key] || payload.Type != kind ||
			item.SourceSession != "" || item.InReplyTo != "" ||
			item.PayloadSummary != wake.key+" task dependency changed" || item.SourceEventID != fmt.Sprint(wake.id) ||
			item.EventID != eventID || item.TraceID != eventID || item.IssuedAt != wake.created.UnixMilli() ||
			item.Topic != message.Subject || item.DedupeKey != eventID+":dependency:"+wake.key {
			t.Errorf("wake on %s includes the wrong identity or source evidence: %+v", message.Subject, item)
		}
	}
	for subject, wake := range wants {
		receipts := apitest.PublishedDestinations(t, tour.Database, wake.id)
		if seen[subject] != 1 || !slices.Contains(receipts, subject) {
			t.Errorf("source event %d target %d has %d JetStream wakes for %s, want exactly one and its own Postgres receipt",
				id, wake.id, seen[subject], subject)
		}
	}
}
