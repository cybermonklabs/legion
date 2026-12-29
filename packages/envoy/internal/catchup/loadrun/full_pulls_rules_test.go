//go:build catchupload

package loadrun

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type fullPullConsumer struct{ jetstream.Consumer }

func (fullPullConsumer) Fetch(int, ...jetstream.FetchOpt) (jetstream.MessageBatch, error) {
	return nil, errors.New("the consumer requested copies beyond its existing requests")
}

type fullPullDelivery struct {
	consumer, stream uint64
}

type fullPullMessage struct {
	jetstream.Msg
	meta jetstream.MsgMetadata
}

func (m fullPullMessage) Metadata() (*jetstream.MsgMetadata, error) { return &m.meta, nil }

func (m fullPullMessage) Subject() string { return "" }

func (m fullPullMessage) Headers() natsgo.Header { return nil }

func fullPullMessageOf(consumer, stream uint64) jetstream.Msg {
	return fullPullMessage{meta: jetstream.MsgMetadata{Sequence: jetstream.SequencePair{Consumer: consumer, Stream: stream}}}
}

type fullPullBatch struct {
	messages chan jetstream.Msg
	err      error
}

func (b *fullPullBatch) Messages() <-chan jetstream.Msg { return b.messages }

func (b *fullPullBatch) Error() error { return b.err }

func fullPullBatchOf(deliveries ...fullPullDelivery) *fullPullBatch {
	b := &fullPullBatch{messages: make(chan jetstream.Msg, fullOldBatch)}
	for _, delivery := range deliveries {
		b.messages <- fullPullMessageOf(delivery.consumer, delivery.stream)
	}
	return b
}

func TestFullConsumerPullsOrder(t *testing.T) {
	for _, row := range []struct {
		name    string
		first   []fullPullDelivery
		second  []fullPullDelivery
		streams []uint64
		lost    []bool
		asked   []uint64
	}{
		{
			name:    "alternating batches",
			first:   []fullPullDelivery{{1, 1}, {3, 3}, {5, 5}},
			second:  []fullPullDelivery{{2, 2}, {4, 4}, {6, 6}},
			streams: []uint64{1, 2, 3, 4, 5, 6},
			lost:    []bool{false, false, false, false, false, false},
			asked:   []uint64{7, 8, 7, 8, 7, 8},
		},
		{
			name:    "real hole is immediate",
			first:   []fullPullDelivery{{1, 1}},
			second:  []fullPullDelivery{{2, 8}},
			streams: []uint64{1, 8},
			lost:    []bool{false, false},
			asked:   []uint64{7, 8},
		},
		{
			name:    "lost delivery",
			first:   []fullPullDelivery{{1, 1}, {4, 4}},
			second:  []fullPullDelivery{{3, 3}},
			streams: []uint64{1, 3, 4},
			lost:    []bool{false, true, false},
			asked:   []uint64{7, 8, 7},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				batches := []*fullPullBatch{fullPullBatchOf(row.first...), fullPullBatchOf(row.second...)}
				var sizes []int
				fetch := func(count int, _ ...jetstream.FetchOpt) (jetstream.MessageBatch, error) {
					if len(sizes) == len(batches) {
						t.Fatal("a third request was opened")
					}
					sizes = append(sizes, count)
					return batches[len(sizes)-1], nil
				}
				var p fullOldPulls
				defer p.stop()
				if err := errors.Join(p.fill(t.Context(), fetch, 1000, 7), p.fill(t.Context(), fetch, 3000, 8)); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(sizes, []int{1000, 1000}) || p.pending != 2000 {
					t.Fatalf("requests of %v copies are open, %d in all; want two of 1000", sizes, p.pending)
				}
				began := time.Now()
				wait, stop := context.WithTimeout(t.Context(), time.Minute)
				defer stop()
				for i, stream := range row.streams {
					head, asked, err := p.next(wait)
					if err != nil || head.msg == nil {
						t.Fatalf("delivery %d does not come: %v", i, err)
					}
					if head.meta.Sequence.Stream != stream || head.lost != row.lost[i] || asked != row.asked[i] {
						t.Fatalf("delivery %d is copy %d, lost before it: %t, from call %d; want copy %d, %t, call %d", i, head.meta.Sequence.Stream, head.lost, asked, stream, row.lost[i], row.asked[i])
					}
					if p.pending != 1999-i {
						t.Fatalf("delivery %d leaves %d requested copies, want %d", i, p.pending, 1999-i)
					}
				}
				if waited := time.Since(began); waited != 0 {
					t.Errorf("the deliveries waited %s, want no wait", waited)
				}
			})
		})
	}
}

func TestFullConsumerPullsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := fullPullBatchOf(fullPullDelivery{2, 2}), fullPullBatchOf()
		p := fullOldPulls{count: 2, pending: 2}
		p.queue[0] = fullOldPull{batch: first, stop: func() {}, remaining: 1}
		p.queue[1] = fullOldPull{batch: second, stop: func() {}, remaining: 1}
		go func() {
			time.Sleep(time.Second)
			second.messages <- fullPullMessageOf(1, 1)
		}()
		began := time.Now()
		for _, stream := range []uint64{1, 2} {
			head, _, err := p.next(t.Context())
			if err != nil || head.msg == nil || head.meta.Sequence.Stream != stream || head.lost {
				t.Fatalf("got %+v, want copy %d: %v", head, stream, err)
			}
		}
		if waited := time.Since(began); waited != time.Second {
			t.Errorf("waited %s, want one second for the earlier delivery", waited)
		}
		if p.count != 0 || p.pending != 0 {
			t.Errorf("%d finished requests stay open with %d copies", p.count, p.pending)
		}
	})
}

