package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func readerName(at int) string { return topology.CatchupTopicDurables()[at] }

const (
	logNow = "log-a.1"
	wanted = "notifications.t.>"
)

type world struct {
	t     testing.TB
	name  string
	first uint64
	last  uint64
	began time.Time

	topic        map[uint64]bool
	second       map[uint64]bool
	deleted      map[uint64]bool
	damaged      map[uint64]bool
	gets         map[uint64]func(try int) error
	tries        map[uint64]int
	slow         map[uint64]time.Duration
	states       func(filter string)
	subjectLimit int

	mu      sync.Mutex
	plays   []play
	opened  []opening
	removed []string
	taken   map[string]bool
	removes func(try int) error
	reading int
	most    int
}

type opening struct {
	at      time.Duration
	name    string
	from    uint64
	filters []string
}

type play struct {
	steps     []step
	searching bool
	makes     time.Duration
	opens     func()
}

type step struct {
	after  time.Duration
	seq    uint64
	count  uint64
	hidden bool
	err    error
}

func gives(numbers ...uint64) (steps []step) {
	for _, seq := range numbers {
		steps = append(steps, step{seq: seq})
	}
	return steps
}

func from(first, last uint64, without ...uint64) (numbers []uint64) {
	for seq := first; seq <= last; seq++ {
		if !slices.Contains(without, seq) {
			numbers = append(numbers, seq)
		}
	}
	return numbers
}

func newWorld(t testing.TB, last uint64, topicAt ...uint64) *world {
	w := &world{
		t: t, name: logNow, first: 1, last: last, began: time.Now(), topic: map[uint64]bool{}, deleted: map[uint64]bool{}, damaged: map[uint64]bool{},
		gets: map[uint64]func(int) error{}, tries: map[uint64]int{}, slow: map[uint64]time.Duration{}, taken: map[string]bool{},
		states: func(string) {}, removes: func(int) error { return nil },
	}
	for _, seq := range topicAt {
		w.topic[seq] = true
	}
	return w
}

func (w *world) subject(seq uint64) string {
	if w.topic[seq] {
		return fmt.Sprintf("notifications.t.a.%d", seq)
	}
	if w.second[seq] {
		return fmt.Sprintf("notifications.t.b.%d", seq)
	}
	return fmt.Sprintf("notifications.o.%d", seq)
}

func storedAt(seq uint64) time.Time {
	return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Minute)
}

func body(seq uint64) string { return fmt.Sprintf("body-%04d", seq) }

func (w *world) ReadLogIdentity(context.Context) (stores.Identity, error) {
	return stores.Identity{Name: w.name, Info: bus.StreamInfo{ID: "log-a", State: jetstream.StreamState{FirstSeq: w.first, LastSeq: w.last}}}, nil
}

func (w *world) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	var asks struct {
		Seq     uint64     `json:"seq"`
		Since   *time.Time `json:"start_time"`
		Deleted bool       `json:"deleted_details"`
		Topic   string     `json:"subjects_filter"`
	}
	require.NoError(w.t, json.Unmarshal(data, &asks))
	switch subject {
	case "$JS.API.STREAM.INFO." + bus.Stream:
		require.True(w.t, asks.Deleted)
		w.states(asks.Topic)
		return w.answer(w.info(asks.Topic))
	case "$JS.API.STREAM.MSG.GET." + bus.Stream:
		w.reads(1)
		defer w.reads(-1)
		if asks.Since != nil {
			for seq := w.first; seq <= w.last; seq++ {
				if w.readable(seq) && !storedAt(seq).Before(*asks.Since) {
					return w.answer(w.stored(seq))
				}
			}
			return w.answer(w.stored(w.last + 1))
		}
		w.tries[asks.Seq]++
		if gets := w.gets[asks.Seq]; gets != nil {
			if err := gets(w.tries[asks.Seq]); err != nil {
				return nil, err
			}
		}
		if err := clock.Real().Sleep(ctx, w.slow[asks.Seq]); err != nil {
			return nil, err
		}
		return w.answer(w.stored(asks.Seq))
	}
	w.t.Errorf("a request on %s", subject)
	return nil, errors.New("no such request")
}

func (w *world) answer(value any) (*nats.Msg, error) {
	data, err := json.Marshal(value)
	require.NoError(w.t, err)
	return &nats.Msg{Data: data}, nil
}

func (w *world) reads(more int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reading += more
	w.most = max(w.most, w.reading)
}

func (w *world) readable(seq uint64) bool {
	return seq >= w.first && seq <= w.last && !w.deleted[seq] && !w.damaged[seq]
}

func (w *world) stored(seq uint64) any {
	refusal := func(code int, text string) any {
		return map[string]any{"error": map[string]any{"code": 404, "err_code": code, "description": text}}
	}
	switch {
	case w.readable(seq):
		return map[string]any{"message": map[string]any{
			"subject": w.subject(seq), "seq": seq, "time": storedAt(seq),
			"hdrs": []byte("NATS/1.0\r\nN: " + fmt.Sprint(seq) + "\r\n\r\n"), "data": []byte(body(seq)),
		}}
	case w.damaged[seq]:
		return refusal(10051, "malformed or corrupt message in 1.blk: hash mismatch")
	default:
		return refusal(10037, "no message found")
	}
}

