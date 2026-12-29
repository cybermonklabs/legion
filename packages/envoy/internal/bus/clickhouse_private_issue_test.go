package bus

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestClickHousePrivateIssueMigrationPreservesTheDurableAndItsPendingMessages(t *testing.T) {
	t.Parallel()
	client := startClickHouseOwner(t, captureLogs())
	config := ClickHouseDurableConfig()
	config.FilterSubjects = []string{DispatchTopicPrefix + ">"}
	config.MaxAckPending = 19
	config.AckWait = 37 * time.Second
	config.Metadata = map[string]string{"operator": "kept"}
	if _, err := client.JS().AddConsumer(Stream, &config); err != nil {
		t.Fatal(err)
	}
	for id := 1; id <= 2; id++ {
		item := privateIssueClickHouseEnvelope(id, "notifications.dispatch.issue.BB.BB-1.comment.created")
		if err := client.PublishStoredAs(t.Context(), item.Topic, item, StoredMsgID(item)); err != nil {
			t.Fatal(err)
		}
	}
	subscription, err := client.JS().PullSubscribe("", ClickHouseDurable, nats.Bind(Stream, ClickHouseDurable))
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Unsubscribe()
	messages, err := subscription.Fetch(1, nats.Context(t.Context()))
	if err != nil || len(messages) != 1 {
		t.Fatalf("fetch the first message: %d messages, %v", len(messages), err)
	}
	if err := messages[0].AckSync(nats.Context(t.Context())); err != nil {
		t.Fatal(err)
	}
	before, err := client.JS().ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := client.MigrateClickHousePrivateIssueFilter(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	after, err := client.JS().ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Consumer != before.AckFloor.Consumer || after.AckFloor.Stream != before.AckFloor.Stream || after.NumAckPending != before.NumAckPending || after.NumPending != before.NumPending {
		t.Fatalf("migration changed durable progress: before %+v, after %+v", before, after)
	}
	if after.Config.MaxAckPending != 19 || after.Config.AckWait != 37*time.Second || after.Config.Metadata["operator"] != "kept" {
		t.Fatalf("migration changed non-filter settings: %+v", after.Config)
	}
	want := []string{DispatchTopicPrefix + ">", contracts.PrivateDispatchIssueSubjects}
	if !slices.Equal(slices.Sorted(slices.Values(after.Config.FilterSubjects)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("filters = %v, want %v", after.Config.FilterSubjects, want)
	}
	for index, subject := range []string{
		"private.BB.notifications.dispatch.issue.BB-1.comment.created",
		"private.BB.notifications.dispatch.issue.BB.BB-1.comment.created",
		"private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed",
	} {
		item := privateIssueClickHouseEnvelope(index+3, subject)
		if err := client.PublishStoredAs(t.Context(), subject, item, StoredMsgID(item)); err != nil {
			t.Fatal(err)
		}
	}
	messages, err = subscription.Fetch(4, nats.Context(t.Context()))
	if err != nil || len(messages) != 4 {
		t.Fatalf("durable lost old pending or new private messages: %d, %v", len(messages), err)
	}
	for _, message := range messages {
		if err := message.AckSync(nats.Context(t.Context())); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClickHousePrivateIssueMigrationRefusesCrossingFiltersWithoutChangingThem(t *testing.T) {
	t.Parallel()
	client := startClickHouseOwner(t, captureLogs())
	config := ClickHouseDurableConfig()
	config.FilterSubjects = []string{"private.BB.notifications.dispatch.>"}
	if _, err := client.JS().AddConsumer(Stream, &config); err != nil {
		t.Fatal(err)
	}
	before, err := client.JS().ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.MigrateClickHousePrivateIssueFilter(t.Context()); err == nil {
		t.Fatal("a crossing filter was silently widened to another private project")
	}
	after, err := client.JS().ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil || !reflect.DeepEqual(before.Config, after.Config) || !before.Created.Equal(after.Created) {
		t.Fatalf("refused migration changed the durable: before %+v, after %+v, %v", before, after, err)
	}
}

func TestClickHousePrivateIssueMigrationLeavesUnreadStateAsAnError(t *testing.T) {
	t.Parallel()
	client := startClickHouseOwner(t, captureLogs())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := client.MigrateClickHousePrivateIssueFilter(ctx); err == nil {
		t.Fatal("an unread durable was reported migrated")
	}
}

func privateIssueClickHouseEnvelope(id int, subject string) contracts.Envelope {
	return contracts.Envelope{
		EventID: fmt.Sprintf("dispatch-%d", id), Source: "dispatch", SourceEventID: fmt.Sprint(id), TraceID: fmt.Sprintf("dispatch-%d", id),
		Topic: subject, DedupeKey: fmt.Sprintf("dispatch-%d", id), IssuedAt: 1, PayloadSummary: "BB-1 private issue",
		Payload: fmt.Sprintf(`{"id":%d,"issue_key":"BB-1","project":"BB","type":"comment.created"}`, id),
	}
}
