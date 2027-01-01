package agentrun_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
	"github.com/google/uuid"
)

func TestTheReportsWithoutAnAnswerAreCounted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		for name, directory := range map[string]string{"empty": r.settings.Saved, "not there": filepath.Join(t.TempDir(), "no agent ran")} {
			if unsent, err := agentrun.UnsentReports(directory, nil); unsent != 0 || err != nil {
				t.Fatalf("a directory that is %s holds %d reports (%v), want none", name, unsent, err)
			}
		}
		r.daemon.dispatchAway(true)
		r.save(wait())
		r.save(report())
		if err := os.WriteFile(filepath.Join(r.settings.Saved, uuid.NewString()+launcherwire.SavedRequestSuffix), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if unsent, err := agentrun.UnsentReports(r.settings.Saved, nil); unsent != 2 || err != nil {
			t.Fatalf("the directory holds %d reports without an answer (%v), want the report and the file that nobody can read", unsent, err)
		}
	})
}

func (r *rig) hideSaved() (reopen func() error) {
	r.t.Helper()
	kept := r.settings.Saved + ".kept"
	if err := errors.Join(os.Rename(r.settings.Saved, kept), os.WriteFile(r.settings.Saved, nil, 0o600)); err != nil {
		r.t.Fatal(err)
	}
	return func() error { return errors.Join(os.Remove(r.settings.Saved), os.Rename(kept, r.settings.Saved)) }
}

func TestAReportSavedInTheMiddleOfATurnIsSentBeforeItsEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.save(report())
			<-finish
			return agentruntest.Outcome{}
		}
		r.launch()
		r.daemon.dispatchAway(true)
		r.turn("m1", "The long one.").next()
		pass(time.Minute)
		if sent := r.daemon.sent(); sent != 0 {
			t.Errorf("in the first minute the daemon got the report %d times, want none: the dispatch command may still send it itself", sent)
		}
		pass(time.Hour)
		if sent := r.daemon.sent(); sent < 2 {
			t.Errorf("Dispatch is away and the turn goes on, and the daemon got the report %d times in an hour, want it again and again", sent)
		}
		r.daemon.dispatchAway(false)
		pass(time.Hour)
		if unsent, err := agentrun.UnsentReports(r.settings.Saved, nil); unsent != 0 || err != nil || len(r.daemon.ends()) != 0 {
			t.Errorf("Dispatch is back and the turn goes on: %d reports have no answer (%v), and %d turns have ended; want none and none", unsent, err, len(r.daemon.ends()))
		}
		sent := r.daemon.sent()
		pass(time.Hour)
		close(finish)
		pass(time.Hour)
		if again := r.daemon.sent() - sent; again != 0 || len(r.daemon.ends()) != 1 {
			t.Errorf("the answered report went out %d times more, and %d turns have ended; want none and one", again, len(r.daemon.ends()))
		}
	})
}

func TestADeletedDirectoryHoldsNoReport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := agentWithAReport(t)
		if err := os.RemoveAll(r.settings.Saved); err != nil {
			t.Fatal(err)
		}
		r.host.die()
		pass(time.Hour)
		if unsent, err := agentrun.UnsentReports(r.settings.Saved, nil); r.goesOn() || unsent != 0 || err != nil || len(r.daemon.got) != 1 {
			t.Fatalf("the directory is gone: the launcher goes on: %t, %d reports without an answer (%v), %d ends of a turn told; want the end, none and one",
				r.goesOn(), unsent, err, len(r.daemon.got))
		}
	})
}

