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
	single    map[uint64]single
	taken     int64

	stop     mailrules.StretchStop
	held     holdup
	steps    []mailrules.PageStep
	copies   map[uint64]native.SessionMailCopy
	verdict  lossVerdict
	losses   []mailrules.MailboxLoss
	withheld *mailrules.Position
	replay   *mailrules.ReplayStretch
	ended    []mailrules.LateCopy
	expired  int
}

const (
	forRight chains.Why = "right"
	forYoung chains.Why = "young"
)

type holdup struct {
	why chains.Why
	at  uint64
}

type single struct {
	entry copies.Entry
	found chains.Found
	cut   bool
}

type readOne func(ctx context.Context, session string, seq uint64) single

func (one readOne) readEach(ctx context.Context, session string, numbers []uint64) []single {
	found, _ := gather(ctx, numbers, func(ctx context.Context, number uint64) (single, error) { return one(ctx, session, number), nil })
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

func (b *mailbox) place() mailrules.Position {
	if !b.own && b.numbers.OthersPlace.Seq > b.numbers.Place.Seq {
		return b.numbers.OthersPlace
	}
	return b.numbers.Place
}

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
	read := make(map[uint64]*standing, len(b.single))
	for seq, got := range b.single {
		read[seq] = standingOf(got.entry, got.found)
	}
	return lossFacts{
		Session: b.at.Session, MailboxID: b.at.Mailboxes.Name, Now: now, After: b.from.Seq, Index: b.index, Row: b.at.Row,
		Store: store, MustAsk: b.numbers.MustAsk, Run: b.run, Read: read,
	}
}

func (b *mailbox) wants(now int64) []uint64 {
	numbers := toRead(b.facts(now, bus.StreamInfo{}))
	if !b.fromKnown {
		numbers = append(numbers, b.from.Seq)
	}
	if at := b.unseenByOthers(); at != 0 && !b.noted(at) {
		numbers = append(numbers, at)
	}
	slices.Sort(numbers)
	return slices.DeleteFunc(slices.Compact(numbers), func(number uint64) bool {
		_, asked := b.single[number]
		return asked
	})
}

func (b *mailbox) reads(ctx context.Context, one readOne, now int64) {
	b.single = map[uint64]single{}
	for numbers := b.wants(now); len(numbers) != 0; numbers = b.wants(now) {
		for i, got := range one.readEach(ctx, b.at.Session, numbers) {
			b.single[numbers[i]] = got
		}
	}
}

func (b *mailbox) noted(number uint64) bool {
	return slices.ContainsFunc(b.numbers.NotedLost, func(lost mailrules.NumberRange) bool { return lost.From <= number && number <= lost.To })
}

func (b *mailbox) unseenByOthers() uint64 {
	if at := b.numbers.OthersPassedUnseen; !b.own && at != nil && at.Seq <= b.from.Seq {
		return at.Seq
	}
	return 0
}

