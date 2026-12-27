package supervise

import (
	"context"
	"errors"
	"fmt"
)

// StopFenced reports whether a stop released the claim's session and no start has been handed to it since: its
// last start row is at or below the stop's row, so no launch of it may run.
func (c Claim) StopFenced() bool {
	return c.StoppedStartRow != 0 && c.LastStartRow <= c.StoppedStartRow
}

func (c Claim) stopFenced() bool {
	return c.StopFenced()
}

func (m *Machine) stopFenceRefusal(request string) error {
	c := m.claim
	m.log.Info("supervise: a stop released this claim's session and no start has been handed to it since; its launch is refused",
		"request", request, "stoppedStartRow", c.StoppedStartRow, "lastStartRow", c.LastStartRow, "state", c.State)
	return &RefusedError{State: c.State, Request: request, Reason: fmt.Sprintf(
		"the stop at outbox row %d released its session and no start has been handed to it since (its last start row is %d); a start queued after the stop, or a retry, starts it",
		c.StoppedStartRow, c.LastStartRow)}
}

func (m *Machine) refuseStopFencedTry(ctx context.Context) error {
	var unwritten error
	if m.claim.State == StateLaunching {
		m.claim.State = StateQueued
		unwritten = m.persist(ctx)
	}
	return errors.Join(m.stopFenceRefusal("launch"), unwritten)
}
