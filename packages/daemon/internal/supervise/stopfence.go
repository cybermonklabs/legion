package supervise

import (
	"context"
	"errors"
	"fmt"
)

// ErrStopFenced is the refusal of a launch of a claim a stop fences (Claim.StopFenced). The
// refusal is the stop's designed answer, not a fault.
var ErrStopFenced = errors.New("a stop released this claim's session and no start has been handed to it since")

// StopFenced answers whether a stop released this claim's session and no start has been handed to
// it since: its last start row is at or below the stop's row. Only a stop mark
// (Claim.StoppedStartRow) fences: the upgrade's conversion keeps one for a stop made before the
// upgrade, and a `claims stop` made on this release writes none, so the claim's owed start
// stands. Every launch of the claim is refused while it holds.
func (c Claim) StopFenced() bool {
	return c.StopOutlives(c.LastStartRow)
}

// StopOutlives answers whether the stop that released this claim's session outlives the start at
// outbox row: the row is at or below the stop's, so that start ends unrun. A claim no stop
// released outlives no start.
func (c Claim) StopOutlives(row int64) bool {
	return c.StoppedStartRow != 0 && row <= c.StoppedStartRow
}

func (m *Machine) stopFenceRefusal(request, refused string) error {
	c := m.claim
	m.log.Info("supervise: a stop released this claim's session and no start has been handed to it since; "+refused+" is refused",
		"request", request, "stoppedStartRow", c.StoppedStartRow, "lastStartRow", c.LastStartRow, "state", c.State)
	return &RefusedError{State: c.State, Request: request, Err: fmt.Errorf(
		"the claim is %s: %w: the stop at outbox row %d released its session (its last start row is %d); a start queued after the stop, a task taken after it, or a retry, starts it",
		c.State, ErrStopFenced, c.StoppedStartRow, c.LastStartRow)}
}

func (m *Machine) refuseStopFencedTry(ctx context.Context) error {
	var unwritten error
	if m.claim.State == StateLaunching {
		m.claim.State = StateQueued
		unwritten = m.persist(ctx)
	}
	refusal := m.stopFenceRefusal("launch", "its launch")
	if unwritten != nil {
		return fmt.Errorf("the stop refused the claim's launch, and the write of its return to queued failed: %w", unwritten)
	}
	return refusal
}

func stopFencedAlone(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if !stopFencedAlone(e) {
				return false
			}
		}
		return len(joined.Unwrap()) > 0
	}
	return errors.Is(err, ErrStopFenced)
}

// TaskStartHandedOver hands the claim the task the task queue took at outbox sequence row: while a
// stop fences the claim and row is above the stop's row, the claim's last start row rises to row,
// so the launch of that task runs. A task taken at or before the stop's row hands nothing over,
// and neither does any task of a claim no stop fences.
func (m *Machine) TaskStartHandedOver(ctx context.Context, row int64) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "TaskStartHandedOver"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if !m.claim.StopFenced() || m.claim.StopOutlives(row) {
		return nil
	}
	m.log.Info("supervise: a task taken after the stop that released this claim's session hands its start over",
		"row", row, "stoppedStartRow", m.claim.StoppedStartRow, "lastStartRow", m.claim.LastStartRow)
	m.claim.LastStartRow = row
	return m.persist(ctx)
}
