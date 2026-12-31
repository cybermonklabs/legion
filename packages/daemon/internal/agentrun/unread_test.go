package agentrun_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const (
	pointing = "What came in before this message, at the very end of your turn"
	newTry   = "This is a new try."
)

// The message is in the conversation after the last request of its turn. It gets one turn, unless the next turn
// answered a request that had it. It does not matter whether the launcher finds the message before that turn begins.
func TestAnUnreadMessageGetsOneTurnUnlessTheNextTurnAnswered(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		takes  time.Duration
		tries  int
		failed int
		want   []string
	}{
		"it fails at once":                      {failed: 1, want: []string{"Go on.", pointing}},
		"it fails after 10 seconds":             {failed: 1, takes: 10 * time.Second, want: []string{"Go on.", pointing}},
		"it fails after a minute":               {failed: 1, takes: time.Minute, want: []string{"Go on.", pointing}},
		"each new try fails":                    {failed: 3, tries: 2, want: []string{"Go on.", newTry, newTry, pointing}},
		"a new try answers":                     {failed: 2, tries: 2, want: []string{"Go on.", newTry, newTry}},
		"it answers at once":                    {want: []string{"Go on."}},
		"it answers after a minute":             {takes: time.Minute, want: []string{"Go on."}},
		"the pointing turn fails for good":      {failed: 4, tries: 2, want: []string{"Go on.", newTry, newTry, pointing}},
		"both fail for good, without a new try": {failed: 2, want: []string{"Go on.", pointing}},
		"both take a minute and fail for good":  {failed: 2, takes: time.Minute, want: []string{"Go on.", pointing}},
	} {
		for _, found := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, found before: %t", name, found), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t)
					r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, tc.tries
					r.launch()
					failed := 0
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Show()
						if turn.Text() == "Do it." {
							text := <-turn.Steers()
							time.Sleep(10 * time.Millisecond)
							return agentruntest.Outcome{Late: []string{text}}
						}
						time.Sleep(tc.takes)
						if failed++; failed <= tc.failed {
							return agentruntest.Overloaded()
						}
						return agentruntest.Outcome{}
					}
					v := r.viewAs(ana, "write")
					r.turn("m-1", "Do it.").next()
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					if found {
						pass(300 * time.Millisecond)
						v.wantStates("m-81", "saved")
					} else {
						pass(20 * time.Millisecond)
						v.wantStates("m-81")
					}
					v.prompt("m-82", "Go on.")
					pass(5 * time.Hour)
					v.wantStates("m-81", "saved")
					want := append([]string{"Do it."}, tc.want...)
					wantPrompts(t, r, want...)
					if slices.Contains(tc.want, pointing) && failed == tc.failed {
						wantMarks(t, r, "m-81")
					}
					failed = tc.failed
					v.prompt("m-83", "And now?")
					pass(5 * time.Hour)
					wantPrompts(t, r, append(want, "And now?")...)
					wantShown(t, r, "Use main.", 1)
					wantMarks(t, r)
				})
			})
		}
	}
}

// wantMarks checks the messages that a launcher after this one would find unread in the journal.
func wantMarks(t *testing.T, r *rig, want ...string) {
	t.Helper()
	kept, err := r.readJournal()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = kept.Close() }()
	got, _ := kept.Unread()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("the journal says that %q are unread, want %q", got, want)
	}
}

// Two messages of clients and the result of a job wait together, and no turn answers.
func TestOneTurnPointsToMessagesAndAResultTogether(t *testing.T) {
	t.Parallel()
	for _, tries := range []int{0, 2} {
		t.Run(fmt.Sprintf("%d new tries", tries), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := scripted(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, tries
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch turn.Text() {
					case "Do it.":
						return agentruntest.Outcome{Late: []string{<-turn.Steers(), <-turn.Steers(), <-turn.Steers()}}
					case "And now?":
						return agentruntest.Outcome{}
					}
					return agentruntest.Overloaded()
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				r.jobEnds("job:call_1", result)
				v.steer("m-82", "Use it now.", legionacp.OutcomeInjected)
				pass(5 * time.Hour) // no turn failed before, so the pointing turn has all its new tries
				want := append([]string{"Do it.", pointing}, slices.Repeat([]string{newTry}, tries)...)
				wantPrompts(t, r, want...)
				wantMarks(t, r, "job:call_1", "m-81", "m-82")
				v.prompt("m-83", "And now?")
				pass(5 * time.Hour)
				wantPrompts(t, r, append(want, "And now?")...)
				wantMarks(t, r)
				wantHeld(t, r)
				for _, text := range []string{"Use main.", "Use it now.", result} {
					wantShown(t, r, text, 1)
				}
			})
		})
	}
}

