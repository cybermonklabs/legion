package supervise

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ConsumeHold tells the machine that the claim's hold of the upgrade repair is consumed: it clears
// the hold and lets out the launch the hold held, once. A queued worker whose hold held no launch
// starts once in its kept session, as the resume of the release before started it; By names who
// consumed the hold. Owed marks a let-out a boot makes for a consumption an earlier daemon
// committed and whose claim has not launched since: the machine read no standing hold, and the
// queued worker starts as the consumption would have started it. Hold names the consumed hold and
// Generation the claim generation it captured; every launch raises the generation, so an owed
// let-out of a claim at another generation launches nothing and answers ErrHoldLaunchMade. The
// let-out releases no stop mark (Claim.StopFenced), which only a stop the upgrade's conversion
// kept carries: a mark that fences the claim refuses its launch. A `claims stop` made on this
// release writes no mark.
type ConsumeHold struct {
	Claim      claim.Token
	By         Asker
	Owed       bool
	Hold       int64
	Generation uint64
}

// ErrHoldLaunchMade answers an owed let-out of a claim that launched after its hold was consumed:
// the launch that consumption owed was made, so the let-out launches nothing.
var ErrHoldLaunchMade = errors.New("the claim launched after its hold was consumed, so the launch that consumption owed was made")

func (m *Machine) holdHeldTry(ctx context.Context, l launchTry, class string) error {
	m.stopLetGo(ctx, "the claim's hold to be consumed")
	waiting := m.heldTryWake(l, "")
	waiting.held = class
	m.disarm(TimerWake)
	m.log.Info("supervise: a hold of the upgrade repair stands on this claim; its launch waits for the hold to be consumed",
		"class", class, "kind", waiting.kind, "state", m.claim.State)
	m.wake = waiting
	return nil
}

func consumeHold(m *Machine, ctx context.Context, ev Event) error {
	consume := ev.(ConsumeHold)
	if consume.Owed && m.claim.Generation != consume.Generation {
		return fmt.Errorf("the hold %d captured generation %d and the claim is at generation %d: %w",
			consume.Hold, consume.Generation, m.claim.Generation, ErrHoldLaunchMade)
	}
	consumed := m.claim.Held != "" || consume.Owed
	m.claim.Held = ""
	waiting := m.wake
	if waiting == nil || waiting.held == "" {
		if consumed && m.claim.State == StateQueued && m.claim.Role != claim.RoleController {
			m.log.Info("supervise: the claim's hold is consumed and held no launch; the queued claim starts once in its kept session",
				"owed", consume.Owed)
			return retryReleasing(m, ctx, RequestAskedRetry{Claim: m.claim.Token, By: consume.By}, false)
		}
		return m.sendPending(ctx)
	}
	waiting.held = ""
	m.claim.State = StateLaunching
	if pause, holds := m.pauseHolds(); holds {
		m.log.Info("supervise: the claim's hold is consumed under an open pause; its launch stays owed to that pause",
			"pause", pause, "kind", waiting.kind, "state", m.claim.State)
		return m.pauseGate(ctx, waiting, pause)
	}
	return m.letOutWake(ctx, waiting, "the claim's hold was consumed and the launch it held joined the pacing")
}
