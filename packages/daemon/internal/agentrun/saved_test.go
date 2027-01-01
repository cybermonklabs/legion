package agentrun_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
	"github.com/cybermonklabs/legion/packages/envoy/acpclient"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
	"github.com/google/uuid"
)

func TestReportGoesOutBeforeTheEndOfItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var keys []string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			keys = append(keys, r.save(report()), r.save(wait()))
			path := filepath.Join(r.settings.Saved, keys[0]+launcherwire.SavedRequestSuffix)
			file, err := os.ReadFile(path)
			newer := append([]byte(`{ "nobody_knows": ["<b> &", 1.0], `), bytes.TrimPrefix(file, []byte("{"))...)
			if err := errors.Join(err, os.WriteFile(path, newer, 0o600)); err != nil {
				t.Error(err)
			}
			return agentruntest.Outcome{}
		}
		sent, declared := 0, 0
		r.daemon.onEnd = func() { sent, declared = len(r.daemon.reports), len(r.daemon.waits) }
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Second)
		if sent != 1 || declared != 1 {
			t.Fatalf("before the end of the turn, %d reports and %d waits went out, want one of each", sent, declared)
		}
		file, err := os.ReadFile(filepath.Join(r.settings.Saved, keys[0]+launcherwire.SavedRequestSuffix))
		if err != nil {
			t.Fatal(err)
		}
		if got := r.daemon.reports[0]; got != string(file) {
			t.Fatalf("the daemon got the report %s, want the saved file as it is: %s", got, file)
		}
		if got := r.daemon.waits[0].Key; got != keys[1] {
			t.Fatalf("the wait that went out has the key %q, want the one of its file, %s", got, keys[1])
		}
		if end := r.daemon.ends()[0]; len(end.Saved) != 2 {
			t.Fatalf("the end names the keys %q, want the report and the wait", end.Saved)
		}
	})
}

func TestEndsComeInOrderWhenTheDaemonIsBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.set(func(d *daemon) { d.down = true })
		first := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Hour)
		second := r.turn("m2", "And this.").next().(launcherwire.TurnStarted).Turn
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		pass(3 * time.Hour)
		r.daemon.set(func(d *daemon) { d.down = false })
		pass(5 * time.Minute)
		ends := r.daemon.ends()
		if len(ends) != 2 || ends[0].Turn != first || ends[1].Turn != second {
			t.Fatalf("the daemon got the ends %+v, want those of %s and %s", ends, first, second)
		}
	})
}

func TestStartTaskWaitsForAReportWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.answer = agentrun.StartAnswer{Launch: firstLaunch}
		r.daemon.dispatchAway(true)
		r.save(report())
		if answer, waits := r.startTask().(launcherwire.MustWait); !waits {
			t.Fatalf("got the answer %+v, want wait", answer)
		}
		if r.daemon.asked != 0 {
			t.Fatal("the daemon was asked for a task while a report had no answer")
		}
		r.daemon.dispatchAway(false)
		if _, may := r.startTask().(launcherwire.MayStart); !may {
			t.Fatal("the agent may not start after its report has an answer")
		}
	})
}

func TestASlowReportTakesNoTimeFromTheDaemonsAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.answer = agentrun.StartAnswer{Launch: firstLaunch}
		r.daemon.sendTakes, r.daemon.askTakes = 4*time.Second, 24*time.Second
		r.save(report())
		if answer, may := r.startTask().(launcherwire.MayStart); !may {
			t.Fatalf("got the answer %+v, want may-start: the report has its answer after 4 seconds, and the daemon may take 25", answer)
		}
	})
}

func TestStartTaskDoesNotAskTheDaemonAfterAReportThatTakesTooLong(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.answer = agentrun.StartAnswer{Launch: firstLaunch}
		r.daemon.sendTakes = 10 * time.Second
		key := r.save(report())
		asked := time.Now()
		answer, waits := r.startTask().(launcherwire.MustWait)
		if !waits || !strings.Contains(answer.Reason, "A report that you saved has no answer") || r.daemon.asked != 0 {
			t.Fatalf("got the answer %+v, and the daemon was asked %d times, want wait for the report and no question", answer, r.daemon.asked)
		}
		if took := time.Since(asked); took != 5*time.Second {
			t.Errorf("the answer came after %s, want 5s: the daemon needs the other 25 of the 30 seconds", took)
		}
		pass(time.Minute)
		if _, err := os.Stat(filepath.Join(r.settings.Saved, key+launcherwire.SavedAnswerSuffix)); err != nil {
			t.Errorf("the send did not go on after the answer to the agent: %v", err)
		}
	})
}

