package calls

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

const (
	atHostMax = 256
	pagesFor  = 6 * time.Second
)

type stuckOn string

const (
	onRight  stuckOn = "right"
	onCopy   stuckOn = "copy"
	onYoung  stuckOn = "young"
	onOld    stuckOn = "old"
	onNewest stuckOn = "newest"
	onTime   stuckOn = "time"
)

type stuck struct {
	on    stuckOn
	seq   uint64
	since int64
}

func (r *reporting) readMail(ctx context.Context) {
	reads := r.readsCopies()
	if !reads {
		r.unread[unreadMailboxes] = true
	}
	own := r.boxes[0]
	if !own.readable() {
		return
	}
	r.mail.began = r.settings.Clock.Now()
	entries, cancel := r.settings.Clock.WithDeadline(ctx, r.mail.began.Add(readsFor))
	defer cancel()
	page := r.store.OpenMailboxPage(own.Mailboxes)
	for _, box := range r.boxes {
		if box.readable() {
			r.lacks(unreadMailboxes, r.checkPlace(entries, page, box, reads))
		}
	}
	held := r.hostHolds()
	if !reads {
		r.atHost = held
		return
	}
	r.readPages(ctx)
	if held != nil {
		r.atHost = each(entries, held, func(ctx context.Context, at ReportCopy) ReportCopy {
			if entry, found := r.settings.Walker.One(ctx, page, at.Session, at.Seq); found == chains.Here && entry.Gap == nil {
				return reportCopy(entry, own.Log.Name)
			}
			return at
		})
	}
	each(entries, r.boxes, func(ctx context.Context, box *reportBox) *reportBox {
		if box.stuck.on == onOld {
			_, found := r.settings.Walker.One(ctx, page, box.Session, newestIn(box.State))
			box.newestGone = found == chains.Foreign
		}
		return box
	})
	closed, err := page.Close(entries)
	if err != nil {
		r.unread[unreadMailboxes], r.atHost = true, held
	}
	for _, box := range r.boxes {
		above := box.Row.MailboxID == own.Mailboxes.Name && box.Row.Copy > closed.Info.State.LastSeq
		box.wrong = box.wrong && err == nil
		box.newestGone = err == nil && (box.newestGone || above || box.stuck.on == onNewest)
		r.judgesOldest(box)
	}
}

func reportCopy(entry copies.Entry, logID string) ReportCopy {
	out := ReportCopy{Session: entry.Session, Seq: entry.Seq, LogSeq: entry.Header.LogSeq, MessageID: entry.Header.MessageID}
	if entry.Header.LogID != logID {
		out.LogID = entry.Header.LogID
	}
	switch {
	case entry.Body != nil:
		out.FirstAt = int64(entry.Body.FirstAt)
	case entry.Removed != nil:
		out.FirstAt = int64(entry.Removed.FirstAt)
	}
	return out
}

func (r *reporting) checkPlace(ctx context.Context, page *stores.MailboxPage, box *reportBox, reads bool) error {
	waits, err := withWaiting(nil, box.State, box.own)
	if err != nil {
		return err
	}
	box.waits = waits[0]
	if !reads {
		_, box.waits.facts.PlaceWrong, err = placeAboveAll(box.State, !box.own)
		return err
	}
	box.wrong, err = r.placeIsWrong(ctx, page, box.State, !box.own)
	box.waits.facts.PlaceWrong = box.wrong || err != nil
	return err
}

func (r *reporting) hostHolds() []ReportCopy {
	if r.unread[unreadPresence] || !r.eachIsReadable() {
		return nil
	}
	held := []ReportCopy{}
	for _, box := range r.boxes {
		var highest uint64
		for _, program := range r.heard.Programs {
			highest = max(highest, r.has(program)[box.Session])
		}
		for seq, waits := mailrules.FirstWaiting(box.waits.facts, 0); waits && seq <= highest; seq, waits = mailrules.FirstWaiting(box.waits.facts, seq) {
			held = append(held, ReportCopy{Session: box.Session, Seq: seq})
		}
	}
	slices.SortFunc(held, func(a, b ReportCopy) int { return cmp.Compare(a.Seq, b.Seq) })
	named := held[:min(len(held), atHostMax)]
	r.atHostLeftOut = new(uint64(len(held) - len(named)))
	return named
}

