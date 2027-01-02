package bus

import (
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
)

// ListenerCIRepairsDurable is the notification stream's durable pull consumer through which the
// listener that receives GitHub's webhook folds Dispatch's CI repair and backfill answers onto the
// CI records it holds (cmd/listener, ci_repairs.go): every repository's repair subject
// (contracts.GithubCIRepairFilter). The listener creates it at its start where the stream holds
// none (CreateCIDurable) and binds one the hub holds as it stands; every replica pulls from it, so
// each answer reaches one of them.
const ListenerCIRepairsDurable = "listener-ci-repairs"

// ListenerCIRepairsDurableConfig is the listener's repairs durable as this build declares it: a
// pull consumer over contracts.GithubCIRepairFilter, with explicit acknowledgements, replayed at
// once, from the stream's next message at its creation (DeliverNew), with no delivery limit and no
// inactivity threshold, so under the stream's interest retention no answer leaves its pending set
// but by its acknowledgement, at most 1,000 messages unacknowledged and a minute for each
// acknowledgement. Each call returns fresh values.
func ListenerCIRepairsDurableConfig() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       ListenerCIRepairsDurable,
		FilterSubject: contracts.GithubCIRepairFilter(),
		AckPolicy:     jetstream.AckExplicitPolicy,
		DeliverPolicy: jetstream.DeliverNewPolicy,
		ReplayPolicy:  jetstream.ReplayInstantPolicy,
		MaxDeliver:    -1,
		MaxAckPending: 1000,
		AckWait:       time.Minute,
	}
}
