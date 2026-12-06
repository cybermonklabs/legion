package supervise

import "context"

// privacyRead leaves an unchanged hold in place without a write, timer or launch attempt. Once
// it opens, the held try keeps its paid pacing turn and takes the ordinary lifecycle recheck.
// launchTries checks both pause and privacy again before it can call Specs or the runtime.
func privacyRead(m *Machine, ctx context.Context, _ Event) error {
	waiting := m.wake
	if waiting == nil || waiting.privacy == "" {
		return m.sendPending(ctx)
	}
	if m.deps.LaunchHold != nil {
		if reason := m.deps.LaunchHold(ctx, m.claim); reason != "" {
			waiting.privacy = reason
			return m.sendPending(ctx)
		}
	}
	m.wake = nil
	waiting.privacy = ""
	if err := m.runWake(ctx, waiting, true); err != nil {
		return err
	}
	return m.sendPending(ctx)
}
