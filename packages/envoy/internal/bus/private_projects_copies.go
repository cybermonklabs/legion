package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

// PrivateProjectsCopies is what the server that leads the private-projects bucket's stream says of
// the stream's copies. Behind names each copy that is missing or not current, and is empty where
// the leader names every copy the stream is set to have and has each current.
type PrivateProjectsCopies struct {
	Leader StreamLeader
	Behind string
}

// Copies asks the server that leads the bucket's stream for the state of its copies. A refusal, and
// a reply of a server that does not lead the stream, are errors.
func (p *PrivateProjects) Copies(ctx context.Context) (PrivateProjectsCopies, error) {
	reply, err := p.client.requestRead(ctx, bucketOpenSubject(PrivateProjectsBucket), nil, leaderReadTry)
	if err != nil {
		return PrivateProjectsCopies{}, err
	}
	copies, err := readPrivateProjectsCopies(reply.Data)
	eventline.APIError("PrivateProjects.Copies", "STREAM.INFO", err)
	if err != nil {
		return PrivateProjectsCopies{}, fmt.Errorf("bus: read the copies of KV bucket %s: %w", PrivateProjectsBucket, err)
	}
	return copies, nil
}

func readPrivateProjectsCopies(reply []byte) (PrivateProjectsCopies, error) {
	var led leaderStreamInfo
	var info nats.StreamInfo
	if err := errors.Join(json.Unmarshal(reply, &led), json.Unmarshal(reply, &info)); err != nil {
		return PrivateProjectsCopies{}, err
	}
	if led.Error != nil {
		return PrivateProjectsCopies{}, led.Error
	}
	if err := answeredByLeader(led.Cluster, led.Config.Replicas); err != nil {
		return PrivateProjectsCopies{}, err
	}
	return PrivateProjectsCopies{Leader: led.leader(), Behind: copiesBehind(&info, info.Config.Replicas)}, nil
}
