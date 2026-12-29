package supervisetest

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type Holds struct {
	mu    sync.Mutex
	holds map[holdKey]claim.Token
}

type holdKey struct {
	project string
	hold    supervise.Hold
}

func (h *Holds) HoldSessions(_ context.Context, project string, token claim.Token, holds []supervise.Hold) ([]claim.Token, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.holds == nil {
		h.holds = map[holdKey]claim.Token{}
	}
	holders := make([]claim.Token, len(holds))
	mine, added := true, map[holdKey]bool{}
	for i, hold := range holds {
		holder, held := h.holds[holdKey{project, hold}]
		if !held {
			holder = token
			added[holdKey{project, hold}] = true
		}
		holders[i] = holder
		mine = mine && holder == token
	}
	if !mine {
		return holders, nil
	}
	if len(added) > 0 {
		held := len(added)
		for k, holder := range h.holds {
			if k.project == project && holder == token {
				held++
			}
		}
		if held > supervise.MaxHeldNamesPerClaim {
			return nil, fmt.Errorf("%d names held with this call's %d new ones: %w", held, len(added), supervise.ErrHeldNamesCap)
		}
	}
	for _, hold := range holds {
		h.holds[holdKey{project, hold}] = token
	}
	return holders, nil
}

func (h *Holds) ClaimHolds(_ context.Context, project string, token claim.Token) ([]supervise.Hold, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var holds []supervise.Hold
	for k, holder := range h.holds {
		if k.project == project && holder == token {
			holds = append(holds, k.hold)
		}
	}
	slices.SortFunc(holds, supervise.CompareHolds)
	return holds, nil
}

func (h *Holds) ReleaseWith(ctx context.Context, put func(context.Context, supervise.Claim) (bool, error), c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, bool, error) {
	over, err := put(ctx, c)
	if err != nil {
		return nil, false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var freed []supervise.Hold
	for _, hold := range holds {
		k := holdKey{c.Project, hold}
		if holder, held := h.holds[k]; held && holder == c.Token {
			delete(h.holds, k)
			freed = append(freed, hold)
		}
	}
	slices.SortFunc(freed, supervise.CompareHolds)
	return freed, over, nil
}

// HighestRoleEpoch is 0: a fake with these holds has seen no holder of any role.
func (h *Holds) HighestRoleEpoch(context.Context, string) (uint64, error) { return 0, nil }
