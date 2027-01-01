package chains

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	readsAtOnce = 8
	getWithin   = 3 * time.Second
	missTries   = 20
	missPause   = 50 * time.Millisecond
)

// Found is what a question for one number has shown. Below is a number below the first one of the store, and Absent one
// of which the leader says again and again that nothing stands there, since a leader that has just taken over can lack
// for a moment a number that the servers have. Neither proves that a copy is lost. Nowhere does: one question has heard
// from all three servers that they lack the copy. Unread is the same proof of one that is damaged: no server has it to
// read. One and Late have both only from Old.
type Found string

const (
	Here     Found = "here"
	Foreign  Found = "foreign"
	Unread   Found = "unread"
	Below    Found = "below"
	Absent   Found = "absent"
	Nowhere  Found = "nowhere"
	NoAnswer Found = "no_answer"
)

// One reads a single entry of the session's mailbox. The entry is set for Here alone. Old has the entries that are old,
// and without it each of these is NoAnswer. It is asked too for one that the leader lacks or cannot read. Where it has no
// answer, the first of them is Absent and the second NoAnswer, since another server can have that one whole.
func (w *Walker) One(ctx context.Context, page *stores.MailboxPage, session string, seq uint64) (copies.Entry, Found) {
	return w.one(ctx, leader{at: page.Identity(), read: page.Read}, session, seq)
}

// Late reads a copy that a server brought late, as One does. It asks Old below the leader's first number too, since the
// copy can still stand on another server.
func (w *Walker) Late(ctx context.Context, page *stores.MailboxPage, session string, seq uint64) (copies.Entry, Found) {
	return w.late(ctx, leader{at: page.Identity(), read: page.Read}, session, seq)
}

func (w *Walker) late(ctx context.Context, from leader, session string, seq uint64) (copies.Entry, Found) {
	if seq < from.at.Info.State.FirstSeq {
		return w.fromOld(ctx, from.at, session, seq)
	}
	return w.one(ctx, from, session, seq)
}

func (w *Walker) one(ctx context.Context, from leader, session string, seq uint64) (copies.Entry, Found) {
	if from.old(seq) && seq >= from.at.Info.State.FirstSeq {
		return w.fromOld(ctx, from.at, session, seq)
	}
	read := w.get(ctx, from, session, seq)
	if read.found != Absent && read.found != Unread {
		return read.entry, read.found
	}
	entry, found := w.fromOld(ctx, from.at, session, seq)
	if found == NoAnswer && read.found == Absent {
		found = Absent
	}
	return entry, found
}

func (w *Walker) fromOld(ctx context.Context, mailbox stores.Identity, session string, seq uint64) (copies.Entry, Found) {
	if w.Old == nil {
		return copies.Entry{}, NoAnswer
	}
	ctx, cancel := w.Clock.WithTimeout(ctx, oldWithin)
	defer cancel()
	entry, found, err := w.Old.Entry(ctx, mailbox, session, seq)
	if w.unanswered(err) {
		return copies.Entry{}, NoAnswer
	}
	if found == Here {
		w.took(entry)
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
	entry    copies.Entry
	storedAt time.Time
	size     int
}

func (w *Walker) get(ctx context.Context, from leader, session string, seq uint64) got {
	if seq < from.at.Info.State.FirstSeq {
		return got{found: Below}
	}
	for try := 1; ctx.Err() == nil; try++ {
		value, err := w.once(ctx, from, seq)
		if err == nil || errors.Is(err, bus.ErrBrokenHeader) {
			read := readAs(session, value)
			if read.found == Here {
				w.took(read.entry)
			}
			return read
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
	return got{found: NoAnswer}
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