func TestTheStateSaysThatTheAgentsLastQuestionForATaskIsOpen(t *testing.T) {
	t.Parallel()
	starts := func(r *rig) {
		r.t.Helper()
		r.daemon.set(func(d *daemon) { d.answer, d.down = agentrun.StartAnswer{Launch: firstLaunch}, false })
		if answer, may := r.startTask().(launcherwire.MayStart); !may {
			r.t.Fatalf("got the answer %+v, want may-start", answer)
		}
	}
	waits := func(r *rig) {
		r.t.Helper()
		if answer, may := r.startTask().(launcherwire.MayStart); may {
			r.t.Fatalf("got the answer %+v, want no start", answer)
		}
	}
	for name, tc := range map[string]struct {
		asks func(r *rig)
		open bool
	}{
		"it did not ask":         {func(*rig) {}, false},
		"it may start":           {starts, false},
		"no task is there":       {waits, true},
		"the daemon says wait":   {func(r *rig) { r.daemon.answer.Wait = "The project is paused."; waits(r) }, true},
		"the daemon is away":     {func(r *rig) { r.daemon.down = true; waits(r) }, true},
		"it waits after a start": {func(r *rig) { starts(r); r.daemon.down = true; waits(r) }, true},
		"it starts after a wait": {func(r *rig) { waits(r); starts(r) }, false},
		"its turn ends after a may-start": {func(r *rig) {
			finish := make(chan struct{})
			pass(time.Second)
			r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Show()
				turn.Until(finish)
				return agentruntest.Outcome{}
			}
			r.turn("m2", "Go on.").next()
			waits(r)
			starts(r)
			if r.running() == "" {
				r.t.Fatal("no turn is open at the may-start, so this row shows nothing")
			}
			close(finish)
			pass(time.Minute)
			if turn := r.running(); turn != "" {
				r.t.Fatalf("the turn %s does not end, so this row shows nothing", turn)
			}
		}, false},
		"its command does not take the may-start": {func(r *rig) {
			r.daemon.answer.Launch = firstLaunch
			line, err := json.Marshal(launcherwire.StartTaskRequest{ID: uuid.NewString()})
			if err != nil {
				r.t.Fatal(err)
			}
			if _, err := r.listener.dial().Write(append(line, '\n')); err != nil {
				r.t.Fatal(err)
			}
			pass(time.Minute)
		}, true},
		"the launcher holds it back for a report": {func(r *rig) {
			starts(r)
			r.daemon.dispatchAway(true)
			r.save(report())
			waits(r)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.turn("m1", "Do it.").next()
				tc.asks(r)
				if got := r.daemon.last().WantsTask; got != tc.open {
					t.Errorf("the state says that the question is open: %t, want %t", got, tc.open)
				}
				r.daemon.set(func(d *daemon) { d.states = nil })
				r.dies()
				if got := r.daemon.last(); got.Conversation == "" || got.WantsTask != tc.open {
					t.Errorf("a new launcher says %+v, want that the question is open: %t", got, tc.open)
				}
			})
		})
	}
}

func TestAQuestionThatTheJournalCannotTakeIsOpenAllTheSame(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.turn("m1", "Do it.").next()
		r.daemon.set(func(d *daemon) { d.answer = agentrun.StartAnswer{Launch: firstLaunch} })
		pass(time.Second)
		if turn := r.running(); turn != "" {
			t.Fatalf("the turn %s has not ended, and its end would carry the question", turn)
		}
		back := r.journalAway()
		defer back()
		if answer, waits := r.startTask().(launcherwire.MustWait); !waits || !r.daemon.last().WantsTask {
			t.Fatalf("got the answer %+v and the state %+v, want wait and an open question", answer, r.daemon.last())
		}
		pass(time.Minute)
		back()
		pass(10 * time.Minute)
		r.daemon.set(func(d *daemon) { d.states = nil })
		r.dies()
		if got := r.daemon.last(); got.Conversation == "" || !got.WantsTask {
			t.Errorf("the disk was back for ten minutes, and a new launcher says %+v, want an open question", got)
		}
	})
}

func TestAQuestionIsOnTheDiskBeforeItHasAnAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.turn("m1", "Do it.").next()
		pass(time.Second)
		r.daemon.set(func(d *daemon) { d.askTakes = 10 * time.Second })
		answer := send(r, launcherwire.StartTaskRequest{ID: uuid.NewString()}, launcherwire.DecodeStartTaskAnswer)
		pass(time.Second)
		answer.silent()
		r.daemon.set(func(d *daemon) { d.states = nil })
		r.dies()
		if got := r.daemon.last(); got.Conversation == "" || !got.WantsTask {
			t.Errorf("the launcher died while the daemon had the question, and a new launcher says %+v, want an open question", got)
		}
	})
}

func TestStartTaskDoesNotWaitForASavedWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.set(func(d *daemon) { d.answer, d.noWaits = agentrun.StartAnswer{Launch: firstLaunch}, true })
		r.save(wait())
		if answer, may := r.startTask().(launcherwire.MayStart); !may {
			t.Fatalf("got the answer %+v, want may-start: only a report says that the work is done already", answer)
		}
	})
}

func TestStartTaskPassesTheDaemonsAnswerOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		if answer, none := r.startTask().(launcherwire.NoTask); !none {
			t.Fatalf("got the answer %+v, want none", answer)
		}
		r.daemon.answer = agentrun.StartAnswer{Wait: "The project is paused."}
		if answer, waits := r.startTask().(launcherwire.MustWait); !waits || answer.Reason != "The project is paused." {
			t.Fatalf("got the answer %+v, want the daemon's reason", answer)
		}
		r.daemon.down = true
		if answer, waits := r.startTask().(launcherwire.MustWait); !waits || answer.Reason == "" {
			t.Fatalf("got the answer %+v, want wait while the daemon is down", answer)
		}
		r.daemon.down, r.daemon.answer = false, agentrun.StartAnswer{Launch: firstLaunch}
		answer, may := r.startTask().(launcherwire.MayStart)
		if !may || answer.Issue != "LEG-7" || answer.Task != "build" || answer.Attempt != "a1" || answer.Launch != 1 || answer.BindingID != "b1" {
			t.Fatalf("got the answer %+v, want may-start with the launch", answer)
		}
		kept, err := r.readJournal()
		if err != nil {
			t.Fatal(err)
		}
		if launch, _ := kept.Launch(); launch != firstLaunch {
			t.Fatalf("the journal has the launch %+v, want %+v", launch, firstLaunch)
		}
	})
}

func TestReportWithoutAnAnswerComesAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var key string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			key = r.save(report())
			return agentruntest.Outcome{}
		}
		r.launch()
		r.daemon.dispatchAway(true)
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		tries := len(r.daemon.reports)
		if tries < 10 || tries > 100 {
			t.Fatalf("the report was sent %d times in an hour", tries)
		}
		wantPrompts(t, r, "Do it.")
		wantReasons(t, r)
		r.daemon.dispatchAway(false)
		pass(5 * time.Minute)
		wantReasons(t, r, launcherwire.EndReasonCompleted)
		var answer launcherwire.SavedAnswer
		data, err := os.ReadFile(filepath.Join(r.settings.Saved, key+launcherwire.SavedAnswerSuffix))
		if err := errors.Join(err, json.Unmarshal(data, &answer)); err != nil {
			t.Fatalf("the report has no answer: %v", err)
		}
		if answer.Status != 200 || answer.Body != receipt || answer.At.IsZero() {
			t.Fatalf("the answer file has %+v, want the status and the exact body that the daemon gave, with the time", answer)
		}
		tries = len(r.daemon.reports)
		pass(time.Hour)
		if got := len(r.daemon.reports); got != tries {
			t.Fatalf("a report with an answer was sent %d times more", got-tries)
		}
	})
}

// A daemon that restarts has no record of an end that the launcher holds back, and the pod holds the
// report of that end on its disk. The state says that the launcher holds such an end until the daemon
// has it.
func TestTheStateSaysThatTheLauncherHoldsAnEndUntilTheDaemonHasIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.save(report())
			return agentruntest.Outcome{}
		}
		r.launch()
		if got := r.daemon.last(); got.Conversation == "" || got.EndsUnsent {
			t.Fatalf("the state of a run that ended no turn is %+v, want the conversation and no end held", got)
		}
		r.daemon.dispatchAway(true)
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		wantReasons(t, r)
		if got := r.daemon.last(); got.Turn != "" || !got.EndsUnsent {
			t.Fatalf("the state after a turn whose report has no answer is %+v, want no turn and an end held", got)
		}
		r.daemon.dispatchAway(false)
		pass(5 * time.Minute)
		wantReasons(t, r, launcherwire.EndReasonCompleted)
		if got := r.daemon.last(); got.Turn != "" || got.EndsUnsent {
			t.Fatalf("the state after the daemon took the end is %+v, want no turn and no end held", got)
		}
	})
}

