package calls

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type stayingMail struct {
	left native.MoveEndLeft
	lost *native.MoveEndLost
	of   map[string]bool
}

func (m *moveEndCall) stays(ctx context.Context, at lists.State, handedOver bool) *stayingMail {
	found := &stayingMail{left: native.MoveEndLeft{Sessions: []string{}, Senders: []string{}}, of: map[string]bool{}}
	found.losesAsNoted(at)
	if at.Newest != nil && !m.finds(ctx, at, handedOver, found) {
		found.left = native.MoveEndLeft{}
		return found
	}
	found.left.Known = true
	return found
}

func (m *moveEndCall) finds(ctx context.Context, at lists.State, handedOver bool, found *stayingMail) (known bool) {
	now, err := m.settings.Keeper.Finished(ctx, m.store, m.session, &at)
	if err != nil || now.Newest == nil || now.Newest.WriteID != at.Newest.WriteID {
		return false
	}
	known = m.request.CountOnly || now.Place.LogID == now.Log.Name && now.Place.LogSeq >= at.Newest.Number
	if now.Behind != nil && now.Behind.Change == valueOf(at.NewestList.CameBy) {
		known = false
	}
	own := asEnd(now.State)
	names, err := m.settings.Keeper.Names(ctx, m.store, m.session)
	if err != nil {
		return false
	}
	boxes, here, err := m.boxesBehind(ctx, own, names)
	if err != nil {
		return false
	}
	known = known && !slices.ContainsFunc(boxes, func(each *mailbox) bool { return !each.replaced.Passed })
	found.losesAsNoted(own)
	for _, each := range boxes {
		found.losesAsNoted(each.at)
	}
	box, err := newMailbox(own, !handedOver)
	if err != nil {
		return false
	}
	scope, err := scopeOf(own)
	if err != nil {
		return false
	}
	viewer := copies.Viewer{Reader: readerOf(own, scope, names, here), MayFollow: m.settings.MayFollow}
	noted, page := found.lost, m.store.OpenMailboxPage(own.Mailboxes)
	for _, each := range append(boxes, box) {
		known = m.goesThrough(ctx, page, viewer, each, found) && known
	}
	if _, err := page.Close(ctx); err != nil {
		found.lost = noted
		return false
	}
	found.names(names, own.Record.Unfinished)
	return known
}

func (m *moveEndCall) boxesBehind(ctx context.Context, own lists.State, names lists.Names) (boxes []*mailbox, here []string, err error) {
	read, err := m.settleReplaced(ctx, m.store, own, own.Record.Unfinished)
	if err != nil {
		return nil, nil, err
	}
	for _, each := range read {
		finished, _, err := each.finished(m.settings.Clock.Now().UnixMilli())
		if err != nil {
			return nil, nil, err
		}
		if finished {
			continue
		}
		if each.At.State, err = m.settings.Keeper.Cut(ctx, m.store, each.At.State, nil); err != nil {
			return nil, nil, err
		}
		box, err := newMailbox(each.At.State, false)
		if err != nil {
			return nil, nil, err
		}
		box.replaced = each
		boxes = append(boxes, box)
	}
	return boxes, leadingHere(read), nil
}

func (m *moveEndCall) goesThrough(ctx context.Context, page *stores.MailboxPage, viewer copies.Viewer, box *mailbox, found *stayingMail) (known bool) {
	session := box.at.Session
	viewer.Move = valueOf(box.at.NewestList.CameBy)
	known = true
	came := map[uint64]bool{}
	takes := func(entries ...copies.Entry) {
		viewer.Private = m.settings.Private.List(ctx, m.conns)
		for _, entry := range entries {
			known = (came[entry.Seq] || m.takes(viewer, box, entry, found)) && known
		}
	}
	for _, late := range mailrules.StillLate(box.numbers.Late, nil, m.settings.Clock.Now().UnixMilli()) {
		switch read := m.settings.Walker.Late(ctx, page, session, late.Position.Seq); read.Found {
		case chains.Here:
			takes(read.Entry)
			came[late.Position.Seq] = true
		case chains.Nowhere, chains.Unread, chains.Foreign:
		default:
			known = false
		}
	}
	for after := box.place().Seq; ; {
		run := m.settings.Walker.Walk(ctx, page, chains.Start{
			Session: session, Began: m.began, After: after, Row: box.at.Row, Copies: native.SessionMailPageMaxCopies, Bytes: mailrules.AnswerMaxBytes,
		})
		takes(run.Entries...)
		reached := run.Gone
		for _, entry := range run.Entries {
			reached = max(reached, entry.Seq)
		}
		if run.Stop == chains.Complete {
			return known
		}
		if run.Stop == chains.Waits || reached <= after {
			return false
		}
		after = reached
	}
}

