package supervise

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ConsumeHold tells the machine that the claim's hold of the upgrade repair is consumed: it clears
// the hold and lets out the launch the hold held, once. A queued worker whose hold held no launch
// starts once in its kept session, as the resume of the release before started it; By names who
// consumed the hold.
type ConsumeHold struct {
	Claim claim.Token
	By    Asker
}

func (m *Machine) holdHeldTry(ctx context.Context, l launchTry, class string) error {
	m.stopLetGo(ctx, "the claim's hold to be consumed")
	return m.holdGate(ctx, m.heldTryWake(l, ""), class)
}

func (m *Machine) holdGate(ctx context.Context, waiting *wake, class string) error {
	waiting.held = class
	m.disarm(TimerWake)
	m.log.Info("supervise: a hold of the upgrade repair stands on this claim; its launch waits for the hold to be consumed",
		"class", class, "kind", waiting.kind, "state", m.claim.State)
	return m.waitOnMachine(ctx, waiting)
}

func consumeHold(m *Machine, ctx context.Context, ev Event) error {
	consumed := m.claim.Held != ""
	m.claim.Held = ""
	waiting := m.wake
	if waiting == nil || waiting.held == "" {
		if consumed && m.claim.State == StateQueued && m.claim.Role != claim.RoleController {
			m.log.Info("supervise: the claim's hold is consumed and held no launch; the queued claim starts once in its kept session")
			return retry(m, ctx, RequestAskedRetry{Claim: m.claim.Token, By: ev.(ConsumeHold).By})
		}
		return m.sendPending(ctx)
	}
	waiting.held = ""
	if pause, holds := m.pauseHolds(); holds {
		m.log.Info("supervise: the claim's hold is consumed under an open pause; its launch stays owed to that pause",
			"pause", pause, "kind", waiting.kind, "state", m.claim.State)
		return m.pauseGate(ctx, waiting, pause)
	}
	return m.letOutWake(ctx, waiting, "the claim's hold was consumed and the launch it held joined the pacing")
}
