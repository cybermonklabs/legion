package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/eventline"
)

const scopedProbeIdle = 200 * time.Millisecond

const scopedProbeReadBound = 2 * time.Second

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

func (p *scopedReads) firstStoredAfter(ctx context.Context, js jetstream.JetStream, info *jetstream.ConsumerInfo, after uint64) (uint64, error) {
	if info == nil || info.Name == "" || info.Stream == "" || info.Config.FilterSubject == "" || len(info.Config.FilterSubjects) != 0 {
		return 0, errors.New("a scoped stored-message read needs a named consumer with one FilterSubject")
	}
	if after == math.MaxUint64 {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, scopedProbeReadBound)
	defer cancel()
	name := info.Name + "-probe"
	slot := p.slot(name)
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	conn := js.Conn()
	inbox := conn.NewInbox()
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
		eventline.APIError("scopedReads.firstStoredAfter", "CONSUMER.CREATE", err)
		if err == nil {
			break
		}
		var api *jetstream.APIError
		if !errors.As(err, &api) || api.ErrorCode != jetstream.JSErrCodeConsumerExists {
			return 0, fmt.Errorf("create read probe %s: %w", name, err)
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("wait for probe %s to expire: %w", name, ctx.Err())
		case <-time.After(scopedProbeIdle / 2):
		}
	}
	made := probe.CachedInfo()
	if made == nil || made.Name != name || made.Config.Description != cfg.Description {
		return 0, fmt.Errorf("create of read probe %s did not confirm its own consumer", name)
	}

	replies := make(chan *nats.Msg, 1)
	sub, err := conn.ChanSubscribe(inbox, replies)
	if err != nil {
		return 0, fmt.Errorf("subscribe for read probe %s: %w", name, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	subject := "$JS.API.CONSUMER.MSG.NEXT." + info.Stream + "." + name
	if err := conn.PublishRequest(subject, inbox, []byte(`{"batch":1,"no_wait":true}`)); err != nil {
		return 0, fmt.Errorf("send pull for read probe %s: %w", name, err)
	}
	var msg *nats.Msg
	select {
	case msg = <-replies:
	case <-ctx.Done():
		return 0, fmt.Errorf("read pull reply for probe %s: %w", name, ctx.Err())
	}
	if msg.Reply == "" {
		if msg.Header.Get("Status") == "404" {
			if conn.ConnectedClusterName() != "" {
				return 0, confirmScopedEmpty(ctx, js, info, name+"-leader", after)
			}
			return 0, nil
		}
		return 0, fmt.Errorf("pull for read probe %s returned status %q: %s", name, msg.Header.Get("Status"), msg.Header.Get("Description"))
	}
	meta, err := msg.Metadata()
	if err != nil {
		return 0, fmt.Errorf("read metadata for probe %s: %w", name, err)
	}
	if meta.Stream != info.Stream || meta.Consumer != name || meta.Sequence.Stream <= after {
		return 0, fmt.Errorf("unexpected message metadata for probe %s: %s/%s at sequence %d after %d", name, meta.Stream, meta.Consumer, meta.Sequence.Stream, after)
	}
	return meta.Sequence.Stream, nil
}

func (p *scopedReads) streamCut(ctx context.Context, js jetstream.JetStream, info *jetstream.ConsumerInfo) (int64, error) {
	if info == nil || info.Name == "" || info.Stream == "" || info.Config.FilterSubject == "" ||
		strings.ContainsAny(info.Config.FilterSubject, "*>") || len(info.Config.FilterSubjects) != 0 {
		return 0, errors.New("a Dispatch stream cut needs a named consumer with one exact filter")
	}
	ctx, cancel := context.WithTimeout(ctx, scopedProbeReadBound)
	defer cancel()
	name := info.Name + "-probe"
	slot := p.slot(name)
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	answer, err := leaderProbe(ctx, js, info, name+"-leader", jetstream.DeliverNewPolicy, 0)
	if err != nil {
		return 0, fmt.Errorf("read the committed stream cut with the stream leader: %w", err)
	}
	if answer.AckFloor.Consumer != 0 || answer.AckFloor.Stream != answer.Delivered.Stream || answer.AckFloor.Stream > math.MaxInt64 {
		return 0, errors.New("the stream leader did not confirm the initial stream cut")
	}
	return int64(answer.AckFloor.Stream), nil
}

func (p *scopedReads) lastStoredOnFilters(ctx context.Context, js jetstream.JetStream, info *jetstream.ConsumerInfo, confirmEmpty bool) (uint64, error) {
	if info == nil || info.Name == "" || info.Stream == "" ||
		(info.Config.FilterSubject != "") == (len(info.Config.FilterSubjects) != 0) {
		return 0, errors.New("a last-message read needs a named consumer with filters")
	}
	ctx, cancel := context.WithTimeout(ctx, scopedProbeReadBound)
	defer cancel()
	name := info.Name + "-probe"
	slot := p.slot(name)
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	answer, err := leaderProbe(ctx, js, info, name+"-leader", jetstream.DeliverLastPolicy, 0)
	if err != nil {
		return 0, fmt.Errorf("read the last message for %s with the stream leader: %w", info.Name, err)
	}
	if answer.NumPending == 0 {
		if confirmEmpty {
			if err := confirmScopedEmpty(ctx, js, info, name+"-empty", 0); err != nil {
				return 0, err
			}
		}
		return 0, nil
	}
	return answer.Delivered.Stream + 1, nil
}

func confirmScopedEmpty(ctx context.Context, js jetstream.JetStream, info *jetstream.ConsumerInfo, name string, after uint64) error {
	answer, err := leaderProbe(ctx, js, info, name, jetstream.DeliverByStartSequencePolicy, after+1)
	if err != nil {
		return fmt.Errorf("confirm empty read probe %s with the stream leader: %w", name, err)
	}
	if answer.NumPending != 0 {
		filter := info.Config.FilterSubject
		if filter == "" {
			filter = info.Name
		}
		return fmt.Errorf("the stream leader did not confirm that %s has no messages after %d", filter, after)
	}
	return nil
}

func leaderProbe(ctx context.Context, js jetstream.JetStream, info *jetstream.ConsumerInfo, name string, policy jetstream.DeliverPolicy, start uint64) (*jetstream.ConsumerInfo, error) {
	type directConfig struct {
		jetstream.ConsumerConfig
		Direct bool `json:"direct"`
	}
	conn := js.Conn()
	inbox := conn.NewInbox()
	cfg := directConfig{ConsumerConfig: jetstream.ConsumerConfig{
		Name: name, Description: inbox, FilterSubject: info.Config.FilterSubject,
		FilterSubjects: info.Config.FilterSubjects, DeliverSubject: inbox,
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
	subject := "$JS.API.CONSUMER.CREATE." + info.Stream + "." + name
	if cfg.FilterSubject != "" {
		subject += "." + cfg.FilterSubject
	}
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
			eventline.APIErrorCode("leaderProbe", "CONSUMER.CREATE", int(answer.Error.ErrorCode))
			if answer.Error.ErrorCode != jetstream.JSErrCodeConsumerExists {
				return nil, answer.Error
			}
			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("wait for leader probe %s to expire: %w", name, ctx.Err())
			case <-time.After(cfg.InactiveThreshold):
				continue
			}
		}
		if answer.Stream != info.Stream || answer.Name != name || answer.Config.Description != inbox ||
			answer.Config.DeliverSubject != inbox || answer.Config.FilterSubject != cfg.FilterSubject ||
			!slices.Equal(answer.Config.FilterSubjects, cfg.FilterSubjects) || answer.Config.DeliverPolicy != policy ||
			answer.Config.OptStartSeq != start || answer.Delivered.Consumer != 0 {
			return nil, fmt.Errorf("the stream leader's answer is not the probe %s this call made", name)
		}
		return &answer.ConsumerInfo, nil
	}
}
