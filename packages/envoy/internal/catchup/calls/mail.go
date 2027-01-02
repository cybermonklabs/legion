package calls

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var errNamesUnread = errors.New("calls: the names of the replaced sessions were not read")

const (
	shortRetryMin = time.Second
	shortRetryMax = 2 * time.Second

	readsFor     = 7 * time.Second
	closesWithin = time.Second
	restWithin   = 500 * time.Millisecond
	walksWithin  = time.Second
	takenWithin  = 3 * time.Second
	standsWithin = time.Second

	roundsMax = 1000
)

// Mail answers the call mail. A page names a gap only once it stands in the record. Nothing goes out by a judgement from
// before the reading that closes the page, so the rights and the private projects are those of the answer. A copy to give
// again is judged before it too: one that is hidden then takes no place on the page, and a call that finds none to give
// lets the next one of this replica go on behind it.
//
// A page has at most 64 mailboxes of replaced sessions, the newest unfinished ones. One that only waits for a copy that was
// told as missing gets room there after all others, since it can stand for 72 hours and bring nothing.
//
// The reading of the names ends early enough for the copies of those that were read, and the reading of the copies early
// enough for a loss of a move, a late copy and one to give again, where the page has any. Where names are left then, the
// session's own mail waits, and the page without a copy comes again after Wait's shortest time. The next call of this
// replica then goes on behind the last name, and own mail goes out once one of them has come to the end of the names.
//
// A session that has woken reads on from its own place, whatever others have handled since. A receipt for a copy of a
// stretch that is given again settles all lower ones, so none goes out before all below it are known: where fan-out's row
// does not reach down to them, the reader of old copies is asked, as for other mail. A late copy that only this reader may
// not see stays in the record until it ends, for a reader with other rights.
//
// A copy for a session that a host has named as replaced is mail for the caller, whether or not anything proves that name.
// What an event says of such a session goes out only once a call has followed its handovers to the caller. The caller's
// names say so then for later calls. Where that is not written the page goes out all the same, and the next call tries it.
//
// Where the log lacks the handover by which a mailbox came to the caller, the page goes by the time that the handover says
// itself, and the service then writes it back. That holds the page up for a second at most and never fails it.
//
// What the session's last move lost on the old side is judged before the copies, by the reader and the private projects of
// this page. Where one of these losses cannot be judged now, all of them wait for a later page, and this one goes out.
//
// A failed call may come again after Wait's shortest time where one of its reads waited long for its store, whatever the
// error says, or where a crowd kept it back: no place became free, its time ended, no leader answered, or another writer
// was first each time. Until its first page the session gets no new mail either. So may one whose page lacks mail after
// such a wait or since its time ended. Only a page that waits for old mail or for a right, or for what no repeat brings
// nearer, names the long time. That holds for a page that is handed on too, since it goes out as it is where the other
// replica gives no word.
func (c *Calls) Mail(ctx context.Context, conns stores.Conns, caller Caller, request native.SessionMailRequest) (native.SessionMailPage, error) {
	store, err := stores.New(conns, c.settings.Places, stores.Mail, new(bus.LeaderAsks))
	if err != nil {
		return native.SessionMailPage{}, err
	}
	call := &mailCall{Calls: c, store: store, conns: conns, caller: caller, request: request, began: c.settings.Clock.Now(), noted: map[string]string{}}
	ctx, end := inTimeToSayWhy(ctx)
	defer end()
	page, err := readAnew(func() (native.SessionMailPage, error) { return call.try(ctx) })
	if err != nil {
		return page, soonInACrowd(ctx, store, err)
	}
	if page.RetryAfterMs != 0 && (ctx.Err() != nil || call.rightLate || store.MetSilence()) {
		page.RetryAfterMs = uint64(between(shortRetryMin, shortRetryMax).Milliseconds())
	}
	if call.needsAnother(page) {
		return page, ErrElsewhere
	}
	call.putsBack(ctx)
	return page, nil
}

type mailCall struct {
	*Calls
	store   *stores.Store
	conns   stores.Conns
	caller  Caller
	request native.SessionMailRequest
	began   time.Time
	noted   map[string]string

	walker chains.Walker
	names  *lists.Names
	here   []string
	lost   []string
	copies int
	bytes  int

	before round
	readTo string
	cut    bool

	rightLate      bool
	reports        bool
	asksLate       bool
	elsewhere      atomic.Bool
	againElsewhere atomic.Bool
}

