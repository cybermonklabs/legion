package bus

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

const (
	ClickHouseStagingDurable   = "clickhouse-notifications-staging"
	ClickHouseStagingCIDurable = "clickhouse-ci-staging"
)

type StreamDurable struct {
	Stream string
	Config nats.ConsumerConfig
}

func ClickHouseStagingDurables(start time.Time) []StreamDurable {
	notifications := ClickHouseDurableConfig()
	notifications.Durable = ClickHouseStagingDurable
	ci := topology.ClickHouseCIConfig()
	ci.Durable = ClickHouseStagingCIDurable
	durables := []StreamDurable{{Stream: Stream, Config: notifications}, {Stream: topology.CIEventsStream, Config: ci}}
	for i := range durables {
		at := start
		durables[i].Config.DeliverPolicy = nats.DeliverByStartTimePolicy
		durables[i].Config.OptStartTime = &at
	}
	return durables
}