func (m *moveEndCall) takes(viewer copies.Viewer, box *mailbox, entry copies.Entry, found *stayingMail) (judged bool) {
	if entry.Gap != nil {
		found.loses(mailrules.FanoutGapStart(entry.Gap.Reason, int64(entry.Gap.Since)))
		return true
	}
	if box.hasRefused(entry.Seq) {
		return true
	}
	switch copies.Judge(viewer, entry).Disposition {
	case "":
		return false
	case copies.RemovedForAnother:
		found.loses(int64(entry.Removed.FirstAt), false)
	case "copy":
		if of := mailOf(viewer, entry); entry.Removed == nil && (of != m.session || !m.goesBack(entry.Header)) {
			found.counts(of, m.session, entry)
		}
	}
	return true
}

func mailOf(viewer copies.Viewer, entry copies.Entry) (session string) {
	if entry.Body != nil {
		if to := contracts.SubjectSession(entry.Body.OriginSubject); slices.Contains(viewer.Reader.Addressed, to) {
			return to
		}
	}
	return entry.Session
}

func (m *moveEndCall) goesBack(copied native.CopyHeader) bool {
	from := m.request.OldSideFrom
	return from != nil && copied.LogID == from.LogID && copied.LogSeq >= from.LogSeq
}

func (s *stayingMail) counts(of, own string, entry copies.Entry) {
	s.left.Messages++
	stored := cmp.Or(entry.Header.LogTime/int64(time.Millisecond), entry.StoredAt)
	if s.left.OldestAt == 0 || uint64(stored) < s.left.OldestAt {
		s.left.OldestAt = uint64(stored)
	}
	if of != own {
		s.of[of] = true
	}
	if entry.Body == nil {
		return
	}
	sender := native.StatedSender([]byte(entry.Body.Body))
	switch {
	case sender == "" || slices.Contains(s.left.Senders, sender):
	case len(s.left.Senders) == native.MoveEndMaxNames || !native.MoveEndNames(sender):
		s.left.MoreSenders = true
	default:
		s.left.Senders = append(s.left.Senders, sender)
	}
}

func (s *stayingMail) names(known lists.Names, unfinished []string) {
	for _, session := range append(namesIn(known.Names), unfinished...) {
		if !s.of[session] {
			continue
		}
		delete(s.of, session)
		if len(s.left.Sessions) == native.MoveEndMaxNames {
			s.left.MoreSessions++
			continue
		}
		s.left.Sessions = append(s.left.Sessions, session)
	}
}

func (s *stayingMail) losesAsNoted(at lists.State) {
	numbers, err := forms.Numbers(at.Session, at.Record)
	if err != nil {
		return
	}
	for _, gap := range numbers.Gaps {
		if gap.Kind == native.SessionMailGapKindLost {
			s.loses(gap.Since, gap.OpenStart)
		}
	}
}

func (s *stayingMail) loses(since int64, open bool) {
	if s.lost == nil {
		s.lost = &native.MoveEndLost{Since: uint64(since), OpenStart: open}
		return
	}
	s.lost = &native.MoveEndLost{Since: min(s.lost.Since, uint64(since)), OpenStart: s.lost.OpenStart || open}
}
