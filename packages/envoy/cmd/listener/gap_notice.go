package main

import (
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

type gapAttempt uint8

const (
	gapNoAttempt gapAttempt = iota
	gapAttemptOpen
	gapAttemptFrameTold
)

type gapNotices struct {
	mu       sync.Mutex
	sessions map[string]gapAccount
	epoch    func() uint64
	delivery *sessionDelivery
}

type gapAccount struct {
	attempt  gapAttempt
	rejected *uint64
	pair     *gapPair
}

type gapPair struct {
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

func (n *gapNotices) setLocked(sessionID string, account gapAccount) {
	if account.attempt == gapNoAttempt && account.pair == nil {
		delete(n.sessions, sessionID)
		return
	}
	if n.sessions == nil {
		n.sessions = map[string]gapAccount{}
	}
	n.sessions[sessionID] = account
}

func (n *gapNotices) registrationBegins(sessionID string) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.setLocked(sessionID, gapAccount{attempt: gapAttemptOpen, pair: n.sessions[sessionID].pair})
}

func (n *gapNotices) registrationEnds(sessionID string, told bool, revision uint64) {
	if n == nil {
		return
	}
	epoch := n.bindEpoch()
	n.mu.Lock()
	account := n.sessions[sessionID]
	counts := account.attempt == gapAttemptFrameTold
	if told && account.attempt == gapAttemptOpen {
		counts, account.pair = true, nil
		if account.rejected == nil || revision > *account.rejected {
			account.pair = &gapPair{revision: revision, epoch: epoch}
		}
	}
	n.setLocked(sessionID, gapAccount{pair: account.pair})
	n.mu.Unlock()
	if counts {
		n.count()
	}
}

func (n *gapNotices) notWanted(sessionID string, why relayCancelReason, revision uint64) {
	if n == nil || (why != relayCancelNotOurs && why != relayCancelSessionGone) {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	account := n.sessions[sessionID]
	if account.pair != nil && account.pair.revision <= revision {
		account.pair = nil
	}
	if account.rejected == nil || *account.rejected < revision {
		account.rejected = &revision
	}
	n.setLocked(sessionID, account)
}

func (n *gapNotices) frameSent(sessionID string, gap bool) {
	if n == nil {
		return
	}
	n.mu.Lock()
	account, counts := n.sessions[sessionID], gap
	pair := account.pair
	account.pair = nil
	switch {
	case pair != nil && pair.epoch == n.bindEpoch():
		counts = false
	case gap && account.attempt == gapAttemptOpen:
		account.attempt, counts = gapAttemptFrameTold, false
	}
	n.setLocked(sessionID, account)
	n.mu.Unlock()
	if counts {
		n.count()
	}
}

type registrationGap struct {
	notices   *gapNotices
	sessionID string
	tells     bool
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
	g.notices.registrationBegins(sessionID)
	return g
}

func (g *registrationGap) found() {
	if g == nil {
		return
	}
	g.tells = true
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
	if g == nil {
		return
	}
	g.tells = false
}

func (g *registrationGap) recordedHere(told *session.ToldResumePoint) bool {
	return g != nil && g.told != nil && told != nil && *g.told == *told
}

func (g *registrationGap) answeredOK() {
	if g == nil || g.settled {
		return
	}
	g.settled = true
	g.notices.registrationEnds(g.sessionID, g.tells, g.revision)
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
	g.notices.registrationEnds(g.sessionID, false, 0)
	if g.told != nil {
		logger.Warn("listener refused a registration whose entry records its resume point's gap as told; no answer told the session the gap",
			slog.String("session_id", g.sessionID),
			slog.String("resume_stream_id", g.told.StreamID),
			slog.Uint64("resume_seq", g.told.Seq))
	}
}
