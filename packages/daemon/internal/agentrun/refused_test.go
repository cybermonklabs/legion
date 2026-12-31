package agentrun_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	replaced = `{"code":"RUN_REPORT_CONFLICT","error":"the task was replaced"}`
	accepted = `{"id":"r2","status":"accepted"}`
	lost     = `{"code":"RUN_REPORT_CONFLICT","error":"this submission already holds different report facts"}`
)

func (r *rig) savedPath(key string) string {
	return filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix)
}

func (r *rig) keeps(key string) bool {
	_, err := os.Stat(r.savedPath(key))
	return err == nil
}

func (r *rig) savesIn(text string, finish <-chan struct{}) (key *string) {
	key = new(string)
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		switch turn.Text() {
		case text:
			*key = r.save(report())
		case "The long one.":
			turn.Until(finish)
		}
		return agentruntest.Outcome{}
	}
	return key
}

func TestTheAgentHearsOnceWhyItsReportWasRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		key := r.savesIn("Do it.", nil)
		r.daemon.refusal = replaced
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "the task was replaced")
		if told := r.prompts()[1]; !strings.Contains(told, "RUN_REPORT_CONFLICT") || !strings.Contains(told, r.savedPath(*key)) {
			t.Fatalf("the agent heard %q, want the reason and the file of its report", told)
		}
		if !r.keeps(*key) {
			t.Fatal("the refused report is gone, and no other report of the attempt counts")
		}
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		pass(time.Hour)
		if prompts := r.prompts(); len(prompts) != 2 {
			t.Fatalf("the agent heard of its refused report again after a restart: %q", prompts)
		}
	})
}

func TestTheAgentHearsOfARefusalOnlyAfterTheTurnThatRuns(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lasts time.Duration
		dies  bool
	}{
		"in one run":                          {lasts: time.Hour},
		"when the launcher dies in that turn": {lasts: time.Hour, dies: true},
		"when the launcher dies in that turn after eight days": {lasts: 8 * 24 * time.Hour, dies: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				finish := make(chan struct{})
				r.savesIn("Do it.", finish)
				r.daemon.answer = agentrun.StartAnswer{Launch: firstLaunch}
				r.daemon.dispatchAway(true)
				r.launch()
				r.turn("m1", "Do it.").next()
				r.turn("m2", "The long one.").next()
				r.daemon.set(func(d *daemon) { d.noReport, d.refusal = false, replaced })
				pass(tc.lasts)
				wantPrompts(t, r, "Do it.", "The long one.")
				if answer, waits := r.startTask().(launcherwire.MustWait); !waits {
					t.Fatalf("got the answer %+v, want wait: the agent does not know yet that its report was refused, and would do the work again", answer)
				}
				want := []string{"Do it.", "The long one.", "the task was replaced"}
				if tc.dies {
					r.dies()
					want = []string{"Do it.", "The long one.", "", "the task was replaced"}
				} else {
					close(finish)
				}
				pass(time.Hour)
				wantPrompts(t, r, want...)
				if answer, may := r.startTask().(launcherwire.MayStart); !may {
					t.Fatalf("got the answer %+v, want may-start: the agent has heard of the refusal", answer)
				}
			})
		})
	}
}

func TestTheAgentMayStartInTheTurnThatTellsItOfTheRefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var answer launcherwire.StartTaskAnswer
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				r.save(report())
			} else {
				answer = r.startTask()
			}
			return agentruntest.Outcome{}
		}
		r.daemon.answer, r.daemon.refusal = agentrun.StartAnswer{Launch: firstLaunch}, replaced
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		if _, may := answer.(launcherwire.MayStart); !may {
			t.Fatalf("got the answer %+v in the turn that tells of the refusal, want may-start", answer)
		}
	})
}

