package main

import (
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

type gapMark uint8

const (
	gapNone gapMark = iota
	gapPending
	gapFrameTold
	gapAnswered
)

type gapNotices struct {
	mu       sync.Mutex
	marks    map[string]gapNotice
	epoch    func() uint64
	delivery *sessionDelivery
}

type gapNotice struct {
	mark            gapMark
	revision, epoch uint64
}

func (n *gapNotices) count() {
	if n.delivery != nil {
		n.delivery.outcomes.count(outcomeGap)
	}
}

func (n *gapNotices) bindEpoch() uint64 {
	if n.epoch == nil {
		return 0
	}
	return n.epoch()
}

func (n *gapNotices) setLocked(sessionID string, mark gapMark) {
	if mark == gapNone {
		delete(n.marks, sessionID)
		return
	}
	if n.marks == nil {
		n.marks = map[string]gapNotice{}
	}
	n.marks[sessionID] = gapNotice{mark: mark}
}

func (n *gapNotices) answerFound(sessionID string) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if mark := n.marks[sessionID].mark; mark != gapPending && mark != gapFrameTold {
		n.setLocked(sessionID, gapPending)
	}
}

func (n *gapNotices) answerExpected(sessionID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.marks[sessionID].mark == gapNone {
		n.setLocked(sessionID, gapPending)
	}
}

func (n *gapNotices) answered(sessionID string, ok bool, revision uint64) {
	if n == nil {
		return
	}
	var epoch uint64
	if ok {
		epoch = n.bindEpoch()
	}
	n.mu.Lock()
	mark := n.marks[sessionID].mark
	switch {
	case mark == gapPending && ok:
		n.marks[sessionID] = gapNotice{mark: gapAnswered, revision: revision, epoch: epoch}
	case mark == gapPending, mark == gapFrameTold:
		n.setLocked(sessionID, gapNone)
	}
	n.mu.Unlock()
	if mark == gapFrameTold || (mark == gapPending && ok) {
		n.count()
	}
}

func (n *gapNotices) notWanted(sessionID string, why relayCancelReason, revision uint64) {
	if n == nil || (why != relayCancelNotOurs && why != relayCancelSessionGone) {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if notice := n.marks[sessionID]; notice.mark == gapAnswered && notice.revision <= revision {
		n.setLocked(sessionID, gapNone)
	}
}

func (n *gapNotices) frameSent(sessionID string, gap bool) {
	if n == nil {
		return
	}
	n.mu.Lock()
	notice := n.marks[sessionID]
	counts := false
	switch notice.mark {
	case gapNone:
		counts = gap
	case gapPending:
		if gap {
			n.setLocked(sessionID, gapFrameTold)
		}
	case gapFrameTold:
		counts = gap
	case gapAnswered:
		counts = gap && notice.epoch != n.bindEpoch()
		n.setLocked(sessionID, gapNone)
	}
	n.mu.Unlock()
	if counts {
		n.count()
	}
}

type registrationGap struct {
	notices   *gapNotices
	sessionID string
	marked    bool
	carried   bool
	told      *session.ToldResumePoint
	replaced  *session.ToldResumePoint
	revision  uint64
	settled   bool
}

func (m *sessionDelivery) registrationGap(sessionID string) *registrationGap {
	g := &registrationGap{sessionID: sessionID}
	if m != nil {
		g.notices = m.gaps
	}
	return g
}

func (g *registrationGap) expected() {
	if g == nil || g.notices == nil {
		return
	}
	g.carried = true
	g.notices.answerExpected(g.sessionID)
}

func (g *registrationGap) found() {
	if g == nil {
		return
	}
	g.marked = true
	g.notices.answerFound(g.sessionID)
}

func (g *registrationGap) recorded(told *session.ToldResumePoint, revision uint64) {
	if g == nil {
		return
	}
	g.told, g.revision = told, revision
}

func (g *registrationGap) recordedOver(told, replaced *session.ToldResumePoint, revision uint64) {
	if g == nil {
		return
	}
	g.recorded(told, revision)
	g.replaced = replaced
}

func (g *registrationGap) toldToRestore(toldResume *session.ToldResumePoint) (restore, recorded *session.ToldResumePoint, ok bool) {
	if g == nil || g.told == nil || toldResume != nil {
		return nil, nil, false
	}
	return g.replaced, g.told, true
}

func (g *registrationGap) withdrawn() {
	if g == nil || !g.marked {
		return
	}
	g.marked, g.carried = false, true
}

func (g *registrationGap) recordedHere(told *session.ToldResumePoint) bool {
	return g != nil && g.told != nil && told != nil && *g.told == *told
}

func (g *registrationGap) answeredOK() {
	if g == nil || g.settled {
		return
	}
	g.settled = true
	switch {
	case g.marked:
		g.notices.answered(g.sessionID, true, g.revision)
	case g.carried:
		g.notices.answered(g.sessionID, false, 0)
	}
}

// refused settles a registration that answered anything but 200: its mark clears, counting a
// frame's notice it holds, and a resume point its entry write recorded as told is named in one
// WARN, since the answer that would have told the session its gap was never written and the next
// registration with that point is told none. The relay's start still tells a gap the consumer's
// floor shows.
func (g *registrationGap) refused(logger *logging.Logger) {
	if g == nil || g.settled {
		return
	}
	g.settled = true
	if g.marked || g.carried {
		g.notices.answered(g.sessionID, false, 0)
	}
	if g.told != nil {
		logger.Warn("listener refused a registration whose entry records its resume point's gap as told; no answer told the session the gap",
			slog.String("session_id", g.sessionID),
			slog.String("resume_stream_id", g.told.StreamID),
			slog.Uint64("resume_seq", g.told.Seq))
	}
}
