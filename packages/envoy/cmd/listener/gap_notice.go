// The count of the gap notices the listener sends a session (docs/architecture.md, "Gap
// notices"): a notice that messages may be missing, told by a registration's answer (its
// delivery.gap), by a frame that carries Envoy-Gap, and by the edge's repository mark, which is a
// frame carrying Envoy-Gap too. A session that registers while its relay runs can be told one gap
// twice, once by the answer and once by the run's next frame, in either order, so each session
// keeps a mark between the two.

package main

import (
	"log/slog"
	"sync"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

// gapMark is where a session's gap notice stands between a registration's answer and its relay's
// next frame (gapNotices).
type gapMark uint8

const (
	// gapNone: no notice waits on another; a frame with Envoy-Gap is a notice of its own.
	gapNone gapMark = iota
	// gapPending: a pass of a registration of the session computed an answer gap, and its answer
	// is not written yet.
	gapPending
	// gapFrameTold: pending, and the session's run has sent a frame with Envoy-Gap since, which
	// told the same notice before the answer could.
	gapFrameTold
	gapAnswered
)

// gapNotices is each session's gap mark, which a relay set keeps (sessionRelays.gaps) and the
// registrations of its listener reach through their delivery (sessionDelivery.gaps). A
// registration's pass that computes an answer gap sets the mark before its entry write, since that
// write can start the session's run, whose first frame can go out before the answer is written.
// The table the marks follow, and what each event counts:
//
//	mark        event                                                 count  mark after
//	none        a pass computes an answer gap                         0      pending
//	answered    a pass of a later registration computes an answer gap 0      pending
//	pending     another pass of the same registration                 0      pending
//	frame told  another pass of the same registration                 0      frame told
//	pending     the run sends a frame with Envoy-Gap                  0      frame told
//	pending     the 200 answer is written                             +1     answered
//	frame told  the 200 answer is written                             +1     none
//	answered    the next frame, with or without gap, same epoch      0      none
//	answered    the next frame with gap, after a later holder read   +1     none
//	answered    a pass rejects the answer's entry or a later one      0      none
//	pending     the registration answers anything but 200             0      none
//	frame told  the registration answers anything but 200             +1     none
//	pending     a 200 with no gap after a pass withdrew its gap       0      none
//	frame told  a 200 with no gap after a pass withdrew its gap       +1     none
//	none        a frame with Envoy-Gap, or the edge's repository mark +1     none
//
// A frame with Envoy-Gap sent while the frame told mark stands is a further notice, which counts
// at once. A mark that stands as answered waits for the session's next frame, however long, under
// the same bind rule as a machine mark (relayMoveMarks): it stands on the bind epoch at the answer
// (sessionRelays.bindEpoch), which advances on each actual acquisition read that finds another
// holder. A later such read makes the next frame's gap a notice of its own, since that process may
// have sent the session the answer's pair. A read before the answer does not invalidate its mark.
// It also stands on the revision of the session's entry the answering registration wrote, and a
// relay loop pass that rejects that entry or a later one retires it (notWanted). The zero
// gapNotices counts on no delivery; delivery is set before any registration or relay run.
type gapNotices struct {
	mu    sync.Mutex
	marks map[string]gapNotice
	// epoch reads the bind epoch of the relay set that keeps the marks (sessionRelays.bindEpoch);
	// startSessionRelays sets it before any registration, and nil reads 0.
	epoch func() uint64
	// delivery's outcomes count each notice (deliveryOutcomes, outcomeGap).
	delivery *sessionDelivery
}

// gapNotice is a session's mark. An answered mark also records the entry revision and bind epoch
// it pairs the next frame under.
type gapNotice struct {
	mark            gapMark
	revision, epoch uint64
}

// count counts one gap notice to sessionID.
func (n *gapNotices) count(sessionID string) {
	if n.delivery != nil {
		n.delivery.outcomes.gap(sessionID)
	}
}

// bindEpoch is the current bind epoch, 0 for marks of no relay set.
func (n *gapNotices) bindEpoch() uint64 {
	if n.epoch == nil {
		return 0
	}
	return n.epoch()
}

// setLocked records mark as sessionID's, forgetting the session at gapNone, and what an earlier
// answered mark stood on.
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

// answerFound is a pass of a registration of sessionID that computed an answer gap: the mark is
// pending, unless a frame of the session told the gap already.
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

// answered is the answer of the registration that set sessionID's mark: ok for a 200, which tells
// the gap, and false for any other, which tells none. Either way it counts a frame's notice the
// mark holds. A 200 leaves the mark answered, standing on revision, that of the entry the
// registration wrote, and on the bind epoch now.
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
		n.count(sessionID)
	}
}

// notWanted is a relay loop pass that found sessionID not this listener's to relay
// (sessionRelays.apply), for why, its read of the cache having taken revision, the revision of the
// session's newest record there (session.SessionRegistry.GetRevision). An answered mark goes where
// the pass rejected the entry the answer stands on, or a later one: the session moved to another
// listener or left consumer delivery (relayCancelNotOurs), or its record is gone
// (relayCancelSessionGone), whose revision is the delete's, or the lapsed entry's own. A pass that
// read an older entry leaves the mark, as one does that read the cache before the answering
// registration's write and settles after its 200; and so does a loss of the binding
// (relayCancelBindingLost), since the next frame is still this process's to send, under the bind
// rule. A pending or frame told mark stays for its registration's answer.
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

