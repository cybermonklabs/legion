package core

import (
	"time"
)

func (r RouteRoster) BlockingClaimHolders(now time.Time) []string {
	blocked := make([]string, 0, len(r.entries))
	for id, index := range r.entries {
		if !JudgeClaim(r.StateOf(id), r.Sessions[index].LastSeen, now).Takeable {
			blocked = append(blocked, id)
		}
	}
	return blocked
}
