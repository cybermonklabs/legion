//go:build linux

package executor

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestLostIncarnationRecovery drives a replacement executor's real Stop path against an earlier
// incarnation of itself on the same delegated root, whose recorded cgroup holds a sentinel: a
// harmless process no stop asked about. A second sentinel runs outside every cgroup this test
// makes.
//
// What may be done to the recorded cgroup is decided by the evidence the earlier incarnation
// registered, and by nothing else: each earlier incarnation here really ran in a delegated leaf
// of its own, so only its registration tells the cases apart. One that registered fence_only
// recorded, as far as the log knows, the cgroup it was itself in, shared with other work, so the
// replacement neither retires nor kills it, whether its reaper answers or not; nor one whose
// evidence is unknown. One that registered reaper evidence recorded a leaf of its own, and the
// replacement recovers it: it retires it, kills it through the pinned descriptor, reads it empty,
// and the stop completes. That case is the control for the refusals: the fixture does reach the
// kill, so the refusals come from the evidence rather than from a path the fixture never took.
//
// After a stop the session goes on, and it must be able to launch again on this machine. The
// recovered instance is retired, and the log refuses any launch that names it, so the
// replacement's generation must be a new cgroup. The recovered leaf stays where it was, empty:
// an overlapping request may still be working from an older reading of the log, and a leaf
// removed under it could never be pinned again. Keeping it also makes the relaunch a real
// control, since a launch that reused the old name would find the old directory and its retired
// identity. Where the new tool runs is read from the kernel, from inside the tool, and not from
// what the executor recorded. The recovered case proves all of it.
//
// Lost recovery acts only on an incarnation that registered from this host and this boot: a
// kernel identity names nothing on another machine, and a reboot reuses identities. A prior that
// registered elsewhere stays owed.
//
// The idle drain of a delegated generation needs the same delegated instance, so it runs here
// too. Each idle generation is drained with authenticated evidence: the log holds one
// processes_ended per generation, answering a challenge of request 0 in the delegated scope, and
// no processes_lost; the reaper, its state directory and its cgroup leaf are gone, and the
// executor holds nothing for the session. The next open takes the next number, in a new instance.
// A process left in the instance keeps its generation open, neither sealed nor challenged, and its
// leaf in place, so a later call still runs in it, until the process ends. That case is the
// control that the probes see a generation that did not drain. An idle answer the log refuses
// after the challenge is retried while a call waits for the generation, so the call runs in the
// next generation instead of waiting for ever. Each way to finish it is also tested alone: the
// idle sweep's retry answers the same challenge while a turn is open and no call waits, and a
// waiting call answers it while the sweep is parked.
//
// A stop's own drain of the generation this process holds ends that generation the same way. The
// log records it drained and never lost, its reaper and state directory go, and the executor keeps
// the session with no generation and no use, so the next call opens the next number. A fresh
// session state reads the same number from the log. A replacement incarnation starts from
// generation 1 under its own key, and what the earlier incarnation still owes stays as it was. A
// stop report the log refuses leaves the sealed generation out of every lookup but the stop's
// own, so no call or helper is handed a generation that can no longer admit one.
//
// Every cgroup here is one this test makes under its own subtree of the delegated root, and the
// only processes in one are a sentinel and the executor's own reapers and tools. No live shared
// cgroup is ever a target. It needs a delegated cgroup v2 subtree and a real log, which
// //packages/daemon/internal/agentsession/executor:executor_lost_recovery_test gives it in a
// privileged container with PostgreSQL.
func TestLostIncarnationRecovery(t *testing.T) {
	t.Parallel()
	root := delegatedCgroupRoot(t)
	t.Run("a_shared_prior_whose_reaper_is_gone_is_refused", func(t *testing.T) {
		f := newLostFixture(t, root, EvidenceFenceOnly, true)
		outcomes, err := f.r.e.EndProcesses(testwait.Context(t), command.EndProcesses{Session: f.r.sid, RequestSeq: f.request})
		if err != nil {
			t.Fatalf("EndProcesses: %v", err)
		}
		f.requireOwing(t, outcomes)
		f.requireUntouched(t)
	})
	t.Run("a_shared_prior_whose_reaper_answers_is_refused", func(t *testing.T) {
		f := newLostFixture(t, root, EvidenceFenceOnly, false)
		_, err := f.r.e.EndProcesses(testwait.Context(t), command.EndProcesses{Session: f.r.sid, RequestSeq: f.request})
		if !errors.Is(err, ErrSharedCgroup) {
			t.Fatalf("EndProcesses answered %v for an adopted shared incarnation; want ErrSharedCgroup", err)
		}
		f.requireUntouched(t)
	})
	t.Run("a_prior_of_unknown_evidence_is_refused", func(t *testing.T) {
		f := newLostFixture(t, root, EvidenceReaper, true)
		status, err := f.r.log.StopStatus(testwait.Context(t), f.r.sid)
		if err != nil {
			t.Fatal(err)
		}
		owed := owedHere(status, f.r.e.cfg.ID)
		if len(owed) != 1 || owed[0].Incarnation.Incarnation != f.prior {
			t.Fatalf("the stop owes %+v; want exactly the earlier incarnation %s", owed, f.prior)
		}
		wait := owed[0]
		wait.Evidence = ""
		out, err := f.r.e.coverLost(testwait.Context(t), command.EndProcesses{Session: f.r.sid, RequestSeq: f.request}, wait)
		if err != nil {
			t.Fatal(err)
		}
		if out.Status != command.OutcomeLost {
			t.Fatalf("an incarnation of unknown evidence was reported %q; want %q", out.Status, command.OutcomeLost)
		}
		f.requireUntouched(t)
	})
	t.Run("a_prior_from_another_host_or_boot_is_refused", func(t *testing.T) {
		f := newLostFixtureOn(t, root, EvidenceReaper, true, "host:other-machine:other-boot")
		outcomes, err := f.r.e.EndProcesses(testwait.Context(t), command.EndProcesses{Session: f.r.sid, RequestSeq: f.request})
		if err != nil {
			t.Fatalf("EndProcesses: %v", err)
		}
		f.requireOwing(t, outcomes)
		f.requireUntouched(t)
	})
	t.Run("a_delegated_prior_whose_reaper_answers_is_ended_through_it", func(t *testing.T) {
		f := newLostFixture(t, root, EvidenceReaper, false)
		ctx := testwait.Context(t)
		outcomes, err := f.r.e.EndProcesses(ctx, command.EndProcesses{Session: f.r.sid, RequestSeq: f.request})
		if err != nil {
			t.Fatalf("EndProcesses: %v", err)
		}
		if len(outcomes) != 1 || outcomes[0].Incarnation != f.prior || outcomes[0].Status != command.OutcomeEnded {
			t.Fatalf("EndProcesses answered %+v; want the adopted incarnation %s ended", outcomes, f.prior)
		}
		// The adopted reaper read its own instance under the challenge, so the evidence names
		// that instance, the request and the delegated scope, and nothing was retired: an
		// incarnation whose reaper answers is adopted, not lost.
		ended := f.processesEnded(t)
		if len(ended) != 1 || ended[0].Incarnation.Incarnation != f.prior || ended[0].CgroupID != f.instance ||
			ended[0].Scope != string(scopeDelegated) || ended[0].RequestSeq != f.request || ended[0].DrainID == nil {
			t.Fatalf("the log holds the evidence %+v; want one reading of the adopted instance %d for request %d", ended, f.instance, f.request)
		}
		if retired := f.kinds(t)[event.KindCgroupRetired]; retired != 0 {
			t.Fatalf("the log holds %d cgroup retirements; an adopted incarnation is not recovered as lost", retired)
		}
		if err := f.r.completeStop(t, f.request); err != nil {
			t.Fatalf("the stop did not complete on the adopted reaper's evidence: %v", err)
		}
		if gone(f.outside) {
			t.Fatalf("the process %d outside every cgroup of the session was ended", f.outside)
		}
	})
	t.Run("a_delegated_prior_is_recovered_and_the_session_launches_in_a_new_cgroup", func(t *testing.T) {
		f := newLostFixture(t, root, EvidenceReaper, true)
		ctx := testwait.Context(t)
		outcomes, err := f.r.e.EndProcesses(ctx, command.EndProcesses{Session: f.r.sid, RequestSeq: f.request})
		if err != nil {
			t.Fatalf("EndProcesses: %v", err)
		}
		if len(outcomes) != 1 || outcomes[0].Incarnation != f.prior || outcomes[0].Status != command.OutcomeEnded {
			t.Fatalf("EndProcesses answered %+v; want the earlier incarnation %s ended", outcomes, f.prior)
		}
		testwait.Eventually(t, "the sentinel in the recovered cgroup to be gone", func() bool { return gone(f.sentinel) })
		if gone(f.outside) {
			t.Fatalf("the process %d outside the recovered cgroup was ended", f.outside)
		}
		if retired := f.kinds(t)[event.KindCgroupRetired]; retired != 1 {
			t.Fatalf("the log holds %d cgroup retirements; want the recovered cgroup's one", retired)
		}
		procs, err := os.ReadFile(filepath.Join(f.cgroup, "cgroup.procs"))
		if err != nil {
			t.Fatalf("the recovered leaf %s is gone after its evidence (%v); it must stay for an overlapping request to pin", f.cgroup, err)
		}
		if len(strings.TrimSpace(string(procs))) != 0 {
			t.Fatalf("the recovered leaf %s still holds %q after the stop", f.cgroup, procs)
		}
		if err := f.r.completeStop(t, f.request); err != nil {
			t.Fatalf("the stop did not complete on the recovery's evidence: %v", err)
		}

		// The retired instance can never be launched into again: a generation that names it is
		// refused. This is the launch the replacement made before each generation had a leaf of
		// its own, when it pinned the session's one leaf again and found the recorded cgroup.
		reporter, err := f.r.e.credential()
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.r.log.ReserveToolAttempt(ctx, f.r.sid, reporter, f.r.epoch, sessionlog.LaunchRequest{
			AttemptID: uuid.New(), LaunchKind: "reaper", Generation: 1, CgroupID: f.instance, LauncherID: uuid.New(),
		})
		if !errors.Is(err, sessionlog.ErrCgroupRetired) {
			t.Fatalf("a generation naming the retired instance %d answered %v; want ErrCgroupRetired", f.instance, err)
		}

		f.r.run("two", `cat /proc/self/cgroup`)
		res := f.r.result("two")
		if res.Status != event.StatusOK {
			t.Fatalf("the session could not launch after the recovery: %+v", res)
		}
		gen := f.r.e.currentGeneration(f.r.sid)
		started, ok := f.r.log.started(t, f.r.sid, "two")
		switch {
		case gen == nil || gen.scope != scopeDelegated:
			t.Fatalf("the replacement's generation is %+v; want a delegated one", gen)
		case gen.cgroupID == f.instance:
			t.Fatalf("the replacement launched into the retired instance %d", f.instance)
		case !ok || started.CgroupID != gen.cgroupID || started.ExecutorIncarnation != f.r.e.incarnation || started.AttemptID == nil:
			t.Fatalf("the log started call two as %+v; want it in the replacement's instance %d under an attempt", started, gen.cgroupID)
		}
		// The kernel's own answer, read by the tool: it ran in its call's leaf, which the reaper
		// makes under the replacement's leaf for this generation and names by the attempt the log
		// recorded, and not under the retired leaf, whose directory is still there to be found.
		leaf := fmt.Sprintf("/legion-%s-%s-%d/call-%s", f.r.sid, f.r.e.incarnation, gen.number, *started.AttemptID)
		placed := strings.TrimSpace(text(res))
		if !strings.HasPrefix(placed, "0::/") || !strings.HasSuffix(placed, leaf) {
			t.Fatalf("call two ran in cgroup %q; want its call leaf %s under the replacement's leaf", placed, leaf)
		}
		if strings.Contains(placed, f.prior.String()) {
			t.Fatalf("call two ran in cgroup %q, a leaf of the recovered incarnation %s", placed, f.prior)
		}
		if gone(f.outside) {
			t.Fatalf("the process %d outside every cgroup of the session was ended", f.outside)
		}
	})
	t.Run("an_idle_delegated_generation_drains_and_the_next_one_opens", func(t *testing.T) {
		t.Parallel()
		idleDelegatedGenerationsDrain(t, root)
	})
	t.Run("a_stop_drains_the_held_generation_and_the_next_call_opens_the_next", func(t *testing.T) {
		t.Parallel()
		stopDrainsTheHeldGeneration(t, root)
	})
	t.Run("a_dropped_state_opens_the_generation_after_the_stop_drain", func(t *testing.T) {
		t.Parallel()
		droppedStateReadsTheDrain(t, root)
	})
	t.Run("a_restart_after_a_stop_opens_generation_1_and_keeps_the_earlier_debt", func(t *testing.T) {
		t.Parallel()
		restartAfterAStopKeepsTheEarlierDebt(t, root)
	})
	t.Run("a_failed_idle_answer_is_retried_while_a_call_waits", func(t *testing.T) {
		t.Parallel()
		failedIdleAnswerIsRetriedWhileACallWaits(t, root)
	})
	t.Run("a_refused_idle_answer_is_finished_by_the_sweep_retry_while_a_turn_is_open", func(t *testing.T) {
		t.Parallel()
		sweepRetryFinishesARefusedIdleAnswer(t, root)
	})
	t.Run("a_refused_idle_answer_is_finished_by_a_waiting_call_while_the_sweep_is_parked", func(t *testing.T) {
		t.Parallel()
		waitingCallFinishesARefusedIdleAnswer(t, root)
	})
	t.Run("a_sealed_generation_is_hidden_after_a_failed_stop_report", func(t *testing.T) {
		t.Parallel()
		sealedGenerationIsHiddenAfterAFailedStopReport(t, root)
	})
}