// frameSent is a frame the session's relay published, with Envoy-Gap where gap is set: the edge's
// repository mark is such a frame too, and so is the notice a message too large to frame goes out
// as, which carries the frame's headers (publishTooLargeNotice).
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
		// A holder read after the answer advanced the epoch: that process may have sent the
		// session the answer's pair, so this frame's gap is a notice of its own.
		counts = gap && notice.epoch != n.bindEpoch()
		n.setLocked(sessionID, gapNone)
	}
	n.mu.Unlock()
	if counts {
		n.count(sessionID)
	}
}

// registrationGap is one registration's part in its session's gap mark (gapNotices): whether a
// pass of it computed an answer gap, which set the mark, the resume point its entry write
// recorded as told (session.SessionEntry.ToldResumeGap), the told point the unchanged path's write
// replaced, and the revision of the entry it wrote, which an answered mark stands on.
// subscribeHandler makes one for each registration and settles it once: answerRegistration where
// it writes the full path's 200, subscribeHandler itself where it writes the unchanged path's 200,
// and the handler's deferred settle on every other answer.
type registrationGap struct {
	notices   *gapNotices
	sessionID string
	marked    bool
	// carried is a mark an earlier pass of the registration set and withdrew (withdrawn), which
	// stands for the registration's answer to settle: a later pass that computes a gap marks it
	// again, and an answer with no gap clears it, counting a frame's notice it holds.
	carried bool
	told    *session.ToldResumePoint
	// replaced is the told point the session's entry held before the unchanged path's write
	// recorded told over it (recordedOver), nil for none.
	replaced *session.ToldResumePoint
	revision uint64
	settled  bool
}

// registrationGap is the part of sessionID's registration in the session's gap mark, on the
// marks of m's relay (sessionDelivery.gaps); a delivery with no relay counts none.
func (m *sessionDelivery) registrationGap(sessionID string) *registrationGap {
	g := &registrationGap{sessionID: sessionID}
	if m != nil {
		g.notices = m.gaps
	}
	return g
}

// found is a pass of the registration that computed an answer gap, before its entry write.
func (g *registrationGap) found() {
	if g == nil {
		return
	}
	g.marked = true
	g.notices.answerFound(g.sessionID)
}

// recorded is the registration's entry write, which has taken effect at revision and recorded told
// as the resume point whose gap its answer tells, nil for none. The revision is the successful
// write's own, not a later cache read that another write could have changed. A full path's write
// that tells no point leaves none of this registration's on the entry: it sets back a point the
// unchanged path's write recorded where the entry still records it, and otherwise keeps another
// write's (toldToRestore).
func (g *registrationGap) recorded(told *session.ToldResumePoint, revision uint64) {
	if g == nil {
		return
	}
	g.told, g.revision = told, revision
}

// recordedOver is recorded for the unchanged path's write, with replaced, the told point the
// session's entry held before that write, which the write replaced where it recorded told.
func (g *registrationGap) recordedOver(told, replaced *session.ToldResumePoint, revision uint64) {
	if g == nil {
		return
	}
	g.recorded(told, revision)
	g.replaced = replaced
}

// toldToRestore is the told point a full path's entry write sets the session's entry back to, the
// point the unchanged path's write of this registration recorded, and whether it sets one, for a
// pass whose answer tells toldResume. It does where that write recorded a point as told
// (recordedOver) and the full path, answering in its place, tells no resume point's gap: no answer
// tells the recorded point, so where the entry still records that point the write puts back the
// point the entry held before that write, none included (session.SessionRegistry.PutSettingTold),
// and a later registration with the recorded point is compared again rather than read as told. It
// is read before the full path's own write records.
func (g *registrationGap) toldToRestore(toldResume *session.ToldResumePoint) (restore, recorded *session.ToldResumePoint, ok bool) {
	if g == nil || g.told == nil || toldResume != nil {
		return nil, nil, false
	}
	return g.replaced, g.told, true
}

// withdrawn is a pass whose answer gap its registration will not answer: the unchanged path's,
// whose entry write another write won or whose known-session fence failed after it, so the full
// path answers in its place from a read of its own. The session's mark stands, pending or frame
// told, for the registration's answer to settle (carried): a frame that told the gap meanwhile
// and the full path's own gap count once between them, as the table above counts a frame told
// and a 200.
func (g *registrationGap) withdrawn() {
	if g == nil || !g.marked {
		return
	}
	g.marked, g.carried = false, true
}

// recordedHere reports whether told is the resume point this registration's own entry write
// recorded as told (recorded): the unchanged path's, whose answer a full path then takes over
// (registerUnchanged), so the full path tells that point's gap in its place rather than read it
// as told already.
func (g *registrationGap) recordedHere(told *session.ToldResumePoint) bool {
	return g != nil && g.told != nil && told != nil && *g.told == *told
}

// answeredOK is the registration's 200, about to be written: its answer's gap counts here.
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