func TestCorrectionAndOriginalHaveSeparateAnswersForOneLaunch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		if err := os.Mkdir(r.settings.Saved, 0o700); err != nil {
			t.Fatal(err)
		}
		wrong := report()
		wrong.Body = `{"pull_request":{"repository":"acme/widgets","number":16}}`
		originalKey := r.save(wrong)
		corrected := wrong
		corrected.Body = `{"pull_request":{"repository":"acme/widgets","number":17}}`
		var correctedKey string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.daemon.set(func(*daemon) { correctedKey = r.save(corrected) })
			return agentruntest.Outcome{}
		}
		const accepted = `{"id":"r1","status":"accepted"}`
		const conflict = `{"code":"RUN_REPORT_CONFLICT","error":"this submission already holds different report facts"}`
		var arrived, settlesLoser bool
		r.daemon.answerReport = func(file json.RawMessage) (int, string, error) {
			request, err := launcherwire.DecodeSavedRequest(file)
			if err != nil {
				t.Error(err)
				return 0, "", err
			}
			saved := request.(launcherwire.SavedReport)
			if saved.Launch != wrong.Launch || saved.Attempt != wrong.Attempt || saved.Session != wrong.Session {
				t.Errorf("forwarded report has a different identity: %+v", saved)
			}
			original := saved.Key == originalKey && saved.Body == wrong.Body
			fixed := saved.Key == correctedKey && saved.Body == corrected.Body
			if !original && !fixed {
				t.Errorf("saved key or body changed: %+v", saved)
			}
			switch {
			case !arrived:
				return 0, "", errors.New("503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
			case fixed:
				return 200, accepted, nil
			case !settlesLoser:
				return 0, "", errors.New("Dispatch reply lost")
			default:
				return 409, conflict, nil
			}
		}
		r.launch()
		synctest.Wait()
		if len(r.daemon.reports) == 0 {
			t.Fatal("the launcher never tried the original saved report")
		}
		turn := r.turn("m1", "Correct the number.").next().(launcherwire.TurnStarted).Turn
		synctest.Wait()
		if originalKey == correctedKey || correctedKey == "" {
			t.Fatalf("correction did not get a fresh saved key: %q, %q", originalKey, correctedKey)
		}
		expectAnswer := func(key string, status int, body string) {
			t.Helper()
			data, err := os.ReadFile(filepath.Join(r.settings.Saved, key+launcherwire.SavedAnswerSuffix))
			var answer launcherwire.SavedAnswer
			if err := errors.Join(err, json.Unmarshal(data, &answer)); err != nil || answer.Status != status || answer.Body != body {
				t.Errorf("answer for %s = %+v, %v, want %d %s", key, answer, err, status, body)
			}
		}
		r.daemon.set(func(*daemon) { arrived = true })
		pass(3 * time.Minute)
		wantReasons(t, r)
		expectAnswer(correctedKey, 200, accepted)
		r.daemon.set(func(d *daemon) {
			d.onEnd = func() { expectAnswer(originalKey, 409, conflict) }
			settlesLoser = true
		})
		pass(3 * time.Minute)
		ends := r.daemon.ends()
		if len(ends) != 1 || ends[0].Turn != turn ||
			!slices.Contains(ends[0].Saved, originalKey) || !slices.Contains(ends[0].Saved, correctedKey) {
			t.Fatalf("expected one confirmed turn end carrying both saved keys, got %+v", ends)
		}
	})
}

func TestEndWaitsUntilItsReportIsTaken(t *testing.T) {
	t.Parallel()
	for name, saved := range map[string]func() launcherwire.SavedRequest{
		"a report": func() launcherwire.SavedRequest { return report() },
		"a wait":   func() launcherwire.SavedRequest { return wait() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						r.save(saved())
					}
					return agentruntest.Outcome{}
				}
				away := func(away bool) {
					r.daemon.dispatchAway(away)
					r.daemon.set(func(d *daemon) { d.noWaits = away })
				}
				r.launch()
				first := r.turn("m0", "Before it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Second)
				away(true)
				second := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(time.Hour)
				third := r.turn("m2", "And this.").next().(launcherwire.TurnStarted).Turn
				pass(time.Hour)
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				r.launch()
				pass(time.Hour)
				if ends := r.daemon.ends(); len(ends) != 1 || ends[0].Turn != first {
					t.Fatalf("the daemon got %d ends while Dispatch was away, want only the end of the turn before: it now decides about a turn that saved %s which Dispatch never got", len(ends), name)
				}
				away(false)
				pass(time.Hour)
				var got []string
				for _, end := range r.daemon.ends() {
					got = append(got, end.Turn)
				}
				if want := []string{first, second, third}; !slices.Equal(got, want) {
					t.Fatalf("after Dispatch came back, the daemon has the ends of the turns %q, want each once and in order: %q", got, want)
				}
			})
		})
	}
}