func (r *reporting) has(program Program) map[string]uint64 {
	if program.MailboxID != r.at.Mailboxes.Name {
		return nil
	}
	return program.AtHost
}

func (r *reporting) eachIsReadable() bool {
	return !slices.ContainsFunc(r.boxes, func(box *reportBox) bool { return !box.readable() })
}

func (r *reporting) readPages(ctx context.Context) {
	own := r.boxes[0]
	if own.Newest == nil {
		own.oldestRead = r.at.ListUnread == nil
		return
	}
	scope, err := scopeOf(own.State)
	if err != nil {
		r.unread[unreadList] = true
		return
	}
	r.mail.caller.Scope = scope
	for _, box := range r.boxes {
		if box.open = box.readable(); !box.open {
			continue
		}
		for _, gap := range box.view.numbers.Gaps {
			if !slices.ContainsFunc(box.noted, func(noted mailrules.Gap) bool { return noted.ID == gap.ID }) {
				r.mail.noted[box.Session] = gap.ID
			}
		}
	}
	for slices.ContainsFunc(r.boxes, func(box *reportBox) bool { return box.open }) {
		if err := r.readPage(ctx); err != nil {
			r.unread[unreadMailboxes] = true
			return
		}
		clear(r.mail.noted)
		r.paged = true
	}
	for _, box := range r.boxes[1:] {
		wait := mailrules.InheritedWait{TakenAt: box.taken, Drained: box.drained, Passed: box.replaced.Passed}
		if box.view != nil && !mailrules.OwnMailReady(r.now, []mailrules.InheritedWait{wait}) {
			r.waitsFor = box
			return
		}
	}
}

func (r *reporting) readPage(ctx context.Context) error {
	own := r.boxes[0]
	r.mail.request.After = map[string]uint64{}
	begins := func(box *reportBox) (*mailbox, error) {
		if box.after != nil {
			r.mail.request.After[box.Session] = *box.after
		}
		return newMailbox(box.State, box.own)
	}
	var open []*reportBox
	var boxes []*mailbox
	for _, box := range r.boxes[1:] {
		if !box.open {
			continue
		}
		one, err := begins(box)
		if err != nil {
			return err
		}
		one.replaced = box.replaced
		open, boxes = append(open, box), append(boxes, one)
	}
	ownBox, err := newMailbox(lists.State{Session: own.Session, Log: own.Log, Mailboxes: own.Mailboxes}, true)
	if own.open {
		ownBox, err = begins(own)
	}
	if err != nil {
		return err
	}
	read, err := r.mail.read(ctx, own.State, boxes, ownBox)
	if err != nil {
		return err
	}
	for i, box := range open {
		if err := r.takesPage(box, boxes[i], read); err != nil {
			return err
		}
	}
	if own.open && !read.ownBlocked {
		return r.takesPage(own, ownBox, read)
	}
	return nil
}

func (r *reporting) takesPage(box *reportBox, got *mailbox, read *reading) error {
	box.taken = got.taken
	for _, step := range got.steps {
		box.shown = box.shown || step.Disposition != "hidden"
		if copied, given := got.copies[step.Position.Seq]; given && box.oldest == nil {
			box.oldest = &ReportCopy{Seq: copied.Seq, LogSeq: copied.LogSeq, FirstAt: int64(copied.FirstAt)}
			if copied.LogID != box.Log.Name {
				box.oldest.LogID = copied.LogID
			}
		}
	}
	through := got.from.Seq
	if n := len(got.steps); n != 0 {
		through = got.steps[n-1].Position.Seq
	}
	box.after = &through
	next, _, full := got.written(r.mail, read.now, read.first)
	if full {
		box.open, box.noRoom, box.oldestRead = false, true, true
		return nil
	}
	record := box.Record
	if err := forms.PutNumbers(&record, next); err != nil {
		return err
	}
	box.Record = record
	var err error
	if box.view, err = newMailbox(box.State, box.own); err != nil {
		return err
	}
	switch got.stop {
	case mailrules.StretchCut:
		return nil
	case mailrules.StretchComplete:
		box.drained, box.oldestRead = true, true
	default:
		box.stuck = r.stuckAt(box, got, read, through)
	}
	box.open = false
	return nil
}

