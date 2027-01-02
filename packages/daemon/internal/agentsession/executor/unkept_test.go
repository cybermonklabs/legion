//go:build linux

package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A Run whose attempt cannot be kept after the log granted its right never asks the reaper to
// clone for it. The claim the reaper holds proves nothing, so the call ends not_started only on
// the reaper's own abort and its proof that nothing was cloned, and that close frees the right.
//
// The failure is made inside Run: once the log has granted the right, a directory takes the
// place of the call's attempt file, so the rename that keeps the attempt is refused. Control,
// read at that moment: the log holds the right consumed and the reaper holds the attempt claimed
// and unaborted. A Run that ended the call on its own word, as it did before, leaves the reaper's
// claim unaborted, and this fails.
func TestAnUnkeptAttemptEndsOnTheReapersProof(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "unkept"
	gen := r.generation()
	if gen == nil || gen.launcher == nil {
		t.Fatalf("the session's generation is %+v; this case needs its reaper", gen)
	}
	incarnation, err := uuid.Parse(r.e.incarnation)
	if err != nil {
		t.Fatal(err)
	}
	path := attemptPath(r.e.cfg.Dir, r.sid, call)
	t.Cleanup(func() { _ = os.RemoveAll(path) })
	var attempt uuid.UUID
	var consumedAs string
	var claimedAs reaper.Attempt
	var claimErr error
	r.log.setAfterGrant(func(granted uuid.UUID) {
		attempt = granted
		consumedAs = openTicketState(t, r, incarnation, granted)
		claimedAs, claimErr = attemptIn(gen.launcher, granted)
		_ = os.Remove(path)
		if err := os.MkdirAll(filepath.Join(path, "blocker"), 0o700); err != nil {
			t.Errorf("put a directory in place of the attempt file: %v", err)
		}
	})
	err = r.e.Run(ctx, r.command(call, shellArgs{Command: "touch " + r.file("ran")}))
	r.log.setAfterGrant(nil)
	if attempt == uuid.Nil {
		t.Fatalf("the log never granted the call's right; Run answered %v", err)
	}
	if consumedAs != "consumed" {
		t.Fatalf("the log held the call's right %s as %q past its consume; want consumed", attempt, consumedAs)
	}
	if claimErr != nil || claimedAs.State != reaper.StateClaimed || claimedAs.Cloned {
		t.Fatalf("the reaper held the attempt as %+v, %v past its consume; want it claimed and never cloned", claimedAs, claimErr)
	}

	if !errors.Is(err, command.ErrNotStarted) || !errors.Is(err, ErrNoFork) {
		t.Fatalf("Run answered %v; want ErrNotStarted for a refusal that cloned nothing", err)
	}
	if at, err := attemptIn(gen.launcher, attempt); err != nil || at.State != reaper.StateAborted || at.Cloned {
		t.Fatalf("the reaper holds the attempt as %+v, %v; want it aborted and never cloned", at, err)
	}
	if proved, err := gen.launcher.NoFork(attempt); err != nil || !proved {
		t.Fatalf("the reaper answered %v, %v after the refusal; want its proof that nothing was cloned", proved, err)
	}
	if state := openTicketState(t, r, incarnation, attempt); state != "" {
		t.Fatalf("the log still holds the call's right %s as %q after the refusal; want it closed", attempt, state)
	}
	// The call ends not_started on that proof, once, and its tool never ran.
	if res := r.result(call); res.Status != event.StatusNotStarted || !res.Result.IsError {
		t.Fatalf("the call ended as %+v; want an error result with status not_started", res)
	}
	if _, n, _ := r.log.result(t, r.sid, call); n != 1 {
		t.Fatalf("the log holds %d results for %s; want 1", n, call)
	}
	if fileExists(r.file("ran")) {
		t.Fatal("the tool of an unkept attempt ran")
	}
}

