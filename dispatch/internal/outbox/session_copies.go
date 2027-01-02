package outbox

import (
	"context"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/subjectnames"
)

func judgedCopy(item *batchEvent, dest destination) (access.SessionCopy, bool) {
	if !item.somebodyMisses {
		return access.SessionCopy{}, false
	}
	session, ok := subjectnames.AgentSession(dest.subject)
	return access.SessionCopy{Session: session, Project: item.project(), Login: item.protected.For(session).LoginEntry()}, ok
}

func leaveOutUnseenCopies(ctx context.Context, deps Deps, events []*batchEvent) {
	asked := map[access.SessionCopy]struct{}{}
	for _, event := range events {
		for _, dest := range event.destinationsOf {
			if judged, ok := judgedCopy(event, dest); ok {
				asked[judged] = struct{}{}
			}
		}
	}
	if len(asked) == 0 {
		return
	}
	var outOfSight map[access.SessionCopy]bool
	err := deps.lanes.statement(func() error {
		var err error
		outOfSight, err = access.CopiesOutOfSight(ctx, deps.queryer(), slices.Collect(maps.Keys(asked)))
		return err
	})
	for _, event := range events {
		kept := event.destinationsOf[:0]
		for _, dest := range event.destinationsOf {
			judged, ok := judgedCopy(event, dest)
			if ok && outOfSight[judged] {
				continue
			}
			if ok {
				dest.unjudged = err
			}
			kept = append(kept, dest)
		}
		event.destinationsOf = kept
	}
}