func TestWaitHoldsAnEndOnlyWhenTheDaemonTakesWaits(t *testing.T) {
	t.Parallel()
	for name, takes := range map[string]bool{"a daemon that takes none": false, "a daemon that takes them and is away": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var key string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "m0" {
						key = r.save(wait())
					}
					return agentruntest.Outcome{}
				}
				r.daemon.untaken, r.daemon.noWaits = !takes, takes
				r.launch()
				var turns []string
				for _, message := range []string{"m0", "m1", "m2", "m3"} {
					turns = append(turns, r.turn(message, message).next().(launcherwire.TurnStarted).Turn)
					pass(time.Minute)
				}
				told := func() (got []string) {
					for _, end := range r.daemon.ends() {
						got = append(got, end.Turn)
					}
					return got
				}
				if takes {
					if got := told(); len(got) != 0 {
						t.Fatalf("the daemon got the ends of the turns %q before the wait of the first one", got)
					}
					r.daemon.set(func(d *daemon) { d.noWaits = false })
					pass(time.Hour)
				}
				if got := told(); !slices.Equal(got, turns) {
					t.Fatalf("a wait holds back the end of its turn and each later end: the daemon has the ends of the turns %q, want each once and in order: %q", got, turns)
				}
				if saved := r.daemon.ends()[0].Saved; !slices.Equal(saved, []string{key}) {
					t.Fatalf("the first end names the saved requests %q, want the wait %s", saved, key)
				}
				if !takes {
					if _, err := os.Stat(filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix)); err != nil {
						t.Fatalf("the wait that no daemon took is lost: %v", err)
					}
					r.daemon.set(func(d *daemon) { d.untaken = false })
					pass(time.Hour)
					if len(r.daemon.waits) != 1 {
						t.Fatalf("a daemon that takes waits got the saved one %d times, want once", len(r.daemon.waits))
					}
				}
			})
		})
	}
}

func TestReportHoldsAnEndThatAnUntakenWaitDoesNot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var keys []string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			keys = []string{r.save(report()), r.save(wait())}
			return agentruntest.Outcome{}
		}
		r.daemon.dispatchAway(true)
		r.daemon.untaken = true
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		if ends := r.daemon.ends(); len(ends) != 0 {
			t.Fatalf("the daemon got the ends %+v, and it now decides about a turn whose report Dispatch never got", ends)
		}
		r.daemon.dispatchAway(false)
		pass(time.Hour)
		ends := r.daemon.ends()
		if len(ends) != 1 {
			t.Fatalf("the report has its answer and this daemon takes no waits, and the daemon got %d ends, want one", len(ends))
		}
		saved := slices.Sorted(slices.Values(ends[0].Saved))
		if want := slices.Sorted(slices.Values(keys)); !slices.Equal(saved, want) {
			t.Fatalf("the end names the saved requests %q, want the report and the wait %q", saved, want)
		}
		if _, err := os.Stat(filepath.Join(r.settings.Saved, keys[1]+launcherwire.SavedRequestSuffix)); err != nil {
			t.Fatalf("the wait that no daemon took is lost: %v", err)
		}
	})
}

func TestReportCountsForItsOwnTurnOnly(t *testing.T) {
	t.Parallel()
	for name, crash := range map[string]bool{"in one run": false, "after a crash": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var key string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch turn.Text() {
					case "The first.":
						key = r.save(report())
					case "The third.":
						if crash {
							return turn.Hold()
						}
						return agentruntest.Overloaded()
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				for _, message := range []string{"The first.", "The second.", "The third."} {
					r.turn(message, message).next()
					synctest.Wait()
				}
				if crash {
					r.dies()
				}
				pass(time.Minute)
				ends := r.daemon.ends()
				if len(ends) < 3 || !slices.Equal(ends[0].Saved, []string{key}) || len(ends[1].Saved) != 0 {
					t.Fatalf("the daemon got the ends %+v, want the report with the first turn alone", ends)
				}
				if len(ends[2].Saved) != 0 || len(r.prompts()) != 4 {
					t.Fatalf("the work of the third turn is lost: the report of the first one, %s, counts for it (%q), so it gets no other try, and the prompts are %q", key, ends[2].Saved, r.prompts())
				}
			})
		})
	}
}

type slowEar struct {
	agentrun.Program
	hears chan struct{}
}

func (p *slowEar) Update(update acpclient.Update) agentrun.Signal {
	<-p.hears
	return p.Program.Update(update)
}

func (p *slowEar) Extension(method string, params json.RawMessage) agentrun.Signal {
	<-p.hears
	return p.Program.Extension(method, params)
}