// The reaper's abort closes an unkept attempt's consumed right, and the not_started write does
// not: it closes only a right never consumed. Here that abort does not reach the log at once, and
// the right stays owed until a durable reaper-backed abort or a fence closes it. In every case the
// reaper holds the attempt aborted and never cloned, the tool never runs, and the call has
// exactly one result, not_started.
//
//   - The log refuses the abort: the right stays consumed and its close is kept. EndProcesses
//     tries the kept close again, and the right is closed as an abort.
//   - The abort commits and its answer is lost: the right is closed, and the kept close is
//     dropped at the next EndProcesses without a second abort.
//   - The executor restarts before the abort is taken: the kept close is gone with it, the right
//     stays consumed, and the old incarnation owes evidence until a fence of it discharges the
//     right.
//
// The first check is the control: without the abort in refuseUnkept, the Run asks for no abort
// and every case fails at "the Run asked for".
func TestAnUnkeptAttemptsRightWaitsForTheReapersAbort(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		commit  bool
		restart bool
	}{
		{name: "an_abort_the_log_refused"},
		{name: "an_abort_whose_answer_was_lost", commit: true},
		{name: "a_restart_before_the_abort_is_taken", restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			ctx := testwait.Context(t)
			const call = "unkept"
			log := &unsettledAbort{Log: r.log, call: call, commit: tc.commit}
			log.fail.Store(1)
			r.reopenWith(log)
			gen := r.generation()
			if gen == nil || gen.launcher == nil {
				t.Fatalf("the session's generation is %+v; this case needs its reaper", gen)
			}
			attempt, err := runUnkept(t, r, call)
			if !errors.Is(err, command.ErrNotStarted) || !errors.Is(err, ErrNoFork) {
				t.Fatalf("Run answered %v; want ErrNotStarted for a refusal that cloned nothing", err)
			}
			if n := log.aborts.Load(); n != 1 {
				t.Fatalf("the Run asked for %d abort closes of the call's right; want one", n)
			}
			if at, err := attemptIn(gen.launcher, attempt); err != nil || at.State != reaper.StateAborted || at.Cloned {
				t.Fatalf("the reaper holds the attempt as %+v, %v; want it aborted and never cloned", at, err)
			}
			if proved, err := gen.launcher.NoFork(attempt); err != nil || !proved {
				t.Fatalf("the reaper answered %v, %v; want its proof that nothing was cloned", proved, err)
			}
			oneNotStarted := func() {
				t.Helper()
				if res, n, _ := r.log.result(t, r.sid, call); n != 1 || res.Status != event.StatusNotStarted {
					t.Fatalf("the log holds %d results for %s (%+v); want one, not_started", n, call, res)
				}
				if fileExists(r.file("ran")) {
					t.Fatal("the tool of an unkept attempt ran")
				}
			}
			oneNotStarted()
			rights := func() []string { return r.log.LaunchTicketsForTest(t, ctx, r.sid, call) }
			request := r.requestStop(t)
			endProcesses := func() {
				t.Helper()
				if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request}); !errors.Is(err, command.ErrNoEvidence) {
					t.Fatalf("EndProcesses answered %v; want ErrNoEvidence from a rig with no delegated cgroup", err)
				}
			}

			if tc.commit {
				if got := rights(); !slices.Equal(got, []string{"closed/abort"}) {
					t.Fatalf("the call's rights are %v after an abort that committed; want it closed as the abort", got)
				}
				if n := keptCloses(r); n != 1 {
					t.Fatalf("%d closes are kept after the lost answer; want the one", n)
				}
				endProcesses()
				if n, aborts := keptCloses(r), log.aborts.Load(); n != 0 || aborts != 1 {
					t.Fatalf("after EndProcesses %d closes are kept and %d aborts were asked for; want the kept close dropped without a second abort", n, aborts)
				}
				if got := rights(); !slices.Equal(got, []string{"closed/abort"}) {
					t.Fatalf("the call's rights are %v; want the one abort", got)
				}
				oneNotStarted()
				return
			}

			if got := rights(); !slices.Equal(got, []string{"consumed"}) {
				t.Fatalf("the call's rights are %v after the log refused the abort; want it still consumed", got)
			}
			if n := keptCloses(r); n != 1 {
				t.Fatalf("%d closes are kept after the refused abort; want the one", n)
			}
			old := uuid.MustParse(r.e.incarnationID())
			if !owesEvidence(t, r, old) {
				t.Fatalf("incarnation %s does not owe evidence while its right is consumed", old)
			}
			if !tc.restart {
				endProcesses()
				if got := rights(); !slices.Equal(got, []string{"closed/abort"}) {
					t.Fatalf("the call's rights are %v after EndProcesses tried the kept close; want the reaper-backed abort", got)
				}
				if n, aborts := keptCloses(r), log.aborts.Load(); n != 0 || aborts != 2 {
					t.Fatalf("after EndProcesses %d closes are kept and %d aborts were asked for; want the kept close taken on its second try", n, aborts)
				}
				oneNotStarted()
				return
			}

			// The kept close lives in the executor that stopped: nothing here closes the right.
			r.reopenWith(r.log)
			if got := rights(); !slices.Equal(got, []string{"consumed"}) {
				t.Fatalf("the call's rights are %v after the restart; want it still consumed", got)
			}
			if !owesEvidence(t, r, old) {
				t.Fatalf("incarnation %s does not owe evidence after the restart while its right is consumed", old)
			}
			if err := r.completeStop(t, request); err == nil {
				t.Fatal("the stop completed while the old incarnation's right was consumed")
			}
			fenceIncarnationByNewBoot(t, r, old)
			if got := rights(); !slices.Equal(got, []string{"closed/discharged"}) {
				t.Fatalf("the call's rights are %v after the fence; want the fence's discharge", got)
			}
			if owesEvidence(t, r, old) {
				t.Fatalf("incarnation %s still owes evidence after its fence", old)
			}
			oneNotStarted()
		})
	}
}

