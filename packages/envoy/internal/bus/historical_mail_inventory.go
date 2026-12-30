package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
)

// HistoricalMailBoundary is the notification leader's retained population at one read.
type HistoricalMailBoundary struct {
	StreamID      string    `json:"stream_id"`
	StreamEpoch   int64     `json:"stream_epoch"`
	Created       time.Time `json:"created_at"`
	Domain        string    `json:"domain,omitempty"`
	FirstSequence uint64    `json:"first_sequence"`
	LastSequence  uint64    `json:"last_sequence"`
	Messages      uint64    `json:"messages"`
	LastStored    time.Time `json:"last_stored_at"`
}

func (info historicalMailStreamInfo) boundary() HistoricalMailBoundary {
	stream := info.identity()
	return HistoricalMailBoundary{
		StreamID: stream.ID, StreamEpoch: stream.Epoch, Created: info.Created, Domain: info.Domain,
		FirstSequence: info.State.First, LastSequence: info.State.Last, Messages: info.State.Messages, LastStored: info.State.LastTime,
	}
}

// HistoricalMailInventoryBoundary reads the notification stream's identity and counts together.
func (c *Client) HistoricalMailInventoryBoundary(ctx context.Context) (HistoricalMailBoundary, error) {
	info, err := c.readHistoricalMailStreamInfo(ctx, []byte(`{}`))
	if err != nil {
		return HistoricalMailBoundary{}, err
	}
	return info.boundary(), nil
}

// HistoricalMailSubjects lists every retained subject matching filter at boundary, including its retained count.
func (c *Client) HistoricalMailSubjects(ctx context.Context, boundary HistoricalMailBoundary, filter string) (map[string]uint64, error) {
	counts := make(map[string]uint64)
	total, last := -1, ""
	for {
		request, err := json.Marshal(struct {
			Filter string `json:"subjects_filter"`
			Offset int    `json:"offset"`
		}{filter, len(counts)})
		if err != nil {
			return nil, err
		}
		info, err := c.readHistoricalMailStreamInfo(ctx, request)
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", filter, err)
		}
		if info.boundary() != boundary {
			return nil, fmt.Errorf("the notification stream changed while listing %s", filter)
		}
		if info.Total == nil || info.Offset == nil || info.Limit == nil || *info.Total < 0 || *info.Limit < 0 {
			return nil, fmt.Errorf("the broker omitted the subject count or page offset while listing %s", filter)
		}
		page := info.State.Subjects
		if total < 0 {
			total = *info.Total
		}
		if *info.Total != total || *info.Offset != len(counts) || len(page) > *info.Limit || len(page)+len(counts) > total {
			return nil, fmt.Errorf("the subject count or page offset changed while listing %s", filter)
		}
		for _, subject := range slices.Sorted(maps.Keys(page)) {
			if subject <= last || page[subject] == 0 || !TokensContain(strings.Split(filter, "."), strings.Split(subject, ".")) {
				return nil, fmt.Errorf("the broker returned an invalid subject page while listing %s", filter)
			}
			last, counts[subject] = subject, page[subject]
		}
		if len(counts) == total {
			return counts, nil
		}
		if len(page) == 0 {
			return nil, fmt.Errorf("the broker omitted subjects while listing %s", filter)
		}
	}
}

// HistoricalMailSelection checks the configured naming mode using only the broker's sentinel read.
func (c *Client) HistoricalMailSelection(ctx context.Context, streamID string) (consumernames.StoreState, error) {
	state, fresh, err := c.historicalMailSelection(ctx, streamID)
	if err == nil && fresh != (c.ConsumerNames() == consumernames.ModeFresh) {
		err = errors.New("the session consumer marker does not authorize the configured mode for this stream")
	}
	return state, err
}