func TestAReportInADirectoryThatNobodyCanListIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := agentWithAReport(t)
		reopen := r.hideSaved()
		r.daemon.dispatchAway(false)
		pass(time.Hour)
		if unsent, err := agentrun.UnsentReports(r.settings.Saved, nil); err == nil {
			t.Errorf("nobody can list the directory, and it is said to hold %d reports", unsent)
		}
		if told := len(r.daemon.got); told != 0 {
			t.Errorf("the daemon heard of %d ends of a turn, and nobody knows if the report of the turn has its answer", told)
		}
		r.host.die()
		pass(time.Hour)
		if !r.goesOn() {
			t.Fatal("the agent has ended, and the launcher waits no longer for a report that it cannot see now")
		}
		if err := reopen(); err != nil {
			t.Fatal(err)
		}
		pass(time.Hour)
		if unsent, err := agentrun.UnsentReports(r.settings.Saved, nil); r.goesOn() || unsent != 0 || err != nil || len(r.daemon.got) != 1 {
			t.Fatalf("the directory can be listed again: the launcher goes on: %t, %d reports without an answer (%v), %d ends of a turn told; want the end, none and one",
				r.goesOn(), unsent, err, len(r.daemon.got))
		}
	})
}

func TestTheReportsOfAnEndedAgentAreSentWithoutIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := agentWithAReport(t)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		files := r.settings
		files.Run, files.Conversation = "", ""
		var ofRun string
		sent := make(chan error, 1)
		send := func(ctx context.Context) {
			go func() {
				sent <- agentrun.SendSaved(ctx, files, func(run string) (agentrun.Daemon, error) {
					ofRun = run
					return r.daemon, nil
				})
			}()
		}
		ctx, stop := context.WithCancel(context.Background())
		send(ctx)
		pass(time.Hour)
		stop()
		if err := <-sent; !errors.Is(err, context.Canceled) {
			t.Fatalf("Dispatch is away, and the sender returned %v; want it to try until it is stopped", err)
		}

		send(context.Background())
		pass(time.Hour)
		r.daemon.dispatchAway(false)
		pass(time.Hour)
		if err := <-sent; err != nil {
			t.Fatal(err)
		}
		if unsent, err := agentrun.UnsentReports(r.settings.Saved, nil); unsent != 0 || err != nil {
			t.Errorf("after the sender returned, %d reports have no answer (%v), want none", unsent, err)
		}
		if ofRun != "g1" {
			t.Errorf("the reports are of the run %q, want g1", ofRun)
		}
		send(context.Background())
		synctest.Wait()
		if err := <-sent; err != nil {
			t.Errorf("no report waits, and the sender returned %v, want nil at once", err)
		}
	})
}

func (r *rig) sendsWithoutAnAgent() (sent chan error) {
	sent = make(chan error, 1)
	go func() {
		sent <- agentrun.SendSaved(context.Background(), r.settings, func(string) (agentrun.Daemon, error) { return r.daemon, nil })
	}()
	return sent
}

func TestTheEndOfAnEndedAgentsTurnIsToldWithoutIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.daemon.set(func(d *daemon) { d.down = true })
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		sent := r.sendsWithoutAnAgent()
		pass(time.Hour)
		r.daemon.set(func(d *daemon) { d.down = false })
		pass(time.Hour)
		if err := <-sent; err != nil {
			t.Error(err)
		}
		if len(r.daemon.got) != 1 {
			t.Fatalf("the daemon took %d ends of a turn after the agent had ended, want the one that it missed", len(r.daemon.got))
		}
	})
}

func TestTheSenderEndsWhenACorrectedReportOfAnUnfinishedTurnCounts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		kept, err := journal.Open(r.settings.Journal, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		err = errors.Join(kept.NewRun("g1"), kept.SetConversation(journal.Conversation{ID: "ses-1", Directory: r.settings.Directory}))
		_, begun := kept.BeginTurn(journal.KindWork, "m1", "", "")
		if err := errors.Join(err, begun, kept.Close(), os.MkdirAll(r.settings.Saved, 0o700)); err != nil {
			t.Fatal(err)
		}
		r.refusesInTheCommand(r.save(report()))
		r.daemon.receipt = accepted
		r.save(report())
		sent := r.sendsWithoutAnAgent()
		pass(time.Hour)
		select {
		case err := <-sent:
			if err != nil {
				t.Error(err)
			}
		default:
			t.Error("the corrected report counts and nothing is left to send, and the sender goes on")
		}
	})
}