func (b *mailbox) seesOthers(v copies.Viewer) string {
	number := b.unseenByOthers()
	if number == 0 {
		return "deny"
	}
	if b.noted(number) {
		return "allow"
	}
	switch got := b.single[number]; {
	case got.found == chains.NoAnswer:
		return ""
	case got.found == chains.Foreign || got.entry.Gap != nil:
		return "deny"
	case got.found != chains.Here:
		return "allow"
	default:
		return accessOf(copies.Judge(v, got.entry))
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
	if got := b.single[b.from.Seq]; !b.fromKnown && got.found == chains.Here {
		b.from = b.behind(got.entry, b.from)
	}
	unseen, known := mailrules.UnseenLosses(mailrules.UnseenFacts{Record: b.numbers, Own: b.own, SeesOthers: b.seesOthers(v)})
	if !known {
		b.stop, b.held = mailrules.StretchUnjudged, holdup{forRight, b.unseenByOthers()}
		if b.single[b.held.at].found == chains.NoAnswer {
			b.held = b.unanswered(b.held.at)
		}
		return
	}
	for _, number := range unseen {
		if number <= b.from.Seq {
			since, open := mailrules.LostGapStart(now, nil)
			b.loses(mailrules.Gap{LastLost: number, Since: since, OpenStart: open}, nil)
		}
	}
	facts := b.facts(now, store)
	b.verdict = lossesOf(facts)
	b.losses = append(b.losses, b.verdict.Losses...)
	if b.run.Gone != 0 && b.run.Gone < b.run.First && b.verdict.EndsBefore == 0 {
		for _, number := range (&lossJudge{lossFacts: facts}).lostNumbers() {
			if number > b.place().Seq && !b.noted(number) {
				b.expired++
			}
		}
	}
	b.stop, b.held = stopOf(b.run.Stop), holdup{b.run.Why, b.run.At}
	gone, ends := b.run.Gone, b.verdict.EndsBefore
	if ends != 0 {
		gone, b.stop, b.held = 0, mailrules.StretchFetching, b.endsBefore(ends)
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
		if !b.judges(v, entry, &step) {
			b.stop, b.held = mailrules.StretchUnjudged, holdup{forRight, entry.Seq}
			return
		}
		b.steps = append(b.steps, step)
		last = step.Position
	}
	if gone != 0 {
		b.passes(last, gone)
	}
}

func (b *mailbox) unanswered(number uint64) holdup {
	if b.single[number].cut {
		return holdup{chains.ForTime, number}
	}
	return holdup{chains.ForCopy, number}
}

func (b *mailbox) endsBefore(number uint64) holdup {
	if slices.Contains(b.verdict.Found, CopyTooYoung) {
		return holdup{forYoung, number}
	}
	return b.unanswered(b.verdict.MustAsk[len(b.verdict.MustAsk)-1])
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

func (b *mailbox) judges(v copies.Viewer, entry copies.Entry, step *mailrules.PageStep) bool {
	if entry.Gap != nil {
		since, open := mailrules.FanoutGapStart(entry.Gap.Reason, int64(entry.Gap.Since))
		b.loses(mailrules.Gap{LastLost: entry.Seq, Since: since, OpenStart: open, Reason: entry.Gap.Reason}, &mailrules.Position{Seq: entry.Seq, LogID: entry.Header.LogID, LogSeq: entry.Gap.LastLostLogSeq})
		step.Disposition = "noted_fanout_gap"
		return true
	}
	if slices.ContainsFunc(b.numbers.Refused, func(refused mailrules.RefusalReservation) bool { return refused.Told && refused.Seq == entry.Seq }) {
		step.Disposition = "hidden"
		return true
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
	case "hidden":
		at := step.Position
		b.withheld = &at
	}
	return judged.Disposition != ""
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
	b.losses = append(b.losses, mailrules.MailboxLoss{Gap: gap, Previous: gap.LastLost - 1, LostThrough: gap.LastLost, Fanout: fanout})
}

func (b *mailbox) handledElsewhere(entry copies.Entry) string {
	var unseen, uncertain uint64
	if at := b.numbers.OthersPassedUnseen; at != nil {
		unseen = at.Seq
	}
	if maybe := b.numbers.MaybeUpTo; maybe.MailboxID == b.at.Mailboxes.Name {
		uncertain = maybe.Seq
	}
	others := b.numbers.OthersPlace.Seq
	word := mailrules.HandledElsewhere(entry.Seq, others, unseen, uncertain, b.own, others != 0, isInput(entry))
	return cmp.Or(word, native.SessionHandledElsewhereNo)
}

func isInput(entry copies.Entry) bool {
	return entry.Body != nil && native.ParseAgentInputSubject(entry.Body.OriginSubject).Class == native.AgentInputInFamily
}

func addressee(entry copies.Entry) string {
	if entry.Body == nil {
		return ""
	}
	subject := entry.Body.OriginSubject
	if session, ok := contracts.TaskSubagentTopicOwner(subject); ok {
		return session
	}
	if to := native.ParseAgentInputSubject(subject); to.Class == native.AgentInputInFamily {
		return to.Input.Session
	}
	return contracts.SubjectSession(subject)
}

func (b *mailbox) written(m *mailCall, now int64, first uint64) (next mailrules.MailboxNumbers, changed, full bool) {
	next = b.numbers
	if told := m.toTell(next.Gaps); len(told) != len(next.Gaps) {
		next.Gaps, changed = told, true
	}
	reader := next
	reader.Place = b.place()
	noted := mailrules.NoteMailboxLoss(reader, b.from, mailrules.MailboxLossFacts{
		Losses: b.losses, ID: newID(), JoinedID: newID(), First: first, Noted: m.noted[b.at.Session],
	})
	if noted.GapsFull {
		return next, false, true
	}
	if noted.Write {
		next.Gaps, next.NotedLost, changed = noted.Record.Gaps, noted.Record.NotedLost, true
	}
	asked := slices.DeleteFunc(slices.Clone(next.MustAsk), func(q mailrules.CopyQuestion) bool { return slices.Contains(b.verdict.Settled, q.Seq) })
	for _, number := range b.verdict.MustAsk {
		if !slices.ContainsFunc(asked, func(q mailrules.CopyQuestion) bool { return q.Seq == number }) {
			asked = append(asked, mailrules.CopyQuestion{Seq: number, Since: now})
		}
	}
	if !slices.Equal(asked, next.MustAsk) {
		next.MustAsk, changed = asked, true
	}
	if b.withheld != nil {
		var write bool
		next, write = mailrules.NoteWithheld(next, *b.withheld)
		changed = changed || write
	}
	if b.replay != next.GivenAgain {
		next.GivenAgain, changed = b.replay, true
	}
	if len(b.ended) != 0 {
		next.Late, changed = slices.DeleteFunc(slices.Clone(next.Late), func(late mailrules.LateCopy) bool { return slices.Contains(b.ended, late) }), true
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
