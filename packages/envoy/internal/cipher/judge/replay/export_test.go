// export_test.go hands this package's external tests what the replay reads of each person
// decision's frozen facts, which no report holds: the issue check (R10) reads its projects and the
// target check (R12) its target.
package replay

import (
	"cmp"
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/clock"
)

// FrozenFacts is what a person decision's request.created row froze, as the replay reads it.
type FrozenFacts = frozenFacts

// ReadFrozen reads window of o's grant log as Run reads it, and answers each person decision's
// frozen facts by its request id.
func ReadFrozen(ctx context.Context, o Options, window Period) (map[string]FrozenFacts, error) {
	decisions, err := readDecisions(ctx, cmp.Or(o.HTTP, &http.Client{Timeout: readBound}), cmp.Or[clock.Clock](o.Clock, clock.Real()), o, window)
	if err != nil {
		return nil, err
	}
	frozen := make(map[string]FrozenFacts, len(decisions))
	for _, d := range decisions {
		frozen[d.requestID] = d.frozen
	}
	return frozen, nil
}