// The next turn begins and answers at each moment of the launcher's wait, between two looks or during one. The message has
// it then, or the pointing turn came first.
func TestATurnThatAnswersDuringTheWaitTakesThePointingTurnAway(t *testing.T) {
	t.Parallel()
	for _, during := range []bool{false, true} {
		for at := time.Duration(0); at <= 4*time.Second; at += 100 * time.Millisecond {
			t.Run(fmt.Sprintf("after %s, during a look %t", at, during), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r, s := scripted(t)
					r.agent.Steering, r.agent.Unshown = true, true
					var due, came atomic.Bool
					v := new(viewer)
					asks := func() {
						v.write(map[string]any{"id": 99, "method": acp.AgentMethodSessionPrompt, "params": written(v, "m-82", "Go on.", nil)})
					}
					s.looked = func() {
						if due.CompareAndSwap(true, false) {
							go asks()
							time.Sleep(10 * time.Millisecond)
						}
					}
					r.launch()
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Show()
						switch {
						case turn.Text() == "Do it.":
							return agentruntest.Outcome{Late: []string{<-turn.Steers()}}
						case turn.Text() == "Go on.":
							came.Store(true)
						case came.Load():
							t.Errorf("a turn begins with %q after the one that answered", turn.Text())
						}
						return agentruntest.Outcome{}
					}
					v = r.viewAs(ana, "write")
					r.turn("m-1", "Do it.").next()
					v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
					pass(at)
					if during {
						due.Store(true)
					} else {
						asks()
					}
					pass(time.Hour)
					wantShown(t, r, "Use main.", 1)
					wantMarks(t, r)
				})
			})
		}
	}
}

// The launcher dies while the message is unread. The next one gives it its turn, and gives it once.
func TestAnUnreadMessageGetsOneTurnOverRestarts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		next  string
		waits time.Duration
		slow  bool
		fails bool
		want  []string
	}{
		"right after the row, and a slow start":         {waits: 300 * time.Millisecond, slow: true, want: []string{pointing}},
		"right after the row":                           {waits: 300 * time.Millisecond, want: []string{pointing}},
		"in the next turn":                              {next: "Go on.", waits: 10 * time.Second, want: []string{"Go on.", "was interrupted"}},
		"in the next turn, and the one after fails":     {next: "Go on.", waits: 10 * time.Second, fails: true, want: []string{"Go on.", "was interrupted", pointing}},
		"in the pointing turn":                          {waits: 10 * time.Second, want: []string{pointing, "was interrupted"}},
		"in the pointing turn, and the one after fails": {waits: 10 * time.Second, fails: true, want: []string{pointing, "was interrupted", pointing}},
		"after the pointing turn answered":              {waits: 2 * time.Minute, want: []string{pointing}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
				r.launch()
				var died bool
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch {
					case turn.Text() == "Do it.":
						return agentruntest.Outcome{Late: []string{<-turn.Steers()}}
					case !died:
						select {
						case <-time.After(time.Minute):
						case <-turn.Done():
						}
					case tc.fails && !strings.HasPrefix(turn.Text(), pointing):
						return agentruntest.Overloaded()
					}
					return agentruntest.Outcome{}
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				if tc.next != "" {
					pass(300 * time.Millisecond)
					v.prompt("m-82", tc.next)
				}
				pass(tc.waits)
				died = true
				if tc.slow {
					ready := make(chan struct{})
					time.AfterFunc(10*time.Second, func() { close(ready) })
					r.agent.Hang = func() <-chan struct{} { return ready }
				}
				r.dies()
				pass(5 * time.Hour)
				wantPrompts(t, r, append([]string{"Do it."}, tc.want...)...)
				r.dies()
				pass(5 * time.Hour)
				wantPrompts(t, r, append([]string{"Do it."}, tc.want...)...)
				wantShown(t, r, "Use main.", 1)
				wantMarks(t, r)
			})
		})
	}
}