func (c *Client) historicalMailSelection(ctx context.Context, streamID string) (consumernames.StoreState, bool, error) {
	state, err := c.SelectionStore().State(ctx)
	if errors.Is(err, consumernames.ErrNoStore) {
		return consumernames.StoreState{}, false, nil
	}
	if err != nil {
		return state, false, err
	}
	if (state.StreamID != "" && state.StreamID != streamID) || state.Hold != "" {
		return state, false, errors.New("the session consumer marker does not bind a settled mode for this stream")
	}
	return state, state.Cutover == consumernames.CutoverDone, nil
}

// HistoricalMailboxFloor is a read-only snapshot of the durable or stopped session position.
type HistoricalMailboxFloor struct {
	Source            string                  `json:"source"`
	Name              string                  `json:"consumer,omitempty"`
	Leader            string                  `json:"consumer_leader,omitempty"`
	Created           *time.Time              `json:"consumer_created_at,omitempty"`
	SelectionRevision uint64                  `json:"selection_revision,omitempty"`
	ResumeSequence    uint64                  `json:"resume_record_sequence,omitempty"`
	Filters           []string                `json:"filters,omitempty"`
	Start             uint64                  `json:"start_sequence"`
	AckFloor          uint64                  `json:"ack_floor"`
	RawAckFloor       *jetstream.SequenceInfo `json:"raw_ack_floor,omitempty"`
	Delivered         *jetstream.SequenceInfo `json:"delivered,omitempty"`
	Pending           uint64                  `json:"pending"`
	AckPending        int                     `json:"ack_pending"`
}

// Covers reports whether the snapshot's durable selects the exact subject and sequence.
func (f HistoricalMailboxFloor) Covers(subject string, sequence uint64) bool {
	return sequence >= f.Start && (f.Source == "resume" || slices.ContainsFunc(f.Filters, func(filter string) bool {
		return TokensContain(strings.Split(filter, "."), strings.Split(subject, "."))
	}))
}

// ReadHistoricalMailboxFloor reads selection and INFO directly. It never finishes a consumer operation.
func (c *Client) ReadHistoricalMailboxFloor(ctx context.Context, streamID, session string, last uint64) (HistoricalMailboxFloor, error) {
	return c.readHistoricalMailboxFloor(ctx, streamID, session, last, c.ConsumerNames() == consumernames.ModeFresh, true)
}

func (c *Client) readHistoricalMailboxFloor(ctx context.Context, streamID, session string, last uint64, fresh, readResume bool) (HistoricalMailboxFloor, error) {
	floor := HistoricalMailboxFloor{}
	name, ok := SessionConsumerName(session)
	if !ok {
		return floor, fmt.Errorf("invalid mailbox session %q", session)
	}
	if fresh {
		record, revision, err := c.SelectionStore().Read(ctx, session)
		if err != nil && !errors.Is(err, consumernames.ErrNoRecord) {
			return floor, err
		}
		if record.Op != nil || record.Restore != nil {
			return floor, errors.New("the session consumer has a pending operation or restore")
		}
		name, floor.SelectionRevision = record.Current, revision
	}
	if name != "" {
		info, err := sessionConsumersOn(c, 0, nil).info(ctx, name)
		if err != nil && !errors.Is(err, ErrSessionConsumerNotFound) {
			return floor, err
		}
		if fresh && errors.Is(err, ErrSessionConsumerNotFound) {
			floor.Source, floor.Name = "missing", name
			return floor, nil
		}
		if info != nil && err == nil {
			if info.Cluster != nil {
				if err := answeredByLeader(info.Cluster); err != nil {
					return floor, err
				}
				floor.Leader = info.Cluster.Leader
			} else {
				state, err := c.readHistoricalMailStreamInfo(ctx, []byte(`{}`))
				if err != nil || state.identity().ID != streamID || state.Cluster.Name != "" || len(state.Cluster.Replicas) != 0 {
					return floor, errors.New("the session consumer INFO did not identify its leader")
				}
				floor.Leader = state.Cluster.Leader
			}
			if fresh {
				selected, revision, err := c.SelectionStore().Read(ctx, session)
				if err != nil || selected.Current != name || revision != floor.SelectionRevision || selected.Op != nil || selected.Restore != nil {
					return floor, errors.New("the selected session consumer changed while reading its position")
				}
			}
			return historicalConsumerFloor(info, floor, name, session, last, fresh)
		}
	}
	if !readResume {
		floor.Source, floor.Name = "missing", name
		return floor, nil
	}
	stored, err := c.LastStoredMessage(ctx, SessionResumeSubject(session))
	if errors.Is(err, nats.ErrMsgNotFound) {
		floor.Source, floor.Name = "missing", name
		return floor, nil
	}
	if err != nil {
		return floor, fmt.Errorf("read the stopped mailbox's resume record: %w", err)
	}
	var resume SessionResumeRecord
	if json.Unmarshal(stored.Data, &resume) != nil || resume.StreamID != streamID || resume.Floor > last || stored.Sequence > last {
		return floor, errors.New("the stopped mailbox's resume record does not bind the notification stream")
	}
	floor.Source, floor.AckFloor, floor.ResumeSequence = "resume", resume.Floor, stored.Sequence
	return floor, nil
}

