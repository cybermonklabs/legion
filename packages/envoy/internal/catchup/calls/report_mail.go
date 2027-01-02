package calls

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

const listedMax = 256

type stuck struct {
	holdup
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
	if !reads {
		r.atHost = r.hostHolds()
		return
	}
	r.readPages(ctx)
	held := r.hostHolds()
	if held != nil {
		r.atHost = each(entries, held, func(ctx context.Context, at ReportCopy) ReportCopy {
			switch got := r.settings.Walker.One(ctx, page, at.Session, at.Seq); {
			case got.Found == chains.Here && got.Entry.Gap == nil:
				return reportCopy(got.Entry, own.Log.Name)
			case got.Found == chains.NoAnswer:
				r.mu.Lock()
				defer r.mu.Unlock()
				r.unread[unreadBy(got.Why)] = true
			}
			return at
		})
	}
	each(entries, r.boxes, func(ctx context.Context, box *reportBox) *reportBox {
		if index := chains.Index(box.Row, box.Mailboxes); box.waitsForOld() && len(index.Numbers) != 0 {
			box.newestGone = r.settings.Walker.One(ctx, page, box.Session, index.Newest).Found == chains.Foreign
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
		box.newestGone = err == nil && (box.newestGone || above || box.heldAt().why == chains.ForNewest)
		r.judgesOldest(box)
		if why := box.replayHeld.why; why != "" && !box.newestGone {
			r.unread[unreadBy(why)] = true
		}
	}
	if slices.ContainsFunc(r.boxes, (*reportBox).waitsForOld) {
		r.oldSilent, r.oldSilentKnown = r.settings.OldSilent(ctx)
	}
}

func (b *reportBox) heldAt() stuck { return cmp.Or(b.stuck, b.replayHeld) }

func (b *reportBox) waitsForOld() bool { return b.heldAt().why == chains.ForOld && !b.newestGone }

func unreadBy(why chains.Why) string {
	switch why {
	case chains.ForOld:
		return unreadOldCopy
	case forRight:
		return unreadPrivate
	}
	return unreadMailboxes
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
		numbers := slices.DeleteFunc(slices.Clone(box.given), func(seq uint64) bool { return seq > highest })
		facts := box.forHosts().facts
		for seq, waits := mailrules.FirstWaiting(facts, 0); waits && seq <= highest; seq, waits = mailrules.FirstWaiting(facts, seq) {
			numbers = append(numbers, seq)
		}
		slices.Sort(numbers)
		for _, seq := range slices.Compact(numbers) {
			held = append(held, ReportCopy{Session: box.Session, Seq: seq})
		}
	}
	slices.SortFunc(held, func(a, b ReportCopy) int { return cmp.Compare(a.Seq, b.Seq) })
	named := held[:min(len(held), listedMax)]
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
			own.err = errors.Join(own.err, err)
			if errors.Is(err, errNamesUnread) {
				r.unread[unreadRecord] = true
			} else {
				r.unread[unreadMailboxes] = true
			}
			return
		}
		clear(r.mail.noted)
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
	for _, box := range read.all() {
		if box.moveWaits != "" {
			r.unread[box.moveWaits] = true
		}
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
		copied, given := got.copies[step.Position.Seq]
		if !given {
			continue
		}
		box.given = append(box.given, copied.Seq)
		if box.oldest == nil {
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
	given := slices.ContainsFunc(read.again, func(each *givenCopy) bool { return each.box == got && each.late == nil && each.out != nil })
	switch {
	case got.replayHeld.why != "":
		box.replayHeld = stuck{got.replayHeld, r.now}
	case given || got.replay == nil || got.replay.Next > box.replayHeld.at:
		box.replayHeld = stuck{}
	}
	switch {
	case got.held.why != "":
		box.stuck = r.stuckAt(got)
	case got.stop == mailrules.StretchCut:
		return nil
	case got.stop == mailrules.StretchComplete:
		box.drained, box.oldestRead = true, true
	default:
		r.unread[unreadMailboxes] = true
	}
	box.open = false
	return nil
}

func (r *reporting) judgesOldest(box *reportBox) {
	switch why := box.stuck.why; {
	case box.newestGone || why == forYoung:
		box.oldestRead = true
	case why == forRight:
		r.unread[unreadPrivate] = true
	case why == chains.ForCopy || why == chains.ForTime:
		r.unread[unreadMailboxes] = true
	case why == chains.ForOld:
		r.unread[unreadOldCopy] = true
		facts := box.waits.facts
		if above := max(facts.Place, valueOf(box.after)); box.oldest == nil && mailrules.MissingAfter(facts.Index, above).Complete {
			first, _ := mailrules.FirstWaiting(facts, above)
			box.oldest = &ReportCopy{Seq: cmp.Or(first, box.stuck.at)}
		}
	}
}

func (r *reporting) stuckAt(got *mailbox) stuck {
	out := stuck{holdup: got.held, since: r.now}
	for _, question := range got.numbers.MustAsk {
		if question.Seq == out.at && slices.Contains(got.verdict.MustAsk, out.at) {
			out.since = question.Since
		}
	}
	return out
}

func (r *reporting) factsOf(box *reportBox) mailrules.ReportFacts {
	held := box.heldAt()
	facts := mailrules.ReportFacts{
		Now: r.now, LogID: r.at.Log.Name,
		SessionBehindKnown: box.placed, NewestNotThere: box.newestGone, NewestSeq: box.Row.Copy,
		NextSeq: held.at, RightUnread: held.why == forRight, CopyTooYoung: held.why == forYoung,
		CopyUnread: held.why == chains.ForCopy, CopyUnreadSince: held.since,
		OldMail: box.waitsForOld(), ReaderKnown: r.oldSilentKnown, ReaderRunning: true, ConsumerPresent: !r.oldSilent,
		PlaceWrong: box.wrong, WrongPlaceSession: box.Session, GapNotWritten: box.noRoom,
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
		facts.FanoutLagMS = at.lag
	}
	if mark := box.Behind; mark != nil {
		facts.SessionBehind, facts.SessionLogID, facts.SessionFrom = true, mark.LogID, mark.LogSeq
		facts.SessionSince = box.BehindAt.UnixMilli()
		facts.SessionLagMS = box.lag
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

	facts.NoConnectionEnd, facts.BuildRefused, facts.StoreSettings = r.stopped == NoConnectionEnd, r.stopped == BuildRefused, r.stopped == lists.StoreSettings
	if box := r.waitsFor; box != nil {
		facts.OwnMailWaits, facts.OwnMailWaitsFor, facts.OwnMailWaitsSince = true, box.Session, box.taken
	}
	r.addsWaiting(facts)
}

func (r *reporting) addsMove(facts *mailrules.ReportFacts, last listentry.List) {
	ended := endedByMove(r.move, last)
	facts.MoveKnown = ended || r.move.state != moveUnread && r.move.state != moveUnknown
	facts.OnOldPath = ended || r.move.leadsAway()
	if r.move.leadsAway() {
		facts.Move = r.move.change
	}
	if ended {
		facts.Move = max(facts.Move, valueOf(last.LeftBy))
	}
	if facts.Moving = r.move.state == moveOpen; facts.Moving {
		facts.MoveSince, facts.MovingChange = r.move.opened, r.move.change
	}
	facts.MoveUnknown = mailrules.MoveAccess(accessFacts(r.move, last.CameBy, last)).Alarm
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
		waiting = append(waiting, box.forHosts())
	}
	lacksOne := func(has map[string]uint64) bool {
		return slices.ContainsFunc(waiting, func(box waitingBox) bool {
			_, lacks := mailrules.FirstWaiting(box.facts, has[box.session])
			return lacks
		})
	}
	facts.EveryProgramHasAll = facts.MailProgramRunning && facts.ProgramsKnown && lacksOne(nil)
	for _, program := range r.heard.Programs {
		if has := r.has(program); program.ReadsMail && lacksOne(has) && takesMore(waiting, has) {
			facts.EveryProgramHasAll = false
		}
	}
}

func (b *reportBox) forHosts() waitingBox {
	out := b.waits
	out.facts.Refused = slices.Clone(out.facts.Refused)
	for seq, waits := mailrules.FirstWaiting(b.waits.facts, 0); waits && seq <= valueOf(b.after); seq, waits = mailrules.FirstWaiting(b.waits.facts, seq) {
		if !slices.Contains(b.given, seq) {
			out.facts.Refused = append(out.facts.Refused, seq)
		}
	}
	return out
}