func (r *reporting) judgesOldest(box *reportBox) {
	switch on := box.stuck.on; {
	case box.newestGone || on == onYoung:
		box.oldestRead = true
	case on == onRight:
		r.unread[unreadPrivate] = true
	case on == onCopy || on == onTime:
		r.unread[unreadMailboxes] = true
	case on == onOld:
		r.unread[unreadOldCopy] = true
		if box.oldest == nil {
			box.oldest = &ReportCopy{Seq: box.stuck.seq}
		}
	}
}

func (r *reporting) stuckAt(box *reportBox, got *mailbox, read *reading, through uint64) stuck {
	seq, _ := mailrules.FirstWaiting(box.waits.facts, through)
	out := stuck{on: onCopy, seq: cmp.Or(seq, got.index.Newest), since: r.now}
	asked := func(number uint64) {
		for _, question := range got.numbers.MustAsk {
			if question.Seq == number {
				out.since = question.Since
			}
		}
	}
	switch ends := got.verdict.EndsBefore; {
	case got.stop == mailrules.StretchUnjudged && got.seesOthers(read.viewer) == "":
		if out.seq = got.unseenByOthers(); got.single[out.seq].found != chains.NoAnswer {
			out.on = onRight
		}
	case got.stop == mailrules.StretchUnjudged:
		out.on = onRight
	case ends != 0:
		out.seq = ends
		if slices.Contains(got.verdict.Found, CopyTooYoung) {
			out.on = onYoung
			break
		}
		for _, number := range got.verdict.MustAsk {
			asked(number)
		}
	case got.run.Why == chains.ForOld:
		out.on = onOld
	case got.run.Why == chains.ForNewest:
		out.on = onNewest
	case r.paged && r.settings.Clock.Now().Sub(r.mail.began) >= pagesFor:
		out.on = onTime
	}
	return out
}

func (r *reporting) factsOf(box *reportBox) mailrules.ReportFacts {
	facts := mailrules.ReportFacts{
		Now: r.now, LogID: r.at.Log.Name,
		SessionBehindKnown: box.placed, NewestKnown: true, NewestNotThere: box.newestGone, NewestSeq: box.Row.Copy,
		NextKnown: true, NextSeq: box.stuck.seq, RightUnread: box.stuck.on == onRight, CopyTooYoung: box.stuck.on == onYoung,
		CopyUnread: box.stuck.on == onCopy, CopyUnreadSince: box.stuck.since, OldMail: box.stuck.on == onOld && !box.newestGone,
		PlaceKnown: true, PlaceWrong: box.wrong, WrongPlaceSession: box.Session, GapNotWritten: box.noRoom,
		NewerRecord: errors.Is(box.err, stores.ErrRecordVersion), NewerRecordSession: box.Session,
	}
	if at := box.slice; at != nil {
		facts.FanoutKnown, facts.FanoutPassed, facts.LogLast = true, at.passed, r.at.Log.Info.State.LastSeq
		if !at.at.IsZero() {
			facts.FanoutWrittenAt = at.at.UnixMilli()
		}
		if stopped := at.place.Stopped; stopped != nil {
			facts.FanoutStopped, facts.FanoutWhy = true, stopped.Cause
			facts.FanoutWrittenAt = stopped.Since / int64(time.Millisecond)
		}
		if at.lag != nil {
			facts.FanoutLagMS = *at.lag
		}
	}
	if mark := box.Behind; mark != nil {
		facts.SessionBehind, facts.SessionLogID, facts.SessionFrom = true, mark.LogID, mark.LogSeq
		facts.SessionSince = box.BehindAt.UnixMilli()
		if box.lag != nil {
			facts.SessionLagMS = *box.lag
		}
	}
	if box == r.boxes[0] {
		r.addsOwn(&facts)
	}
	return facts
}