func (m *mailCall) try(ctx context.Context) (native.SessionMailPage, error) {
	m.names, m.here = nil, nil
	at, err := m.settings.Keeper.Settle(ctx, m.store, m.caller.Session, lists.Ask{})
	if err != nil {
		return native.SessionMailPage{}, err
	}
	m.remembers(at)
	if err := fits(m.request, at.Mailboxes.Name); err != nil {
		return native.SessionMailPage{}, err
	}
	own, err := newMailbox(at, true)
	if err != nil {
		return native.SessionMailPage{}, err
	}
	if !hasList(at) {
		if len(own.numbers.Gaps) >= native.SessionMailPageMaxGaps {
			return m.gapsAlone(ctx, at)
		}
		return native.SessionMailPage{}, &Refused{Code: native.SessionCallRefusalNoList}
	}
	boxes, more, err := m.replacedMailboxes(ctx, at)
	if err != nil {
		return native.SessionMailPage{}, err
	}
	read, err := m.read(ctx, at, boxes, own)
	if err != nil {
		return native.SessionMailPage{}, err
	}
	if err := m.proves(ctx); err != nil {
		return native.SessionMailPage{}, err
	}
	for _, box := range read.all() {
		for _, found := range box.verdict.Found {
			m.settings.Found(found, box.at.Session)
		}
	}
	read.more = more
	if full, err := m.note(ctx, read); err != nil {
		return native.SessionMailPage{}, err
	} else if full != nil {
		return m.gapsAlone(ctx, *full)
	}
	page, err := m.pageOf(read)
	if err == nil {
		m.goesOn(read, page)
	}
	return page, err
}

type round struct {
	last   string
	blocks bool
}

func (m *mailCall) goesOn(r *reading, page native.SessionMailPage) {
	if m.cut && Gives(page) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.cut {
		delete(m.rounds, m.caller.Session)
		return
	}
	if len(m.rounds) == roundsMax {
		clear(m.rounds)
	}
	m.rounds[m.caller.Session] = round{m.readTo, m.before.blocks || blocked(r.now, r.boxes, drainedByPage)}
}

func (m *mailCall) namesFrom(names []string) (left []string, passed uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.before = m.rounds[m.caller.Session]
	behind := slices.Index(names, m.before.last) + 1
	if behind == 0 {
		m.before = round{}
	}
	return names[behind:], uint64(behind)
}

func (m *mailCall) remembers(at lists.State) {
	if at.Gap != nil {
		m.noted[at.Session] = at.Gap.ID
	}
}

func hasList(at lists.State) bool {
	judged := mailrules.ClassifyListBase(mailrules.ListBaseFacts{LogID: at.Log.Name, Finished: at.Newest, WholeWanted: at.Mark})
	return judged.Status != native.SessionListStatusNoList && at.Newest.Kind == kindList
}

func fits(request native.SessionMailRequest, mailbox string) error {
	if counts := len(request.After) != 0 || request.Reach != 0; counts && request.MailboxID != mailbox {
		return &Refused{Code: native.SessionCallRefusalOtherMailbox, MailboxID: mailbox}
	}
	return nil
}

func (m *mailCall) gapsAlone(ctx context.Context, at lists.State) (native.SessionMailPage, error) {
	numbers, err := forms.Numbers(at.Session, at.Record)
	if err != nil {
		return native.SessionMailPage{}, &lists.TryAgain{Why: "the session's record is unread", Err: err}
	}
	if told := m.toTell(numbers.Gaps); len(told) != len(numbers.Gaps) {
		numbers.Gaps = told
		if _, err := m.settings.Keeper.Note(ctx, m.store, at, putting(numbers)); err != nil {
			return native.SessionMailPage{}, err
		}
		return native.SessionMailPage{}, lists.ErrChanged
	}
	decision, err := mailrules.BuildPage(mailrules.PageFacts{
		Own: m.caller.Session, MailboxID: at.Mailboxes.Name, RecordedGaps: numbers.Gaps, GapNoRoom: true, RetryAfterMS: int64(retryAfterMs()),
	}, nil)
	if err != nil {
		return native.SessionMailPage{}, &lists.TryAgain{Why: "the page of a full record is wrong", Err: err}
	}
	page := native.SessionMailPage{MailboxID: at.Mailboxes.Name, LogID: at.Log.Name, RetryAfterMs: uint64(decision.RetryAfterMS), GapsFull: decision.GapsFull}
	for i := range decision.Gaps {
		page.Gaps = append(page.Gaps, *gapOf(&decision.Gaps[i]))
	}
	return page, nil
}

func (m *mailCall) toTell(gaps []mailrules.Gap) []mailrules.Gap {
	return slices.DeleteFunc(slices.Clone(gaps), func(gap mailrules.Gap) bool {
		return gap.Kind == native.SessionMailGapKindWentTo && gap.To == m.caller.Session
	})
}

