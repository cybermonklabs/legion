package supervise

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type ProcessRead string

const (
	ProcessRuns             ProcessRead = "runs"
	ProcessGone             ProcessRead = "gone"
	ProcessUnanswered       ProcessRead = "unanswered"
	ProcessNotRecorded      ProcessRead = "not recorded"
	ProcessReplacedByLaunch ProcessRead = "replaced by launch"
)

const processReadBound = 5 * time.Second

func (m *Machine) ReadProcess(ctx context.Context) ProcessRead {
	m.mu.Lock()
	defer m.unlock()
	if m.evicted.Load() {
		return ProcessUnanswered
	}
	m.section = "ReadProcess"
	if m.rereadOwed != "" {
		m.log.Info("supervise: the process is not read while the claim waits for a read of its row after a refused claim write")
		return ProcessUnanswered
	}
	if m.claim.Locator == nil {
		m.log.Info("supervise: the claim records no process to read; the runtime is asked nothing")
		return ProcessNotRecorded
	}
	if m.launchWaits() {
		m.log.Info("supervise: the process a waiting launch replaces is not read; its turn replaces that process",
			"incarnation", m.claim.Locator.Incarnation, "due", m.wake.due())
		return ProcessReplacedByLaunch
	}
	reading, cancel := context.WithTimeout(ctx, processReadBound)
	defer cancel()
	observation, err := m.deps.Runtime.Probe(reading, *m.claim.Locator)
	if err != nil {
		m.log.Warn("supervise: the runtime could not read the claim's process",
			"incarnation", m.claim.Locator.Incarnation, "error", err)
		return ProcessUnanswered
	}
	var clearErr error
	if cleared, delivery, outlived := m.recordProcessVerdict(observation); cleared || outlived {
		if cleared {
			m.spendStart()
		}
		if clearErr = m.writeCleared(ctx, delivery); clearErr != nil {
			m.logStoreFailure(ctx, clearErr, slog.LevelError, clearUnwritten, "incarnation", m.claim.Locator.Incarnation)
		}
	}
	incarnation := m.claim.Locator.Incarnation
	if clearErr == nil && observation.Kind == runtime.Alive {
		if err := m.returnDroppedCompaction(ctx, observation.Kind, true); err != nil {
			m.log.Error("supervise: the read of the claim's process found it running and the give-back of the compaction its false death dropped was not made or did not finish",
				"incarnation", incarnation, "error", err)
		}
	}
	m.log.Info("supervise: the claim's process was read at the caller's request",
		"incarnation", incarnation, "observed", string(observation.Kind), "detail", observation.Detail)
	read := ProcessReadOf(observation.Kind)
	if read == ProcessUnanswered && observation.Kind != runtime.Uncertain {
		m.log.Error("supervise: the runtime answered the read with a verdict this daemon does not know; reading it as no answer",
			"incarnation", incarnation, "observed", string(observation.Kind))
	}
	return read
}

var clearUnwritten = storeFailureLines{
	failed:  "supervise: the read of the claim's process found it running and what the read cleared was not written; a write the rule owes is made at the claim's next decision, and one the store refused leaves the claim as the store holds it",
	stopped: "supervise: the read of the claim's process found it running, and the daemon's stop cut short the write of what the read cleared; the write is owed",
}

// ProcessReadOf is the one rule that reads a runtime observation of a recorded process as running, gone or unanswered.
func ProcessReadOf(kind runtime.ObservationKind) ProcessRead {
	switch kind {
	case runtime.Gone, runtime.NotRecordedProcess:
		return ProcessGone
	case runtime.Alive, runtime.StaleAddress:
		return ProcessRuns
	default:
		return ProcessUnanswered
	}
}
