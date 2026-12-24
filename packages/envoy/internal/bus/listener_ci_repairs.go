package bus

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

const ListenerCIRepairsDurable = "listener-ci-repairs"

func ListenerCIRepairsDurableConfig() nats.ConsumerConfig {
	return nats.ConsumerConfig{
		Durable:       ListenerCIRepairsDurable,
		FilterSubject: contracts.GithubCIRepairFilter(),
		AckPolicy:     nats.AckExplicitPolicy,
		DeliverPolicy: nats.DeliverNewPolicy,
		ReplayPolicy:  nats.ReplayInstantPolicy,
		MaxDeliver:    -1,
		MaxAckPending: 1000,
		AckWait:       time.Minute,
	}
}
