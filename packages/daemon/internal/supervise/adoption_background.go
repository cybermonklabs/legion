package supervise

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type adoptionBackgroundHold struct {
	delivery string
	holder   claim.Token
	began    time.Time
	told     bool
}

func (m *Machine) noteAdoptionBackgroundHold(ctx context.Context, p Delivery, holder claim.Token, kinds []string) error {
	now := m.deps.Clock.Now()
	hold := &m.adoptionBackgroundHold
	if hold.delivery != p.ID || hold.holder != holder {
		*hold = adoptionBackgroundHold{delivery: p.ID, holder: holder, began: now}
		m.log.Info("supervise: a claim of this issue holds on background activity; the phase task waits rather than adopt the working copy they share",
			"delivery", p.ID, "issue", m.claim.Issue, "background", holder, "kinds", kinds)
	}
	limit, heldFor := m.deps.AdoptionBackgroundLimit, now.Sub(hold.began)
	if hold.told || limit <= 0 || heldFor < limit {
		return nil
	}
	if tell := m.deps.AdoptionBackgroundStalled; tell != nil {
		writing, cancel := m.bounded(ctx)
		defer cancel()
		if err := tell(writing, m.claim, AdoptionBackgroundStall{
			DeliveryID: p.ID, Phase: p.Phase, Holder: holder, Kinds: kinds, HeldFor: heldFor,
		}); err != nil {
			return fmt.Errorf("report the adoption hold for %s: %w", p.ID, err)
		}
	}
	hold.told = true
	m.log.Warn("supervise: background activity still holds the phase task past worker_background_hours; it still waits rather than adopt the working copy",
		"delivery", p.ID, "issue", m.claim.Issue, "background", holder, "kinds", kinds, "heldFor", heldFor)
	return nil
}
