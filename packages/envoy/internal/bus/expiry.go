package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

const messageTTLHeader = "Nats-TTL"

// ExpiryStreamState is how the notification stream ends its messages. EarlyDrop says a setting can
// remove a message before MaxAge, so a message that is gone proves nothing about who had read it.
type ExpiryStreamState struct {
	StreamID  string
	First     uint64
	Last      uint64
	MaxAge    time.Duration
	EarlyDrop bool
}

func (c *Client) ExpiryStream(ctx context.Context) (ExpiryStreamState, error) {
	reply, err := c.requestConfirmed(ctx, streamInfoSubject, nil)
	if err != nil {
		return ExpiryStreamState{}, err
	}
	var info struct {
		nats.StreamInfo
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return ExpiryStreamState{}, fmt.Errorf("bus: read the settings of %s: %w", Stream, err)
	}
	if info.Error != nil {
		return ExpiryStreamState{}, fmt.Errorf("bus: read the settings of %s: %w", Stream, info.Error)
	}
	state := ExpiryStreamState{
		StreamID: info.Config.Metadata[StreamIDMetadataKey],
		First:    info.State.FirstSeq,
		Last:     info.State.LastSeq,
		MaxAge:   info.Config.MaxAge,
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

// SettledPosition reads the floor of sessionID's consumer and then the stream's first sequence. The
// floor also moves past messages that expired unread, so it settles only those from first on.
func (s *SessionConsumers) SettledPosition(ctx context.Context, sessionID string) (streamID string, first, floor uint64, found bool, err error) {
	info, err := s.Info(ctx, sessionID)
	if errors.Is(err, ErrSessionConsumerNotFound) {
		return "", 0, 0, false, nil
	}
	if err != nil {
		return "", 0, 0, false, err
	}
	state, err := s.streamState(ctx)
	if err != nil {
		return "", 0, 0, false, err
	}
	streamID, err = state.streamID()
	if err != nil {
		return "", 0, 0, false, err
	}
	return streamID, max(state.firstSeq, 1), ackFloor(info), true, nil
}
