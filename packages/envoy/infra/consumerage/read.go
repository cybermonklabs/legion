package consumerage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// jsAPI begins every JetStream API subject the probe sends: the consumer info and the
// stored-message read, the only two requests its grant holds.
const jsAPI = "$JS.API."

// Consumer is one durable the probe measures: the stream it reads and its name.
type Consumer struct {
	Stream, Durable string
}

func (c Consumer) String() string { return c.Stream + "/" + c.Durable }

// consumerInfo is what the probe reads of a CONSUMER.INFO answer.
type consumerInfo struct {
	Error  *nats.APIError `json:"error"`
	Config struct {
		FilterSubject  string   `json:"filter_subject"`
		FilterSubjects []string `json:"filter_subjects"`
	} `json:"config"`
	AckFloor struct {
		Stream uint64 `json:"stream_seq"`
	} `json:"ack_floor"`
}

// filters are the subjects the durable takes. A durable with no filter takes every subject of its
// stream, which `>` matches as a stored-message read's filter.
func (i consumerInfo) filters() []string {
	switch {
	case len(i.Config.FilterSubjects) > 0:
		return i.Config.FilterSubjects
	case i.Config.FilterSubject != "":
		return []string{i.Config.FilterSubject}
	default:
		return []string{">"}
	}
}

// storedMessage is what the probe reads of a STREAM.MSG.GET answer.
type storedMessage struct {
	Error   *nats.APIError `json:"error"`
	Message *struct {
		Sequence uint64    `json:"seq"`
		Time     time.Time `json:"time"`
	} `json:"message"`
}

// nextStoredRequest asks for the first message the stream stores at or after Seq on a subject that
// NextFor matches.
type nextStoredRequest struct {
	Seq     uint64 `json:"seq"`
	NextFor string `json:"next_by_subj"`
}

// oldestUnacked reads when the stream stored the oldest message c has not acknowledged, and false
// when c has acknowledged every message it takes. The server moves the acknowledgement floor only
// over acknowledged messages, so every message at or below it is acknowledged and the first one
// above it on a subject the durable takes is not: that message is the oldest unacknowledged one.
// The answer of each filter is the first stored message above the floor on it, and the lowest of
// those sequences is the oldest.
func oldestUnacked(ctx context.Context, conn *nats.Conn, c Consumer) (time.Time, bool, error) {
	var info consumerInfo
	if err := request(ctx, conn, jsAPI+"CONSUMER.INFO."+c.Stream+"."+c.Durable, nil, &info); err != nil {
		return time.Time{}, false, fmt.Errorf("read the info of %s: %w", c, err)
	}
	if info.Error != nil {
		return time.Time{}, false, fmt.Errorf("read the info of %s: %w", c, info.Error)
	}
	first := info.AckFloor.Stream + 1
	var oldest uint64
	var stored time.Time
	for _, filter := range info.filters() {
		body, err := json.Marshal(nextStoredRequest{Seq: first, NextFor: filter})
		if err != nil {
			return time.Time{}, false, err
		}
		var answer storedMessage
		if err := request(ctx, conn, jsAPI+"STREAM.MSG.GET."+c.Stream, body, &answer); err != nil {
			return time.Time{}, false, fmt.Errorf("read %s above sequence %d on %s: %w", c.Stream, info.AckFloor.Stream, filter, err)
		}
		if answer.Error != nil {
			if errors.Is(answer.Error, nats.ErrMsgNotFound) {
				continue
			}
			return time.Time{}, false, fmt.Errorf("read %s above sequence %d on %s: %w", c.Stream, info.AckFloor.Stream, filter, answer.Error)
		}
		if answer.Message == nil {
			return time.Time{}, false, fmt.Errorf("read %s above sequence %d on %s: the answer holds no message", c.Stream, info.AckFloor.Stream, filter)
		}
		if oldest == 0 || answer.Message.Sequence < oldest {
			oldest, stored = answer.Message.Sequence, answer.Message.Time
		}
		if oldest == first {
			// No filter can answer a lower sequence.
			break
		}
	}
	return stored, oldest != 0, nil
}

// request sends one JetStream API request on conn and decodes its answer into answer. A publish the
// grant refuses fails at once (bus.ErrPublishDenied) rather than at the end of ctx.
func request(ctx context.Context, conn *nats.Conn, subject string, body []byte, answer any) error {
	reply, err := bus.RequestConfirmedOnConn(ctx, conn, subject, body)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(reply.Data, answer); err != nil {
		return fmt.Errorf("decode the answer to %s: %w", subject, err)
	}
	return nil
}