func TestARefusedReportStaysUntilAnotherOneOfItsAttemptCounts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var refused, counts string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				refused = r.save(report())
			} else {
				r.daemon.set(func(d *daemon) { d.refusal, d.receipt = "", accepted })
				counts = r.save(report())
			}
			return agentruntest.Outcome{}
		}
		r.daemon.refusal = replaced
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		if len(r.prompts()) != 2 || counts == "" || r.keeps(refused) || r.keeps(counts) {
			t.Fatalf("after %d prompts, the refused report is kept: %t, and the one that counts: %t, want neither", len(r.prompts()), r.keeps(refused), r.keeps(counts))
		}
	})
}

func (r *rig) refusesInTheCommand(key string) { r.answersInTheCommand(key, replaced) }

func (r *rig) answersInTheCommand(key, body string) {
	r.t.Helper()
	answer, err := json.Marshal(launcherwire.SavedAnswer{Status: http.StatusConflict, Body: body, At: time.Now().UTC()})
	path := strings.TrimSuffix(r.savedPath(key), launcherwire.SavedRequestSuffix) + launcherwire.SavedAnswerSuffix
	if err := errors.Join(err, os.WriteFile(path, answer, 0o600)); err != nil {
		r.t.Error(err)
	}
}

func TestTheAgentHearsNoMoreOfARefusalThatItsCommandAndTheLauncherBothGot(t *testing.T) {
	t.Parallel()
	for name, commandLast := range map[string]bool{"the command first": false, "the launcher first": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var key string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						key = r.save(report())
						r.startTask()
						if commandLast {
							time.Sleep(time.Millisecond)
							r.refusesInTheCommand(key)
						}
					}
					return agentruntest.Outcome{}
				}
				r.daemon.refusal = replaced
				if !commandLast {
					r.daemon.onReport = func() { r.refusesInTheCommand(key) }
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(time.Hour)
				wantPrompts(t, r, "Do it.")
			})
		})
	}
}

func TestARefusalThatCannotGoOutHoldsNoOtherOneBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var keys []string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			keys = slices.Sorted(slices.Values([]string{r.save(report()), r.save(report())}))
			for _, key := range keys {
				r.refusesInTheCommand(key)
			}
			r.daemon.set(func(d *daemon) { d.unsent = keys[0] })
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		heard := map[string]int{}
		for _, sent := range r.daemon.reports {
			for _, key := range keys {
				if strings.Contains(sent, key) {
					heard[key]++
				}
			}
		}
		if heard[keys[0]] < 2 || heard[keys[1]] != 1 {
			t.Fatalf("the launcher sent the refusals %v times, want the one that cannot go out again and again, and the other one once", heard)
		}
	})
}

func TestARefusalIsNotFinalBeforeTheJournalOwesItToTheAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		finish := make(chan struct{})
		key := r.savesIn("Do it.", finish)
		r.daemon.dispatchAway(true)
		r.daemon.refusal = replaced
		r.launch()
		r.turn("m1", "Do it.").next()
		r.turn("m2", "The long one.").next()
		pass(time.Minute)
		back := r.journalAway()
		r.daemon.dispatchAway(false)
		pass(time.Hour)
		answer := strings.TrimSuffix(r.savedPath(*key), launcherwire.SavedRequestSuffix) + launcherwire.SavedAnswerSuffix
		if _, err := os.Stat(answer); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the refusal is final (%v), and after a crash nobody would tell the agent", err)
		}
		back()
		close(finish)
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "The long one.", "the task was replaced")
	})
}

