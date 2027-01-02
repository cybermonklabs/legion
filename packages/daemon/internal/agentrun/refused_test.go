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

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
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
		v := r.view("watch")
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "the task was replaced")
		if told := r.prompts()[1]; !strings.Contains(told, "RUN_REPORT_CONFLICT") || !strings.Contains(told, r.savedPath(*key)) {
			t.Fatalf("the agent heard %q, want the reason and the file of its report", told)
		}
		v.mu.Lock()
		lines := slices.Clone(v.lines)
		v.mu.Unlock()
		if !slices.Contains(lines, "in from legion: "+r.prompts()[1]) {
			t.Fatalf("a client saw %q, want the message about the refusal from Legion", lines)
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
				r.wrap = answersAtOnce
				finish := make(chan struct{})
				r.savesIn("Do it.", finish)
				r.daemon.dispatchAway(true)
				r.launch()
				r.turn("m1", "Do it.").next()
				r.turn("m2", "The long one.").next()
				r.daemon.set(func(d *daemon) { d.away, d.refusal = nil, replaced })
				pass(tc.lasts)
				wantPrompts(t, r, "Do it.", "The long one.")
				want := []string{"Do it.", "The long one.", "the task was replaced"}
				if tc.dies {
					r.dies()
					want = []string{"Do it.", "The long one.", "", "the task was replaced"}
				} else {
					close(finish)
				}
				pass(time.Hour)
				wantPrompts(t, r, want...)
			})
		})
	}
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

func (r *rig) refusesInTheCommand(key string) {
	r.t.Helper()
	answer, err := json.Marshal(launcherwire.SavedAnswer{Status: http.StatusConflict, Body: replaced, At: time.Now().UTC()})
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
						if commandLast {
							time.Sleep(3 * time.Minute)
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

func TestTheAgentHearsNotToReportAgainWhenDispatchHoldsOtherFactsOfItsLaunch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		key := r.savesIn("Do it.", nil)
		r.daemon.refusal = lost
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "already holds another report of the same launch")
		told := r.prompts()[1]
		for _, want := range []string{"do not send this report again", r.savedPath(*key), "already holds different report facts"} {
			if !strings.Contains(told, want) {
				t.Errorf("the agent heard %q, want it to name %q", told, want)
			}
		}
		for _, wrong := range []string{"report again.", "your architect hears"} {
			if strings.Contains(told, wrong) {
				t.Errorf("the agent heard %q, which says %q although Dispatch keeps the report of the launch that it holds", told, wrong)
			}
		}
	})
}

func TestTheAgentHearsOfARefusedCorrectionAlsoWhenTheReportThatItCorrectsCounts(t *testing.T) {
	t.Parallel()
	const invalid = `{"code":"RUN_REPORT_INVALID","error":"a fail names the checks that failed"}`
	for name, refused := range map[string]bool{"Dispatch takes the correction": false, "Dispatch refuses the correction for what it says": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var first, correction, taken string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						r.daemon.set(func(*daemon) { first, correction = r.save(report()), r.save(report()) })
					}
					return agentruntest.Outcome{}
				}
				r.daemon.answerReport = func(saved launcherwire.SavedReport) (int, string, error) {
					switch {
					case refused && saved.Key == correction:
						return http.StatusBadRequest, invalid, nil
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
				r.daemon.dispatchAway(false)
				pass(time.Hour)
				counts, heard := correction, []string{"Do it."}
				if refused {
					counts, heard = first, append(heard, "a fail names the checks that failed")
				}
				r.daemon.set(func(*daemon) {
					if taken != counts {
						t.Errorf("Dispatch took the report %s, want %s: the correction goes out first", taken, counts)
					}
				})
				wantPrompts(t, r, heard...)
				if refused && (!strings.Contains(r.prompts()[1], r.savedPath(correction)) || !r.keeps(correction)) {
					t.Fatalf("the agent heard %q, want the file of the refused correction, which stays: %t", r.prompts()[1], r.keeps(correction))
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
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		if len(r.daemon.reports) != 0 {
			t.Fatalf("the file that nobody can read was sent: %q", r.daemon.reports)
		}
		wantPrompts(t, r, "Do it.", r.savedPath(key))
		if !r.keeps(key) {
			t.Fatal("the file that nobody could read is gone")
		}
	})
}

