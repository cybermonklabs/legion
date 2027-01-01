package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
)

const streamInfoFamily = "STREAM.INFO"

// Request sends a raw request of the API family STREAM.INFO or STREAM.MSG.GET by the rule of LeaderAsks: ask
// sends it, once more each time that a server that does not lead the stream answers. An answer of the leader
// comes back as it is, also where it says that something failed. Where no leader answered, the error wraps
// ErrNoLeaderAnswered and what the first answer said. Where the first answer said that the stream is missing,
// the error is that one (BucketMissing), and a STREAM.INFO is then not asked again, as in ReadLeadersState.
// Request writes the line of each answer that it does not give back (eventline.APIError).
func (a *LeaderAsks) Request(ctx context.Context, family string, ask func(ctx context.Context) (*nats.Msg, error)) (*nats.Msg, error) {
	reply, err := askLeader(a.Share(ctx), nil, func(_ *nats.Msg, err error) bool {
		return !notTheLeaders(err) || family == streamInfoFamily && BucketMissing(err)
	}, func(ctx context.Context) (*nats.Msg, error) {
		reply, err := ask(ctx)
		if err != nil {
			return nil, err
		}
		if err := saidByAnother(family, reply.Data); err != nil {
			eventline.APIError("LeaderAsks.Request", family, err)
			return nil, err
		}
		return reply, nil
	})
	if BucketMissing(err) {
		return nil, err
	}
	return reply, noLeader(err)
}

// LeaderAnswered lets the reads that share a ask for a second again. A memory that outlives its caller needs it
// each time that the leader has answered.
func (a *LeaderAsks) LeaderAnswered() { a.unanswered.Store(false) }

func saidByAnother(family string, answer []byte) error {
	if family != streamInfoFamily && !bytes.Contains(answer, []byte(`"err_code"`)) {
		return nil
	}
	var said struct {
		Error  *jetstream.APIError `json:"error"`
		Config struct {
			Replicas int `json:"num_replicas"`
		} `json:"config"`
		Cluster *jetstream.ClusterInfo `json:"cluster"`
	}
	if json.Unmarshal(answer, &said) != nil {
		return nil
	}
	switch {
	case said.Error == nil && family == streamInfoFamily:
		return answeredByLeader(said.Cluster, said.Config.Replicas)
	case said.Error == nil || !notTheLeaders(said.Error):
		return nil
	case BucketMissing(said.Error):
		return fmt.Errorf("%w: %w", nats.ErrStreamNotFound, said.Error)
	}
	return said.Error
}
