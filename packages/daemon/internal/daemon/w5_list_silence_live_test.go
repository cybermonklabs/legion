//go:build e2e

// The whole-list silence of check w5 of this change's verification, on the main run's rig
// (w5_unreachable_live_test.go, w5_rig_live_test.go): with every session the listener holds blocked,
// the controller's included, no claim is marked, the controller is told nothing, and the daemon
// writes R6's line for a list with no live session once, 20 minutes or more after its first read
// that found none. The listener runs with production's session age (rigSessionAge), so a blocked
// session stays in its list until its own expiry: the block lasts through that expiry and then the
// original 30 minutes, which hold the 20-minute no-live duration. It is a run of its own
// (scripts/e2e/unreachable-claims-list-silence.sh), since that expiry and the main run's other
// steps do not fit one hosted job.
package daemon

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
)

// w5ExpiryBound is how long the block waits for the listener's own list to name no live session:
// the session age production's listener keeps a session for, and a quarter of an hour over it.
const w5ExpiryBound = rigSessionAge + 15*time.Minute

// TestW5SessionListSilenceLive sets up the main run's claims, blocks every session the listener
// holds through the listener's actual session expiry and then 30 minutes with no live session,
// lets them register again one at a time over 2 minutes, and reads R6's lines of the run.
func TestW5SessionListSilenceLive(t *testing.T) {
	r := newW5Run(t, "scripts/e2e/unreachable-claims-list-silence.sh")
	r.step("setup-every-claim-in-the-state-the-check-names", r.setup)
	r.step("every-session-blocked-through-its-expiry-and-20-minutes-with-no-live-session", r.sessionListSilence)
	r.step("totals", func() { r.totalsOf(map[string]int{w5CaseNoLive: 1}) })
}

// sessionListSilence blocks the registrations of every session the listener holds, waits until
// the listener's own list names no live session, records how long that took against the
// listener's configured age, keeps the block 30 minutes from the daemon's first read that found no
// live session, and reads every clause of the check's block of every session.
func (r *w5Run) sessionListSilence() {
	r.releaseEveryBlock()
	health := r.listenerHealth()
	r.record("the listener's session age: %v (rigSessionAge %s)", health["session_max_age"], rigSessionAge)
	r.record("every session blocked: before the block %s", describeSnapshot(r.answeredSnapshot("every session blocked, before the block"), r.names))
	launchesBefore := len(r.runtime.Launches())
	sessions := r.envoySessions()
	var all []string
	var lastRegistered time.Time
	for session, s := range sessions {
		all = append(all, session)
		if s.lastSeen.After(lastRegistered) {
			lastRegistered = s.lastSeen
		}
		r.front.blockRegistrations(session)
	}
	sort.Strings(all)
	blockedAt := time.Now()
	r.record("blocked every session the listener holds at %s: %v; the latest registration before it %s", clockAt(blockedAt), all, clockAt(lastRegistered))
	markedDuring := []string{}
	unread := 0
	read := func(label string) {
		snap := r.snapshot()
		r.record("%s: %s", label, describeSnapshot(snap, r.names))
		if !r.covers(snap) {
			unread++
		}
		for token, v := range snap.views {
			if v.marked() {
				markedDuring = append(markedDuring, string(token))
			}
		}
		if snap.controllerMark() != "" {
			markedDuring = append(markedDuring, "controller")
		}
	}
	var noLiveAt time.Time
	for time.Now().Before(blockedAt.Add(w5ExpiryBound)) {
		time.Sleep(time.Minute)
		read("all blocked, before the expiry")
		listed := r.envoySessions()
		if listed == nil {
			continue
		}
		live := 0
		for _, s := range listed {
			if s.state == "live" {
				live++
			}
		}
		if live == 0 {
			noLiveAt = time.Now()
			break
		}
	}
	r.check("precondition-the-listener-lists-no-live-session-once-its-sessions-expire", !noLiveAt.IsZero(),
		"the listener's own list named no live session %s after the block at %s (bound %s)", noLiveAt.Sub(blockedAt).Round(time.Second), clockAt(blockedAt), w5ExpiryBound)
	if noLiveAt.IsZero() {
		for _, session := range all {
			r.front.unblock(session)
		}
		return
	}
	daemonEmpty := r.envoy.emptyReadsFrom(blockedAt)
	firstEmpty := noLiveAt
	if len(daemonEmpty) > 0 {
		firstEmpty = daemonEmpty[0]
	}
	r.record("actual session age: the listener's list named no live session at %s, %s after the block and %s after the latest registration; the daemon's first read that found none at %s",
		clockAt(noLiveAt), noLiveAt.Sub(blockedAt).Round(time.Second), noLiveAt.Sub(lastRegistered).Round(time.Second), clockAt(firstEmpty))
	for time.Now().Before(firstEmpty.Add(w5AllBlocked)) {
		time.Sleep(time.Minute)
		read("all blocked, no live session")
	}
	r.check("every-session-blocked-none-marked", len(markedDuring) == 0 && unread == 0, "marked while every session was blocked: %v; minutes whose read did not answer with the run's claims: %d", markedDuring, unread)
	r.recordEmptyReads("every session blocked", blockedAt)
	// The empty list is R6's line alone: the controller is told nothing of it, and the line is
	// written once, 20 minutes or more after the block and after the daemon's first read that found
	// no live session.
	noLive := []w5Notice{}
	for _, n := range r.controllerNoticesW5() {
		if n.kind == w5NoticeNoLive && !n.at.Before(blockedAt) {
			noLive = append(noLive, n)
		}
	}
	r.check("controller-told-nothing-of-the-empty-list", len(noLive) == 0, "envoy-no-live-session notices to the controller: %v", noLive)
	lines := r.logs(func(rec loggedRecord) bool {
		return strings.HasPrefix(rec.Message, w5FleetAlertPrefix) && fmt.Sprint(rec.Attrs["case"]) == w5CaseNoLive && !rec.at.Before(blockedAt)
	})
	r.check("empty-list-r6-line-once-after-20m", len(lines) == 1 && lines[0].at.Sub(blockedAt) >= w5Unreachable && lines[0].at.Sub(firstEmpty) >= w5Unreachable,
		"%d %s lines from the block at %s, the daemon's first read with no live session at %s; the first %s", len(lines), w5CaseNoLive, clockAt(blockedAt), clockAt(firstEmpty), describeLine(firstOf(lines)))
	// They register again one at a time over 2 minutes.
	step := w5RegisterOver / time.Duration(max(1, len(all)))
	for _, session := range all {
		r.front.unblock(session)
		r.record("let %s register again at %s", session, clockAt(time.Now()))
		time.Sleep(step)
	}
	time.Sleep(3 * time.Minute)
	snap := r.answeredSnapshot("every session registering again")
	markedAfter := []string{}
	for token, v := range snap.views {
		if v.marked() {
			markedAfter = append(markedAfter, string(token))
		}
	}
	r.check("none-marked-or-relaunched-while-they-register-again", r.covers(snap) && len(markedAfter) == 0 && len(r.runtime.Launches()) == launchesBefore,
		"read answered with the run's claims: %t (%s); marked %v; launches since the block %d", r.covers(snap), snap.err, markedAfter, len(r.runtime.Launches())-launchesBefore)
}