func TestReportCountsForTheTurnOfTheProgramThatCameBeforeAPrompt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		dies    bool
		play    func(r *rig, key *string) agentruntest.Outcome
		reasons []launcherwire.EndReason
	}{
		"and the program died before it took the prompt": {
			dies:    true,
			reasons: []launcherwire.EndReason{launcherwire.EndReasonInterrupted, launcherwire.EndReasonCompleted, launcherwire.EndReasonInterrupted},
		},
		"and the turn of the prompt failed": {
			play:    func(*rig, *string) agentruntest.Outcome { return agentruntest.Overloaded() },
			reasons: []launcherwire.EndReason{launcherwire.EndReasonFailed, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted},
		},
		"and the turn of the prompt saved a report too": {
			play: func(r *rig, key *string) agentruntest.Outcome {
				time.Sleep(time.Second)
				*key = r.save(report())
				return agentruntest.Outcome{}
			},
			reasons: []launcherwire.EndReason{launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				ear := &slowEar{hears: make(chan struct{})}
				close(ear.hears)
				r.wrap = func(inner agentrun.Program) agentrun.Program {
					ear.Program = inner
					return ear
				}
				var first, own, prompted string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch turn.Text() {
					case "Earlier work.":
						first = r.save(report())
					case "Do it.":
						return tc.play(r, &prompted)
					}
					return agentruntest.Outcome{}
				}
				r.launch()
				r.turn("m0", "Earlier work.").next()
				pass(time.Second)
				finish := make(chan struct{})
				ear.hears = make(chan struct{})
				go r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Until(finish)
					own = r.save(report())
					outcome := agentruntest.Outcome{}
					if tc.dies {
						outcome.Then = func(turn *agentruntest.Turn) agentruntest.Outcome {
							synctest.Wait()
							r.host.die()
							return turn.Hold()
						}
					}
					return outcome
				})
				synctest.Wait()
				r.turn("m1", "Do it.")
				if len(r.prompts()) != 2 {
					t.Fatal("no prompt is on its way while the program works in its own turn, so this test shows nothing")
				}
				close(ear.hears)
				synctest.Wait()
				close(finish)
				if tc.dies {
					if err := r.over(); !errors.Is(err, agentrun.ErrProgramEnded) {
						t.Fatal(err)
					}
				} else {
					pass(time.Hour)
					if len(tc.reasons) >= len(r.daemon.ends()) {
						r.turn("m2", "The next work.").next()
						pass(time.Second)
					}
				}
				wantReasons(t, r, append([]launcherwire.EndReason{launcherwire.EndReasonCompleted}, tc.reasons...)...)
				var got [][]string
				for _, end := range r.daemon.ends() {
					got = append(got, slices.Clip(end.Saved))
				}
				want := [][]string{{first}, nil, {own}, nil}
				if prompted != "" {
					want[1] = []string{prompted}
				}
				if !slices.EqualFunc(got, want, slices.Equal) {
					t.Fatalf("a report counts for another turn than the one that saved it: the ends have the keys %q, want %q for the earlier turn, the prompted one, the program's own and the last one", got, want)
				}
			})
		})
	}
}

func TestKeyBelongsToOneTurnAcrossARestart(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ dies, saves bool }{
		"when the third turn ends":                                    {},
		"when the third turn ends with a report of its own":           {saves: true},
		"when the launcher dies in the third turn":                    {dies: true},
		"when the launcher dies in the third turn after a new report": {dies: true, saves: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				began := time.Now()
				var key string
				var own []string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch turn.Text() {
					case "The first.":
						key = r.save(report())
					case "The third.":
						if tc.saves {
							own = []string{r.save(report())}
						}
						if tc.dies {
							return turn.Hold()
						}
						return agentruntest.Overloaded()
					}
					return agentruntest.Outcome{}
				}
				r.daemon.answer = agentrun.StartAnswer{Launch: firstLaunch}
				r.launch()
				r.startTask()
				r.turn("m1", "The first.").next()
				synctest.Wait()
				r.turn("m2", "The second.").next()
				synctest.Wait()
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				later := firstLaunch
				later.Number, later.BindingID = 2, "b2"
				r.daemon.set(func(d *daemon) { d.answer = agentrun.StartAnswer{Launch: later} })
				r.launch()
				r.startTask()
				r.turn("m3", "The third.").next()
				synctest.Wait()
				if tc.dies {
					r.dies()
				}
				ends := r.daemon.ends()
				if len(ends) < 3 || !slices.Equal(ends[0].Saved, []string{key}) || ends[2].At.Sub(began) >= time.Second {
					t.Fatalf("the daemon got the ends %+v, want those of three turns in the same second, and the report %s with the first one", ends, key)
				}
				if slices.Contains(ends[2].Saved, key) {
					t.Fatalf("the work of the third turn is lost: the report %s of the first turn counts for it too, after the restart", key)
				}
				if !slices.Equal(ends[2].Saved, own) {
					t.Fatalf("the third turn saved the reports %q, and its end names %q", own, ends[2].Saved)
				}
				pass(time.Minute)
				times := 0
				for _, end := range r.daemon.ends() {
					for _, saved := range end.Saved {
						if slices.Contains(own, saved) {
							times++
						}
					}
				}
				if times != len(own) {
					t.Fatalf("the report of the third turn is in %d ends, want one", times)
				}
				if goesOn := len(r.prompts()) == 4; goesOn == tc.saves {
					t.Fatalf("the third turn saved a report: %t, and its work goes on: %t, with the prompts %q", tc.saves, goesOn, r.prompts())
				}
			})
		})
	}
}

