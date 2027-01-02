package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// SessionConsumerAckWait is how long the server waits for a pulled message's ack, or its next
	// InProgress, before it delivers the message again.
	SessionConsumerAckWait = 60 * time.Second
)

const sessionConsumerPrefix = consumernames.SessionFixedPrefix

var ErrConsumerNotGranted = errors.New("bus: the NATS user may not manage session consumers")

const unansweredCreateSettles = 60 * time.Second

const clusterNotAvailable jetstream.ErrorCode = 10008

var ErrNoStreamID = errors.New("bus: the stream carries no " + StreamIDMetadataKey + " metadata")

func SessionConsumerName(sessionID string) (string, bool) {
	if !consumerNameToken(sessionID) {
		return "", false
	}
	return sessionConsumerPrefix + sessionID, true
}

func consumerNameToken(s string) bool {
	return !strings.ContainsAny(s, `/\`) && native.ValidSubjectToken(s)
}

type ConsumerPosition struct {
	AckFloorStream   uint64
	AckFloorConsumer uint64
	OptStartSeq      uint64
	DeliveredStream  uint64
	NumAckPending    int
}

func AckFloor(p ConsumerPosition) uint64 {
	floor := p.AckFloorStream
	if floor == 0 && p.AckFloorConsumer == 0 && p.OptStartSeq > 0 && p.DeliveredStream+1 >= p.OptStartSeq {
		floor = p.OptStartSeq - 1
	}
	if p.NumAckPending == 0 {
		floor = max(floor, p.DeliveredStream)
	}
	return floor
}

func consumerAPI(op, name string) string {
	return "$JS.API.CONSUMER." + op + "." + Stream + "." + name
}

type consumerResponse struct {
	jetstream.ConsumerInfo
	Counting bool                `json:"counting"`
	Error    *jetstream.APIError `json:"error"`
}

type consumerConfigRequest struct {
	Stream string                    `json:"stream_name"`
	Config *jetstream.ConsumerConfig `json:"config"`
	Action string                    `json:"action"`
}

func (c *Client) consumerRequest(ctx context.Context, subject string, request, response any) error {
	var data []byte
	if request != nil {
		var err error
		if data, err = json.Marshal(request); err != nil {
			return err
		}
	}
	reply, err := c.requestConfirmed(ctx, subject, data)
	if errors.Is(err, ErrPublishDenied) {
		return fmt.Errorf("%w: %w", ErrConsumerNotGranted, err)
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(reply.Data, response); err != nil {
		return fmt.Errorf("bus: read the answer of %s: %w", subject, err)
	}
	return nil
}
