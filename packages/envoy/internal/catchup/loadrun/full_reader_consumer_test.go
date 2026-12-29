//go:build catchupload

package loadrun

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	// fullOldSilent is how long the reader waits for its consumer before it makes another one.
	fullOldSilent = 4 * time.Second
	// fullOldConsumer is one name for all, so that a reader that starts finds what one before it has left behind.
	fullOldConsumer = "full-old"

	fullOldBehind = 5
)

// errFullNoRight says that another reader of old copies has been given the right to read.
var errFullNoRight = errors.New("this reader of old copies has no right to read any more")

// fullConsumer reads the mailbox forward with the one consumer that the reader may have. It has no filter: with one the
// server searches, and stores nothing meanwhile.
type fullConsumer struct {
	js   jetstream.JetStream
	c    fullConfig
	rows *fullRows
	// bounds is the first and the last number of the mailbox, and right says whether this reader still has the right to read.
	bounds func(ctx context.Context) (first, last uint64, err error)
	right  func(ctx context.Context) (bool, error)
	on     jetstream.Consumer
	// read is the number of the last copy that came, first the one with which the mailbox began when the consumer was made,
	// and missing a number that a consumer has left out.
	read, first, missing uint64

	behind int
	pulls  fullOldPulls
	calls  uint64
}

// The trial recreates its one-copy consumer; the product moves its three-copy consumer to another server.
func (f *fullConsumer) bringTo(ctx context.Context, from uint64) error {
	f.pulls.stop()
	wait, stop := context.WithTimeout(ctx, 2*fullAnswerWithin)
	defer stop()
	// The consumer that stands there can be another reader's by now.
	right, err := f.right(wait)
	if err != nil {
		return fmt.Errorf("whether this reader has the right to read: %w", err)
	}
	if !right {
		return errFullNoRight
	}
	first, _, err := f.bounds(wait)
	if err != nil {
		return err
	}
	deleting, deleted := context.WithTimeout(wait, fullAnswerWithin)
	// Where the server of the old consumer has died nobody answers this, and it is deleted all the same. If it still stands,
	// the server refuses the new one.
	_ = f.js.DeleteConsumer(deleting, plainMail, fullOldConsumer)
	deleted()
	making, made := context.WithTimeout(ctx, fullAnswerWithin)
	defer made()
	on, err := f.js.CreateConsumer(making, plainMail, jetstream.ConsumerConfig{
		Name: fullOldConsumer, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: from,
		AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true, Replicas: 1, InactiveThreshold: time.Minute,
	})
	if err != nil {
		return err
	}
	info, server := on.CachedInfo(), ""
	if info.Cluster != nil {
		server = info.Cluster.Leader
	}
	f.rows.row("consumers", time.Now(), from, info.Created, server, info.NumPending)
	f.on, f.read, f.first = on, from-1, first
	return nil
}

func (f *fullConsumer) began() uint64 { return f.first }

// A server can lack minutes of mail after NATS calls it current.
func (f *fullConsumer) ends(ctx context.Context, through, until uint64) (uint64, error) {
	wait, stop := context.WithTimeout(ctx, fullAnswerWithin)
	defer stop()
	_, last, err := f.bounds(wait)
	if err != nil {
		return through, err
	}
	if f.behind++; last > through && f.behind <= fullOldBehind {
		return through, fmt.Errorf("the consumer ends at copy %d, and the mailbox at %d", through, last)
	}
	if last > through && f.rows != nil {
		f.rows.row("accepted-ends", time.Now(), through, until)
	}
	f.behind = 0
	return until, nil
}

// copies reads count copies at most from the number from on, and says up to which number it has looked. Where nothing lies
// behind them that is until, the last one that somebody waits for.
//
// After an error, and where a number is missing, the next call makes another consumer behind the last copy that came. Where
// that one leaves out the same number, the mailbox does not have it. A copy that cannot be read is left out: the session
// lacks it then, and nobody else waits for that.
func (f *fullConsumer) copies(ctx context.Context, from, until, reach uint64, count int) (copies []fullCopy, through uint64, err error) {
	through = from - 1
	if f.on == nil || f.read != through {
		if err := f.bringTo(ctx, from); err != nil {
			return nil, through, err
		}
		if f.on.CachedInfo().NumPending == 0 {
			// It would bring nothing, and say so only after fullOldSilent.
			f.on = nil
			through, err = f.ends(ctx, through, until)
			return nil, through, err
		}
	}
	on := f.on
	f.on = nil
	f.calls++
	call := f.calls
	pending := uint64(math.MaxUint64)
	taken := 0
	for taken < count {
		ahead := 0
		if through < reach {
			ahead = int(min(uint64(2*fullOldBatch), reach-through))
		}
		if err := f.pulls.fill(ctx, on.Fetch, ahead, call); err != nil {
			return copies, through, err
		}
		if f.pulls.count == 0 {
			break
		}
		head, asked, err := f.pulls.next(ctx)
		if err != nil && !(errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil) {
			f.pulls.stop()
			return copies, through, err
		}
		if head.msg == nil {
			if asked < call {
				continue
			}
			break
		}
		if head.lost {
			f.pulls.stop()
			return copies, through, nil
		}
		taken++
		msg, meta := head.msg, head.meta
		number := meta.Sequence.Stream
		if number != f.read+1 && number > f.first && f.missing != f.read+1 {
			f.missing = f.read + 1
			return copies, through, nil
		}
		if stored, err := f.c.storedAs(number, meta.Timestamp.UnixNano(), msg.Subject(), msg.Headers().Get); err == nil {
			copies = append(copies, fullCopy{stored, msg.Data()})
		} else {
			name, _, _ := strings.Cut(strings.TrimPrefix(msg.Subject(), fullMailPrefix), ".")
			f.rows.row("alerts", time.Now(), name, fmt.Sprintf("old copy %d: %v", number, err))
		}
		f.read, through, pending = number, number, meta.NumPending
		if pending == 0 {
			break
		}
	}
	if ctx.Err() != nil {
		f.pulls.stop()
		return copies, through, ctx.Err()
	}
	if through < from {
		wait, stop := context.WithTimeout(ctx, fullAnswerWithin)
		defer stop()
		info, err := on.Info(wait)
		if err != nil {
			return nil, through, err
		}
		if pending = info.NumPending; pending != 0 {
			return nil, through, errors.New("the consumer brings nothing")
		}
	}
	if pending == 0 && through < until {
		if through, err = f.ends(ctx, through, until); err != nil {
			return copies, through, err
		}
	}
	f.on, f.behind = on, 0
	return copies, through, nil
}

// fullConsumersAt is how many consumers of the mailbox the reader of old copies has, and how many of all have a filter.
func fullConsumersAt(ctx context.Context, js jetstream.JetStream) (ofReader, filtered int, err error) {
	stream, err := js.Stream(ctx, plainMail)
	if err != nil {
		return 0, 0, err
	}
	all := stream.ListConsumers(ctx)
	for info := range all.Info() {
		if strings.HasPrefix(info.Name, fullOldConsumer) {
			ofReader++
		}
		if info.Config.FilterSubject != "" || len(info.Config.FilterSubjects) != 0 {
			filtered++
		}
	}
	return ofReader, filtered, all.Err()
}
