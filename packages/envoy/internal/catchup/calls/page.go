package calls

import (
	"cmp"
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type mailbox struct {
	own      bool
	replaced replaced
	at       lists.State
	numbers  mailrules.MailboxNumbers
	index    mailrules.MailboxIndex

	from      mailrules.Position
	fromKnown bool
	run       chains.Run
	single    map[uint64]chains.Single
	taken     int64

	stop    mailrules.StretchStop
	held    holdup
	steps   []mailrules.PageStep
	copies  map[uint64]native.SessionMailCopy
	verdict lossVerdict
	losses  []mailrules.MailboxLoss
	hidden  []uint64
	seen    []uint64
	replay  *mailrules.ReplayStretch
	nowhere []uint64
	old     fromOld
	expired int

	replayHeld holdup

	move       moveRecord
	moveJudged bool
	moveWaits  string
}

const (
	forRight   chains.Why = "right"
	forRecords chains.Why = "program records"
	forYoung   chains.Why = "young"
)

type holdup struct {
	why chains.Why
	at  uint64
}

type readOne func(ctx context.Context, session string, seq uint64) chains.Single

func (one readOne) readEach(ctx context.Context, session string, numbers []uint64) []chains.Single {
	found, _ := gather(ctx, numbers, func(ctx context.Context, number uint64) (chains.Single, error) { return one(ctx, session, number), nil })
	return found
}

func newMailbox(at lists.State, own bool) (*mailbox, error) {
	numbers, err := forms.Numbers(at.Session, at.Record)
	if err != nil {
		return nil, &lists.TryAgain{Why: "the session's record is unread", Err: err}
	}
	numbers.MailboxID = at.Mailboxes.Name
	return &mailbox{own: own, at: at, numbers: numbers, index: chains.Index(at.Row, at.Mailboxes), replay: numbers.GivenAgain}, nil
}

func (b *mailbox) place() mailrules.Position { return b.numbers.PlaceFor(!b.own) }

func (b *mailbox) begins(after map[string]uint64) {
	seq, named := after[b.at.Session]
	switch place := b.place(); {
	case !named || seq == place.Seq:
		b.from, b.fromKnown = place, true
	case seq == b.index.Newest && seq == b.at.Row.Copy:
		b.from, b.fromKnown = mailrules.Position{Seq: seq, LogID: b.at.Row.LogID, LogSeq: b.at.Row.LogSeq}, true
	default:
		b.from, b.fromKnown = mailrules.Position{Seq: seq}, seq == 0
	}
	b.from.LogID = cmp.Or(b.from.LogID, b.at.Log.Name)
}

func (b *mailbox) facts(now int64, store bus.StreamInfo) lossFacts {
	return lossFacts{
		Session: b.at.Session, MailboxID: b.at.Mailboxes.Name, Now: now, After: b.from.Seq, Index: b.index, Row: b.at.Row,
		Store: store, MustAsk: b.numbers.MustAsk, Run: b.run, Read: b.single, Nowhere: b.old.nowhere(),
	}
}

func (b *mailbox) wants(now int64) []uint64 {
	numbers := toRead(b.facts(now, bus.StreamInfo{}))
	if !b.fromKnown {
		numbers = append(numbers, b.from.Seq)
	}
	slices.Sort(numbers)
	return slices.DeleteFunc(slices.Compact(numbers), func(number uint64) bool {
		_, asked := b.single[number]
		return asked
	})
}

func (b *mailbox) reads(ctx context.Context, one readOne, now int64) {
	b.single = map[uint64]chains.Single{}
	for numbers := b.wants(now); len(numbers) != 0; numbers = b.wants(now) {
		for i, got := range one.readEach(ctx, b.at.Session, numbers) {
			b.single[numbers[i]] = got
		}
	}
}

func accessOf(judged copies.Judged) string {
	switch judged.Disposition {
	case "copy":
		return "allow"
	case "":
		return ""
	}
	return "deny"
}

func (b *mailbox) judge(v copies.Viewer, now int64, store bus.StreamInfo) {
	v.Move = valueOf(b.at.NewestList.CameBy)
	if got := b.single[b.from.Seq]; !b.fromKnown && got.Found == chains.Here {
		b.from = b.behind(got.Entry, b.from)
	}
	b.judgesMove(v, now)
	for _, number := range mailrules.UnseenLosses(b.numbers, b.at.Session, v.Reader.Session) {
		if number <= b.from.Seq {
			since, open := mailrules.LostGapStart(now, nil)
			b.loses(mailrules.Gap{LastLost: number, Since: since, OpenStart: open}, nil)
			b.losses[len(b.losses)-1].Unseen = true
		}
	}
	b.verdict = lossesOf(b.facts(now, store))
	b.losses = append(b.losses, b.verdict.Losses...)
	for _, number := range b.verdict.Expired {
		if number > b.place().Seq && !b.numbers.Noted(number) {
			b.expired++
		}
	}
	b.stop, b.held = stopOf(b.run.Stop), holdup{b.run.Why, b.run.At}
	gone, ends := b.run.Gone, b.verdict.EndsBefore
	if ends != 0 {
		gone, b.stop, b.held = 0, mailrules.StretchFetching, b.verdict.Held
	}
	last := b.from
	for _, entry := range b.run.Entries {
		if ends != 0 && entry.Seq >= ends {
			return
		}
		if gone != 0 && entry.Seq > gone {
			last, gone = b.passes(last, gone), 0
		}
		step := mailrules.PageStep{Position: b.behind(entry, last), Before: entry.Header.MailboxBefore}
		if why := b.judges(v, entry, &step); why != "" {
			b.stop, b.held = mailrules.StretchUnjudged, holdup{why, entry.Seq}
			return
		}
		b.steps = append(b.steps, step)
		last = step.Position
	}
	if gone != 0 {
		b.passes(last, gone)
	}
}

func stopOf(stop chains.Stop) mailrules.StretchStop {
	switch stop {
	case chains.Complete:
		return mailrules.StretchComplete
	case chains.More:
		return mailrules.StretchCut
	}
	return mailrules.StretchFetching
}

func waitsFor(judged copies.Judged) chains.Why {
	switch {
	case judged.Disposition != "":
		return ""
	case judged.NotGiven:
		return forRecords
	}
	return forRight
}

func (b *mailbox) judges(v copies.Viewer, entry copies.Entry, step *mailrules.PageStep) (waits chains.Why) {
	if entry.Gap != nil {
		since, open := mailrules.FanoutGapStart(entry.Gap.Reason, int64(entry.Gap.Since))
		b.loses(mailrules.Gap{LastLost: entry.Seq, Since: since, OpenStart: open, Reason: entry.Gap.Reason}, &mailrules.Position{Seq: entry.Seq, LogID: entry.Header.LogID, LogSeq: entry.Gap.LastLostLogSeq})
		step.Disposition = "noted_fanout_gap"
		return ""
	}
	if b.hasRefused(entry.Seq) {
		step.Disposition = "hidden"
		return ""
	}
	judged := copies.Judge(v, entry)
	step.Disposition = judged.Disposition
	switch judged.Disposition {
	case "copy":
		judged.Copy.HandledElsewhere = b.handledElsewhere(entry)
		step.AnswerBytes = judged.Copy.PageSize(b.at.Log.Name)
		if b.copies == nil {
			b.copies = map[uint64]native.SessionMailCopy{}
		}
		b.copies[entry.Seq] = judged.Copy
		b.seen = append(b.seen, entry.Seq)
	case "hidden":
		b.hidden = append(b.hidden, entry.Seq)
	case copies.RemovedForAnother:
		at := step.Position
		b.loses(mailrules.Gap{LastLost: entry.Seq, Since: int64(entry.Removed.FirstAt)}, &at)
		step.Disposition = "noted_fanout_gap"
		b.seen = append(b.seen, entry.Seq)
	}
	return waitsFor(judged)
}

func (b *mailbox) hasRefused(seq uint64) bool {
	return slices.ContainsFunc(b.numbers.Refused, func(refused mailrules.RefusalReservation) bool { return refused.Told && refused.Seq == seq })
}

func (b *mailbox) passes(last mailrules.Position, gone uint64) mailrules.Position {
	at := last
	at.Seq = gone
	if row := b.at.Row; gone == b.index.Newest && gone == row.Copy && row.LogSeq != 0 {
		at.LogID, at.LogSeq = row.LogID, row.LogSeq
	}
	b.steps = append(b.steps, mailrules.PageStep{Position: at, Before: last.Seq, Disposition: "noted_lost"})
	return at
}

func (b *mailbox) behind(entry copies.Entry, last mailrules.Position) mailrules.Position {
	at := mailrules.Position{Seq: entry.Seq, LogID: entry.Header.LogID, LogSeq: entry.Header.LogSeq}
	if entry.Gap == nil {
		return at
	}
	if at.LogSeq = entry.Gap.LastLostLogSeq; at.LogSeq == 0 || entry.Header.Change < valueOf(b.at.NewestList.CameBy) {
		at.LogID, at.LogSeq = last.LogID, last.LogSeq
	}
	return at
}

func (b *mailbox) loses(gap mailrules.Gap, fanout *mailrules.Position) {
	gap.Kind, gap.Session, gap.MailboxID = native.SessionMailGapKindLost, b.at.Session, b.at.Mailboxes.Name
	b.losses = append(b.losses, mailrules.MailboxLoss{Gap: gap, Previous: max(gap.LastLost, 1) - 1, LostThrough: gap.LastLost, Fanout: fanout})
}

func (b *mailbox) handledElsewhere(entry copies.Entry) string {
	at := mailrules.Position{Seq: entry.Seq, LogID: entry.Header.LogID, LogSeq: entry.Header.LogSeq}
	byTopic := func() bool { return cameByTopic(entry, b.at.Session) }
	return cmp.Or(mailrules.HandledElsewhere(numbersUnder(b.at.Log, b.numbers, at.LogID), at, b.own, entry.IsInput(), byTopic), native.SessionHandledElsewhereNo)
}

func numbersUnder(log stores.Identity, numbers mailrules.MailboxNumbers, name string) mailrules.MailboxNumbers {
	for _, place := range []*mailrules.Position{&numbers.Place, &numbers.OthersPlace} {
		at := forms.CountedIn(log, mailrules.LogPosition{LogID: place.LogID, LogSeq: place.LogSeq}, name)
		place.LogID, place.LogSeq = at.LogID, at.LogSeq
	}
	numbers.FormerHandled = forms.CountedIn(log, numbers.FormerHandled, name)
	return numbers
}

func sameEntry(log stores.Identity, at mailrules.LogPosition) bool {
	return forms.CountedIn(log, at, log.Name) == mailrules.LogPosition{LogID: log.Name, LogSeq: at.LogSeq}
}

func cameByTopic(entry copies.Entry, session string) bool {
	if entry.Body == nil {
		return false
	}
	first, known := entry.FirstSubject(entry.Body.OriginSubject)
	return known && mailrules.CameByTopic(contracts.PublicForm(entry.Body.OriginSubject), contracts.PublicForm(first)) && !entry.Mentions(session)
}

func (b *mailbox) written(m *mailCall, now int64, first uint64) (next mailrules.MailboxNumbers, changed, full bool) {
	next = b.numbers
	if told := m.toTell(next.Gaps); len(told) != len(next.Gaps) {
		next.Gaps, changed = told, true
	}
	if b.moveJudged {
		next.MoveLost, changed = 0, true
	}
	next.MustAsk = mailrules.StillToAsk(next.MustAsk, b.verdict.Settled, b.place().Seq, now)
	noted := mailrules.NoteMailboxLoss(next, b.from, mailrules.MailboxLossFacts{
		Losses: b.losses, ID: newID(), JoinedID: newID(), First: first, Noted: m.noted[b.at.Session], Replaced: !b.own,
	})
	if noted.GapsFull {
		return next, false, true
	}
	if noted.Write {
		next, changed = noted.Record, true
	}
	next.MustAsk = mailrules.AskFor(next.MustAsk, b.verdict.MustAsk, now)
	changed = changed || !slices.Equal(next.MustAsk, b.numbers.MustAsk)
	if len(b.hidden) != 0 {
		var write bool
		next, write = mailrules.NoteWithheld(next, b.hidden, b.seen)
		changed = changed || write
	}
	if b.replay != next.GivenAgain {
		next.GivenAgain, changed = b.replay, true
	}
	if late := mailrules.StillLate(next.Late, b.nowhere, now); len(late) != len(next.Late) {
		next.Late, changed = late, true
	}
	if came, gone := b.old.late(b.numbers.MayComeLate(!b.own, now)); len(came)+len(gone) != 0 {
		asked := len(next.MustAsk)
		next = mailrules.NoteLate(next, came, now)
		next.MustAsk = mailrules.StillToAsk(next.MustAsk, gone, b.place().Seq, now)
		changed = changed || len(next.MustAsk) != asked
	}
	return next, changed, false
}

func (m *mailCall) note(ctx context.Context, r *reading) (full *lists.State, err error) {
	for _, box := range r.all() {
		next, changed, noRoom := box.written(m, r.now, r.first)
		if noRoom {
			return &box.at, nil
		}
		if !changed {
			continue
		}
		at, err := m.settings.Keeper.Note(ctx, m.store, box.at, putting(next))
		if err != nil {
			return nil, err
		}
		box.at, box.numbers = at, next
		if box.expired != 0 {
			m.settings.Copies(Expired, box.expired)
		}
	}
	return nil, nil
}

func (b *mailbox) stretch() (mailrules.Stretch, error) {
	through := b.from
	if len(b.steps) != 0 {
		through = b.steps[len(b.steps)-1].Position
	}
	return mailrules.NewStretch(b.at.Session, b.at.Mailboxes.Name, b.place().Seq, b.from, through, b.steps, b.stop, b.numbers.NotedLost, b.verdict.Start)
}

func (b *mailbox) widest() native.SessionPlace {
	out := native.SessionPlace(b.from)
	for _, step := range b.steps {
		out.Seq, out.LogSeq = step.Position.Seq, max(out.LogSeq, step.Position.LogSeq)
		if step.Position.LogID != b.at.Log.Name {
			out.LogID = step.Position.LogID
		}
	}
	return out
}

func (m *mailCall) pageOf(r *reading) (native.SessionMailPage, error) {
	wrong := func(err error) (native.SessionMailPage, error) {
		return native.SessionMailPage{}, &lists.TryAgain{Why: "the page is wrong", Err: err}
	}
	own := r.own.at
	page := native.SessionMailPage{MailboxID: own.Mailboxes.Name, LogID: own.Log.Name, MoreMailboxes: r.more}
	if len(m.request.After) == 0 {
		handled, err := forms.Handled(own.Record)
		if err != nil {
			return wrong(err)
		}
		page.HostHandled = (*native.SessionHandled)(handled)
	}
	facts := mailrules.PageFacts{
		Own: own.Session, MailboxID: own.Mailboxes.Name, Reach: m.request.Reach, RetryAfterMS: r.retryAfter().Milliseconds(),
		OwnBlocked: r.ownBlocked, MailboxGaps: map[string][]mailrules.PageRecordGap{},
	}
	boxes := map[string]*mailbox{}
	widest := page
	widest.RetryAfterMs, widest.Through = uint64(RetryMax.Milliseconds()), map[string]native.SessionPlace{}
	var stretches []mailrules.Stretch
	for _, box := range r.all() {
		session := box.at.Session
		stretch, err := box.stretch()
		if err != nil {
			return wrong(err)
		}
		stretches = append(stretches, stretch)
		boxes[session], widest.Through[session] = box, box.widest()
		for _, gap := range box.numbers.Gaps {
			facts.MailboxGaps[session] = append(facts.MailboxGaps[session], mailrules.PageRecordGap{Gap: gap, AnswerBytes: gapOf(&gap).PageSize()})
		}
	}
	var err error
	if facts.EnvelopeBytes, err = native.SessionMailPageSize(m.request.RequestID, widest); err != nil {
		return wrong(err)
	}
	decision, err := mailrules.BuildPage(facts, stretches)
	if err != nil {
		return wrong(err)
	}
	again, err := addAgain(decision, r.again)
	if err != nil {
		return wrong(err)
	}

	page.More, page.RetryAfterMs, page.GivenAgain = decision.More, uint64(decision.RetryAfterMS), again
	page.Through = make(map[string]native.SessionPlace, len(decision.Through))
	for _, place := range decision.Through {
		page.Through[place.Session] = native.SessionPlace(place.Position)
	}
	for i := range decision.Gaps {
		page.Gaps = append(page.Gaps, *gapOf(&decision.Gaps[i]))
	}
	repeated := len(again)
	for _, copied := range decision.Copies {
		box := boxes[copied.Session]
		page.Copies = append(page.Copies, box.copies[copied.Position.Seq])
		if copied.Position.Seq <= box.place().Seq {
			repeated++
		}
	}
	if repeated != 0 {
		m.settings.Copies(Repeated, repeated)
	}
	return page, nil
}