func TestKeyStaysWithATurnThatTheJournalForgot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var keys []string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() != "The second." {
				keys = append(keys, r.save(report()))
			}
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "The first.").next()
		synctest.Wait()
		first := r.daemon.ends()[0].Turn
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		fillWithConfirmedEnds(t, r)
		r.runs--
		r.launch()
		r.turn("m2", "The second.").next()
		synctest.Wait()
		kept, err := r.readJournal()
		if err != nil {
			t.Fatal(err)
		}
		if err := kept.Confirm(first); !errors.Is(err, journal.ErrUnknownTurn) {
			t.Fatal("the journal still has the end of the first turn, so this test shows nothing")
		}
		r.turn("m3", "The third.").next()
		synctest.Wait()
		ends := r.daemon.ends()
		if len(ends) != 3 || !slices.Equal(ends[0].Saved, keys[:1]) || len(ends[1].Saved) != 0 || !slices.Equal(ends[2].Saved, keys[1:]) {
			t.Fatalf("the first and the third turn saved the reports %q, and the daemon got the ends %+v", keys, ends)
		}
	})
}

func fillWithConfirmedEnds(t *testing.T, r *rig) {
	t.Helper()
	path := filepath.Join(r.settings.Journal, "state.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]json.RawMessage
	var ends []journal.End
	if err := errors.Join(json.Unmarshal(data, &state), json.Unmarshal(state["ends"], &ends)); err != nil {
		t.Fatal(err)
	}
	for number := range uint64(1000) {
		ends = append(ends, journal.End{
			Turn: uuid.NewString(), Number: number + 1, Conversation: "another one", Run: r.settings.Run, At: time.Now(), Confirmed: true,
			Ending: journal.Ending{Reason: launcherwire.EndReasonCompleted},
		})
	}
	if state["ends"], err = json.Marshal(ends); err == nil {
		data, err = json.Marshal(state)
	}
	if err := errors.Join(err, os.WriteFile(path, data, 0o600)); err != nil {
		t.Fatal(err)
	}
}

func TestUnreadableRequestAcrossARestart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var log logged
		r.settings.Log = slog.New(slog.NewTextHandler(&log, nil))
		var key string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "The first." {
				key = r.save(report())
				if err := os.WriteFile(filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix), []byte("{"), 0o600); err != nil {
					t.Error(err)
				}
			}
			return agentruntest.Outcome{}
		}
		r.daemon.down = true
		r.launch()
		var turns []string
		for _, message := range []string{"The first.", "The second."} {
			turns = append(turns, r.turn(message, message).next().(launcherwire.TurnStarted).Turn)
			pass(time.Minute)
		}
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.daemon.set(func(d *daemon) { d.down, d.answer = false, agentrun.StartAnswer{Launch: firstLaunch} })
		before := len(log.String())
		r.launch()
		pass(time.Minute)
		wantPrompts(t, r, "The first.", "The second.", r.savedPath(key))
		turns = append(turns, r.daemon.ends()[2].Turn, r.turn("The third.", "The third.").next().(launcherwire.TurnStarted).Turn)
		pass(time.Minute)
		if answer, may := r.startTask().(launcherwire.MayStart); !may {
			t.Fatalf("got the answer %+v, want may-start: the agent has heard that nobody can read its report", answer)
		}
		var got []string
		for _, end := range r.daemon.ends() {
			got = append(got, end.Turn)
		}
		if !slices.Equal(got, turns) {
			t.Fatalf("the daemon got the ends of the turns %q, want each once and in order: %q", got, turns)
		}
		if saved := r.daemon.ends()[0].Saved; !slices.Equal(saved, []string{key}) {
			t.Fatalf("the first end names the saved requests %q, want %s", saved, key)
		}
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		if logged := log.String()[before:]; !strings.Contains(logged, "level=ERROR") || !strings.Contains(logged, "key="+key) {
			t.Fatalf("the log does not say that the request %s cannot be read:\n%s", key, logged)
		}
	})
}

