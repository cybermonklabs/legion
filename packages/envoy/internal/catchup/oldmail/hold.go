package oldmail

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/backlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	tick       = 100 * time.Millisecond
	idle       = 50 * time.Millisecond
	readsAgain = 500 * time.Millisecond
	readsFor   = 3 * time.Second
	saysFor    = 300 * time.Millisecond
	knownFor   = time.Second
	forgets    = 2 * time.Minute
	watchEvery = 30 * time.Second

	ahead     = 3300
	within    = 4_000_000
	pullLeast = 2
)

var errNoAnswer = errors.New("oldmail: the question had no answer")

type mailboxes interface {
	ReadMailbox(ctx context.Context, seq uint64) (bus.ExactReading, error)
	ReadMailboxIdentity(ctx context.Context) (stores.Identity, error)
}

type text struct {
	*copies.Entry
	bytes int
}

func textOf(entry copies.Entry, d delivery) text { return text{&entry, len(d.msg.Data) + besideBody} }

func (t text) BacklogNumber() uint64 { return t.Seq }

func (t text) BacklogBefore() uint64 { return t.Header.MailboxBefore }

func (t text) BacklogBytes() int { return t.bytes }

type asker struct {
	id int
	at time.Time
}

type question struct {
	ctx     context.Context
	mailbox string
	numbers []uint64
	answer  chan []shown
}

type hold struct {
	Settings
	store  mailboxes
	finder finder
	done   <-chan struct{}
	alone  chan question

	feed backlog.Feed
	came []delivery

	mu     sync.Mutex
	mail   *backlog.Mail[text]
	at     stores.Identity
	read   time.Time
	doubts bool
	askers map[string]asker
	ids    int
}

func newHold(s Settings, store mailboxes, w wire, done <-chan struct{}) *hold {
	h := &hold{Settings: s, store: store, done: done, alone: make(chan question), doubts: true, askers: map[string]asker{}}
	h.finder = finder{clock: s.Clock, wire: w}
	h.mail = backlog.New[text](s.Bytes, CopyBytes, ahead, within, retry, func(session, what string) {
		s.Logger.Warn("catch-up's reader of old mail has found a fault", "session", session, "fault", what)
	})
	return h
}

func retry() time.Duration {
	return backlog.RetryLeast + rand.N(backlog.RetryMost-backlog.RetryLeast)
}

func entryOf(session string, d delivery) (copies.Entry, chains.Found) {
	if named, _, ok := native.ParseSessionMailbox(d.msg.Subject); !ok || named != session {
		return copies.Entry{}, chains.Foreign
	}
	entry, err := copies.Of(bus.StreamValue{Subject: d.msg.Subject, Seq: d.number, Data: d.msg.Data, StoredAt: d.storedAt}, d.msg.Header)
	if err != nil {
		return copies.Entry{}, chains.Unread
	}
	return entry, chains.Here
}

func readable(d delivery) bool {
	session, _, ok := native.ParseSessionMailbox(d.msg.Subject)
	if !ok {
		return true
	}
	_, found := entryOf(session, d)
	return found == chains.Here
}

func (h *hold) ticks(ctx context.Context) {
	for h.Clock.Sleep(ctx, tick) == nil {
		h.mu.Lock()
		now := h.Clock.Now()
		h.mail.Tick(now)
		maps.DeleteFunc(h.askers, func(_ string, each asker) bool { return now.Sub(each.at) > forgets })
		h.mu.Unlock()
	}
}

func (h *hold) watches(ctx context.Context) {
	for ctx.Err() == nil {
		if _, err := h.finder.wire.leads(ctx); err != nil && ctx.Err() == nil && !errors.Is(err, stores.ErrNoPlace) {
			h.Silent(err)
		}
		_ = h.Clock.Sleep(ctx, watchEvery)
	}
}

