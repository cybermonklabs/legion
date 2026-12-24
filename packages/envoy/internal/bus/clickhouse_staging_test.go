package bus

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

func TestEachStagingDurableIsProductionsButDeliversFromItsStart(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 6, 30, 0, 0, time.UTC)
	durables := ClickHouseStagingDurables(start)
	production := map[string]nats.ConsumerConfig{Stream: ClickHouseDurableConfig(), topology.CIEventsStream: topology.ClickHouseCIConfig()}
	var named []string
	for _, durable := range durables {
		named = append(named, durable.Stream+"/"+durable.Config.Durable)
		got := durable.Config
		if got.DeliverPolicy != nats.DeliverByStartTimePolicy || got.OptStartTime == nil || !got.OptStartTime.Equal(start) {
			t.Fatalf("%s delivers by %v from %v, want by start time from %v", got.Durable, got.DeliverPolicy, got.OptStartTime, start)
		}
		want := production[durable.Stream]
		got.Durable, got.DeliverPolicy, got.OptStartTime = want.Durable, want.DeliverPolicy, nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s differs from production's durable beyond its name and start:\n got %+v\nwant %+v", durable.Config.Durable, got, want)
		}
	}
	if want := []string{"ENVOY_NOTIFICATIONS/clickhouse-notifications-staging", "ENVOY_CI_EVENTS/clickhouse-ci-staging"}; !slices.Equal(named, want) {
		t.Fatalf("the staging durables are %v, want %v", named, want)
	}
	notifications, ci := durables[0].Config, durables[1].Config
	if !slices.Equal(notifications.FilterSubjects, ClickHouseFilters()) || notifications.FilterSubject != "" {
		t.Errorf("the notification durable filters %q and %q, want ClickHouse's filters %q", notifications.FilterSubject, notifications.FilterSubjects, ClickHouseFilters())
	}
	if ci.FilterSubject != topology.CIEventsSubjects || ci.FilterSubjects != nil {
		t.Errorf("the CI durable filters %q and %q, want %q", ci.FilterSubject, ci.FilterSubjects, topology.CIEventsSubjects)
	}
	for _, config := range []nats.ConsumerConfig{notifications, ci} {
		if config.AckPolicy != nats.AckExplicitPolicy || config.ReplayPolicy != nats.ReplayInstantPolicy || config.MaxDeliver != -1 ||
			config.MaxAckPending != 10000 || config.AckWait != 60*time.Second || config.DeliverSubject != "" {
			t.Errorf("%s is %+v, want an explicit-ack pull durable replayed at once, no delivery limit, 10,000 pending and 60 s to ack", config.Durable, config)
		}
	}
	*notifications.OptStartTime = start.Add(time.Hour)
	if !ci.OptStartTime.Equal(start) || !ClickHouseStagingDurables(start)[0].Config.OptStartTime.Equal(start) {
		t.Fatal("a change to one durable's start moved another's")
	}
}

func TestProductionsDurablesKeepTheirDeclarations(t *testing.T) {
	t.Parallel()
	notifications := ClickHouseDurableConfig()
	if notifications.Durable != "clickhouse-notifications" || notifications.DeliverPolicy != nats.DeliverAllPolicy || notifications.OptStartTime != nil {
		t.Errorf("production's notification durable is %+v, want clickhouse-notifications from the stream's first message", notifications)
	}
	ci := topology.ClickHouseCIConfig()
	if ci.Durable != "clickhouse-ci" || ci.DeliverPolicy != nats.DeliverAllPolicy || ci.OptStartTime != nil {
		t.Errorf("production's CI durable is %+v, want clickhouse-ci from the stream's first message", ci)
	}
	for _, store := range topology.Declared() {
		if store.Name() != topology.CIEventsStream {
			continue
		}
		if len(store.Consumers) != 1 || !reflect.DeepEqual(store.Consumers[0].Config, ci) {
			t.Errorf("the CI stream's row declares %+v, want ClickHouse's durable alone, %+v", store.Consumers, ci)
		}
	}
}
