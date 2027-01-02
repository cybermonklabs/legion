package agentrun_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func TestTheReportsWithoutAnAnswerAreCounted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		for name, directory := range map[string]string{"empty": r.settings.Saved, "not there": filepath.Join(t.TempDir(), "no agent ran")} {
			if unsent, err := agentrun.UnsentReports(directory, time.Time{}); len(unsent) != 0 || err != nil {
				t.Fatalf("a directory that is %s holds the reports %+v (%v), want none", name, unsent, err)
			}
		}
		r.daemon.dispatchAway(true)
		r.save(wait())
		key := r.save(report())
		if err := os.WriteFile(filepath.Join(r.settings.Saved, uuid.NewString()+launcherwire.SavedRequestSuffix), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if unsent, err := agentrun.UnsentReports(r.settings.Saved, r.settings.LoginMade); len(unsent) != 1 || unsent[0].Key != key || err != nil {
			t.Fatalf("the directory holds the reports %+v without an answer (%v), want %s: nobody ever sends the file that nobody can read", unsent, err, key)
		}
	})
}

func (r *rig) unsent() (count int, err error) {
	keys, err := agentrun.UnsentReports(r.settings.Saved, r.settings.LoginMade)
	return len(keys), err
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
			t.Errorf("in the first minute the launcher sent the report %d times, want none: the dispatch command may still send it itself", sent)
		}
		pass(time.Hour)
		if sent := r.daemon.sent(); sent < 2 {
			t.Errorf("Dispatch is away and the turn goes on, and the launcher sent the report %d times in an hour, want it again and again", sent)
		}
		r.daemon.dispatchAway(false)
		pass(time.Hour)
		if unsent, err := r.unsent(); unsent != 0 || err != nil || len(r.daemon.ends()) != 0 {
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
		if unsent, err := r.unsent(); r.goesOn() || unsent != 0 || err != nil || len(r.daemon.got) != 1 {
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
		if unsent, err := r.unsent(); err == nil {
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
		if unsent, err := r.unsent(); r.goesOn() || unsent != 0 || err != nil || len(r.daemon.got) != 1 {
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
				}, r.daemon)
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
		if unsent, err := r.unsent(); unsent != 0 || err != nil {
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
		sent <- agentrun.SendSaved(context.Background(), r.settings, func(string) (agentrun.Daemon, error) { return r.daemon, nil }, r.daemon)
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
		_, begun := kept.BeginTurn(journal.KindWork, "m1", "", 0, false, true)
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

func TestAReportOfAnEarlierRunIsNotSentAndStaysForTheNextStart(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"no answer", "not yet"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := agentWithAReport(t)
				if name == "not yet" {
					r.daemon.set(func(d *daemon) { d.away = fmt.Errorf("%w: 503", agentrun.ErrNotYet) })
					pass(time.Hour)
					if ends := len(r.daemon.ends()); ends != 1 {
						t.Fatalf("after Dispatch answered not yet, the daemon got %d ends, want one before the next run", ends)
					}
				}
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				tries := r.daemon.sent()
				r.launch()
				r.daemon.dispatchAway(false)
				pass(time.Hour)
				if again := r.daemon.sent() - tries; again != 0 {
					t.Errorf("the next run sent the report of the run before %d times: it has another login, and the report counts only for the launch that made it", again)
				}
				if unsent, err := r.unsent(); unsent != 0 || err != nil || len(r.daemon.ends()) != 1 {
					t.Errorf("%d reports hold the pod (%v), and the daemon heard of %d ends of a turn; want none and one", unsent, err, len(r.daemon.ends()))
				}
				files := r.savedFiles()
				if len(files) != 1 {
					t.Errorf("the disk has %q, want the one report without an answer: the next start of the task names it", files)
				}
			})
		})
	}
}

func TestWhatHoldsTheEndOfATurnAndTheNextRunBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err                  error
		told, returns, sends bool
	}{
		"nobody answers":                        {err: errAway, sends: true},
		"Dispatch answers that it cannot say":   {err: fmt.Errorf("%w: 503", agentrun.ErrNotYet), told: true, returns: true, sends: true},
		"the login of the run is not there now": {err: fmt.Errorf("%w: 400", agentrun.ErrNoLogin), returns: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					r.save(report())
					return agentruntest.Outcome{}
				}
				r.launch()
				r.daemon.set(func(d *daemon) { d.away = tc.err })
				r.turn("m1", "Do it.").next()
				pass(time.Hour)
				if tries := r.daemon.sent(); tries < 5 {
					t.Errorf("the report was sent %d times in an hour, want it again and again", tries)
				}
				if told := len(r.daemon.ends()) == 1; told != tc.told {
					t.Errorf("the daemon heard of the end of the turn: %t, want %t", told, tc.told)
				}
				r.host.die()
				pass(time.Hour)
				if r.goesOn() == tc.returns {
					t.Fatalf("the agent has ended, and its runner returned: %t, want %t", !tc.returns, tc.returns)
				}
				if !tc.returns {
					r.stop()
				}
				_ = r.over()
				tries, sent := r.daemon.sent(), r.sendsWithoutAnAgent()
				pass(time.Hour)
				if again := r.daemon.sent() - tries; again == 0 || tc.sends != (again > 5) {
					t.Errorf("without an agent the report was sent %d times in an hour, want again and again: %t", again, tc.sends)
				}
				r.daemon.dispatchAway(false)
				pass(time.Hour)
				if err := <-sent; err != nil {
					t.Error(err)
				}
				if ends := len(r.daemon.ends()); ends != 1 {
					t.Errorf("the daemon heard of %d ends of a turn, want one", ends)
				}
			})
		})
	}
}