func putting(numbers mailrules.MailboxNumbers) func(*stores.Session) error {
	return func(record *stores.Session) error { return forms.PutNumbers(record, numbers) }
}

const replacedMax = native.SessionMaxMailboxes - 1

func (m *mailCall) replacedMailboxes(ctx context.Context, at lists.State) (boxes []*mailbox, more uint64, err error) {
	picked, more, err := m.pick(ctx, at)
	if err != nil {
		return nil, 0, err
	}
	for _, each := range picked {
		if each.At.State, err = m.settings.Keeper.Cut(ctx, m.store, each.At.State, nil); err != nil {
			return nil, 0, err
		}
		m.remembers(each.At.State)
		box, err := newMailbox(each.At.State, false)
		if err != nil {
			return nil, 0, err
		}
		box.replaced = each
		boxes = append(boxes, box)
	}
	return boxes, more, nil
}

func (m *mailCall) pick(ctx context.Context, at lists.State) (picked []replaced, more uint64, err error) {
	names, err := m.newestFirst(ctx, at)
	if err != nil {
		return nil, 0, err
	}
	names, passed := m.namesFrom(names)
	m.readTo, m.cut = "", false
	picking, cancel := m.endsBy(ctx, m.began.Add(readsFor), closesWithin+restWithin+walksWithin)
	defer cancel()
	picked, more, err = chooses(names, func(names []string) (found []candidate[replaced], err error) {
		for next := range slices.Chunk(names, readsAtOnce) {
			if m.cut = m.readTo != "" && picking.Err() != nil; m.cut {
				return found, nil
			}
			read, err := m.settleReplaced(ctx, m.store, at, next)
			if err != nil {
				return nil, err
			}
			m.here = append(m.here, leadingHere(read)...)
			for _, each := range read {
				finished, onlyAsked, err := each.finished(m.settings.Clock.Now().UnixMilli())
				if err != nil {
					return nil, err
				}
				found = append(found, candidate[replaced]{each, finished, onlyAsked})
			}
			m.readTo = next[len(next)-1]
		}
		return found, nil
	})
	return picked, more + passed, err
}

type candidate[T any] struct {
	mailbox   T
	finished  bool
	onlyAsked bool
}

func chooses[T any](names []string, read func(names []string) ([]candidate[T], error)) (chosen []T, left uint64, err error) {
	var open []candidate[T]
	onlyAsked := 0
	for all := true; all && len(names) != 0 && len(open)-onlyAsked < replacedMax; {
		next := names[:min(len(names), replacedMax-len(open)+onlyAsked)]
		found, err := read(next)
		if err != nil {
			return nil, 0, err
		}
		names, all = names[len(found):], len(found) == len(next)
		for _, each := range found {
			if each.finished {
				continue
			}
			open = append(open, each)
			if each.onlyAsked {
				onlyAsked++
			}
		}
	}
	left = uint64(len(names))
	for i := len(open) - 1; len(open) > replacedMax; i-- {
		if open[i].onlyAsked {
			open = slices.Delete(open, i, i+1)
			left++
		}
	}
	for _, each := range open {
		chosen = append(chosen, each.mailbox)
	}
	return chosen, left, nil
}

func (m *mailCall) replacedNames(ctx context.Context) (lists.Names, error) {
	if m.names == nil {
		known, err := m.settings.Keeper.Names(ctx, m.store, m.caller.Session)
		if err != nil {
			return known, fmt.Errorf("%w: %w", errNamesUnread, err)
		}
		m.names = &known
	}
	return *m.names, nil
}

func (m *mailCall) newestFirst(ctx context.Context, at lists.State) ([]string, error) {
	if len(at.Record.Unfinished) < 2 {
		return at.Record.Unfinished, nil
	}
	known, err := m.replacedNames(ctx)
	if err != nil {
		return nil, err
	}
	order := make(map[string]int, len(known.Sessions))
	for i, name := range known.Sessions {
		order[name.Session] = i - len(known.Sessions)
	}
	names := slices.Clone(at.Record.Unfinished)
	slices.SortStableFunc(names, func(a, b string) int { return order[a] - order[b] })
	return names, nil
}

type reading struct {
	boxes      []*mailbox
	own        *mailbox
	again      []*givenCopy
	ownBlocked bool
	cut        bool
	more       uint64
	now        int64
	first      uint64
}

func (r *reading) all() []*mailbox { return append(slices.Clone(r.boxes), r.own) }