// lostFixture is one replacement executor, a stop it owes for an earlier incarnation of itself,
// and the processes whose survival says what the replacement did.
type lostFixture struct {
	r        *rig
	prior    uuid.UUID
	request  int64
	cgroup   string
	instance uint64
	sentinel int
	outside  int
}

// newLostFixture runs one tool under an earlier incarnation that registered evidence, so the log
// records that incarnation's cgroup, then places the sentinel in that cgroup, optionally kills
// the incarnation's reaper, and opens the replacement on the same directory and delegated root.
// Both register the same host, as an executor restarted on one machine does.
func newLostFixture(t *testing.T, root, evidence string, reaperGone bool) *lostFixture {
	t.Helper()
	return newLostFixtureOn(t, root, evidence, reaperGone, "host:lost-recovery")
}

// newLostFixtureOn is newLostFixture with the host the earlier incarnation registered from.
func newLostFixtureOn(t *testing.T, root, evidence string, reaperGone bool, priorHost string) *lostFixture {
	t.Helper()
	r := newRigWithCgroup(t, root)
	subtree := r.e.cfg.CgroupRoot
	_ = r.e.Close()

	r.evidence, r.hostRef = evidence, priorHost
	r.e = r.open()
	r.e.cfg.CgroupRoot = subtree
	prior, err := uuid.Parse(r.e.incarnation)
	if err != nil {
		t.Fatal(err)
	}
	r.run("one", `true`)
	if res := r.result("one"); res.Status != event.StatusOK {
		t.Fatalf("the earlier incarnation's tool did not run: %+v", res)
	}
	gen := r.e.currentGeneration(r.sid)
	if gen == nil || gen.scope != scopeDelegated || gen.instance == nil || gen.reaper == nil {
		t.Fatalf("the earlier incarnation's generation is %+v; this fixture needs its own leaf and reaper", gen)
	}
	reaperProcess := gen.reaper.Process
	t.Cleanup(func() { _ = reaperProcess.Kill(); _, _ = reaperProcess.Wait() })
	f := &lostFixture{r: r, prior: prior, instance: gen.cgroupID, cgroup: cgroupPath(t, r.e, gen.cgroupID)}
	if reaperGone {
		_ = reaperProcess.Kill()
		_, _ = reaperProcess.Wait()
	}
	_ = r.e.Close()

	f.sentinel = startInCgroup(t, f.cgroup)
	f.outside = startProcess(t, "/bin/sleep", "300")

	r.evidence, r.hostRef = EvidenceReaper, "host:lost-recovery"
	r.e = r.open()
	r.e.cfg.CgroupRoot = subtree
	f.request = r.requestStop(t)
	return f
}

