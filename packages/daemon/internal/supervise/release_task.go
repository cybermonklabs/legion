package supervise

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const saveWorkBeforePodEnds = "Push deliverable work to your assigned branch if safe and permitted. If you cannot push work you want to keep there, save it on a new recovery branch from a separate checkout. " +
	"Record the repository, full branch ref and exact commit on the Dispatch task. If `$LEGION_WORKSPACE` has the same origin, fetch the exact recovery branch there as an origin tracking ref."

func ReleaseTask(round string, deletesAt time.Time) string {
	at := deletesAt.UTC().Format(time.RFC3339)
	return fmt.Sprintf(`The daemon releases every pod of this project. It deletes the pod that runs this issue's roles at %[1]s (UTC), and the disk goes with the pod. The disk holds your workspace. The daemon pushes nothing for you. Work that you do not push before %[1]s is lost with the pod.

The ask is %[2]s. If every asked role of this pod answers, the daemon can delete the pod before that moment. It then deletes the pod once no role is in a turn and each role's last report names no subagent and no background job that runs. Your plugin sends that report at the end of each turn. A turn in progress does not delay that moment.

This message can arrive while you are in a turn. Do these four steps now:

1. `+saveWorkBeforePodEnds+`
2. Let each subagent and each background job that you started finish. Stop one that cannot finish before %[1]s. Follow step 1 for work you want to keep and have each subagent do the same for its own work.
3. Call the `+"`legion`"+` tool with op: "ready_for_update" and round: "%[2]s".
4. End your turn.

If a subagent or a background job finishes after you answer, follow step 2 before you end that turn.

If your `+"`legion`"+` tool has no "ready_for_update" operation, do steps 1 and 2 now. Then end your turn. The daemon deletes the pod at %[1]s whatever you do.

The daemon starts your process again in a new pod, in this same session, after the daemon starts again. The daemon holds your next task until then. Do not start new work now.`, at, round)
}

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

func (m *Machine) ReleaseAnswered(ctx context.Context, round string, generation uint64, session string, answered func()) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ReleaseAnswered"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if pass, err := m.fenceRequest("ready_for_update", generation, session); !pass {
		return err
	}
	p := m.claim.Pending
	if p == nil || !p.PhaseAssignment || (!p.Prompted && p.ConfirmedAt.IsZero()) {
		if answered != nil {
			answered()
		}
		return nil
	}
	m.invalidateWork(fmt.Sprintf("%s:%d:%s", round, p.Generation, p.ID))
	m.log.Info("supervise: the role answered the project release's ask while its phase assignment could be in its turn; that turn's result certifies no completion",
		"round", round, "delivery", p.ID)
	if err := m.persist(ctx); err != nil {
		return err
	}
	if answered != nil {
		answered()
	}
	return nil
}
