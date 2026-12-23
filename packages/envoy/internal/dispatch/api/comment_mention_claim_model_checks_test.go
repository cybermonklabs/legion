//go:build !race

package api

import (
	"slices"
	"time"
)

func (r *cmRun) checkHeldReport() {
	r.lock.Mutex.Lock()
	defer r.lock.Mutex.Unlock()
	if r.reported == r.lock.sections+1 {
		return
	}
	r.reported = r.lock.sections + 1
	for lane, wait := range r.sender.waits {
		if wait.by.EventID == 0 {
			r.fail("unnamed", "the held lane's wait (%v) names event 0, which does not exist", lane.held)
			return
		}
	}
	for lane, sends := range r.sender.lanes {
		for _, send := range sends {
			if send.heldSince.IsZero() || send.warned {
				continue
			}
			if wait := r.sender.reportedWaitLocked(lane, send); wait.by.EventID == 0 {
				r.fail("unnamed", "%s waits on the %s since it parked, and a WARN of it would name event 0, which does not exist",
					send.comment.ID, cmLaneName(lane))
				return
			}
		}
	}
}

func cmLaneName(lane laneKey) string {
	if lane.held {
		return "held lane"
	}
	return "own lane"
}

func (r *cmRun) checkClaims() {
	if r.refresh != nil && r.refresh.stmt != nil && r.refresh.stmt.wrote {
		return
	}
	r.lock.Mutex.Lock()
	r.trusted = r.trusted[:0]
	for key, state := range r.sender.held {
		if !state.unsure {
			r.trusted = append(r.trusted, cmTrusted{key: key, claimed: state.claimed})
		}
	}
	r.lock.Mutex.Unlock()
	for _, trusted := range r.trusted {
		c := cmIndex(trusted.key.comment)
		row := r.rows[c]
		if !row.pending || row.claim.Equal(trusted.claimed) || r.sweeps[c] != nil {
			continue
		}
		if try := r.tries[c]; try != nil && try.took {
			continue
		}
		if slices.ContainsFunc(r.gs, func(g *cmG) bool { return g.ended != nil && cmIndex(g.ended.item.comment.ID) == c }) {
			continue
		}
		r.fail("stale", "the sender trusts %s's claim as %s while its row carries %s: no refresh writes that row again",
			trusted.key.comment, r.name(trusted.claimed), r.name(row.claim))
		return
	}
}

type cmTrusted struct {
	key     mentionKey
	claimed time.Time
}

func (r *cmRun) checkDropped() {
	for c, row := range r.rows {
		if !row.committed || !row.pending || r.cmFree(row.claim) || r.sweeps[c] != nil {
			continue
		}
		r.lock.Mutex.Lock()
		_, held := r.sender.held[cmItemKeys[c]]
		r.lock.Mutex.Unlock()
		if !held {
			r.fail("dropped", "%s is pending under the live claim %s, and the sender holds no send of it", cmComments[c],
				r.name(row.claim))
			return
		}
	}
}