// cgroupPath finds the child of the delegated root whose kernel identity is instance, the way
// the executor finds a recorded instance: by identity, never by a name this test assumes.
func cgroupPath(t *testing.T, e *Executor, instance uint64) string {
	t.Helper()
	pinned, err := e.pinRecorded(instance)
	if err != nil {
		t.Fatalf("find the earlier incarnation's cgroup under %s: %v", e.cfg.CgroupRoot, err)
	}
	defer func() { _ = pinned.Close() }()
	return pinned.Path()
}

// requireOwing says the earlier incarnation is still owed, in the answer and in the log.
func (f *lostFixture) requireOwing(t *testing.T, outcomes []command.IncarnationOutcome) {
	t.Helper()
	if len(outcomes) != 1 || outcomes[0].Incarnation != f.prior || outcomes[0].Status != command.OutcomeLost {
		t.Fatalf("EndProcesses answered %+v; want the earlier incarnation %s still owed", outcomes, f.prior)
	}
	if err := f.r.completeStop(t, f.request); err == nil || !strings.Contains(err.Error(), "evidence") {
		t.Fatalf("the stop was completed or refused for another reason (%v); it still owes the earlier incarnation's evidence", err)
	}
}

// requireUntouched says the recorded cgroup was neither retired nor killed: both sentinels live,
// the cgroup still holds the first, and the log has no retirement.
func (f *lostFixture) requireUntouched(t *testing.T) {
	t.Helper()
	for name, pid := range map[string]int{"sentinel": f.sentinel, "outside process": f.outside} {
		if gone(pid) {
			t.Fatalf("the %s %d was ended", name, pid)
		}
	}
	procs, err := os.ReadFile(filepath.Join(f.cgroup, "cgroup.procs"))
	if err != nil || !slices.Contains(strings.Fields(string(procs)), strconv.Itoa(f.sentinel)) {
		t.Fatalf("the recorded cgroup lists %q, %v; want it still holding the sentinel %d", procs, err, f.sentinel)
	}
	if retired := f.kinds(t)[event.KindCgroupRetired]; retired != 0 {
		t.Fatalf("the log holds %d cgroup retirements; the recorded cgroup was not the session's own", retired)
	}
}