// A compaction after the stop changes nothing: the launcher halts until the next turn of a prompt that asks the model.
func TestTheAgentHearsOfNoRefusalBetweenAPersonsStopAndTheNextTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ away, compacts bool }{
		"the refusal comes in the turn":                     {},
		"the refusal comes after the stop":                  {away: true},
		"the refusal comes after the stop and a compaction": {away: true, compacts: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if strings.HasPrefix(turn.Text(), "/compact") {
						turn.Compaction("completed")
						return agentruntest.Outcome{}
					}
					turn.Show()
					if turn.Text() == "Do it." {
						r.save(report())
						return turn.Hold()
					}
					return agentruntest.Outcome{}
				}
				r.daemon.refusal = replaced
				r.launch()
				r.daemon.dispatchAway(tc.away)
				turn := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted).Turn
				pass(5 * time.Minute)
				r.stopTurn(turn).next()
				pass(time.Minute)
				before := []string{"Do it."}
				if tc.compacts {
					r.compact()
					pass(time.Minute)
					before = append(before, "/compact")
				}
				r.daemon.dispatchAway(false)
				pass(time.Hour)
				wantPrompts(t, r, before...)
				r.turn("m2", "Go on.").next()
				pass(time.Hour)
				wantPrompts(t, r, append(before, "Go on.", "the task was replaced")...)
			})
		})
	}
}

func TestATurnAboutARefusalThatFailsHasOnlyTheNewTriesOfATurn(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]*acp.RequestError{"before the program takes the prompt": agentruntest.Overloaded().Error, "in the turn": nil} {
		for between, usage := range map[string]bool{"": false, ", and /usage between the tries": true} {
			t.Run(name+between, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t)
					r.agent.Commands, r.agent.Local = []string{"usage"}, []string{"usage"}
					fails := false
					r.agent.Refuse = func(prompt string) *acp.RequestError {
						if fails && prompt != "/usage" {
							return refused
						}
						return nil
					}
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Show()
						if fails {
							return agentruntest.Overloaded()
						}
						if turn.Text() == "Do it." {
							for range r.settings.NewTries + 2 {
								r.save(report())
							}
						}
						return agentruntest.Outcome{}
					}
					r.daemon.refusal = replaced
					r.launch()
					r.daemon.dispatchAway(true)
					r.turn("m1", "Do it.").next()
					pass(time.Minute)
					fails = true
					r.daemon.dispatchAway(false)
					got := -1
					if usage {
						pass(time.Minute)
						r.turn("m-usage", "/usage").next()
						got--
					}
					pass(24 * time.Hour)
					if got, most := got+len(r.prompts()), 1+r.settings.NewTries; got <= 0 || got > most {
						t.Fatalf("every turn fails, and in a day %d turns told of the refused reports, want at least one and at most %d", got, most)
					}
				})
			})
		}
	}
}

func TestTheAgentHearsOfARefusalWhoseTurnFailedWithANewReport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		told := 0
		r.agent.Refuse = func(prompt string) *acp.RequestError {
			if !strings.Contains(prompt, "the task was replaced") {
				return nil
			}
			if told++; told > 1 {
				return nil
			}
			other := report()
			other.Attempt = "a2"
			r.daemon.set(func(d *daemon) { d.refusal, d.receipt = "", accepted })
			r.save(other)
			return agentruntest.Overloaded().Error
		}
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				r.save(report())
			}
			return agentruntest.Outcome{}
		}
		r.daemon.refusal = replaced
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(24 * time.Hour)
		wantPrompts(t, r, "Do it.", "the task was replaced", "the task was replaced")
	})
}