// The daemon stops a worker at its last failed try. The turn for the message is due then, or it runs, and the next launch
// starts it.
func TestAWorkerStoppedAtItsLastFailedTryReadsTheMessageAtItsNextLaunch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		waits time.Duration
		fails bool
		want  []string
	}{
		"before the pointing turn":                        {waits: time.Second, want: []string{pointing}},
		"before the pointing turn, which fails":           {waits: time.Second, fails: true, want: []string{pointing}},
		"in the pointing turn":                            {waits: 10 * time.Second, want: []string{pointing, "was interrupted"}},
		"in the pointing turn, and each turn fails after": {waits: 10 * time.Second, fails: true, want: []string{pointing, "was interrupted", pointing}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 1
				r.launch()
				var launched, calm bool
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch {
					case turn.Text() == "Do it.":
						return agentruntest.Outcome{Late: []string{<-turn.Steers()}}
					case !launched && strings.HasPrefix(turn.Text(), pointing):
						return turn.Hold()
					case !launched, tc.fails && !calm:
						return agentruntest.Overloaded()
					}
					return agentruntest.Outcome{}
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				v.prompt("m-82", "Go on.")
				for len(r.prompts()) < 3 {
					pass(100 * time.Millisecond)
				}
				pass(tc.waits)
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				launched = true
				r.launch()
				pass(5 * time.Hour)
				want := append([]string{"Do it.", "Go on.", newTry}, tc.want...)
				wantPrompts(t, r, want...)
				if tc.fails {
					wantMarks(t, r, "m-81")
				}
				calm = true
				r.viewAs(ana, "write").prompt("m-83", "And now?")
				pass(5 * time.Hour)
				wantPrompts(t, r, append(want, "And now?")...)
				wantMarks(t, r)
			})
		})
	}
}

// A person stops the turn after the message came into the conversation. No turn starts by itself then, over a
// compaction and a restart too. When the turn that the person starts fails for good, the message is as unread as before.
func TestAStopHoldsTheTurnForAnUnreadMessageUntilTheNextTurnEnded(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]bool{"the next turn answers": false, "the next turn fails": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if strings.HasPrefix(turn.Text(), "/compact") {
						return agentruntest.Outcome{}
					}
					turn.Show()
					switch {
					case turn.Text() == "Do it.":
						turn.ShowSteered(<-turn.Steers())
						return turn.Hold()
					case turn.Text() == "Go on." && fails:
						return agentruntest.Overloaded()
					}
					return agentruntest.Outcome{}
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(time.Minute)
				v.wantStates("m-81", "saved")
				v.stop(r.running())
				pass(time.Hour)
				r.compact()
				pass(time.Hour)
				v = afterRestart(t, r)
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "/compact")
				wantMarks(t, r, "m-81")
				v.prompt("m-82", "Go on.")
				pass(time.Hour)
				want := []string{"Do it.", "/compact", "Go on."}
				if fails {
					want = append(want, pointing)
				}
				wantPrompts(t, r, want...)
				wantMarks(t, r)
			})
		})
	}
}

// The result of a job is in the conversation, and the launcher dies before it finds it there. Nobody knows then whether
// the model read it. The turn after it fails for good, and exactly one turn points to the result.
func TestAResultInTheConversationThatADeadLauncherDidNotFindGetsOneTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tries                    int
		also, takes, lost, stops bool
		want                     []string
	}{
		"without a new try":                             {want: []string{"was interrupted", pointing}},
		"with new tries":                                {tries: 2, want: []string{"was interrupted", newTry, newTry, pointing}},
		"with an unread message of a client":            {also: true, want: []string{"was interrupted", pointing}},
		"the next turn has the word on the lost result": {takes: true, want: []string{"was interrupted", pointing}},
		"the one turn fails before its prompt is saved": {lost: true, want: []string{"was interrupted", pointing}},
		"a person stops the next turn":                  {stops: true, want: []string{"was interrupted"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := scripted(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, tc.tries
				r.launch()
				write := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if tc.lost && strings.HasPrefix(turn.Text(), pointing) {
						return agentruntest.Overloaded()
					}
					turn.Show()
					switch {
					case turn.Text() == "Do it.":
						if tc.also {
							turn.ShowSteered(<-turn.Steers())
						}
						text := <-turn.Steers()
						<-write
						turn.ShowSteered(text)
						return turn.Hold()
					case turn.Text() == "And now?":
						return agentruntest.Outcome{}
					case tc.stops:
						return turn.Hold()
					}
					failed := agentruntest.Overloaded()
					if tc.takes && len(r.prompts()) == 2 {
						failed.Late = []string{<-turn.Steers()}
					}
					return failed
				}
				var marks []string
				r.turn("m-1", "Do it.").next()
				if tc.also {
					marks = []string{"m-81"}
					r.viewAs(ana, "write").steer("m-81", "Use main.", legionacp.OutcomeInjected)
					pass(time.Minute)
				}
				r.jobEnds("job:call_1", result)
				pass(10 * time.Minute)
				close(write)
				synctest.Wait()
				wantShown(t, r, result, 1)
				wantHeld(t, r, "job:call_1")
				wantMarks(t, r, marks...)
				r.dies()
				pass(time.Minute)
				if tc.stops {
					r.viewAs(ana, "write").stop(r.running())
				}
				pass(5 * time.Hour)
				want := append([]string{"Do it."}, tc.want...)
				wantPrompts(t, r, want...)
				r.dies()
				pass(5 * time.Hour)
				wantPrompts(t, r, want...)
				if !tc.stops && !tc.lost {
					wantHeld(t, r)
					r.viewAs(ana, "write").prompt("m-82", "And now?")
					pass(5 * time.Hour)
					wantPrompts(t, r, append(want, "And now?")...)
				}
				wantShown(t, r, result, 1)
				wantMarks(t, r)
			})
		})
	}
}

