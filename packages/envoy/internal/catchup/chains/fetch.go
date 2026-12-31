package chains

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	readsAtOnce = 8
	getWithin   = 3 * time.Second
	silentAfter = 2 * time.Second
	missTries   = 20
	missPause   = 50 * time.Millisecond
)

// Found is what the gets of one number have shown. Below is a number below the first one of the store, and Absent one
// of which the leader says again and again that nothing stands there, since a leader that has just taken over can lack
// for a moment a number that the servers have. Neither proves that a copy is lost.
type Found string

const (
	Here     Found = "here"
	Foreign  Found = "foreign"
	Unread   Found = "unread"
	Below    Found = "below"
	Absent   Found = "absent"
	NoAnswer Found = "no_answer"
)

// One reads a single entry of the session's mailbox. The entry is set for Here alone. Old has the entries that are old,
// and without it each of these is NoAnswer.
func (w *Walker) One(ctx context.Context, page *stores.MailboxPage, session string, seq uint64) (copies.Entry, Found) {
	return w.one(ctx, leader{at: page.Identity(), read: page.Read}, session, seq)
}

func (w *Walker) one(ctx context.Context, from leader, session string, seq uint64) (copies.Entry, Found) {
	if !from.old(seq) || seq < from.at.Info.State.FirstSeq {
		read := w.get(ctx, from, session, seq)
		return read.entry, read.found
	}
	if w.Old == nil {
		return copies.Entry{}, NoAnswer
	}
	ctx, cancel := w.Clock.WithTimeout(ctx, oldWithin)
	defer cancel()
	entry, found, err := w.Old.Entry(ctx, from.at, session, seq)
	if err != nil {
		return copies.Entry{}, NoAnswer
	}
	return entry, found
}

type leader struct {
	at   stores.Identity
	read func(ctx context.Context, seq uint64) (bus.StreamValue, error)
}

func (l leader) old(seq uint64) bool { return seq+OldBehind < l.at.Info.State.LastSeq }

type got struct {
	found    Found
	cut      bool
	entry    copies.Entry
	storedAt time.Time
	size     int
}

func (w *Walker) cutShort(ctx context.Context, began time.Time, within time.Duration) bool {
	return ctx.Err() != nil && w.Clock.Now().Sub(began) < within
}

func (w *Walker) get(ctx context.Context, from leader, session string, seq uint64) got {
	if seq < from.at.Info.State.FirstSeq {
		return got{found: Below}
	}
	began := w.Clock.Now()
	for try := 1; ctx.Err() == nil; try++ {
		began = w.Clock.Now()
		value, err := w.once(ctx, from, seq)
		if err == nil {
			return readAs(session, value)
		}
		if !errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if try == missTries {
			return got{found: Absent}
		}
		if w.Clock.Sleep(ctx, missPause) != nil {
			break
		}
	}
	return got{found: NoAnswer, cut: w.cutShort(ctx, began, silentAfter)}
}

func (w *Walker) once(ctx context.Context, from leader, seq uint64) (bus.StreamValue, error) {
	ctx, cancel := w.Clock.WithTimeout(ctx, getWithin)
	defer cancel()
	return from.read(ctx, seq)
}

func readAs(session string, value bus.StreamValue) got {
	read := got{storedAt: value.StoredAt, size: len(value.Data)}
	if named, _, ok := native.ParseSessionMailbox(value.Subject); !ok || named != session {
		read.found = Foreign
		return read
	}
	entry, err := copies.Read(value)
	if err != nil {
		read.found = Unread
		return read
	}
	read.found, read.entry = Here, entry
	return read
}

type chain struct {
	session string
	numbers []uint64
	room    int

	mu    sync.Mutex
	reads []got
	asked int
	held  int
	fit   int
	last  uint64
	end   int
}

func newChain(s Start, listed []uint64) *chain {
	numbers := listed[:min(len(listed), s.Copies+1)]
	return &chain{session: s.Session, numbers: numbers, room: s.Bytes, reads: make([]got, len(numbers)), last: s.After, end: len(numbers)}
}

func (c *chain) take() (at int, more bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.asked >= c.end || c.asked > 1 && c.held >= c.room {
		return 0, false
	}
	c.asked++
	return c.asked - 1, true
}

func (c *chain) put(at int, read got) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads[at] = read
	c.held += read.size
	if read.found != Here {
		c.end = min(c.end, at)
	}
	for c.fit < c.end && c.reads[c.fit].found == Here {
		before := c.reads[c.fit].entry.Header.MailboxBefore
		if before > c.last || before < c.last && c.fit != 0 {
			c.end = c.fit
			return
		}
		c.last = c.numbers[c.fit]
		c.fit++
	}
}

func (c *chain) unanswered() (Why, uint64) {
	if c.fit == len(c.reads) || c.reads[c.fit].found != NoAnswer {
		return "", 0
	}
	if c.reads[c.fit].cut {
		return ForTime, c.numbers[c.fit]
	}
	return ForCopy, c.numbers[c.fit]
}

func (w *Walker) readsOn(ctx context.Context, from leader, c *chain) {
	var workers sync.WaitGroup
	for range min(readsAtOnce, c.end-c.asked) {
		workers.Go(func() {
			for at, more := c.take(); more; at, more = c.take() {
				c.put(at, w.get(ctx, from, c.session, c.numbers[at]))
			}
		})
	}
	workers.Wait()
}
