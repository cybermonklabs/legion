//go:build catchupload

package loadrun

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"
)

var errFullConsumerBack = errors.New("the consumer delivery number moved backward")

type fullOldHead struct {
	msg  jetstream.Msg
	meta *jetstream.MsgMetadata
	lost bool
}

type fullOldPull struct {
	batch     jetstream.MessageBatch
	stop      context.CancelFunc
	remaining int
	asked     uint64
	head      fullOldHead
}

type fullOldPulls struct {
	queue     [2]fullOldPull
	count     int
	pending   int
	delivered uint64
}

func (p *fullOldPulls) stop() {
	for i := range p.count {
		p.queue[i].stop()
		p.queue[i] = fullOldPull{}
	}
	p.count, p.pending, p.delivered = 0, 0, 0
}

func (p *fullOldPulls) fill(ctx context.Context, fetch func(int, ...jetstream.FetchOpt) (jetstream.MessageBatch, error), count int, asked uint64) error {
	for p.count < len(p.queue) && p.pending < count {
		wanted := min(fullOldBatch, count-p.pending)
		pulling, stop := context.WithTimeout(ctx, fullOldSilent)
		batch, err := fetch(wanted, jetstream.FetchContext(pulling), jetstream.FetchHeartbeat(fullOldSilent/4))
		if err != nil {
			stop()
			p.stop()
			return err
		}
		p.queue[p.count] = fullOldPull{batch: batch, stop: stop, remaining: wanted, asked: asked}
		p.count++
		p.pending += wanted
	}
	return nil
}

func (p *fullOldPulls) remove(index int) {
	pull := &p.queue[index]
	p.pending -= pull.remaining
	pull.stop()
	copy(p.queue[index:], p.queue[index+1:p.count])
	p.count--
	p.queue[p.count] = fullOldPull{}
}

func (p *fullOldPulls) take(index int) (fullOldHead, uint64, error) {
	pull := &p.queue[index]
	head, asked := pull.head, pull.asked
	head.lost = head.meta.Sequence.Consumer != p.delivered+1
	p.delivered = head.meta.Sequence.Consumer
	pull.head = fullOldHead{}
	pull.remaining--
	p.pending--
	if pull.remaining == 0 {
		err := pull.batch.Error()
		p.remove(index)
		return head, asked, err
	}
	return head, asked, nil
}

// NATS gives successive messages to successive open requests, not successive batches.
func (p *fullOldPulls) next(ctx context.Context) (fullOldHead, uint64, error) {
	for p.count != 0 {
		next := -1
		var waits [2]<-chan jetstream.Msg
		for i := range p.count {
			pull := &p.queue[i]
			if pull.head.msg == nil {
				waits[i] = pull.batch.Messages()
				continue
			}
			number := pull.head.meta.Sequence.Consumer
			if number <= p.delivered {
				return fullOldHead{}, pull.asked, fmt.Errorf("%w: %d after %d", errFullConsumerBack, number, p.delivered)
			}
			if number == p.delivered+1 {
				return p.take(i)
			}
			if next == -1 || number < p.queue[next].head.meta.Sequence.Consumer {
				next = i
			}
		}
		if next != -1 && waits[0] == nil && waits[1] == nil {
			return p.take(next)
		}
		var msg jetstream.Msg
		var ok bool
		index := 0
		select {
		case <-ctx.Done():
			p.stop()
			return fullOldHead{}, 0, ctx.Err()
		case msg, ok = <-waits[0]:
		case msg, ok = <-waits[1]:
			index = 1
		}
		pull := &p.queue[index]
		if !ok {
			asked, err := pull.asked, pull.batch.Error()
			p.remove(index)
			if err != nil && !(errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil) {
				return fullOldHead{}, asked, err
			}
			if p.count == 0 {
				return fullOldHead{}, asked, nil
			}
			continue
		}
		meta, err := msg.Metadata()
		if err != nil {
			return fullOldHead{}, pull.asked, err
		}
		pull.head = fullOldHead{msg: msg, meta: meta}
	}
	return fullOldHead{}, 0, nil
}