// kinds counts the session's events by kind, read from the log.
func (f *lostFixture) kinds(t *testing.T) map[event.Kind]int {
	t.Helper()
	evs, err := f.r.log.Range(testwait.Context(t), f.r.sid, 1, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[event.Kind]int{}
	for _, ev := range evs {
		counts[ev.Kind]++
	}
	return counts
}

// processesEnded reads the session's processes_ended evidence from the log.
func (f *lostFixture) processesEnded(t *testing.T) []event.ProcessesEnded {
	t.Helper()
	evs, err := f.r.log.Range(testwait.Context(t), f.r.sid, 1, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	var ended []event.ProcessesEnded
	for _, ev := range evs {
		if ev.Kind != event.KindProcessesEnded {
			continue
		}
		body, err := event.Decode[event.ProcessesEnded](ev.Body)
		if err != nil {
			t.Fatal(err)
		}
		ended = append(ended, body)
	}
	return ended
}

// startInCgroup clones a sentinel straight into dir, never migrating it, and reaps it at the end.
func startInCgroup(t *testing.T, dir string) int {
	t.Helper()
	cgroup, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cgroup.Close() }()
	cmd := exec.Command("/bin/sleep", "300")
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(cgroup.Fd())}
	if err := cmd.Start(); err != nil {
		t.Fatalf("clone the sentinel into %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}