func TestAnAnswerCountsAlsoWhenTheDiskDoesNotTakeIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var answer string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			answer = filepath.Join(r.settings.Saved, r.save(report())+launcherwire.SavedAnswerSuffix)
			if err := os.Mkdir(answer, 0o700); err != nil {
				t.Error(err)
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		if sent, ends := r.daemon.sent(), len(r.daemon.ends()); sent != 1 || ends != 1 {
			t.Errorf("Dispatch answered, and the disk does not take the answer: the report was sent %d times, and the daemon heard of %d ends of a turn; want one and one", sent, ends)
		}
		if err := os.Remove(answer); err != nil {
			t.Fatal(err)
		}
		pass(time.Hour)
		if sent, unsent := r.daemon.sent(), len(r.savedFiles()); sent != 1 || unsent != 2 {
			t.Errorf("the disk takes files again: the report was sent %d times, and the disk has %q; want one, and the report with its answer", sent, r.savedFiles())
		}
	})
}

func TestTheReportsGoOutWithoutTheJournalAndTheAgentStillHearsOfARefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := agentWithAReport(t)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.daemon.set(func(d *daemon) { d.away, d.refusal = nil, replaced })
		tries, back := r.daemon.sent(), r.journalAway()
		if err := <-r.sendsWithoutAnAgent(); err == nil {
			t.Error("the journal cannot be read, and the sender says that nothing is left")
		}
		if sent := r.daemon.sent() - tries; sent != 1 {
			t.Errorf("the journal cannot be read, and the report went out %d times, want once", sent)
		}
		back()
		if err := <-r.sendsWithoutAnAgent(); err != nil {
			t.Error(err)
		}
		r.launch()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "the task was replaced")
	})
}

func TestAfterAnOutageTheNewestReportOfALaunchGoesOutFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var saved, sent []string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.daemon.set(func(*daemon) {
				for i, clock := range []time.Duration{5, 2, 4, 1, 3} {
					saved = append(saved, r.save(reportOf("a1", 1, clock*time.Millisecond)))
					if i == 0 {
						saved = append(saved, r.save(reportOf("a1", 2, 0)))
					}
				}
			})
			return agentruntest.Outcome{}
		}
		r.daemon.answerReport = func(report launcherwire.SavedReport) (int, string, error) {
			sent = append(sent, report.Key)
			return 200, receipt, nil
		}
		r.daemon.dispatchAway(true)
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		r.daemon.dispatchAway(false)
		pass(time.Hour)
		want := slices.Clone(saved)
		slices.Reverse(want)
		r.daemon.set(func(*daemon) {
			if !slices.Equal(sent, want) {
				t.Errorf("the reports went out in the order %q, want %q: the newest first, and the report of launch 2 in its place", sent, want)
			}
		})
	})
}

func TestAReportWithoutAFinalAnswerHoldsNoOlderReportBackAndIsTriedBeforeIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var older, newer, taken string
		var final bool
		var sent []string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.daemon.set(func(*daemon) { older, newer = r.save(report()), r.save(report()) })
			return agentruntest.Outcome{}
		}
		r.daemon.answerReport = func(saved launcherwire.SavedReport) (int, string, error) {
			switch {
			case !final:
				sent = append(sent, saved.Key)
				return 0, "", fmt.Errorf("%w: 503", agentrun.ErrNotYet)
			case taken == "" || taken == saved.Key:
				taken = saved.Key
				return http.StatusOK, accepted, nil
			}
			return http.StatusConflict, lost, nil
		}
		r.daemon.dispatchAway(true)
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		if ends := len(r.daemon.ends()); ends != 0 {
			t.Fatalf("while nobody answers, the daemon heard of %d ends of a turn, want none", ends)
		}
		r.daemon.dispatchAway(false)
		pass(time.Hour)
		if ends := len(r.daemon.ends()); ends != 1 {
			t.Errorf("after Dispatch answered each report with not yet, the daemon heard of %d ends of a turn, want one", ends)
		}
		r.daemon.set(func(*daemon) {
			if len(sent) < 4 {
				t.Errorf("the two reports were sent %d times in an hour, want each again and again", len(sent))
			}
			for i, key := range sent {
				if want := []string{newer, older}[i%2]; key != want {
					t.Errorf("try %d sent the report %s, want %s: the newer one first at each look", i+1, key, want)
				}
			}
			final = true
		})
		pass(time.Hour)
		r.daemon.set(func(*daemon) {
			if taken != newer {
				t.Errorf("Dispatch took the report %q, want the newer one %s", taken, newer)
			}
		})
	})
}
