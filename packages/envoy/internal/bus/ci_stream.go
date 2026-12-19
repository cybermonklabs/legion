package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/topology"
)

// CIStreamState is what one STREAM.INFO reads of topology.CIEventsStream: the first sequence it still
// holds and its publish time, the last it stored and its publish time, and its epoch.
type CIStreamState struct {
	FirstSeq, LastSeq   uint64
	FirstTime, LastTime time.Time
	// Epoch is the stream's created time in microseconds since the Unix epoch (StreamEpoch), the one
	// canonical value every sequence Dispatch keeps or compares is stored with: a stream created
	// again starts its sequences again.
	Epoch int64
}

// StreamEpoch is the canonical epoch of a stream created at created: microseconds since the Unix
// epoch, truncated once here. NATS reports created in nanoseconds and Postgres keeps microseconds,
// so the epoch is carried as this integer everywhere after (bigint columns, a repair payload's
// boundary_epoch, a replay's id), never as a time.
func StreamEpoch(created time.Time) int64 { return created.UnixMicro() }

// CIStreamInfo reads topology.CIEventsStream's state with one STREAM.INFO, within ctx's bound, on a
// subject Dispatch's grant holds ($JS.API.STREAM.INFO.ENVOY_CI_EVENTS).
func (c *Client) CIStreamInfo(ctx context.Context) (CIStreamState, error) {
	reply, err := c.requestConfirmed(ctx, "$JS.API.STREAM.INFO."+topology.CIEventsStream, nil)
	if err != nil {
		return CIStreamState{}, err
	}
	var response struct {
		Created time.Time `json:"created"`
		State   struct {
			FirstSeq  uint64    `json:"first_seq"`
			FirstTime time.Time `json:"first_ts"`
			LastSeq   uint64    `json:"last_seq"`
			LastTime  time.Time `json:"last_ts"`
		} `json:"state"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return CIStreamState{}, fmt.Errorf("bus: read the info of %s: %w", topology.CIEventsStream, err)
	}
	if response.Error != nil {
		return CIStreamState{}, fmt.Errorf("bus: read the info of %s: %w", topology.CIEventsStream, response.Error)
	}
	return CIStreamState{
		FirstSeq: response.State.FirstSeq, LastSeq: response.State.LastSeq,
		FirstTime: response.State.FirstTime, LastTime: response.State.LastTime,
		Epoch: StreamEpoch(response.Created),
	}, nil
}
