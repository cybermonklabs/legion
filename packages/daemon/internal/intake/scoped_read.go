package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
)

// Let JetStream expire the probe. The legacy daemon grant allows creation
// and pull, but not deletion, so it can serve the scoped client during rollout.
const scopedProbeIdle = 200 * time.Millisecond

// The NATS pull timer adds up to a second of jitter to the configured idle time.
// A second read may wait for the previous probe before it can create and pull.
const scopedProbeReadBound = 2 * time.Second

// scopedReads gives each logical durable one probe name, shared by its physical generations.
// A caller holds that name through one read; probes of other names can read in parallel.
// The zero value is ready to use.
type scopedReads struct {
	mu    sync.Mutex
	slots map[string]chan struct{}
}

func (p *scopedReads) slot(name string) chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.slots == nil {
		p.slots = make(map[string]chan struct{})
	}
	slot := p.slots[name]
	if slot == nil {
		slot = make(chan struct{}, 1)
		p.slots[name] = slot
	}
	return slot
}

// firstStoredAfter uses a named consumer instead of a whole-stream
// get. The probe starts at after+1 on the real durable's single filter. It reads only metadata
// and does not advance or acknowledge the real durable.
func (p *scopedReads) firstStoredAfter(ctx context.Context, js jetstream.JetStream, info *jetstream.ConsumerInfo, after uint64) (*jetstream.RawStreamMsg, error) {
	if info == nil || info.Name == "" || info.Stream == "" || info.Config.FilterSubject == "" || len(info.Config.FilterSubjects) != 0 {
		return nil, errors.New("a scoped stored-message read needs a named consumer with one FilterSubject")
	}
	if after == math.MaxUint64 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, scopedProbeReadBound)
	defer cancel()
	name := consumernames.LogicalOf(info.Name) + "-probe"
	slot := p.slot(name)
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	conn := js.Conn()
	inbox := conn.NewInbox()
	// A create of the same configuration can return an earlier probe. Give every create a
	// distinct description so another daemon's probe cannot be mistaken for this call's own.
	cfg := jetstream.ConsumerConfig{
		Name:              name,
		Description:       "scoped read " + inbox,
		DeliverPolicy:     jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:       after + 1,
		AckPolicy:         jetstream.AckNonePolicy,
		FilterSubject:     info.Config.FilterSubject,
		HeadersOnly:       true,
		Replicas:          1,
		MemoryStorage:     true,
		InactiveThreshold: scopedProbeIdle,
	}
	var probe jetstream.Consumer
	for {
		var err error
		probe, err = js.CreateConsumer(ctx, info.Stream, cfg)
		if err == nil {
			break
		}
		var api *jetstream.APIError
		if !errors.As(err, &api) || api.ErrorCode != jetstream.JSErrCodeConsumerExists {
			return nil, fmt.Errorf("create read probe %s: %w", name, err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for probe %s to expire: %w", name, ctx.Err())
		case <-time.After(scopedProbeIdle / 2):
		}
	}
	made := probe.CachedInfo()
	if made == nil || made.Name != name || made.Config.Description != cfg.Description {
		return nil, fmt.Errorf("create of read probe %s did not confirm its own consumer", name)
	}

	// The synchronous NATS API interprets a stored Status: 503 header as a no-responder
	// error. Inspect the reply subject on the raw message before interpreting its status.
	replies := make(chan *nats.Msg, 1)
	sub, err := conn.ChanSubscribe(inbox, replies)
	if err != nil {
		return nil, fmt.Errorf("subscribe for read probe %s: %w", name, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	subject := "$JS.API.CONSUMER.MSG.NEXT." + info.Stream + "." + name
	if err := conn.PublishRequest(subject, inbox, []byte(`{"batch":1,"no_wait":true}`)); err != nil {
		return nil, fmt.Errorf("send pull for read probe %s: %w", name, err)
	}
	var msg *nats.Msg
	select {
	case msg = <-replies:
	case <-ctx.Done():
		return nil, fmt.Errorf("read pull reply for probe %s: %w", name, ctx.Err())
	}
	// A stored message has a reply subject carrying its metadata (even with AckNone).
	// Only a reply without that subject can carry a broker status instead of a user header.
	if msg.Reply == "" {
		if msg.Header.Get("Status") == "404" {
			if conn.ConnectedClusterName() != "" {
				return nil, confirmScopedEmpty(ctx, js, info, name+"-leader", after)
			}
			return nil, nil
		}
		return nil, fmt.Errorf("pull for read probe %s returned status %q: %s", name, msg.Header.Get("Status"), msg.Header.Get("Description"))
	}
	meta, err := msg.Metadata()
	if err != nil {
		return nil, fmt.Errorf("read metadata for probe %s: %w", name, err)
	}
	if meta.Stream != info.Stream || meta.Consumer != name || meta.Sequence.Stream <= after {
		return nil, fmt.Errorf("unexpected message metadata for probe %s: %s/%s at sequence %d after %d", name, meta.Stream, meta.Consumer, meta.Sequence.Stream, after)
	}
	return &jetstream.RawStreamMsg{Sequence: meta.Sequence.Stream, Time: meta.Timestamp}, nil
}

// lastStored reads the last message stored on the consumer's one filter, 0 where the filter
// stores none. It creates a probe at deliver policy last on the stream leader: nats-server starts
// that consumer at the filter's last stored sequence L, so before it delivers its info counts L and
// every later message pending and names L-1 as delivered, and on a filter with nothing stored it
// counts nothing pending. It reads no stream state and no stored message, as Legion #6234's
// probes do. The probe shares the -probe slot with firstStoredAfter, whose empty check uses the
// same leader name.
func (p *scopedReads) lastStored(ctx context.Context, js jetstream.JetStream, info *jetstream.ConsumerInfo) (uint64, error) {
	if info == nil || info.Name == "" || info.Stream == "" || info.Config.FilterSubject == "" || len(info.Config.FilterSubjects) != 0 {
		return 0, errors.New("a scoped last-message read needs a named consumer with one FilterSubject")
	}
	ctx, cancel := context.WithTimeout(ctx, scopedProbeReadBound)
	defer cancel()
	name := consumernames.LogicalOf(info.Name) + "-probe"
	slot := p.slot(name)
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	answer, err := leaderProbe(ctx, js, info, name+"-leader", jetstream.DeliverLastPolicy, 0)
	if err != nil {
		return 0, fmt.Errorf("read the last message on %s with the stream leader: %w", info.Config.FilterSubject, err)
	}
	if answer.NumPending == 0 {
		return 0, nil
	}
	return answer.Delivered.Stream + 1, nil
}

// A pull consumer can be assigned to a replica behind the stream leader.
// Only the leader answers this direct create, so its initial count confirms a
// pull's empty result.
func confirmScopedEmpty(ctx context.Context, js jetstream.JetStream, info *jetstream.ConsumerInfo, name string, after uint64) error {
	answer, err := leaderProbe(ctx, js, info, name, jetstream.DeliverByStartSequencePolicy, after+1)
	if err != nil {
		return fmt.Errorf("confirm empty read probe %s with the stream leader: %w", name, err)
	}
	if answer.NumPending != 0 {
		return fmt.Errorf("the stream leader did not confirm that %s has no messages after %d", info.Config.FilterSubject, after)
	}
	return nil
}

// leaderProbe creates a direct consumer on info's filter and returns the stream leader's answer
// once it is this call's own consumer, before it delivered anything. There is no subscriber on
// the delivery inbox.
func leaderProbe(ctx context.Context, js jetstream.JetStream, info *jetstream.ConsumerInfo, name string, policy jetstream.DeliverPolicy, start uint64) (*jetstream.ConsumerInfo, error) {
	type directConfig struct {
		jetstream.ConsumerConfig
		Direct bool `json:"direct"`
	}
	conn := js.Conn()
	inbox := conn.NewInbox()
	cfg := directConfig{ConsumerConfig: jetstream.ConsumerConfig{
		Name: name, Description: inbox, FilterSubject: info.Config.FilterSubject, DeliverSubject: inbox,
		DeliverPolicy: policy, OptStartSeq: start,
		AckPolicy: jetstream.AckNonePolicy, HeadersOnly: true, Replicas: 1, MemoryStorage: true,
		InactiveThreshold: 100 * time.Millisecond,
	}, Direct: true}
	body, err := json.Marshal(struct {
		Stream string       `json:"stream_name"`
		Config directConfig `json:"config"`
		Action string       `json:"action"`
	}{info.Stream, cfg, "create"})
	if err != nil {
		return nil, err
	}
	subject := "$JS.API.CONSUMER.CREATE." + info.Stream + "." + name + "." + cfg.FilterSubject
	for {
		reply, err := conn.RequestWithContext(ctx, subject, body)
		if err != nil {
			return nil, err
		}
		var answer struct {
			jetstream.ConsumerInfo
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &answer); err != nil {
			return nil, err
		}
		if answer.Error != nil {
			if answer.Error.ErrorCode != jetstream.JSErrCodeConsumerExists {
				return nil, answer.Error
			}
			// A previous check's direct consumer can still be expiring on the leader.
			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("wait for leader probe %s to expire: %w", name, ctx.Err())
			case <-time.After(cfg.InactiveThreshold):
				continue
			}
		}
		if answer.Name != name || answer.Config.Description != inbox || answer.Config.FilterSubject != cfg.FilterSubject ||
			answer.Config.DeliverPolicy != policy || answer.Delivered.Consumer != 0 {
			return nil, fmt.Errorf("the stream leader's answer is not the probe %s this call made on %s", name, cfg.FilterSubject)
		}
		return &answer.ConsumerInfo, nil
	}
}