func TestTheDaemonHearsOnceOfARefusalThatOnlyTheCommandGot(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ corrected, ends, unsaved bool }{
		"and no other report counts":                           {},
		"and the next report counts":                           {corrected: true},
		"and the agent ends while the daemon is away":          {ends: true},
		"and the agent ends in a turn that no journal can end": {ends: true, unsaved: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var refused, next string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() != "Do it." {
						return agentruntest.Outcome{}
					}
					refused = r.save(report())
					r.refusesInTheCommand(refused)
					if tc.corrected {
						next = r.save(report())
					}
					return agentruntest.Outcome{}
				}
				r.daemon.receipt, r.daemon.down = accepted, tc.ends
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(time.Hour)
				r.turn("m2", "The next one.").next()
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "The next one.")
				if tc.unsaved {
					defer r.journalAway()()
					r.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Outcome{} })
				}
				if tc.ends {
					r.host.die()
					pass(time.Hour)
					if !r.goesOn() {
						t.Fatal("the launcher ended, and nobody told the daemon of the refusal")
					}
					r.daemon.set(func(d *daemon) { d.down, d.reports = false, nil })
					pass(time.Hour)
				}
				var heard []string
				for _, sent := range r.daemon.reports {
					var said struct {
						Kind, Answer string
						Status       int
						Report       struct{ Key string }
					}
					if err := json.Unmarshal([]byte(sent), &said); err != nil {
						t.Fatal(err)
					}
					if said.Kind == "refused" && said.Status == http.StatusConflict && said.Answer == replaced {
						heard = append(heard, said.Report.Key)
					}
				}
				if len(heard) != 1 || heard[0] != refused || r.goesOn() == tc.ends {
					t.Fatalf("the daemon heard of the refusals %q in %q, and the launcher goes on: %t; want one of the report %s", heard, r.daemon.reports, r.goesOn(), refused)
				}
				if tc.corrected && (r.keeps(refused) || r.keeps(next)) {
					t.Fatalf("the refused report is kept: %t, and the one that counts: %t, want neither", r.keeps(refused), r.keeps(next))
				}
			})
		})
	}
}

func TestNobodyHearsOfAReportThatLostToACorrectionBeforeTheOtherReceiptCame(t *testing.T) {
	t.Parallel()
	for name, command := range map[string]bool{"the launcher got the refusal": false, "the command got the refusal": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var key string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						key = r.save(report())
						if command {
							r.answersInTheCommand(key, lost)
						}
					}
					return agentruntest.Outcome{}
				}
				if command {
					r.daemon.receipt = accepted
				} else {
					r.daemon.refusal = lost
				}
				r.launch()
				r.turn("m1", "Do it.").next()
				pass(time.Hour)
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				r.launch()
				pass(time.Hour)
				wantPrompts(t, r, "Do it.")
				for _, sent := range r.daemon.reports {
					if refused, ok := shimwire.ReadRefusedReport(json.RawMessage(sent)); ok {
						t.Fatalf("the daemon heard of the refusal of %s, which another report of its launch counts for", refused.Report.Key)
					}
				}
				if r.keeps(key) {
					t.Fatalf("the report %s that lost to another report of its launch is kept", key)
				}
			})
		})
	}
}

func TestAReportThatNobodyCanReadIsToldAndHoldsNothingBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var key string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				key = r.save(report())
				if err := os.WriteFile(r.savedPath(key), []byte("{"), 0o600); err != nil {
					t.Error(err)
				}
			}
			return agentruntest.Outcome{}
		}
		r.daemon.answer = agentrun.StartAnswer{Launch: firstLaunch}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		if len(r.daemon.reports) != 1 {
			t.Fatalf("the daemon heard %d times of the file that nobody can read, want once: %q", len(r.daemon.reports), r.daemon.reports)
		}
		var told struct{ Kind, File, Error string }
		if err := json.Unmarshal([]byte(r.daemon.reports[0]), &told); err != nil || told.Kind != "unreadable" || told.File != r.savedPath(key) || told.Error == "" {
			t.Fatalf("the daemon heard %s, want the file %s and why nobody can read it", r.daemon.reports[0], r.savedPath(key))
		}
		wantPrompts(t, r, "Do it.", r.savedPath(key))
		if answer, may := r.startTask().(launcherwire.MayStart); !may {
			t.Fatalf("got the answer %+v, want may-start: the file will never be read, and the agent and the architect know it", answer)
		}
		if !r.keeps(key) {
			t.Fatal("the file that nobody could read is gone")
		}
	})
}
