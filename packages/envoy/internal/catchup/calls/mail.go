package calls

import (
	"context"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	rowRetryMin = time.Second
	rowRetryMax = 2 * time.Second

	readsFor    = 7 * time.Second
	takenWithin = 3 * time.Second

	answerMaxBytes = 1 << 20
)

// Mail answers the call mail. A page names a gap only once it stands in the record. Nothing is judged before the reading
// that closes the page, so the rights and the private projects are those of the answer.
//
// A session that has woken reads on from its own place, whatever others have handled since. A receipt for a copy of a
// stretch that is given again settles all lower ones, so none goes out before all below it are known: where fan-out's row
// does not reach down to them, the reader of old copies is asked, as for other mail. A late copy that only this reader may
// not see stays in the record until it ends, for a reader with other rights.
func (c *Calls) Mail(ctx context.Context, conn *nats.Conn, caller Caller, request native.SessionMailRequest) (native.SessionMailPage, error) {
	store, err := stores.New(conn, c.settings.Places, stores.Mail)
	if err != nil {
		return native.SessionMailPage{}, err
	}
	call := &mailCall{Calls: c, store: store, conn: conn, caller: caller, request: request, began: c.settings.Clock.Now(), noted: map[string]string{}}
	return readAnew(func() (native.SessionMailPage, error) { return call.try(ctx) })
}

type mailCall struct {
	*Calls
	store   *stores.Store
	conn    *nats.Conn
	caller  Caller
	request native.SessionMailRequest
	began   time.Time
	noted   map[string]string

	names  *[]stores.ReplacedName
	copies int
	bytes  int
}

