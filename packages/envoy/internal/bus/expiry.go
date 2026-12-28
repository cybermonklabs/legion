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

// ExpiryStreamState is how the notification stream ends its messages. EarlyDrop says a setting can
// remove a message before MaxAge, so a message that is gone proves nothing about who had read it.
type ExpiryStreamState struct {
	StreamID  string
	First     uint64
	FirstTime time.Time
	Last      uint64
	Messages  uint64
	Deleted   int
	MaxAge    time.Duration
	EarlyDrop bool
}

func (c *Client) streamInfo(ctx context.Context, request []byte) (*nats.StreamInfo, error) {
	reply, err := c.requestRead(ctx, streamInfoSubject, request, leaderReadTry)
	if err != nil {
		return nil, err
	}
	var info struct {
		nats.StreamInfo
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return nil, fmt.Errorf("bus: read the settings of %s: %w", Stream, err)
	}
	if info.Error != nil {
		return nil, fmt.Errorf("bus: read the settings of %s: %w", Stream, info.Error)
	}
	return &info.StreamInfo, nil
}

// NextStoredInStream reads the first message at or after stream sequence seq, whatever its subject.
// nats.ErrMsgNotFound and a later message show only that the server did not answer seq. NextStoredMessage's
// rule cannot tell more here: for every subject at once the server finds the end by the stream's last sequence
// alone, so a deleted last message would read as an unreadable one.
func (c *Client) NextStoredInStream(ctx context.Context, seq uint64) (StoredMessage, error) {
	return c.storedMessage(ctx, struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{Seq: seq, NextFor: ">"}, leaderReadTry)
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
// floor also moves past messages that expired unread, so it settles only those from first on. A floor of
// one stream settles nothing on another, so the stream is the same before the floor's read and after it.
func (s *SessionConsumers) SettledPosition(ctx context.Context, sessionID string) (streamID string, first, floor uint64, found bool, err error) {
	before, err := s.streamState(ctx)
	if err != nil {
		return "", 0, 0, false, err
	}
	streamID, err = before.streamID()
	if err != nil {
		return "", 0, 0, false, err
	}
	info, err := s.Info(ctx, sessionID)
	if errors.Is(err, ErrSessionConsumerNotFound) {
		return "", 0, 0, false, nil
	}
	if err != nil {
		return "", 0, 0, false, err
	}
	after, err := s.streamState(ctx)
	if err != nil {
		return "", 0, 0, false, err
	}
	if after.id != streamID {
		return "", 0, 0, false, fmt.Errorf("bus: %s was replaced while the position of session %s was read: its identity was %q and is %q", Stream, sessionID, streamID, after.id)
	}
	return streamID, max(after.firstSeq, 1), ackFloor(info), true, nil
}
