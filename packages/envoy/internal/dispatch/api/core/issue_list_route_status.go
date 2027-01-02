package core

import (
	"time"
)

func (r RouteRoster) BlockingClaimHolders(now time.Time) []string {
	blocked := make([]string, 0, len(r.entries))
	for id, index := range r.entries {
		session := r.Sessions[index]
		if !r.onlyNamed(id) && !JudgeClaim(session.State, session.LastSeen, now).Takeable {
			blocked = append(blocked, id)
		}
	}
	return blocked
}