func (m *mailCall) try(ctx context.Context) (native.SessionMailPage, error) {
	m.names = nil
	at, err := m.settings.Keeper.Settle(ctx, m.store, m.caller.Session, lists.Ask{})
	if err != nil {
		if _, full := Wait(err); full {
			return m.gapsAlone(ctx, at)
		}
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
		if len(own.numbers.Gaps) == native.SessionMailPageMaxGaps {
			return m.gapsAlone(ctx, at)
		}
		return native.SessionMailPage{}, &Refused{Code: native.SessionCallRefusalNoList}
	}
	boxes, more, full, err := m.replacedMailboxes(ctx, at)
	if err != nil {
		return native.SessionMailPage{}, err
	}
	if full != nil {
		return m.gapsAlone(ctx, *full)
	}
	read, err := m.read(ctx, at, boxes, own)
	if err != nil {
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
	return m.pageOf(read)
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

func (m *mailCall) replacedMailboxes(ctx context.Context, at lists.State) (boxes []*mailbox, more uint64, full *lists.State, err error) {
	names, err := m.newestFirst(ctx, at)
	for err == nil && len(names) != 0 && len(boxes) < replacedMax {
		next := names[:min(len(names), replacedMax-len(boxes))]
		names = names[len(next):]
		var read []replaced
		if read, err = m.settleReplaced(ctx, m.store, at, next); err != nil {
			break
		}
		for _, each := range read {
			finished, err := each.finished()
			if err != nil {
				return nil, 0, nil, err
			}
			if finished {
				continue
			}
			if each.full {
				return nil, 0, &each.At.State, nil
			}
			cut, err := m.settings.Keeper.Cut(ctx, m.store, each.At.State, nil, nil)
			if _, noRoom := Wait(err); err != nil && noRoom {
				return nil, 0, &each.At.State, nil
			}
			if err != nil {
				return nil, 0, nil, err
			}
			m.remembers(cut)
			each.At.State = cut
			box, err := newMailbox(cut, false)
			if err != nil {
				return nil, 0, nil, err
			}
			box.replaced = each
			boxes = append(boxes, box)
		}
	}
	return boxes, uint64(len(names)), nil, err
}

func (m *mailCall) replacedNames(ctx context.Context) ([]stores.ReplacedName, error) {
	if m.names == nil {
		_, known, err := m.store.ReadReplaced(ctx, m.caller.Session)
		if err != nil {
			return nil, &lists.TryAgain{Why: "the names of the replaced sessions are unread", Err: err}
		}
		m.names = &known.Sessions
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
	order := make(map[string]int, len(known))
	for i, name := range known {
		order[name.Session] = i - len(known)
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
	more       uint64
	now        int64
	first      uint64
}

func (r *reading) all() []*mailbox { return append(slices.Clone(r.boxes), r.own) }

func (m *mailCall) read(ctx context.Context, at lists.State, boxes []*mailbox, own *mailbox) (*reading, error) {
	r := &reading{boxes: boxes, own: own}
	for _, box := range r.all() {
		box.begins(m.request.After)
	}
	m.copies, m.bytes = native.SessionMailPageMaxCopies, answerMaxBytes
	page := m.store.OpenMailboxPage(at.Mailboxes)
	entries, cancel := m.settings.Clock.WithDeadline(ctx, m.began.Add(readsFor))
	defer cancel()
	one := func(ctx context.Context, session string, seq uint64) single {
		entry, found := m.settings.Walker.One(ctx, page, session, seq)
		return single{entry: entry, found: found, cut: found == chains.NoAnswer && ctx.Err() != nil}
	}
	older := func(ctx context.Context, box *mailbox, after uint64) chains.Run {
		return m.settings.Walker.Walk(ctx, page, chains.Start{
			Session: box.at.Session, Began: m.began, After: after, Row: box.at.Row, Copies: native.SessionMailPageMaxGivenAgain, Bytes: m.bytes,
		})
	}
	for _, box := range boxes {
		m.walk(entries, page, box, 0)
	}
	r.now = m.settings.Clock.Now().UnixMilli()
	if err := m.ledHere(entries, at, boxes); err != nil {
		return nil, err
	}
	if r.ownBlocked = blocked(r.now, boxes, func(box *mailbox) bool { return box.run.Stop == chains.Complete }); r.ownBlocked {
		own.run = chains.Run{Stop: chains.Waits, Why: chains.ForCopy}
	} else {
		m.walk(entries, page, own, m.request.Reach)
	}
	for _, box := range r.all() {
		box.reads(entries, one, r.now)
	}
	r.again = readAgain(entries, one, older, r.all(), m.bytes)
	closed, err := page.Close(ctx)
	if err != nil {
		return nil, &lists.TryAgain{Why: "the mailboxes changed under the page", Err: err}
	}
	r.first = closed.Info.State.FirstSeq
	viewer, err := m.viewer(ctx, r)
	if err != nil {
		return nil, err
	}
	for _, box := range boxes {
		box.judge(viewer, r.now, closed.Info)
	}
	if !r.ownBlocked && blocked(r.now, boxes, func(box *mailbox) bool { return box.stop == mailrules.StretchComplete }) {
		r.ownBlocked, own.run = true, chains.Run{Stop: chains.Waits, Why: chains.ForCopy}
	}
	own.judge(viewer, r.now, closed.Info)
	judgeAgain(viewer, r.again)
	return r, nil
}

func (m *mailCall) walk(ctx context.Context, page *stores.MailboxPage, box *mailbox, reach uint64) {
	if m.copies <= 0 || m.bytes <= 0 {
		box.run = chains.Run{Stop: chains.More}
		return
	}
	box.run = m.settings.Walker.Walk(ctx, page, chains.Start{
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
	taken, err := gather(ctx, open, func(ctx context.Context, box *mailbox) (int64, error) {
		return m.takenAt(ctx, m.store, at.Log, box.replaced.handover)
	})
	if err != nil {
		return &lists.TryAgain{Why: "the time of a handover is unread", Err: err}
	}
	for i, box := range open {
		box.taken = taken[i]
	}
	return nil
}

func blocked(now int64, boxes []*mailbox, drained func(*mailbox) bool) bool {
	waits := make([]mailrules.InheritedWait, len(boxes))
	for i, box := range boxes {
		waits[i] = mailrules.InheritedWait{TakenAt: box.taken, Drained: drained(box), Passed: box.replaced.Passed}
	}
	return !mailrules.OwnMailReady(now, waits)
}

func (m *mailCall) viewer(ctx context.Context, r *reading) (copies.Viewer, error) {
	reader := visible.ReaderOf(m.caller.Session, m.caller.Scope, visible.LimitedMember)
	for _, box := range r.boxes {
		reader.Replaced = append(reader.Replaced, box.at.Session)
	}
	if r.namesOthersThan(reader) {
		names, err := m.replacedNames(ctx)
		if err != nil {
			return copies.Viewer{}, err
		}
		for _, name := range names {
			reader.Replaced = append(reader.Replaced, name.Session)
		}
	}
	private, channels := m.settings.Private.Look(ctx, m.conn, m.store)
	return copies.Viewer{Reader: reader, Private: private, Channels: channels, MayFollow: m.settings.MayFollow}, nil
}

func (r *reading) namesOthersThan(reader visible.Reader) bool {
	other := func(entry copies.Entry) bool {
		to := addressee(entry)
		return to != "" && to != reader.Session && !slices.Contains(reader.Replaced, to)
	}
	for _, box := range r.all() {
		if slices.ContainsFunc(box.run.Entries, other) {
			return true
		}
		for _, got := range box.single {
			if other(got.entry) {
				return true
			}
		}
	}
	return slices.ContainsFunc(r.again, func(given *givenCopy) bool { return other(given.entry) })
}

func (r *reading) retryAfter() time.Duration {
	row := false
	for _, box := range r.all() {
		if box.stop == mailrules.StretchFetching && box.run.Why == chains.ForRow {
			row = true
		} else if box.stop != mailrules.StretchComplete {
			return between(RetryMin, RetryMax)
		}
	}
	if row {
		return between(rowRetryMin, rowRetryMax)
	}
	return between(RetryMin, RetryMax)
}