func (r *reporting) addsOwn(facts *mailrules.ReportFacts) {
	own := r.boxes[0]
	known := !r.unread[unreadPresence]
	facts.PresenceKnown, facts.ProgramsKnown, facts.Stopped = known, known, r.heard.Stopped
	if !r.heard.Last.IsZero() {
		facts.LastHeartbeat = r.heard.Last.UnixMilli()
	}
	facts.ProgramRunning = len(r.heard.Programs) != 0
	facts.MailProgramRunning = slices.ContainsFunc(r.heard.Programs, func(program Program) bool { return program.ReadsMail })

	facts.ListKnown = r.at.ListUnread == nil
	if last := own.Newest; last != nil {
		facts.ListKind, facts.ListBeforeMove = last.Kind, last.BeforeMove
		facts.NoRow = last.Kind == kindList && own.placed && !own.RowStands
	}
	if handover := own.NewestList.Handover; handover != nil {
		facts.HandoverTo, facts.HandoverSince = r.by, handover.Since
	}
	if writing := own.Copy.Writing; writing != nil {
		why := lists.Why(writing.Why)
		facts.ListWriting, facts.Renewal, facts.ListLost, facts.ListWritingSince = true, why == lists.Renewal, why == lists.Lost, writing.Since
	}
	if behind := r.at.LogBehind; behind != 0 {
		facts.ListWriting, facts.Renewal, facts.ListLost, facts.LogBehind = true, false, true, behind
		facts.ListWritingSince = cmp.Or(facts.ListWritingSince, r.now)
	}
	facts.ListUnchecked = r.at.Unchecked
	if mark := own.Mark; mark != nil {
		facts.WholeListWanted, facts.WholeListWantedSince = true, mark.Since
	}
	r.addsMove(facts, own.NewestList)

	facts.ConnectionKnown, facts.NoConnectionEnd = true, r.stopped == NoConnectionEnd
	facts.BuildKnown, facts.BuildRefused = true, r.stopped == BuildRefused
	facts.SettingsKnown, facts.StoreSettings = true, r.stopped == lists.StoreSettings
	if box := r.waitsFor; box != nil {
		facts.OwnMailWaits, facts.OwnMailWaitsFor, facts.OwnMailWaitsSince = true, box.Session, box.taken
	}
	r.addsWaiting(facts)
}

func (r *reporting) addsMove(facts *mailrules.ReportFacts, last listentry.List) {
	ended := endedByMove(r.move, last)
	facts.MoveKnown = ended || r.move.state != moveUnread
	facts.Move, facts.MoveSince = r.move.change, r.move.since
	if facts.OnOldPath = ended || r.move.leadsAway(); ended {
		facts.Move = max(facts.Move, valueOf(last.LeftBy))
	}
	facts.Moving = r.move.state == moveOpen
	facts.MoveUnknown = moveAccess(r.move, last.CameBy, last).Alarm
}

func endedByMove(move moveRecord, last listentry.List) bool {
	return last.Ended == "move" && !(move.state == moveClosed && move.onNewPath && move.change > valueOf(last.LeftBy))
}

func (r *reporting) addsWaiting(facts *mailrules.ReportFacts) {
	facts.WaitingKnown = r.eachIsReadable()
	if !facts.WaitingKnown {
		return
	}
	facts.AllWaitingHidden = true
	var waiting []waitingBox
	for _, box := range r.boxes {
		count := mailrules.ReportWaiting(box.waits.facts)
		facts.WaitingKnown = facts.WaitingKnown && count.Known
		facts.Waiting += count.Count
		facts.AllWaitingHidden = facts.AllWaitingHidden && box.drained && !box.shown
		waiting = append(waiting, box.waits)
	}
	facts.EveryProgramHasAll = facts.MailProgramRunning && facts.ProgramsKnown
	for _, program := range r.heard.Programs {
		has := r.has(program)
		lacksOne := slices.ContainsFunc(waiting, func(box waitingBox) bool {
			_, lacks := mailrules.FirstWaiting(box.facts, has[box.session])
			return lacks
		})
		if program.ReadsMail && lacksOne && takesMore(waiting, has) {
			facts.EveryProgramHasAll = false
		}
	}
}