// runUnkept runs call with its attempt file replaced by a directory once the log grants its
// right, so the rename that keeps the attempt is refused, and answers the attempt and the Run's
// answer.
func runUnkept(t *testing.T, r *rig, call string) (uuid.UUID, error) {
	t.Helper()
	path := attemptPath(r.e.cfg.Dir, r.sid, call)
	t.Cleanup(func() { _ = os.RemoveAll(path) })
	var attempt uuid.UUID
	r.log.setAfterGrant(func(granted uuid.UUID) {
		attempt = granted
		_ = os.Remove(path)
		if err := os.MkdirAll(filepath.Join(path, "blocker"), 0o700); err != nil {
			t.Errorf("put a directory in place of the attempt file: %v", err)
		}
	})
	err := r.e.Run(testwait.Context(t), r.command(call, shellArgs{Command: "touch " + r.file("ran")}))
	r.log.setAfterGrant(nil)
	if attempt == uuid.Nil {
		t.Fatalf("the log never granted the call's right; Run answered %v", err)
	}
	return attempt, err
}

// owesEvidence says whether the log's pending stop waits for evidence from incarnation.
func owesEvidence(t *testing.T, r *rig, incarnation uuid.UUID) bool {
	t.Helper()
	status, err := r.log.StopStatus(testwait.Context(t), r.sid)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(status.AwaitingEvidence, func(w sessionlog.EvidenceWait) bool {
		return w.Incarnation.Incarnation == incarnation
	})
}

// unsettledAbort is a log whose first fail abort closes of call's right do not settle: the log
// refuses them, or, with commit, takes them and the answer is lost. aborts counts every abort of
// call's right asked for.
type unsettledAbort struct {
	Log
	call   string
	commit bool
	fail   atomic.Int32
	aborts atomic.Int32
}

func (l *unsettledAbort) AbortLaunchTicket(ctx context.Context, sid uuid.UUID, reporter sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, proof string) error {
	if !strings.Contains(proof, "call "+l.call+" ") {
		return l.Log.AbortLaunchTicket(ctx, sid, reporter, attemptID, launcherID, proof)
	}
	l.aborts.Add(1)
	if l.fail.Add(-1) < 0 {
		return l.Log.AbortLaunchTicket(ctx, sid, reporter, attemptID, launcherID, proof)
	}
	if !l.commit {
		return errors.New("injected: the log refused the abort close")
	}
	if err := l.Log.AbortLaunchTicket(ctx, sid, reporter, attemptID, launcherID, proof); err != nil {
		return err
	}
	return errors.New("injected: the abort close committed and its answer was lost")
}
