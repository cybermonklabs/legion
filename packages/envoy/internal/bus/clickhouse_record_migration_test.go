package bus

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

func frozenClickHouseRecordConfig() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable: ClickHouseDurable,
		FilterSubjects: []string{
			"notifications.dispatch.>",
			"notifications.legion.*.state",
			"notifications.legion.*.worker",
			"notifications.github.>",
			"notifications.envoy.refused_message_end.>",
			contracts.GithubRateTopicPrefix + ">",
		},
		AckPolicy:     nats.AckExplicitPolicy,
		DeliverPolicy: nats.DeliverAllPolicy,
		ReplayPolicy:  nats.ReplayInstantPolicy,
		MaxDeliver:    -1,
		MaxAckPending: 17,
		AckWait:       time.Minute,
		Description:   "deployed event-store reader",
		Metadata:      map[string]string{"deployment": "preserve-me"},
	}
}

func TestClickHouseRecordFilterMigrationPreservesTheDurableAndUnreadMessages(t *testing.T) {
	t.Parallel()
	client := startClickHouseOwner(t, captureLogs())
	js := client.JS()
	deployed := frozenClickHouseRecordConfig()
	if _, err := js.AddConsumer(Stream, &deployed); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("", ClickHouseDurable, nats.Bind(Stream, ClickHouseDurable))
	if err != nil {
		t.Fatal(err)
	}
	publish := func(subject, body string) {
		t.Helper()
		if _, err := js.Publish(subject, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	fetch := func(want string) *nats.Msg {
		t.Helper()
		messages, err := sub.Fetch(1, nats.Context(t.Context()))
		if err != nil || len(messages) != 1 {
			t.Fatalf("fetch %s: %d messages, %v", want, len(messages), err)
		}
		if string(messages[0].Data) != want {
			t.Fatalf("fetched %q, want %q", messages[0].Data, want)
		}
		return messages[0]
	}
	publish("notifications.dispatch.record.AA.AA-1.plan.recorded", "acked")
	if err := fetch("acked").AckSync(); err != nil {
		t.Fatal(err)
	}
	publish("notifications.dispatch.record.AA.AA-1.step.recorded", "delivered-unacked")
	unacked := fetch("delivered-unacked")
	publish("notifications.dispatch.record.AA.AA-2.plan.recorded", "unread-public")
	before, err := js.ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil {
		t.Fatal(err)
	}
	if before.AckFloor.Consumer != 1 || before.NumAckPending != 1 || before.NumPending != 1 {
		t.Fatalf("the old durable does not hold the control's acked, unacked and unread state: %+v", before)
	}
	if err := client.MigrateClickHousePrivateRecordFilter(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := js.ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Consumer < before.AckFloor.Consumer || after.AckFloor.Stream < before.AckFloor.Stream ||
		after.NumAckPending != 1 || after.NumPending != 1 {
		t.Fatalf("migration replaced or moved the durable, or lost owed messages: before %+v, after %+v", before, after)
	}
	settings, expected := after.Config, before.Config
	settings.FilterSubjects, settings.FilterSubject = expected.FilterSubjects, expected.FilterSubject
	settings.Metadata, expected.Metadata = OwnMetadata(settings.Metadata, 0), OwnMetadata(expected.Metadata, 0)
	if !reflect.DeepEqual(settings, expected) {
		t.Fatalf("migration changed non-filter settings: before %+v, after %+v", before.Config, after.Config)
	}
	if after.Config.Metadata["deployment"] != "preserve-me" || after.Config.Description != expected.Description || after.Config.MaxAckPending != 17 {
		t.Fatalf("migration lost the deployed durable's own settings: %+v", after.Config)
	}
	for _, filter := range consumerFilters(before.Config) {
		if !slices.ContainsFunc(consumerFilters(after.Config), func(got string) bool { return SubjectContains(got, filter) }) {
			t.Errorf("migration lost deployed filter %s: %v", filter, consumerFilters(after.Config))
		}
	}
	stream, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(stream.Config.Subjects, func(subject string) bool { return SubjectContains(subject, privateRecordFilter) }) {
		stream.Config.Subjects = append(stream.Config.Subjects, privateRecordFilter)
		if _, err := js.UpdateStream(&stream.Config); err != nil {
			t.Fatal(err)
		}
	}
	publish("private.BB.notifications.dispatch.record.BB.BB-1.plan.recorded", "unread-private-plan")
	publish("private.BB.notifications.dispatch.record.BB.BB-1.step.recorded", "unread-private-step")
	if err := unacked.Nak(); err != nil {
		t.Fatal(err)
	}
	owed := map[string]int{}
	for range 4 {
		messages, err := sub.Fetch(1, nats.Context(t.Context()))
		if err != nil || len(messages) != 1 {
			t.Fatalf("fetch owed messages: %d, %v", len(messages), err)
		}
		owed[string(messages[0].Data)]++
		if err := messages[0].AckSync(); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]int{"delivered-unacked": 1, "unread-public": 1, "unread-private-plan": 1, "unread-private-step": 1}
	if !reflect.DeepEqual(owed, want) {
		t.Fatalf("owed messages = %v, want %v", owed, want)
	}
	settled, err := js.ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.MigrateClickHousePrivateRecordFilter(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureClickHouseDurable(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := client.createClickHouseDurable(t.Context(), deployed); err == nil {
		t.Fatal("the older create-only owner overwrote the upgraded durable")
	}
	again, err := js.ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Created.Equal(before.Created) || !reflect.DeepEqual(again.Config, after.Config) ||
		again.AckFloor.Consumer < settled.AckFloor.Consumer || again.AckFloor.Stream < settled.AckFloor.Stream || again.NumPending != 0 || again.NumAckPending != 0 {
		t.Fatalf("idempotent migration or an older Ensure changed the upgraded durable: %+v", again)
	}
}

func TestClickHouseRecordMigrationPreservesExistingFilterCoverage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		filters   []string
		unchanged bool
	}{
		{"single public filter", []string{"notifications.dispatch.>"}, false},
		{"unfiltered", nil, true},
		{"already covers every private lane", []string{"notifications.dispatch.>", "private.>"}, true},
		{"already covers the record family", []string{"notifications.dispatch.>", privateRecordFilter}, true},
		{"a filter the record family wholly contains", []string{"notifications.dispatch.>", "private.BB.notifications.dispatch.record.BB.>"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := startClickHouseOwner(t, captureLogs())
			before := addClickHouseDurable(t, client, row.filters)
			if err := client.MigrateClickHousePrivateRecordFilter(t.Context()); err != nil {
				t.Fatal(err)
			}
			after, err := client.JS().ConsumerInfo(Stream, ClickHouseDurable)
			if err != nil {
				t.Fatal(err)
			}
			for _, filter := range append(consumerFilters(before.Config), privateRecordFilter) {
				if !slices.ContainsFunc(consumerFilters(after.Config), func(got string) bool { return SubjectContains(got, filter) }) {
					t.Errorf("%s is not covered by %v", filter, consumerFilters(after.Config))
				}
			}
			if !after.Created.Equal(before.Created) {
				t.Fatal("migration replaced the durable")
			}
			if row.unchanged && !reflect.DeepEqual(after.Config, before.Config) {
				t.Fatalf("migration changed a covering durable: before %+v, after %+v", before.Config, after.Config)
			}
		})
	}
}

func TestClickHouseRecordMigrationRefusesACrossingFilterAndLeavesTheDurable(t *testing.T) {
	t.Parallel()
	for _, crossing := range []string{"private.BB.>", "private.*.notifications.*.record.BB.>"} {
		t.Run(crossing, func(t *testing.T) {
			t.Parallel()
			client := startClickHouseOwner(t, captureLogs())
			before := addClickHouseDurable(t, client, []string{"notifications.dispatch.>", crossing})
			if err := client.MigrateClickHousePrivateRecordFilter(t.Context()); err == nil {
				t.Fatalf("migration accepted a filter that crosses the record family: %s", crossing)
			}
			after, err := client.JS().ConsumerInfo(Stream, ClickHouseDurable)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(after.Config, before.Config) || !after.Created.Equal(before.Created) {
				t.Fatalf("a refused migration changed the durable: before %+v, after %+v", before.Config, after.Config)
			}
		})
	}
}

func addClickHouseDurable(t *testing.T, client *Client, filters []string) *nats.ConsumerInfo {
	t.Helper()
	config := frozenClickHouseRecordConfig()
	config.FilterSubjects = slices.Clone(filters)
	if len(filters) == 1 {
		config.FilterSubject, config.FilterSubjects = filters[0], nil
	}
	info, err := client.JS().AddConsumer(Stream, &config)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestClickHouseRecordMigrationDoesNotCreateAMissingDurable(t *testing.T) {
	t.Parallel()
	client := startClickHouseOwner(t, captureLogs())
	if err := client.MigrateClickHousePrivateRecordFilter(t.Context()); err == nil {
		t.Fatal("migration reported success for a durable that has not been ensured")
	}
	if _, err := client.JS().ConsumerInfo(Stream, ClickHouseDurable); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("migration created the missing durable: %v", err)
	}
}
