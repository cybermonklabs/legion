package agentrun_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

func TestTheReportsWithoutAnAnswerAreCounted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		for name, directory := range map[string]string{"empty": r.settings.Saved, "not there": filepath.Join(t.TempDir(), "no agent ran")} {
			if unsent, err := agentrun.UnsentReports(directory); unsent != 0 || err != nil {
				t.Fatalf("a directory that is %s holds %d reports (%v), want none", name, unsent, err)
			}
		}
		r.daemon.dispatchAway(true)
		r.save(wait())
		r.save(report())
		if err := os.WriteFile(filepath.Join(r.settings.Saved, uuid.NewString()+launcherwire.SavedRequestSuffix), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if unsent, err := agentrun.UnsentReports(r.settings.Saved); unsent != 2 || err != nil {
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

func TestAReportInADirectoryThatNobodyCanListIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := agentWithAReport(t)
		reopen := r.hideSaved()
		r.daemon.dispatchAway(false)
		pass(time.Hour)
		if unsent, err := agentrun.UnsentReports(r.settings.Saved); err == nil {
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
		if unsent, err := agentrun.UnsentReports(r.settings.Saved); r.goesOn() || unsent != 0 || err != nil || len(r.daemon.got) != 1 {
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
		if unsent, err := agentrun.UnsentReports(r.settings.Saved); unsent != 0 || err != nil {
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