// The program did not write the result of a job, and the turn failed for good. The model has the result with the next
// turn. No turn starts for it by itself, also when the launcher dies.
func TestAResultThatDidNotGetIntoAFailedTurnWaitsForTheNextOne(t *testing.T) {
	t.Parallel()
	for name, outcome := range map[string]string{"the program took it": legionacp.OutcomeInjected, "the program refused it": "failed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := scripted(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
				r.agent.Steered = func(string) string { return outcome }
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					time.Sleep(time.Minute)
					return agentruntest.Overloaded()
				}
				r.turn("m-1", "Do it.").next()
				r.jobEnds("job:call_1", result)
				pass(time.Hour)
				wantPrompts(t, r, "Do it.")
				r.dies()
				pass(5 * time.Hour)
				wantPrompts(t, r, "Do it.")
				wantHeld(t, r, "job:call_1")
			})
		})
	}
}

// Without the note in the journal, a launcher that dies then would not know that the conversation can have the result.
func TestAResultGoesIntoATurnOnlyAfterTheJournalHasIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := scripted(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.launch()
		var took atomic.Bool
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			text := <-turn.Steers()
			took.Store(true)
			turn.ShowSteered(text)
			return agentruntest.Outcome{}
		}
		r.turn("m-1", "Do it.").next()
		back := r.journalAway()
		r.jobEnds("job:call_1", result)
		pass(time.Minute)
		if took.Load() {
			t.Error("the program has the result, and the journal does not know it")
		}
		back()
		pass(time.Minute)
		wantShown(t, r, result, 1)
	})
}

// The launcher looks for a result only every two seconds when it waits for long, so it can find a message of a client
// first that came later. The one turn is for both, also when nobody could read the conversation for a minute after that.
func TestTheOneTurnWaitsForAResultThatTheLauncherStillLooksFor(t *testing.T) {
	t.Parallel()
	for i := range 40 {
		wait, away := time.Duration(i/2)*100*time.Millisecond, i%2 == 1
		t.Run(fmt.Sprintf("%s, away %t", wait, away), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					switch turn.Text() {
					case "And now?":
						return agentruntest.Outcome{}
					case "Do it.":
						failed := agentruntest.Overloaded()
						failed.Late = []string{<-turn.Steers(), <-turn.Steers()}
						return failed
					}
					return agentruntest.Overloaded()
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				r.jobEnds("job:call_1", result)
				pass(time.Minute + wait)
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(300 * time.Millisecond)
				s.unread.Store(away)
				pass(time.Minute)
				s.unread.Store(false)
				pass(5 * time.Hour)
				wantPrompts(t, r, "Do it.", pointing)
				wantMarks(t, r, "job:call_1", "m-81")
				v.prompt("m-82", "And now?")
				pass(5 * time.Hour)
				wantPrompts(t, r, "Do it.", pointing, "And now?")
				wantMarks(t, r)
				wantHeld(t, r)
			})
		})
	}
}