func (r *reading) hasText() bool {
	for _, box := range r.all() {
		if slices.ContainsFunc(box.run.Entries, func(entry copies.Entry) bool { return entry.Body != nil }) {
			return true
		}
		for _, got := range box.single {
			if got.Entry.Body != nil {
				return true
			}
		}
	}
	return slices.ContainsFunc(r.again, func(given *givenCopy) bool { return given.Entry.Body != nil })
}

func (m *mailCall) read(ctx context.Context, at lists.State, boxes []*mailbox, own *mailbox) (*reading, error) {
	r := &reading{boxes: boxes, own: own, cut: m.cut}
	for _, box := range r.all() {
		box.begins(m.request.After)
	}
	m.copies, m.bytes = native.SessionMailPageMaxCopies, mailrules.AnswerMaxBytes
	m.walker = *m.settings.Walker
	if !m.reports {
		m.walker.Took = m.counts
	}
	m.elsewhere.Store(false)
	m.walker.Elsewhere = func() { m.elsewhere.Store(true) }
	m.againElsewhere.Store(false)
	page := m.store.OpenMailboxPage(at.Mailboxes)
	entries, cancel := m.endsBy(ctx, m.began.Add(readsFor), closesWithin)
	defer cancel()
	walks, stop := entries, context.CancelFunc(func() {})
	if slices.ContainsFunc(r.all(), (*mailbox).asksBesideItsWalk) {
		walks, stop = m.endsBy(ctx, m.began.Add(readsFor), closesWithin+restWithin)
	}
	defer stop()
	reads := againReads{
		one: func(ctx context.Context, session string, seq uint64) chains.Single {
			return m.walker.One(ctx, page, session, seq)
		},
		late: func(ctx context.Context, session string, seq uint64) chains.Single {
			return m.walker.Late(ctx, page, session, seq)
		},
		older: func(ctx context.Context, box *mailbox, after uint64) chains.Run {
			return m.walker.Walk(ctx, page, chains.Start{
				Session: box.at.Session, Began: m.began, After: after, Row: box.at.Row, Copies: native.SessionMailPageMaxGivenAgain, Bytes: m.bytes,
			})
		},
	}
	for _, box := range boxes {
		m.walk(walks, page, box, 0)
	}
	r.now = m.settings.Clock.Now().UnixMilli()
	if err := m.ledHere(ctx, at, boxes); err != nil {
		return nil, err
	}
	r.ownBlocked = r.cut || m.before.blocks || blocked(r.now, boxes, func(box *mailbox) bool { return box.run.Stop == chains.Complete })
	if r.ownBlocked {
		own.run = chains.Run{Stop: chains.Waits, Why: chains.ForCopy}
	} else {
		m.walk(walks, page, own, m.request.Reach)
	}
	m.asksOld(entries, page.Identity(), r.all(), r.now)
	for _, box := range r.all() {
		box.reads(entries, reads.one, r.now)
	}
	var err error
	m.walker.Elsewhere = func() { m.elsewhere.Store(true); m.againElsewhere.Store(true) }
	if r.again, err = m.readAgain(entries, r.now, reads, func() (copies.Viewer, error) { return m.viewer(ctx, at, true) }, r.all()); err != nil {
		return nil, err
	}
	m.readMoves(entries, r.all())
	closed, err := page.Close(ctx)
	if err != nil {
		return nil, &lists.TryAgain{Why: "the mailboxes changed under the page", Err: err}
	}
	r.first = closed.Info.State.FirstSeq
	m.names = nil
	viewer, err := m.viewer(ctx, at, r.hasText())
	if err != nil {
		return nil, err
	}
	for _, box := range boxes {
		box.judge(viewer, r.now, closed.Info)
	}
	if !r.ownBlocked && blocked(r.now, boxes, drainedByPage) {
		r.ownBlocked, own.run = true, chains.Run{Stop: chains.Waits, Why: chains.ForCopy}
	}
	own.judge(viewer, r.now, closed.Info)
	judgeAgain(viewer, r.again)
	return r, nil
}

func drainedByPage(box *mailbox) bool { return box.stop == mailrules.StretchComplete }

func (b *mailbox) asksBesideItsWalk() bool {
	return b.numbers.MoveLost != 0 || b.numbers.GivenAgain != nil || len(b.numbers.MustAsk)+len(b.numbers.Late) != 0
}

func (m *mailCall) endsBy(ctx context.Context, ends time.Time, before time.Duration) (context.Context, context.CancelFunc) {
	within, cancel := m.settings.Clock.WithDeadline(ctx, ends)
	last, bounded := ctx.Deadline()
	if !bounded {
		return within, cancel
	}
	within, stop := context.WithDeadline(within, last.Add(-before))
	return within, func() { stop(); cancel() }
}

