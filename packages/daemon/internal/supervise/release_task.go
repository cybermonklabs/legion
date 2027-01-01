package supervise

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

var ErrStartCutShort = errors.New("a project release cut the start short to stop its claim")

func (m *Machine) CutStartShort(generation uint64, why string) (string, bool) {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if generation == 0 || m.cancelStart == nil || m.startGeneration != generation {
		return "", false
	}
	m.log.Info("supervise: cancelling the start in flight", "why", why, "generation", generation, "attempt", m.startAttempt)
	m.cancelStart(ErrStartCutShort)
	m.startStopped = true
	m.cutStartAttempt = m.startAttempt
	return m.startAttempt, true
}

func (m *Machine) endNamesAnotherStart(request RequestEnd) bool {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.namesAnotherStart(request.StartAttempt)
}

func (m *Machine) namesAnotherStart(attempt string) bool {
	return attempt != "" && (attempt != m.startAttempt || m.cancelStart != nil && m.startGeneration == 0)
}

func (m *Machine) nameStart() {
	m.startMu.Lock()
	m.startGeneration, m.startAttempt = m.claim.Generation, rand.Text()
	m.startMu.Unlock()
}

func (m *Machine) markStartGeneration() {
	m.startMu.Lock()
	m.startGeneration = m.claim.Generation
	m.startMu.Unlock()
}

func (m *Machine) recordCutStartWithoutProcess(starting context.Context, err error) {
	if err == nil || !errors.Is(err, runtime.ErrNoProcessStarted) || !errors.Is(context.Cause(starting), ErrStartCutShort) {
		return
	}
	m.startMu.Lock()
	m.cutStartNoProcess = m.claim.Generation
	m.startMu.Unlock()
	m.log.Info("supervise: the project release's cut returned before the launch started a process",
		"generation", m.claim.Generation, "error", err)
}

func (m *Machine) SettleCutStart(ctx context.Context, generation uint64, clear func(context.Context, claim.Token, uint64) error) (bool, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "SettleCutStart"
	m.startMu.Lock()
	cut, held := m.cutStartNoProcess, m.cutStartAttempt == m.startAttempt
	m.startMu.Unlock()
	if !held {
		return false, nil
	}
	if generation == 0 || cut != generation || m.claim.Generation != generation || !m.claim.UnfinishedLaunch() {
		return false, nil
	}
	if err := clear(ctx, m.claim.Token, generation); err != nil {
		return false, err
	}
	m.log.Info("supervise: cleared the process generation of the launch the project release cut before it started a process",
		"generation", generation)
	return true, nil
}

func (m *Machine) UnprovenLaunch(ctx context.Context) string {
	m.mu.Lock()
	defer m.unlock()
	m.section = "UnprovenLaunch"
	return m.unprovenLaunch(ctx)
}

func (m *Machine) unprovenLaunch(ctx context.Context) string {
	c := m.claim
	if !c.UnfinishedLaunch() {
		return ""
	}
	m.startMu.Lock()
	cut, held := m.cutStartNoProcess, m.cutStartAttempt == m.startAttempt
	m.startMu.Unlock()
	if cut != 0 && cut == c.Generation && held {
		return ""
	}
	finder, ok := m.deps.Runtime.(runtime.TaskProcessFinder)
	if !ok {
		return fmt.Sprintf("its launch at generation %d records no process, and the runtime cannot search for one, so the release cannot say none runs", c.Generation)
	}
	_, found, err := finder.FindTaskProcess(ctx, c.Token, c.Generation)
	switch {
	case err != nil:
		return fmt.Sprintf("its launch at generation %d records no process, and the runtime could not say none runs: %v", c.Generation, err)
	case found:
		return fmt.Sprintf("its launch at generation %d records no process, but the runtime holds a process of that generation", c.Generation)
	}
	return ""
}