// The program names the prompt of a job's own turn and never writes it. The launcher looks for it as long as it lives, and
// the unread message still gets its turn.
func TestAResultWithoutARowOfItsOwnTurnHoldsNoUnreadMessage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, _ := scripted(t)
		r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				turn.Show()
				return agentruntest.Outcome{Late: []string{<-turn.Steers()}}
			}
			return agentruntest.Overloaded()
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(300 * time.Millisecond)
		v.wantStates("m-81", "saved")
		r.jobEnds("job:call_1", result)
		pass(5 * time.Hour)
		wantPrompts(t, r, "Do it.", result, pointing)
		wantMarks(t, r, "m-81")
	})
}

// The program died in a turn, and the next launch cannot save the start of the interrupted work. The turn for the unread
// message comes after that work, not in its place.
func TestThePointingTurnWaitsForTheInterruptedWork(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, s := scripted(t)
		r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			switch turn.Text() {
			case "Do it.":
				return agentruntest.Outcome{Late: []string{<-turn.Steers()}}
			case "Go on.":
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(300 * time.Millisecond)
		v.wantStates("m-81", "saved")
		s.unseen.Store(true)
		v.prompt("m-82", "Go on.")
		pass(time.Second)
		r.crash()
		own := false
		var back func()
		r.daemon.onChange = func(state agentrun.State) {
			own = own || state.Turn != ""
			if own && state.Turn == "" && back == nil {
				back = r.journalAway()
			}
		}
		looks, finish := r.wrap, make(chan struct{})
		r.worksFirst(finish)
		works := r.wrap
		r.wrap = func(program agentrun.Program) agentrun.Program { return looks(works(program)) }
		r.launch()
		close(finish)
		// Now the launcher tries the turn for the message again before it tries the interrupted work again.
		pass(time.Minute + 500*time.Millisecond)
		if back == nil {
			t.Fatal("the journal was there all the time, so this test shows nothing")
		}
		wantPrompts(t, r, "Do it.", "Go on.")
		back()
		pass(5 * time.Hour)
		wantPrompts(t, r, "Do it.", "Go on.", "was interrupted", pointing)
		wantMarks(t, r, "m-81")
	})
}

// The turn that points to the message can start only when the journal takes it, and only after looks that could read the
// conversation. Until then the launcher tries again, and the turn is still one.
func TestThePointingTurnWaitsForTheJournalAndForTheConversation(t *testing.T) {
	t.Parallel()
	for name, away := range map[string]func(*rig, *script) (back func()){
		"the journal": func(r *rig, _ *script) func() { return r.journalAway() },
		"the conversation": func(_ *rig, s *script) func() {
			s.unread.Store(true)
			return func() { s.unread.Store(false) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						return agentruntest.Outcome{Late: []string{<-turn.Steers()}}
					}
					return agentruntest.Overloaded()
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
				pass(300 * time.Millisecond)
				v.wantStates("m-81", "saved")
				back := away(r, s)
				pass(time.Minute)
				wantPrompts(t, r, "Do it.")
				back()
				pass(5 * time.Hour)
				wantPrompts(t, r, "Do it.", pointing)
				wantMarks(t, r, "m-81")
			})
		})
	}
}

// The launcher died after it saved who wrote a line, and before the journal had the proof. The turn had ended, so
// nothing else runs. The next launcher has the message as unread, and does not say that a result is lost.
func TestAMessageWithAWriterAndWithoutAProofIsUnread(t *testing.T) {
	t.Parallel()
	for name, id := range map[string]string{"a message of a client": "m-81", "the result of a job": "job:call_1"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := scripted(t)
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						return agentruntest.Outcome{Late: []string{<-turn.Steers()}}
					}
					return agentruntest.Overloaded()
				}
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				if id == "m-81" {
					v.steer(id, "Use main.", legionacp.OutcomeInjected)
				} else {
					r.jobEnds(id, result)
				}
				pass(300 * time.Millisecond)
				wantMarks(t, r, id)
				if err := r.end(); err != nil {
					t.Fatal(err)
				}
				takeProofAway(t, r, id)
				wantMarks(t, r)
				r.launch()
				pass(5 * time.Hour)
				wantPrompts(t, r, "Do it.", pointing)
				if prompt := r.prompts()[1]; strings.Contains(prompt, "may not have reached you") {
					t.Errorf("the turn says %q, and the conversation has the result", prompt)
				}
				wantMarks(t, r, id)
				wantHeld(t, r)
			})
		})
	}
}