func (m *mailCall) counts(entry copies.Entry) {
	if entry.Body != nil && m.settings.Clock.Now().Sub(time.Unix(0, entry.Header.LogTime)) > time.Minute {
		m.settings.Copies(ReadLater, 1)
	}
}

func (m *mailCall) walk(ctx context.Context, page *stores.MailboxPage, box *mailbox, reach uint64) {
	if m.copies <= 0 || m.bytes <= 0 {
		box.run = chains.Run{Stop: chains.More}
		return
	}
	box.run = m.walker.Walk(ctx, page, chains.Start{
		Session: box.at.Session, Began: m.began, After: box.from.Seq, Row: box.at.Row, Reach: reach, Copies: m.copies, Bytes: m.bytes,
	})
	for _, entry := range box.run.Entries {
		if entry.Gap == nil {
			m.copies--
		}
		if entry.Body != nil {
			m.bytes -= len(entry.Body.Body)
		}
	}
}

func (m *mailCall) ledHere(ctx context.Context, at lists.State, boxes []*mailbox) error {
	open := slices.DeleteFunc(slices.Clone(boxes), func(box *mailbox) bool {
		return box.replaced.Passed && box.run.Stop == chains.Complete && len(box.run.Entries) == 0
	})
	ctx, cancel := m.settings.Clock.WithTimeout(ctx, takenWithin)
	defer cancel()
	stands, err := gather(ctx, open, func(ctx context.Context, box *mailbox) (stands bool, err error) {
		handover := box.replaced.handover
		if box.taken, err = m.takenAt(ctx, m.store, at.Log, handover.Entry); errors.Is(err, errNotInTheLog) {
			box.taken = handover.List.Handover.Since
			return false, nil
		}
		return true, err
	})
	if err != nil {
		return &lists.TryAgain{Why: "the time of a handover is unread", Err: err}
	}
	m.lost = nil
	for i, box := range open {
		if session := box.replaced.handover.Session; !stands[i] && !slices.Contains(m.lost, session) {
			m.lost = append(m.lost, session)
		}
	}
	return nil
}

func (m *mailCall) putsBack(ctx context.Context) {
	ends := m.settings.Clock.Now().Add(standsWithin)
	if last := m.began.Add(readsFor); last.Before(ends) {
		ends = last
	}
	ctx, cancel := m.endsBy(ctx, ends, closesWithin)
	defer cancel()
	each(ctx, m.lost, func(ctx context.Context, session string) string {
		_, _ = m.settings.Keeper.Settle(ctx, m.store, session, lists.Ask{})
		return session
	})
}

func blocked(now int64, boxes []*mailbox, drained func(*mailbox) bool) bool {
	waits := make([]mailrules.InheritedWait, len(boxes))
	for i, box := range boxes {
		waits[i] = mailrules.InheritedWait{TakenAt: box.taken, Drained: drained(box), Passed: box.replaced.Passed}
	}
	return !mailrules.OwnMailReady(now, waits)
}

func (m *mailCall) proves(ctx context.Context) error {
	if len(m.here) == 0 {
		return nil
	}
	known, err := m.replacedNames(ctx)
	if err != nil {
		return err
	}
	if next, _, err := m.settings.Keeper.NoteLed(ctx, m.store, m.caller.Session, known, m.here); err == nil {
		m.names = &next
	}
	return nil
}

func (m *mailCall) viewer(ctx context.Context, at lists.State, named bool) (copies.Viewer, error) {
	var known lists.Names
	if named {
		var err error
		if known, err = m.replacedNames(ctx); err != nil {
			return copies.Viewer{}, err
		}
	}
	began := time.Now()
	private, late := m.settings.Private.Await(ctx, m.conns)
	m.store.NotesWait(began)
	m.rightLate = m.rightLate || late
	return copies.Viewer{Reader: readerOf(at, m.caller.Scope, known, m.here), Private: private, MayFollow: m.settings.MayFollow}, nil
}

func (r *reading) retryAfter() time.Duration {
	short := r.ownBlocked || r.own.stop == mailrules.StretchFetching && r.own.held.why == chains.ForRow
	for _, box := range r.boxes {
		short = short && box.stop == mailrules.StretchComplete
	}
	ranOut := func(box *mailbox) bool { return box.held.why == chains.ForTime }
	if short || r.cut || slices.ContainsFunc(r.all(), ranOut) {
		return between(shortRetryMin, shortRetryMax)
	}
	return between(RetryMin, RetryMax)
}