func historicalConsumerFloor(info *jetstream.ConsumerInfo, floor HistoricalMailboxFloor, name, session string, last uint64, fresh bool) (HistoricalMailboxFloor, error) {
	cfg := info.Config
	if info.Stream != Stream || info.Name != name || cfg.Durable != name || info.Created.IsZero() || cfg.AckPolicy != jetstream.AckExplicitPolicy ||
		(cfg.DeliverPolicy != jetstream.DeliverAllPolicy && cfg.DeliverPolicy != jetstream.DeliverByStartSequencePolicy) ||
		info.Delivered.Stream > last || info.AckFloor.Stream > last || ackFloor(info) > last {
		return floor, errors.New("the consumer's identity, policy or position does not bind the notification stream")
	}
	if fresh {
		for key, value := range sessionConsumerMetadata(session) {
			if cfg.Metadata[key] != value {
				return floor, errors.New("the selected consumer's metadata names another session")
			}
		}
	}
	floor.Source, floor.Name, floor.Created = "consumer", name, &info.Created
	floor.Start, floor.AckFloor = cfg.OptStartSeq, ackFloor(info)
	floor.RawAckFloor, floor.Delivered = &info.AckFloor, &info.Delivered
	floor.Pending, floor.AckPending = info.NumPending, info.NumAckPending
	floor.Filters = slices.Clone(cfg.FilterSubjects)
	if cfg.FilterSubject != "" {
		floor.Filters = append(floor.Filters, cfg.FilterSubject)
	}
	slices.Sort(floor.Filters)
	if len(floor.Filters) == 0 {
		return floor, errors.New("the selected session consumer has no filters")
	}
	return floor, nil
}

// ReadHistoricalTakeover returns the retained cursor and successor with the original broker coordinates.
func (c *Client) ReadHistoricalTakeover(ctx context.Context, subject string) (StoredTakeoverRecord, string, error) {
	stored, err := c.LastStoredMessage(ctx, subject)
	if err != nil {
		return StoredTakeoverRecord{}, "", err
	}
	var record TakeoverRecord
	if err := json.Unmarshal(stored.Data, &record); err != nil {
		return StoredTakeoverRecord{}, "", fmt.Errorf("decode takeover %s: %w", subject, err)
	}
	role, previous, successor, handover := handoverOf(subject)
	if handover {
		record.Role, record.Previous = role, previous
	}
	if record.Role == "" || record.Previous == "" || !ConcreteSubject(subject) ||
		!strings.HasPrefix(subject, TakeoverSubjectPrefix+record.Role+"."+record.Previous+".") {
		return StoredTakeoverRecord{}, "", fmt.Errorf("the takeover %s does not name its role and predecessor", subject)
	}
	return StoredTakeoverRecord{Subject: subject, Sequence: stored.Sequence, Record: record, Written: stored.Time}, successor, nil
}