// takeProofAway gives the journal the form from before the proof of this message. The job is held then.
func takeProofAway(t *testing.T, r *rig, id string) {
	t.Helper()
	path := filepath.Join(r.settings.Journal, "state.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]json.RawMessage
	var messages map[string]map[string]any
	if err := errors.Join(json.Unmarshal(data, &state), json.Unmarshal(state["messages"], &messages)); err != nil {
		t.Fatal(err)
	}
	if messages[id]["proof"] == nil || messages[id]["inside"] != true {
		t.Fatalf("the journal has %v for the message, want a proof and inside", messages[id])
	}
	delete(messages[id], "proof")
	delete(messages[id], "proof_turn")
	var held []journal.Held
	if strings.HasPrefix(id, "job:") {
		held = []journal.Held{{ID: id, Name: "a job", State: journal.HeldEnded}}
	} else {
		messages[id]["words"] = "a key of the words"
	}
	var failed [3]error
	state["messages"], failed[0] = json.Marshal(messages)
	state["held"], failed[1] = json.Marshal(held)
	data, failed[2] = json.Marshal(state)
	if err := errors.Join(append(failed[:], os.WriteFile(path, data, 0o600))...); err != nil {
		t.Fatal(err)
	}
}

// A message comes at the very end of the turn that points to an older one, and that turn fails for good. The newer
// message gets the one turn of its own. The older one had its turn, and gets no more.
func TestANewerMessageGetsItsOwnPointingTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, 0
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			failed := agentruntest.Overloaded()
			switch {
			case turn.Text() == "And now?":
				return agentruntest.Outcome{}
			case len(r.prompts()) < 3:
				failed.Late = []string{<-turn.Steers()}
			}
			return failed
		}
		v := r.viewAs(ana, "write")
		r.turn("m-1", "Do it.").next()
		v.steer("m-81", "Use main.", legionacp.OutcomeInjected)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.", pointing)
		v.steer("m-82", "Use it now.", legionacp.OutcomeInjected)
		pass(5 * time.Hour)
		wantPrompts(t, r, "Do it.", pointing, pointing)
		wantMarks(t, r, "m-81", "m-82")
		r.dies()
		pass(5 * time.Hour)
		wantPrompts(t, r, "Do it.", pointing, pointing)
		r.viewAs(ana, "write").prompt("m-83", "And now?")
		pass(5 * time.Hour)
		wantPrompts(t, r, "Do it.", pointing, pointing, "And now?")
		wantMarks(t, r)
	})
}

// model is a program's model in random orders. It keeps what each of its requests held: only an answered request read
// its messages. The orders come from the test, and the model decides when its turns fail and when a message that came
// into a running turn goes into the conversation.
type model struct {
	r      *rig
	opened string

	mu     sync.Mutex
	random *rand.Rand
	calm   bool
	read   map[string]bool
	own    map[string]bool
	points map[string]int
	runs   []string
	halted bool
}

func (m *model) one(of int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.random.IntN(of)
}

func (m *model) some(of ...time.Duration) time.Duration { return of[m.one(len(of))] }

// unread gives the messages of the test that the conversation shows and that no answered request held. A message with a
// turn of its own is none of them.
func (m *model) unread() (texts []string) {
	shown := m.r.agent.Shown(m.opened)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, text := range shown {
		if strings.HasPrefix(text, "Message ") && !m.read[text] && !m.own[text] {
			texts = append(texts, text)
		}
	}
	return texts
}