func (h *hold) run(ctx context.Context, q chains.Question) (chains.OldRun, error) {
	answers, left := make(chan backlog.Answer[text], 1), false
	h.mu.Lock()
	now := h.Clock.Now()
	if q.Mailbox != h.at.Name {
		h.doubts = true
	}
	who, known := h.askers[q.Session]
	if !known {
		h.ids++
		who.id = h.ids
	}
	who.at = now
	h.askers[q.Session] = who
	h.mail.Ask(now, who.id, backlog.Request{
		SID: q.Session, After: q.After, Listed: q.Listed, Whole: q.Whole, Misfit: q.Misfit,
		Old: q.Old, Last: q.Last, Mailbox: q.Mailbox, Rowed: q.RowAt,
	}, func(answer backlog.Answer[text]) {
		if !left {
			answers <- answer
		}
	})
	h.mu.Unlock()
	select {
	case answer := <-answers:
		return runOf(answer), nil
	case <-ctx.Done():
	case <-h.done:
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	left = true
	select {
	case answer := <-answers:
		return runOf(answer), nil
	default:
		return chains.OldRun{}, errNoAnswer
	}
}

func runOf(answer backlog.Answer[text]) chains.OldRun {
	run := chains.OldRun{
		Lost:  chains.Lost{Gone: answer.Gone, Behind: answer.Behind, First: answer.First, Beside: answer.Beside},
		Waits: answer.RetryAfter != 0, WrongRow: answer.Why == backlog.WrongRow,
	}
	for _, each := range answer.Texts {
		run.Entries = append(run.Entries, *each.Entry)
	}
	return run
}

func (h *hold) asksAll(ctx context.Context, mailbox string, numbers []uint64) ([]shown, error) {
	q := question{ctx: ctx, mailbox: mailbox, numbers: numbers, answer: make(chan []shown, 1)}
	select {
	case h.alone <- q:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-h.done:
		return nil, chains.ErrElsewhere
	}
	select {
	case found := <-q.answer:
		if found == nil {
			return nil, errNoAnswer
		}
		return found, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-h.done:
		return nil, chains.ErrElsewhere
	}
}

func (h *hold) answers(ctx context.Context, q question) {
	asked, cancel := context.WithCancel(q.ctx)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	if until, limited := q.ctx.Deadline(); limited {
		var end context.CancelFunc
		asked, end = h.Clock.WithTimeout(asked, time.Until(until)-saysFor)
		defer end()
	}
	h.feed.Fails()
	found, err := h.finder.finds(asked, q.numbers)
	if err != nil && asked.Err() == nil {
		h.Silent(err)
	}
	if at, unread := h.identifies(ctx); err != nil || unread != nil || at.Name != q.mailbox {
		found = nil
	}
	q.answer <- found
}

func (h *hold) identifies(ctx context.Context) (stores.Identity, error) {
	ctx, cancel := h.Clock.WithTimeout(ctx, readsFor)
	defer cancel()
	at, err := h.store.ReadMailboxIdentity(ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.read = h.Clock.Now()
	if err != nil {
		h.doubts = true
		return stores.Identity{}, err
	}
	h.doubts = false
	h.mail.SetMailbox(at.Name)
	h.at = at
	return at, nil
}

func (h *hold) reads(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case q := <-h.alone:
			h.answers(ctx, q)
		default:
		}
		if h.doubtful() {
			if _, err := h.identifies(ctx); err != nil {
				h.rests(ctx, readsAgain)
				continue
			}
		}
		h.mu.Lock()
		work := h.mail.Work(h.Clock.Now())
		h.mu.Unlock()
		if work.Count == 0 {
			h.rests(ctx, idle)
			continue
		}
		h.stretch(ctx, work)
	}
}

func (h *hold) doubtful() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.doubts && h.Clock.Now().Sub(h.read) >= knownFor
}

func (h *hold) rests(ctx context.Context, pause time.Duration) {
	select {
	case q := <-h.alone:
		h.answers(ctx, q)
	case <-h.Clock.After(pause):
	case <-ctx.Done():
	}
}

func (h *hold) stretch(ctx context.Context, work backlog.Work[text]) {
	h.came = h.came[:0]
	err := h.brings(ctx, work)
	at, unread := h.identifies(ctx)
	var through uint64
	var again bool
	switch {
	case unread != nil || at.Name != work.Mailbox:
		h.feed.Fails()
		h.came, through = h.came[:0], work.From-1
	case err != nil:
		through = h.feed.Fails()
	default:
		through, again = h.feed.Ends(at.Info.State.LastSeq)
	}
	h.mu.Lock()
	h.mail.Brought(h.Clock.Now(), work, h.wanted(), through, at.Info.State.FirstSeq)
	h.mu.Unlock()
	switch {
	case ctx.Err() != nil:
	case err != nil:
		h.Silent(err)
		_ = h.Clock.Sleep(ctx, readsAgain)
	case unread != nil:
		_ = h.Clock.Sleep(ctx, readsAgain)
	case again:
		h.movesOn(ctx)
		_ = h.Clock.Sleep(ctx, tick)
	}
}