func TestUnreadableReportHoldsTheTaskBack(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(*testing.T, *rig, string) (repair func() error){
		"a file that is no request": func(t *testing.T, r *rig, key string) func() error {
			path := filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data[:len(data)/2], 0o600); err != nil {
				t.Fatal(err)
			}
			return func() error { return os.WriteFile(path, data, 0o600) }
		},
		"a directory that cannot be read": func(_ *testing.T, r *rig, _ string) func() error { return r.hideSaved() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						turn.Until(finish)
					}
					return agentruntest.Outcome{}
				}
				r.daemon.answer = agentrun.StartAnswer{Launch: firstLaunch}
				r.daemon.dispatchAway(true)
				r.launch()
				answer := r.turn("m1", "Do it.").next()
				if _, started := answer.(launcherwire.TurnStarted); !started {
					t.Fatalf("the work turn did not start: %+v", answer)
				}
				repair := spoil(t, r, r.save(report()))
				r.daemon.dispatchAway(false)
				if answer, waits := r.startTask().(launcherwire.MustWait); !waits || answer.Reason == "" || r.daemon.asked != 0 {
					t.Fatalf("the agent may start its finished work again: a saved report could not be read, and the runner took that as no report (the daemon was asked %d times)", r.daemon.asked)
				}
				if err := repair(); err != nil {
					t.Fatal(err)
				}
				close(finish)
				pass(time.Minute)
				if _, may := r.startTask().(launcherwire.MayStart); !may {
					t.Fatal("the agent may not start after its report has an answer, or after it heard that nobody can read the report")
				}
			})
		})
	}
}

func TestUnreadableReportStaysWithItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var path string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() != "Do it." {
				return agentruntest.Outcome{}
			}
			path = r.savedPath(r.save(report()))
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Error(err)
			}
			return agentruntest.Overloaded()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", path)
		if ends := r.daemon.ends(); len(ends) != 2 || len(ends[0].Saved) != 1 || len(ends[1].Saved) != 0 {
			t.Fatalf("a turn saved a report that cannot be read, and the daemon got the ends %+v, want the report with its own turn only", ends)
		}
	})
}

func TestWaitIsDeclaredOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var answer launcherwire.DeclareWaitAnswer
		var key string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			key = r.save(wait())
			answer = r.declareWait(key)
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		if answered, ok := answer.(launcherwire.WaitAnswered); !ok || answered.Status != 201 || answered.Body != `{"declared":true}` {
			t.Fatalf("got the answer %+v, want Dispatch's", answer)
		}
		if len(r.daemon.waits) != 1 {
			t.Fatalf("the daemon got the wait %d times, want once", len(r.daemon.waits))
		}
		if files, err := os.ReadDir(r.settings.Saved); err != nil || len(files) != 0 {
			t.Fatalf("the files %v of the finished wait are left (%v)", files, err)
		}
	})
}

func TestWaitWithoutAnAnswerIsSavedAndComesAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.set(func(d *daemon) { d.down = true })
		key := r.save(wait())
		if answer, saved := r.declareWait(key).(launcherwire.WaitSaved); !saved {
			t.Fatalf("got the answer %+v, want saved", answer)
		}
		r.daemon.set(func(d *daemon) { d.down = false })
		pass(5 * time.Minute)
		if _, err := os.Stat(filepath.Join(r.settings.Saved, key+launcherwire.SavedAnswerSuffix)); err != nil {
			t.Fatalf("the wait has no answer after the daemon came back: %v", err)
		}
		r.turn("m1", "Do it.").next()
		pass(time.Minute)
		if ends := r.daemon.ends(); len(ends) != 1 || !slices.Equal(ends[0].Saved, []string{key}) {
			t.Fatalf("the wait %s was saved while no turn ran, and no end carries its key: %+v", key, ends)
		}
		if _, err := os.Stat(filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the declared wait is still on the disk after an end carried it: %v", err)
		}
	})
}

func TestUnknownWaitIsRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		for _, key := range []string{"8e6bf817-2eff-481a-a548-19e2b661c673", "../journal/journal", r.save(report())} {
			if answer, ok := r.declareWait(key).(launcherwire.WaitAnswered); !ok || answer.Status != 404 {
				t.Errorf("the key %s got the answer %+v, want 404", key, answer)
			}
		}
	})
}