func (m *model) play(turn *agentruntest.Turn) agentruntest.Outcome {
	works := func() bool {
		select {
		case <-time.After(m.some(0, 10*time.Millisecond, time.Second, 10*time.Second, time.Minute)):
			return true
		case <-turn.Done():
			return false
		}
	}
	stopped := agentruntest.Outcome{Stop: acp.StopReasonCancelled}
	if strings.HasPrefix(turn.Text(), "/compact") {
		if !works() {
			return stopped
		}
		return agentruntest.Outcome{}
	}
	m.mu.Lock()
	m.own[turn.Text()] = true
	m.mu.Unlock()
	turn.Show()
	if strings.HasPrefix(turn.Text(), pointing) {
		unread := m.unread()
		m.mu.Lock()
		m.runs = slices.DeleteFunc(slices.Clone(unread), func(text string) bool { return m.points[text] > 0 })
		if len(m.runs) == 0 {
			m.runs = unread
		}
		for _, text := range m.runs {
			m.points[text]++
		}
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			m.runs = nil
			m.mu.Unlock()
		}()
	}
	waiting := func() (texts []string) {
		for {
			select {
			case text := <-turn.Steers():
				texts = append(texts, text)
			default:
				return texts
			}
		}
	}
	for left := m.one(3); ; left-- {
		held := m.r.agent.Shown(m.opened)
		if !works() {
			return stopped
		}
		m.mu.Lock()
		fails := !m.calm && m.random.IntN(3) == 0
		if !fails {
			for _, text := range held {
				m.read[text] = true
			}
		}
		if fails || left <= 0 {
			m.halted = false
		}
		m.mu.Unlock()
		switch {
		case fails:
			failed := agentruntest.Overloaded()
			failed.Late = waiting()
			return failed
		case left <= 0:
			return agentruntest.Outcome{Late: waiting()}
		}
		turn.ShowAnswer()
		for _, text := range waiting() {
			turn.ShowSteered(text)
		}
	}
}

// Each round brings messages, results of jobs, prompts, compactions, stops and deaths of the launcher at random
// moments. After it, each message in the conversation was in an answered request, or a person's stop holds, or the one
// turn that points to it failed for good. The next turn then has it. No message gets two such turns. A turn that points
// is the one of the messages that had none before, and an older message that is still unread gets no other one.
func TestUnreadMessagesInRandomOrders(t *testing.T) {
	t.Parallel()
	for seed := range uint64(150) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, _ := scripted(t)
				m := &model{r: r, random: rand.New(rand.NewPCG(seed, 8609)), read: map[string]bool{}, own: map[string]bool{}, points: map[string]int{}}
				r.agent.Steering, r.agent.Unshown, r.settings.NewTries = true, true, m.one(3)
				r.launch()
				m.opened, r.agent.Play = r.opened, m.play
				var story []string
				tell := func(what string) { story = append(story, time.Now().Format("04:05.000 ")+what) }
				v := r.viewAs(ana, "write")
				r.turn("m-1", "Do it.").next()
				for step := range 14 {
					pass(m.some(0, 10*time.Millisecond, 300*time.Millisecond, 2*time.Second, 10*time.Second, 5*time.Minute))
					id, text := fmt.Sprintf("m-%d", 80+step), fmt.Sprintf("Message %d.", step)
					switch what := m.one(12); {
					case what < 4:
						tell("steers " + text)
						v.sendOf(legionacp.MethodSteering, id, text)
					case what < 6:
						tell("a job ends with " + text)
						r.jobEnds("job:"+id, text)
					case what < 9:
						tell("prompts " + text)
						v.prompt(id, text)
					case what < 10:
						tell("compacts")
						r.compact()
					case what < 11 && r.running() != "":
						tell("stops")
						m.mu.Lock()
						m.halted = true
						m.mu.Unlock()
						v.stop(r.running())
					case what == 11:
						tell("dies")
						m.mu.Lock()
						for _, text := range m.runs {
							m.points[text]--
						}
						m.mu.Unlock()
						v = afterRestart(t, r)
					}
				}
				m.mu.Lock()
				m.calm = true
				m.mu.Unlock()
				tell("no turn fails any more")
				pass(2 * time.Hour)
				check := func(when string, excused func(text string) bool) {
					for _, text := range m.unread() {
						if !excused(text) {
							t.Errorf("%s, no answered request had %q, and no turn points to it", when, text)
						}
					}
					for _, text := range slices.Sorted(maps.Keys(m.points)) {
						if m.points[text] > 1 {
							t.Errorf("%s, %d turns pointed to %q, want one", when, m.points[text], text)
						}
					}
				}
				check("after the orders", func(text string) bool {
					m.mu.Lock()
					defer m.mu.Unlock()
					return m.halted || m.points[text] > 0
				})
				v.prompt("m-99", "And now?")
				pass(2 * time.Hour)
				check("after the next turn", func(string) bool { return false })
				wantMarks(t, r)
				if t.Failed() {
					t.Logf("the orders:\n%s\nthe prompts:\n%q\nthe conversation:\n%q", strings.Join(story, "\n"), r.prompts(), r.agent.Shown(r.opened))
				}
			})
		})
	}
}
