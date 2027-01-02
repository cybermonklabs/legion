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
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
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
// replacement recovers it: it retires it, kills it through the pinned descriptor and reads it
// empty. That case is the control for the refusals: the fixture does reach the kill, so the
// refusals come from the evidence rather than from a path the fixture never took.
//
// In each delegated case the stop owes the earlier incarnation before the replacement acts. When
// that incarnation released its call it handed the call's right off to the tool, so what the stop
// owes for the right is evidence that the tool's processes are gone. In the adopted case the
// adopted reaper's reading of its own instance, under the drain challenge, is that evidence, and
// the stop completes. In the recovered case the replacement's reading of the retired instance is
// that evidence: the stop completes, and the session then launches in a new cgroup. In the third
// delegated case the log refused the handoff, so the call's right is still consumed, and the
// earlier incarnation's reaper is gone. A reading of an instance whose reaper no longer answers
// discharges no consumed right, so that stop keeps owing on the right until an adoption or a
// fence closes it. The recovered leaf stays where it was, empty: an overlapping request may still
// be working from an older reading of the log, and a leaf removed under it could never be pinned
// again.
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
// waiting call answers it while the sweep is parked. When the log refuses a waiting call's answer
// too and the call then gives up, the idle sweep still finishes the drain, although it dropped its
// entry while the call was answering.
//
// A stop's own drain of the generation this process holds ends that generation the same way. The
// log records it drained and never lost, its reaper and state directory go, and the executor keeps
// the session with no generation and no use, so the next call opens the next number. A fresh
// session state reads the same number from the log. A replacement incarnation starts from
// generation 1 under its own key, and what the earlier incarnation still owes stays as it was. A
// stop report the log refuses leaves the sealed generation out of every lookup but the stop's
// own, so no call or helper is handed a generation that can no longer admit one.
//
// An earlier incarnation that closed while a call still ran, as a crash leaves one, keeps its
// launch rights open in the log, and each one keeps that incarnation owing. Its reaper outlives
// it, since its child lives, and the replacement closes those rights through that reaper before it
// ends anything: a call's right against the child the reaper recorded for it, and a helper's right
// that was consumed but never launched with the reaper's kept abort and its proof that nothing was
// cloned. Only then can the stop complete.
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
		f := newLostFixtureOn(t, root, EvidenceReaper, true, "host:other-machine:other-boot", false)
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
		// The hold: the earlier incarnation handed its call's right off to its tool, so the stop
		// owes that incarnation a drain of its generation and the log refuses to complete it.
		if rights := f.r.log.LaunchTicketsForTest(t, ctx, f.r.sid, "one"); len(rights) != 1 || rights[0] != "closed/handoff" {
			t.Fatalf("call one's rights are %v; this case needs its one right handed off", rights)
		}
		f.requireOwed(t)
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
		// The hold: the earlier incarnation handed its call's right off to its tool, so the stop
		// owes that incarnation evidence that the tool's processes are gone, and the log refuses
		// to complete it.
		if rights := f.r.log.LaunchTicketsForTest(t, ctx, f.r.sid, "one"); len(rights) != 1 || rights[0] != "closed/handoff" {
			t.Fatalf("call one's rights are %v; this case needs its one right handed off", rights)
		}
		f.requireOwed(t)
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
	t.Run("a_drain_a_cancelled_call_failed_to_finish_is_finished_by_the_sweep", func(t *testing.T) {
		t.Parallel()
		sweepFinishesADrainACancelledCallFailed(t, root)
	})
	t.Run("a_reaper_that_dies_after_the_idle_challenge_is_recorded_lost_and_the_next_call_opens_the_next", func(t *testing.T) {
		t.Parallel()
		idleDrainOutlivesItsReaper(t, root)
	})
	t.Run("a_sealed_generation_is_hidden_after_a_failed_stop_report", func(t *testing.T) {
		t.Parallel()
		sealedGenerationIsHiddenAfterAFailedStopReport(t, root)
	})
	t.Run("a_delegated_prior_is_recovered_and_the_stop_owes_its_open_call_right", func(t *testing.T) {
		f := newLostFixtureOn(t, root, EvidenceReaper, true, "host:lost-recovery", true)
		ctx := testwait.Context(t)
		outcomes, err := f.r.e.EndProcesses(ctx, command.EndProcesses{Session: f.r.sid, RequestSeq: f.request})
		if err != nil {
			t.Fatalf("EndProcesses: %v", err)
		}
		// The processes are ended and the evidence is written, but the call's right is still
		// open, so the earlier incarnation is reported as still owing, not ended.
		if len(outcomes) != 1 || outcomes[0].Incarnation != f.prior || outcomes[0].Status != command.OutcomeUnknown {
			t.Fatalf("EndProcesses answered %+v; want the earlier incarnation %s still owing on its open right", outcomes, f.prior)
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
		f.requireOwingOnOpenRight(t)
		if gone(f.outside) {
			t.Fatalf("the process %d outside every cgroup of the session was ended", f.outside)
		}
	})
	t.Run("a_delegated_prior_whose_call_still_runs_is_adopted_and_ended", func(t *testing.T) {
		f := newLiveLostFixture(t, root, true, nil)
		// The control: the log was made to refuse the call's handoff, so the earlier incarnation
		// left the call's right consumed, and its reaper holds the child that right became. A
		// right already closed here would let the stop complete whatever the replacement did.
		if f.refused.Load() == 0 {
			t.Fatal("the earlier incarnation never asked the log to hand off its call's right")
		}
		if ticket, ok := ticketOf(f.openTickets(t), f.attempt); !ok || ticket.State != "consumed" {
			t.Fatalf("the log holds the call's right %s as %+v, %v; want it consumed", f.attempt, ticket, ok)
		}
		if at := f.reaperAttempt(t, f.attempt); at.State != reaper.StateStarted || !at.Live {
			t.Fatalf("the earlier reaper holds the call's attempt as %+v; want it started with a live child", at)
		}
		f.requireOwed(t)

		f.endUntilSettled(t)
		if ticket, ok := ticketOf(f.openTickets(t), f.attempt); ok {
			t.Fatalf("the log still holds the call's right %s as %q after the earlier incarnation settled", f.attempt, ticket.State)
		}
		// The right closed through the adoption, against the child the earlier reaper recorded,
		// not only through the drain's later discharge of whatever was left open.
		if reason := f.r.log.adoptedAs(f.attempt); reason != "handoff" {
			t.Fatalf("the log took the adoption of the call's right %s as %q; want a handoff", f.attempt, reason)
		}
		testwait.Eventually(t, "the earlier incarnation's call to be gone", func() bool {
			return !toolwrap.Alive(f.call.PID, f.call.Start)
		})
		if gone(f.outside) {
			t.Fatalf("the process %d outside every cgroup of the session was ended", f.outside)
		}
		// The incarnation was adopted through its reaper, not recovered as lost: the reaper read
		// its own instance under the challenge, and nothing was retired.
		if retired := f.kinds(t)[event.KindCgroupRetired]; retired != 0 {
			t.Fatalf("the log holds %d cgroup retirements; an adopted incarnation is not recovered as lost", retired)
		}
		ended := f.processesEnded(t)
		if len(ended) != 1 || ended[0].Incarnation.Incarnation != f.prior || ended[0].CgroupID != f.instance ||
			ended[0].RequestSeq != f.request || ended[0].DrainID == nil {
			t.Fatalf("the log holds the evidence %+v; want one reading of the adopted instance %d for request %d", ended, f.instance, f.request)
		}
		// The log completes no stop while a call is open. The replacement follows the call's
		// record, so once the stop ended the call, its result is the replacement's to write.
		if res := f.r.result(liveCall); res.Status == event.StatusOK {
			t.Fatalf("a sleep of 300 s reported ok after the stop ended it: %+v", res)
		}
		if err := f.r.completeStop(t, f.request); err != nil {
			t.Fatalf("the stop did not complete after the adopted call's right closed: %v", err)
		}
	})
	t.Run("a_helper_admitted_before_a_crash_is_aborted_through_its_reaper", func(t *testing.T) {
		var helper uuid.UUID
		f := newLiveLostFixture(t, root, false, func(f *liveLostFixture) {
			// The executor crashes between the consume of a helper's right and its launch: the
			// reaper holds the claim, the log holds the right consumed, and nothing was cloned.
			attempt, _, err := f.r.e.admitHelper(testwait.Context(t), f.r.sid, f.r.epoch, "crashed", f.gen)
			if err != nil {
				t.Fatalf("admit the helper: %v", err)
			}
			helper = attempt
		})
		// The control: the helper's right is consumed in the log and only claimed in the reaper,
		// which proves nothing of it yet. The call's right was handed off, so the helper's is the
		// one the replacement must close.
		open := f.openTickets(t)
		if ticket, ok := ticketOf(open, helper); !ok || ticket.State != "consumed" || ticket.LaunchKind != "helper" {
			t.Fatalf("the log holds the helper's right %s as %+v, %v; want a consumed helper right", helper, ticket, ok)
		}
		if ticket, ok := ticketOf(open, f.attempt); ok {
			t.Fatalf("the log holds the call's right %s as %q; its handoff should have closed it", f.attempt, ticket.State)
		}
		if at := f.reaperAttempt(t, helper); at.State != reaper.StateClaimed || at.Cloned {
			t.Fatalf("the earlier reaper holds the helper's attempt as %+v; want it claimed and never cloned", at)
		}
		if proved, err := f.gen.launcher.NoFork(helper); err != nil || proved {
			t.Fatalf("the earlier reaper answered %v, %v for the helper before anything aborted it; want no proof yet", proved, err)
		}
		f.requireOwed(t)

		f.endUntilSettled(t)
		if open := f.openTickets(t); len(open) != 0 {
			t.Fatalf("the log still holds the earlier incarnation's rights %+v after it settled", open)
		}
		// The right was closed as an abort through the adoption: the log took the adopted abort,
		// and the reaper kept an abort of the attempt and now proves that nothing was cloned.
		if reason := f.r.log.adoptedAs(helper); reason != "abort" {
			t.Fatalf("the log took the adoption of the helper's right %s as %q; want an abort", helper, reason)
		}
		if at := f.reaperAttempt(t, helper); at.State != reaper.StateAborted || at.Cloned {
			t.Fatalf("the earlier reaper holds the helper's attempt as %+v; want it aborted and never cloned", at)
		}
		if proved, err := f.gen.launcher.NoFork(helper); err != nil || !proved {
			t.Fatalf("the earlier reaper answered %v, %v for the helper after the stop; want its proof that nothing was cloned", proved, err)
		}
		testwait.Eventually(t, "the earlier incarnation's call to be gone", func() bool {
			return !toolwrap.Alive(f.call.PID, f.call.Start)
		})
		if gone(f.outside) {
			t.Fatalf("the process %d outside every cgroup of the session was ended", f.outside)
		}
		if res := f.r.result(liveCall); res.Status == event.StatusOK {
			t.Fatalf("a sleep of 300 s reported ok after the stop ended it: %+v", res)
		}
		if err := f.r.completeStop(t, f.request); err != nil {
			t.Fatalf("the stop did not complete after the helper's right was aborted: %v", err)
		}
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
	return newLostFixtureOn(t, root, evidence, reaperGone, "host:lost-recovery", false)
}

// newLostFixtureOn is newLostFixture with the host the earlier incarnation registered from. When
// refuseHandoff is set the log refuses the call's handoff, so the earlier incarnation leaves the
// call's right consumed: its follower holds the result while the right is open, and the
// incarnation closes with the tool exited and the result unsent.
func newLostFixtureOn(t *testing.T, root, evidence string, reaperGone bool, priorHost string, refuseHandoff bool) *lostFixture {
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
	if refuseHandoff {
		r.log.setFailClose(func(reason, detail string) error {
			if reason == "handoff" && strings.HasPrefix(detail, "call ") {
				return errors.New("test: the log does not take this handoff")
			}
			return nil
		})
	}
	r.run("one", `true`)
	if refuseHandoff {
		testwait.Eventually(t, "the earlier incarnation's tool to exit", func() bool {
			rec, err := toolwrap.ReadRecord(recordPath(r.dir, r.sid, "one"))
			return err == nil && rec != nil && rec.State == toolwrap.StateExited
		})
	} else if res := r.result("one"); res.Status != event.StatusOK {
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
	r.log.setFailClose(nil)

	f.sentinel = startInCgroup(t, f.cgroup)
	f.outside = startProcess(t, "/bin/sleep", "300")

	r.evidence, r.hostRef = EvidenceReaper, "host:lost-recovery"
	r.e = r.open()
	r.e.cfg.CgroupRoot = subtree
	f.request = r.requestStop(t)
	return f
}

// liveLostFixture is a lostFixture whose earlier incarnation closed while a call of its
// generation still ran, so that generation's reaper outlives it with a live child, as a crash
// leaves one.
type liveLostFixture struct {
	lostFixture
	// gen is the earlier incarnation's own generation. Its client to the reaper stays open after
	// that incarnation closes, so the test can ask the reaper what became of an attempt, and the
	// reaper, holding a client, stays to be asked.
	gen *generation
	// call is the record of the call that still runs, and attempt is its launch right.
	call    *toolwrap.Record
	attempt uuid.UUID
	// refused counts the call handoffs the log was made to refuse.
	refused atomic.Int32
}

// liveCall is the call the earlier incarnation leaves running.
const liveCall = "long"

// newLiveLostFixture runs a call that does not end under an earlier incarnation that registered
// reaper evidence from this host, and closes that incarnation without waiting for the call. When
// refuseHandoff is set the log refuses the call's handoff, so the earlier incarnation leaves the
// call's right consumed. crash, when set, acts for the earlier incarnation just before it closes.
// The replacement then opens on the same directory and delegated root, from the same host, and a
// stop is requested.
func newLiveLostFixture(t *testing.T, root string, refuseHandoff bool, crash func(f *liveLostFixture)) *liveLostFixture {
	t.Helper()
	r := newRigWithCgroup(t, root)
	subtree := r.e.cfg.CgroupRoot
	_ = r.e.Close()

	r.evidence, r.hostRef = EvidenceReaper, "host:lost-recovery"
	r.e = r.open()
	r.e.cfg.CgroupRoot = subtree
	prior, err := uuid.Parse(r.e.incarnation)
	if err != nil {
		t.Fatal(err)
	}
	f := &liveLostFixture{lostFixture: lostFixture{r: r, prior: prior}}
	if refuseHandoff {
		r.log.setFailClose(func(reason, detail string) error {
			if reason == "handoff" && strings.HasPrefix(detail, "call ") {
				f.refused.Add(1)
				return errors.New("test: the log does not take this handoff")
			}
			return nil
		})
	}
	r.run(liveCall, `exec sleep 300`)
	started, ok := r.log.started(t, r.sid, liveCall)
	if !ok || started.AttemptID == nil {
		t.Fatalf("the log started call %s as %+v, %v; want it under an attempt", liveCall, started, ok)
	}
	f.attempt = *started.AttemptID
	f.call = r.record(liveCall)
	if f.call == nil || !toolwrap.Alive(f.call.PID, f.call.Start) {
		t.Fatalf("the earlier incarnation's call %s is not running: %+v; %s", liveCall, f.call, whyNotAlive(r, f.call))
	}
	// The stop ends the call. A case that fails before then must not leave it running.
	pid, start := f.call.PID, f.call.Start
	t.Cleanup(func() {
		if toolwrap.Alive(pid, start) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	f.gen = r.e.currentGeneration(r.sid)
	if f.gen == nil || f.gen.scope != scopeDelegated || f.gen.instance == nil || f.gen.reaper == nil || f.gen.launcher == nil {
		t.Fatalf("the earlier incarnation's generation is %+v; this fixture needs its own leaf and reaper", f.gen)
	}
	f.instance = f.gen.cgroupID
	reaperProcess := f.gen.reaper.Process
	t.Cleanup(func() { _ = reaperProcess.Kill(); _, _ = reaperProcess.Wait() })
	if crash != nil {
		crash(f)
	}
	_ = r.e.Close()

	f.outside = startProcess(t, "/bin/sleep", "300")
	r.e = r.open()
	r.e.cfg.CgroupRoot = subtree
	f.request = r.requestStop(t)
	return f
}

// whyNotAlive says what is known of a call whose recorded tool does not read alive: the kernel's
// own line for its pid, the record once toolwrap stops calling it running (or after two seconds),
// and what the tool wrote.
func whyNotAlive(r *rig, rec *toolwrap.Record) string {
	if rec == nil {
		return "no record"
	}
	stat, statErr := os.ReadFile("/proc/" + strconv.Itoa(rec.PID) + "/stat")
	path := recordPath(r.dir, r.sid, rec.Call)
	testwait.Holds(2*time.Second, testwait.Poll, func() bool {
		later, err := toolwrap.ReadRecord(path)
		return err == nil && later != nil && later.State == toolwrap.StateRunning
	})
	later, laterErr := toolwrap.ReadRecord(path)
	output, outputErr := os.ReadFile(rec.Output)
	return fmt.Sprintf("/proc/%d/stat is %q (%v); the record later reads %+v (%v); the tool wrote %q (%v)",
		rec.PID, stat, statErr, later, laterErr, output, outputErr)
}

// requireOwed says the stop owes exactly the earlier incarnation, and that the log refuses to
// complete it, so a later reading that owes nothing and a completion are a change the
// replacement made, not a stop that never owed.
func (f *lostFixture) requireOwed(t *testing.T) {
	t.Helper()
	status, err := f.r.log.StopStatus(testwait.Context(t), f.r.sid)
	if err != nil {
		t.Fatal(err)
	}
	if owed := owedHere(status, f.r.e.cfg.ID); len(owed) != 1 || owed[0].Incarnation.Incarnation != f.prior {
		t.Fatalf("the stop owes %+v; want exactly the earlier incarnation %s", owed, f.prior)
	}
	err = f.r.completeStop(t, f.request)
	if err == nil {
		t.Fatal("the stop completed while the earlier incarnation still owed evidence")
	}
	if !strings.Contains(err.Error(), "evidence") {
		t.Fatalf("the stop was refused for %v; want a refusal naming the evidence still owed", err)
	}
}

// endUntilSettled asks the replacement to end the earlier incarnation's processes until the log
// says it owes nothing. The reaper's kill is asynchronous: a reading that still finds a call leaf
// populated writes no evidence and is asked again. An error is never an answer here.
func (f *lostFixture) endUntilSettled(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Eventually(t, "the earlier incarnation to owe no evidence", func() bool {
		if _, err := f.r.e.EndProcesses(ctx, command.EndProcesses{Session: f.r.sid, RequestSeq: f.request}); err != nil {
			t.Fatalf("EndProcesses: %v", err)
		}
		status, err := f.r.log.StopStatus(ctx, f.r.sid)
		if err != nil {
			t.Fatal(err)
		}
		return len(owedHere(status, f.r.e.cfg.ID)) == 0
	})
}

// openTickets lists the launch rights the log still holds open for the earlier incarnation.
func (f *lostFixture) openTickets(t *testing.T) []sessionlog.OpenTicket {
	t.Helper()
	open, err := f.r.log.OpenLaunchTickets(testwait.Context(t), f.r.sid, f.r.e.cfg.ID, f.prior)
	if err != nil {
		t.Fatal(err)
	}
	return open
}

// ticketOf finds one attempt's right among the open ones.
func ticketOf(open []sessionlog.OpenTicket, attempt uuid.UUID) (sessionlog.OpenTicket, bool) {
	i := slices.IndexFunc(open, func(ticket sessionlog.OpenTicket) bool { return ticket.AttemptID == attempt })
	if i < 0 {
		return sessionlog.OpenTicket{}, false
	}
	return open[i], true
}

// reaperAttempt is the earlier generation's reaper's own record of one attempt, asked over the
// earlier incarnation's client.
func (f *liveLostFixture) reaperAttempt(t *testing.T, attempt uuid.UUID) reaper.Attempt {
	t.Helper()
	held, err := f.gen.launcher.Attempts()
	if err != nil {
		t.Fatalf("ask the earlier reaper for its attempts: %v", err)
	}
	for _, at := range held {
		if at.AttemptID == attempt {
			return at
		}
	}
	t.Fatalf("the earlier reaper holds no record of attempt %s: %+v", attempt, held)
	return reaper.Attempt{}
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

// requireOwingOnOpenRight says the stop cannot complete yet, and why: call one's right is still
// consumed, because the log refused its handoff and the reaper that could account for it is gone.
// A consumed right keeps its incarnation owing whatever evidence was read
// (agentsession_settle_reaper counts every right that is not closed), and only an adoption or a
// fence closes this one, so the stop completion is refused. The right must read exactly
// "consumed": a right that closed some other way would not show that hold.
func (f *lostFixture) requireOwingOnOpenRight(t *testing.T) {
	t.Helper()
	rights := f.r.log.LaunchTicketsForTest(t, testwait.Context(t), f.r.sid, "one")
	if len(rights) != 1 || rights[0] != "consumed" {
		t.Fatalf("call one's rights are %v; want exactly one, consumed: the log refused its handoff and nothing else here may close it", rights)
	}
	err := f.r.completeStop(t, f.request)
	if err == nil || !strings.Contains(err.Error(), "stop completion still needs evidence") {
		t.Fatalf("the stop completion answered %v; want it refused while call one's right is consumed", err)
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