func TestFullConsumerPullsEnd(t *testing.T) {
	for _, row := range []struct {
		name  string
		after time.Duration
		ends  error
		want  error
	}{
		{"request ends", 0, nil, nil},
		{"request expires", fullOldSilent, context.DeadlineExceeded, nil},
		{"consumer is deleted", 0, jetstream.ErrConsumerDeleted, jetstream.ErrConsumerDeleted},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				first, second := fullPullBatchOf(), fullPullBatchOf(fullPullDelivery{2, 8})
				first.err = row.ends
				p := fullOldPulls{count: 2, pending: 2000}
				p.queue[0] = fullOldPull{batch: first, stop: func() {}, remaining: 1000, asked: 1}
				p.queue[1] = fullOldPull{batch: second, stop: func() {}, remaining: 1000, asked: 2}
				go func() {
					time.Sleep(row.after)
					close(first.messages)
				}()
				began := time.Now()
				head, asked, err := p.next(t.Context())
				if !errors.Is(err, row.want) {
					t.Fatalf("the ended request says %v, want %v", err, row.want)
				}
				if waited := time.Since(began); waited != row.after {
					t.Errorf("waited %s, want %s", waited, row.after)
				}
				if row.want != nil {
					return
				}
				if head.msg == nil || head.meta.Sequence.Consumer != 2 || !head.lost || asked != 2 || p.pending != 999 {
					t.Errorf("got %+v from call %d with %d copies still requested, want delivery 2 after a lost one, call 2 and 999", head, asked, p.pending)
				}
			})
		})
	}
}

func TestFullConsumerPullsMove(t *testing.T) {
	old := []*fullPullBatch{fullPullBatchOf(fullPullDelivery{1, 1}, fullPullDelivery{4, 4}), fullPullBatchOf(fullPullDelivery{2, 2}, fullPullDelivery{3, 3})}
	fresh := fullPullBatchOf(fullPullDelivery{1, 101}, fullPullDelivery{2, 102})
	batches := append(old, fresh)
	fetch := func(int, ...jetstream.FetchOpt) (jetstream.MessageBatch, error) {
		batch := batches[0]
		batches = batches[1:]
		return batch, nil
	}
	var p fullOldPulls
	defer p.stop()
	if err := p.fill(t.Context(), fetch, 2000, 1); err != nil {
		t.Fatal(err)
	}
	for _, stream := range []uint64{1, 2} {
		if head, _, err := p.next(t.Context()); err != nil || head.msg == nil || head.meta.Sequence.Stream != stream {
			t.Fatalf("before the move: got %+v, want copy %d: %v", head, stream, err)
		}
	}
	p.stop()
	old[0].messages <- fullPullMessageOf(5, 5)
	if err := p.fill(t.Context(), fetch, 2, 2); err != nil {
		t.Fatal(err)
	}
	for _, stream := range []uint64{101, 102} {
		if head, _, err := p.next(t.Context()); err != nil || head.msg == nil || head.meta.Sequence.Stream != stream || head.lost {
			t.Fatalf("after the move: got %+v, want copy %d: %v", head, stream, err)
		}
	}
}

func TestFullConsumerPullsBack(t *testing.T) {
	p := fullOldPulls{count: 1, pending: 1, delivered: 2}
	p.queue[0] = fullOldPull{batch: fullPullBatchOf(fullPullDelivery{1, 10}), stop: func() {}, remaining: 1}
	if head, _, err := p.next(t.Context()); !errors.Is(err, errFullConsumerBack) || head.msg != nil {
		t.Fatalf("after delivery 2 comes delivery 1: got %+v: %v", head, err)
	}
}

func TestFullConsumerPullsCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	stopped := 0
	p := fullOldPulls{count: 2, pending: 2000}
	for i := range p.queue {
		p.queue[i] = fullOldPull{batch: fullPullBatchOf(), stop: func() { stopped++ }, remaining: 1000}
	}
	cancel()
	if head, _, err := p.next(ctx); !errors.Is(err, context.Canceled) || head.msg != nil || stopped != 2 || p.pending != 0 || p.count != 0 {
		t.Fatalf("after cancellation %d requests stopped, %d stay open with %d copies: %v", stopped, p.count, p.pending, err)
	}
}

// The mailbox may lack copy 5, since one consumer has left it out. A delivery that got lost must not count as the second.
func TestFullConsumerLostDelivery(t *testing.T) {
	rows := newFullRows(t.TempDir(), "rules")
	defer rows.close()
	f := fullConsumer{c: fullConfigOf(0.004, 1, 1), rows: rows, on: fullPullConsumer{}, read: 4, first: 1, missing: 5}
	f.pulls.count, f.pulls.pending = 1, 2
	f.pulls.queue[0] = fullOldPull{batch: fullPullBatchOf(fullPullDelivery{2, 6}), stop: func() {}, remaining: 2}
	copies, through, err := f.copies(t.Context(), 5, 6, 6, 1)
	if err != nil || len(copies) != 0 || through != 4 || f.on != nil || f.pulls.pending != 0 {
		t.Fatalf("a lost delivery brings %d copies through %d and leaves %d requested: %v", len(copies), through, f.pulls.pending, err)
	}
}
