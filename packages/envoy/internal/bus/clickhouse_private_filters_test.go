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
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestClickHousePrivateFilterMigrationPreservesTheDurableAndItsPendingMessages(t *testing.T) {
	t.Parallel()
	const (
		issue   = "notifications.dispatch.issue.BB.BB-1.comment.created"
		project = "notifications.dispatch.project.BB.project.updated"
	)
	families := []string{contracts.PrivateDispatchIssueSubjects, contracts.PrivateDispatchProjectSubjects, contracts.PrivateDispatchDocumentSubjects}
	arriving := []string{
		contracts.PrivateSubject("BB", issue),
		contracts.PrivateSubject("BB", "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"),
		contracts.PrivateSubject("BB", project),
		contracts.PrivateSubject("BB", "notifications.dispatch.document.BB.design.artifact.version"),
	}
	for _, start := range []struct {
		name, private, pending string
	}{
		{"no private filter", "", issue},
		{"the private issue filter", contracts.PrivateDispatchIssueSubjects, contracts.PrivateSubject("BB", issue)},
		{"one private project's filter", contracts.PrivateSubject("BB", "notifications.dispatch.project.>"), contracts.PrivateSubject("BB", project)},
	} {
		t.Run(start.name, func(t *testing.T) {
			t.Parallel()
			client := startClickHouseOwner(t, captureLogs())
			captureFamilies(t, client, families)
			config := ClickHouseDurableConfig()
			config.FilterSubjects = []string{DispatchTopicPrefix + ">"}
			if start.private != "" {
				config.FilterSubjects = append(config.FilterSubjects, start.private)
			}
			config.MaxAckPending = 19
			config.AckWait = 37 * time.Second
			config.Metadata = map[string]string{"operator": "kept"}
			if _, err := client.JS().AddConsumer(Stream, &config); err != nil {
				t.Fatal(err)
			}
			publishClickHouseEvents(t, client, 1, issue, start.pending)
			subscription, err := client.JS().PullSubscribe("", ClickHouseDurable, nats.Bind(Stream, ClickHouseDurable))
			if err != nil {
				t.Fatal(err)
			}
			defer subscription.Unsubscribe()
			takeClickHouseEvents(t, subscription, issue)
			before, err := client.JS().ConsumerInfo(Stream, ClickHouseDurable)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := client.MigrateClickHousePrivateFilters(t.Context()); err != nil {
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
			want := append([]string{DispatchTopicPrefix + ">"}, families...)
			if !slices.Equal(slices.Sorted(slices.Values(after.Config.FilterSubjects)), slices.Sorted(slices.Values(want))) {
				t.Fatalf("filters = %v, want %v", after.Config.FilterSubjects, want)
			}
			publishClickHouseEvents(t, client, 3, arriving...)
			takeClickHouseEvents(t, subscription, append([]string{start.pending}, arriving...)...)
		})
	}
}

func TestClickHousePrivateFilterMigrationRefusesCrossingFiltersWithoutChangingThem(t *testing.T) {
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
	if err := client.MigrateClickHousePrivateFilters(t.Context()); err == nil {
		t.Fatal("a crossing filter was silently widened to another private project")
	}
	after, err := client.JS().ConsumerInfo(Stream, ClickHouseDurable)
	if err != nil || !reflect.DeepEqual(before.Config, after.Config) || !before.Created.Equal(after.Created) {
		t.Fatalf("refused migration changed the durable: before %+v, after %+v, %v", before, after, err)
	}
}

func TestClickHousePrivateFilterMigrationLeavesUnreadStateAsAnError(t *testing.T) {
	t.Parallel()
	client := startClickHouseOwner(t, captureLogs())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := client.MigrateClickHousePrivateFilters(ctx); err == nil {
		t.Fatal("an unread durable was reported migrated")
	}
}

func captureFamilies(t *testing.T, client *Client, families []string) {
	t.Helper()
	info, err := client.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatal(err)
	}
	missing := slices.DeleteFunc(slices.Clone(families), func(family string) bool {
		return slices.ContainsFunc(info.Config.Subjects, func(subject string) bool { return SubjectContains(subject, family) })
	})
	if len(missing) == 0 {
		return
	}
	info.Config.Subjects = append(info.Config.Subjects, missing...)
	testnats.UpdateStream(t, client.JS(), info.Config)
}

func publishClickHouseEvents(t *testing.T, client *Client, first int, subjects ...string) {
	t.Helper()
	for index, subject := range subjects {
		id := first + index
		item := contracts.Envelope{
			EventID: fmt.Sprintf("dispatch-%d", id), Source: "dispatch", SourceEventID: fmt.Sprint(id), TraceID: fmt.Sprintf("dispatch-%d", id),
			Topic: subject, DedupeKey: fmt.Sprintf("dispatch-%d", id), IssuedAt: 1, PayloadSummary: "BB private event",
			Payload: fmt.Sprintf(`{"id":%d,"project":"BB"}`, id),
		}
		if err := client.PublishStoredAs(t.Context(), subject, item, StoredMsgID(item)); err != nil {
			t.Fatalf("publish on %s: %v", subject, err)
		}
	}
}

func takeClickHouseEvents(t *testing.T, subscription *nats.Subscription, subjects ...string) {
	t.Helper()
	messages, err := subscription.Fetch(len(subjects), nats.Context(t.Context()))
	if err != nil {
		t.Fatalf("fetch %d messages of the durable: %v", len(subjects), err)
	}
	taken := make([]string, len(messages))
	for index, message := range messages {
		if err := message.AckSync(nats.Context(t.Context())); err != nil {
			t.Fatal(err)
		}
		taken[index] = message.Subject
	}
	if !slices.Equal(taken, subjects) {
		t.Fatalf("the durable gave %q, want %q", taken, subjects)
	}
}
