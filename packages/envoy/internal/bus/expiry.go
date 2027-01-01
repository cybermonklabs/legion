package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
)

// ExpiryStreamState is how the notification stream ends its messages, at the time At of the server that answered.
// EarlyDrop says a setting can remove a message before MaxAge, so a message that is gone proves nothing about who had
// read it.
type ExpiryStreamState struct {
	StreamID  string
	At        time.Time
	First     uint64
	FirstTime time.Time
	Last      uint64
	Messages  uint64
	Deleted   int
	MaxAge    time.Duration
	EarlyDrop bool
}

type streamInfoAnswer struct {
	nats.StreamInfo
	At    time.Time      `json:"ts"`
	Total int            `json:"total"`
	Error *nats.APIError `json:"error"`
}

func (c *Client) streamInfo(ctx context.Context, request []byte) (*streamInfoAnswer, error) {
	reply, err := c.requestRead(ctx, streamInfoSubject, request, leaderReadTry)
	if err != nil {
		return nil, err
	}
	var info streamInfoAnswer
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return nil, fmt.Errorf("bus: read the settings of %s: %w", Stream, err)
	}
	if info.Error != nil {
		eventline.APIErrorCode("Client.streamInfo", "STREAM.INFO", int(info.Error.ErrorCode))
		return nil, fmt.Errorf("bus: read the settings of %s: %w", Stream, info.Error)
	}
	if err := RefuseOtherStream(Stream, info.Config.Name); err != nil {
		return nil, fmt.Errorf("bus: read the settings of %s: %w", Stream, err)
	}
	return &info, nil
}

func (c *Client) subjectsHeld(ctx context.Context, filter string) (*nats.StreamInfo, error) {
	request := nats.StreamInfoRequest{SubjectsFilter: filter}
	held := map[string]uint64{}
	for {
		body, err := json.Marshal(request)
		if err != nil {
			return nil, err
		}
		page, err := c.streamInfo(ctx, body)
		if err != nil {
			return nil, err
		}
		maps.Copy(held, page.State.Subjects)
		request.Offset += len(page.State.Subjects)
		if len(page.State.Subjects) == 0 || request.Offset >= page.Total {
			page.State.Subjects = held
			return &page.StreamInfo, nil
		}
	}
}

// DeletedSequences lists, in order, the sequences that the stream records as deleted behind its first one, with
// the stream's identity. A message that the server holds and cannot load is not among them. The server builds the
// list under the stream's lock and sends all of it, so ask only where ExpiryStreamState.Deleted is small.
func (c *Client) DeletedSequences(ctx context.Context) (streamID string, deleted []uint64, err error) {
	info, err := c.streamInfo(ctx, []byte(`{"deleted_details":true}`))
	if err != nil {
		return "", nil, err
	}
	return info.Config.Metadata[StreamIDMetadataKey], info.State.Deleted, nil
}

func (c *Client) ExpiryStream(ctx context.Context) (ExpiryStreamState, error) {
	info, err := c.streamInfo(ctx, nil)
	if err != nil {
		return ExpiryStreamState{}, err
	}
	state := ExpiryStreamState{
		StreamID:  info.Config.Metadata[StreamIDMetadataKey],
		At:        info.At,
		First:     info.State.FirstSeq,
		FirstTime: info.State.FirstTime,
		Last:      info.State.LastSeq,
		Messages:  info.State.Msgs,
		Deleted:   info.State.NumDeleted,
		MaxAge:    info.Config.MaxAge,
	}
	if state.StreamID == "" {
		return ExpiryStreamState{}, ErrNoStreamID
	}
	state.EarlyDrop = info.Config.Discard != nats.DiscardNew ||
		(info.Config.MaxMsgsPerSubject > 0 && !info.Config.DiscardNewPerSubject)
	switch info.Config.Retention {
	case nats.LimitsPolicy:
	case nats.InterestPolicy:
		kept, err := c.keptToMaxAge(ctx, info.Config.Subjects)
		if err != nil {
			return ExpiryStreamState{}, err
		}
		state.EarlyDrop = state.EarlyDrop || !kept
	default:
		state.EarlyDrop = true
	}
	return state, nil
}

func (c *Client) keptToMaxAge(ctx context.Context, subjects []string) (bool, error) {
	keeper, err := c.JS().ConsumerInfo(Stream, RetentionDurable, nats.Context(ctx))
	eventline.APIError("Client.keptToMaxAge", "CONSUMER.INFO", err)
	if errors.Is(err, nats.ErrConsumerNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("bus: read the durable %s: %w", RetentionDurable, err)
	}
	if keeper.Config.AckPolicy != nats.AckExplicitPolicy || keeper.Config.MaxDeliver > 0 {
		return false, nil
	}
	filters := consumerFilters(keeper.Config)
	return !slices.ContainsFunc(subjects, func(subject string) bool {
		return !slices.ContainsFunc(filters, func(filter string) bool { return SubjectContains(filter, subject) })
	}), nil
}

// EndsBefore reports whether the message's sender gave it a life shorter than maxAge.
func (m StoredMessage) EndsBefore(maxAge time.Duration) bool {
	if m.TTL == "" || m.TTL == "never" {
		return false
	}
	life, err := time.ParseDuration(m.TTL)
	if err != nil {
		seconds, parseErr := strconv.ParseInt(m.TTL, 10, 64)
		if parseErr != nil {
			return false
		}
		life = time.Duration(seconds) * time.Second
	}
	return life < maxAge
}