func (h *hold) brings(ctx context.Context, work backlog.Work[text]) error {
	most := max(work.Count, pullLeast)
	if h.feed.Begins(work.From, work.Until, most) {
		if err := h.finder.wire.resets(ctx, work.From); err != nil {
			return err
		}
	}
	return h.finder.wire.pulls(ctx, most, pullsFor, func(d delivery) {
		if h.feed.Takes(d.number, d.delivered) {
			h.came = append(h.came, d)
		}
	})
}

func (h *hold) wanted() (reads []backlog.Read[text]) {
	for _, d := range h.came {
		session, _, _ := native.ParseSessionMailbox(d.msg.Subject)
		who, known := h.askers[session]
		if !known {
			continue
		}
		if entry, found := entryOf(session, d); found == chains.Here {
			reads = append(reads, backlog.Read[text]{Session: who.id, Text: textOf(entry, d)})
		}
	}
	return reads
}

func (h *hold) movesOn(ctx context.Context) {
	at, err := h.finder.wire.leads(ctx)
	if err != nil {
		return
	}
	var next, lowest string
	for _, other := range at.others {
		if !other.Current || other.Offline {
			continue
		}
		if lowest == "" || other.Name < lowest {
			lowest = other.Name
		}
		if other.Name > at.server && (next == "" || other.Name < next) {
			next = other.Name
		}
	}
	if next = cmp.Or(next, lowest); next != "" {
		_, _ = h.finder.brings(ctx, next)
	}
}

func (h *hold) looks(ctx context.Context) {
	for ctx.Err() == nil {
		h.mu.Lock()
		next, due := h.mail.NextLookup(h.Clock.Now())
		at := h.at
		h.mu.Unlock()
		if !due {
			_ = h.Clock.Sleep(ctx, idle)
			continue
		}
		found, copied, first := h.looksUp(ctx, at, next)
		h.mu.Lock()
		h.mail.LookedUp(h.Clock.Now(), next, found, copied, first)
		h.mu.Unlock()
	}
}

func (h *hold) looksUp(ctx context.Context, at stores.Identity, next backlog.Lookup[text]) (found backlog.Finding, copied text, first uint64) {
	asked, cancel := h.Clock.WithTimeout(ctx, readsFor)
	defer cancel()
	got, err := h.store.ReadMailbox(asked, next.Number)
	if errors.Is(err, bus.ErrBrokenHeader) {
		err = nil
	}
	if err != nil && !stores.MissingNumber(err) || got.Info.ID != at.Info.ID {
		return backlog.FoundNothing, text{}, 0
	}
	first = got.Info.State.FirstSeq
	switch {
	case err == nil:
		header, _ := nats.DecodeHeadersMsg(got.Value.Header)
		found, copied = findingOf(next.SID, delivery{
			number: got.Value.Seq, storedAt: got.Value.StoredAt, msg: &nats.Msg{Subject: got.Value.Subject, Header: header, Data: got.Value.Data},
		})
	case next.Number < first:
		return backlog.FoundGone, text{}, first
	case next.Number > got.Info.State.LastSeq:
		return backlog.FoundBeyond, text{}, first
	default:
		found = backlog.FoundAbsent
	}
	if found == backlog.FoundUnread || found == backlog.FoundAbsent && next.Last {
		asked, cancel := h.Clock.WithTimeout(ctx, readsFor)
		defer cancel()
		if all, err := h.asksAll(asked, at.Name, []uint64{next.Number}); err == nil && all[0].copied != nil {
			found, copied = findingOf(next.SID, *all[0].copied)
		}
	}
	return found, copied, first
}

func findingOf(session string, d delivery) (backlog.Finding, text) {
	switch entry, found := entryOf(session, d); found {
	case chains.Here:
		return backlog.FoundCopy, textOf(entry, d)
	case chains.Foreign:
		return backlog.FoundOther, text{}
	}
	return backlog.FoundUnread, text{}
}
