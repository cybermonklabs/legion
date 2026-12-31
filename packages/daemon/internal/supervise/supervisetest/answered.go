package supervisetest

import (
	"context"
	"sync"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// AnsweredMarks keeps, for a fake supervise.Store, the mark that a delivery's answered failures were told.
type AnsweredMarks struct {
	mu   sync.Mutex
	told map[answeredMark]bool
}

type answeredMark struct {
	token    claim.Token
	delivery string
}

// TellAnsweredFailures runs tell and marks delivery d of token told, unless d is marked already; a failed tell marks nothing.
func (a *AnsweredMarks) TellAnsweredFailures(ctx context.Context, token claim.Token, d supervise.Delivery, tell func(context.Context) error) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := answeredMark{token: token, delivery: d.ID}
	if a.told[key] {
		return false, nil
	}
	if err := tell(ctx); err != nil {
		return false, err
	}
	if a.told == nil {
		a.told = map[answeredMark]bool{}
	}
	a.told[key] = true
	return true, nil
}