func (w *world) info(topic string) any {
	missing, subjects := []uint64{}, map[string]uint64{}
	for seq := w.first; seq <= w.last; seq++ {
		if w.deleted[seq] {
			missing = append(missing, seq)
		} else if topic != "" && bus.SubjectContains(topic, w.subject(seq)) {
			subjects[w.subject(seq)]++
		}
	}
	total := len(subjects)
	if w.subjectLimit > 0 {
		for subject := range subjects {
			if len(subjects) <= w.subjectLimit {
				break
			}
			delete(subjects, subject)
		}
	}
	return map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"config":  map[string]any{"name": bus.Stream, "num_replicas": 3, "metadata": map[string]string{bus.StreamIDMetadataKey: "log-a"}},
		"cluster": map[string]any{"leader": "n1", "leader_since": w.began},
		"state":   map[string]any{"first_seq": w.first, "last_seq": w.last, "deleted": missing, "subjects": subjects},
		"total":   total,
	}
}

func (w *world) open(ctx context.Context, name string, from uint64, filters []string) (reader, error) {
	if w.taken[name] {
		return nil, jetstream.ErrConsumerExists
	}
	p, err := w.next(opening{time.Since(w.began), name, from, filters})
	if err != nil {
		return nil, err
	}
	if p.opens != nil {
		p.opens()
	}
	if err := clock.Real().Sleep(ctx, p.makes); err != nil {
		return nil, err
	}
	return &played{world: w, play: p}, nil
}

func (w *world) next(made opening) (play, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.opened = append(w.opened, made)
	if len(w.plays) < len(w.opened) {
		w.t.Errorf("the page makes the reader %v", made)
		return play{}, errors.New("no such reader")
	}
	return w.plays[len(w.opened)-1], nil
}

func (w *world) remove(_ context.Context, name string) error {
	w.removed = append(w.removed, name)
	return w.removes(len(w.removed))
}

type played struct {
	*world
	play
	count uint64
}

func (p *played) pending() (known uint64) {
	for _, one := range p.steps {
		if !one.hidden {
			known++
		}
	}
	if p.searching {
		known++
	}
	return known
}

func (p *played) waits() bool { return p.pending() > 0 }

func (p *played) pull(ctx context.Context, most int, wait time.Duration) ([]entry, error) {
	var out []entry
	end := time.Now().Add(wait)
	for len(out) < most {
		if len(out) > 0 && !p.waits() {
			return out, nil
		}
		if len(p.steps) == 0 {
			time.Sleep(time.Until(end))
			return out, nil
		}
		next := &p.steps[0]
		if left := time.Until(end); next.after > left {
			time.Sleep(left)
			next.after -= left
			return out, nil
		}
		time.Sleep(next.after)
		one := *next
		p.steps = p.steps[1:]
		if one.err != nil {
			return out, one.err
		}
		if p.count++; one.count != 0 {
			p.count = one.count
		}
		out = append(out, entry{
			Message: Message{Seq: one.seq, Subject: p.subject(one.seq), Data: []byte(body(one.seq)), StoredAt: storedAt(one.seq)},
			at:      time.Now(), count: p.count, pending: p.pending(),
		})
	}
	return out, nil
}

type worldSearcher struct {
	*Searcher
	in *world
}

func (w *world) searcher() worldSearcher {
	return worldSearcher{Searcher: New(slog.New(slog.DiscardHandler), clock.Real()), in: w}
}

func (s worldSearcher) Page(ctx context.Context, q Question) (Page, Cleanup, error) {
	return s.filtered(ctx, q, q.Topic)
}

func (s worldSearcher) filtered(ctx context.Context, q Question, filters ...string) (Page, Cleanup, error) {
	return s.pageOf(ctx, s.in, s.in, q, filters)
}

func (w *world) question(limit int) Question {
	return Question{Topic: wanted, Limit: limit, Bytes: 1 << 20, Judge: judging(Open), JudgeText: judgingText(Open, "")}
}

func judging(verdict Verdict, numbers ...uint64) func(context.Context, string) Verdict {
	return func(_ context.Context, subject string) Verdict {
		for _, seq := range numbers {
			if strings.HasSuffix(subject, fmt.Sprintf(".%d", seq)) {
				return verdict
			}
		}
		return Open
	}
}

func judgingText(verdict Verdict, why string, numbers ...uint64) func(context.Context, Message) (Verdict, string) {
	return func(_ context.Context, m Message) (Verdict, string) {
		if slices.Contains(numbers, m.Seq) {
			return verdict, why
		}
		return Open, ""
	}
}

func numbersOf(p Page) []uint64 {
	numbers := []uint64{}
	for _, m := range p.Messages {
		numbers = append(numbers, m.Seq)
	}
	return numbers
}

func all(numbers ...uint64) map[uint64]bool {
	set := map[uint64]bool{}
	for _, seq := range numbers {
		set[seq] = true
	}
	return set
}
