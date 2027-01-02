package agentrun_test

import (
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
)

func waitForOwnJob(d time.Duration) launcherwire.SavedWait {
	wait := waitFor(d)
	wait.OwnJob = true
	return wait
}

func (r *rig) waitsAtDispatch() (keys []string) {
	r.daemon.mu.Lock()
	defer r.daemon.mu.Unlock()
	for _, wait := range r.daemon.waits {
		keys = append(keys, wait.Key)
	}
	return keys
}

func TestAWaitThatIsOverHoldsNoEndBackAndIsNotSent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lasts time.Duration
		later func() launcherwire.SavedRequest
	}{
		"a later wait of the same launch":   {lasts: 24 * time.Hour, later: func() launcherwire.SavedRequest { return wait() }},
		"a later report of the same launch": {lasts: 24 * time.Hour, later: func() launcherwire.SavedRequest { return report() }},
		"its time":                          {lasts: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var first string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					first = r.save(waitFor(tc.lasts))
					if tc.later != nil {
						r.save(tc.later())
					}
					return agentruntest.Outcome{}
				}
				r.daemon.dispatchAway(true)
				r.launch()
				r.startTask(firstLaunch)
				r.turn("m1", "Do it.").next()
				pass(30 * time.Minute)
				if ends := r.daemon.ends(); len(ends) != 0 {
					t.Fatalf("the daemon got the ends %+v while the last request of the turn has no answer", ends)
				}
				pass(time.Hour)
				before := len(r.waitsAtDispatch())
				r.daemon.dispatchAway(false)
				pass(time.Hour)
				if sent := r.waitsAtDispatch(); slices.Contains(sent[before:], first) || tc.later != nil && slices.Contains(sent, first) {
					t.Fatalf("Dispatch got the wait %s, which %s had ended", first, name)
				}
				if ends := r.daemon.ends(); len(ends) != 1 || !slices.Contains(ends[0].Saved, first) {
					t.Fatalf("the daemon got the ends %+v, want the one of the turn that saved the wait %s", ends, first)
				}
			})
		})
	}
}

func TestAWaitEndsWithTheNextTurnOfItsAgent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		later func(r *rig)
		sent  func(first, next string) []string
	}{
		"no turn starts":      {later: func(*rig) {}, sent: func(first, _ string) []string { return []string{first} }},
		"a compaction starts": {later: func(r *rig) { <-r.compact() }, sent: func(first, _ string) []string { return []string{first} }},
		"a command that asks the model nothing starts": {
			later: func(r *rig) { r.turn("m2", "/context").next() },
			sent:  func(first, _ string) []string { return []string{first} },
		},
		"a turn runs": {
			later: func(r *rig) { r.turn("m2", "Work on.").next() },
			sent:  func(string, string) []string { return nil },
		},
		"a turn has ended": {
			later: func(r *rig) { r.turn("m2", "Say OK.").next() },
			sent:  func(string, string) []string { return nil },
		},
		"a turn and then a compaction have ended": {
			later: func(r *rig) { r.turn("m2", "Say OK.").next(); pass(time.Minute); <-r.compact() },
			sent:  func(string, string) []string { return nil },
		},
		"a turn declares another wait": {
			later: func(r *rig) { r.turn("m2", "Wait again.").next() },
			sent:  func(_, next string) []string { return []string{next} },
		},
	} {
		for agent, ends := range map[string]bool{"and the agent lives": false, "and then the agent ends": true} {
			t.Run(name+" "+agent, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					r := newRig(t)
					r.agent.Commands, r.agent.Local = []string{"context"}, []string{"context"}
					var reported, first, next string
					r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
						turn.Show()
						switch turn.Text() {
						case "Do it.":
							reported, first = r.save(report()), r.save(waitFor(24*time.Hour))
						case "Work on.":
							return turn.Hold()
						case "Wait again.":
							next = r.save(waitFor(24 * time.Hour))
						}
						return agentruntest.Outcome{}
					}
					r.daemon.dispatchAway(true)
					r.launch()
					r.startTask(firstLaunch)
					r.turn("m1", "Do it.").next()
					pass(time.Minute)
					tc.later(r)
					pass(time.Minute)
					if ends {
						if err := r.end(); err != nil {
							t.Fatal(err)
						}
					}
					waits, reports := len(r.waitsAtDispatch()), r.daemon.sent()
					if unsent, err := agentrun.UnsentWaits(r.settings); ends && (err != nil || !slices.Equal(unsent, tc.sent(first, next))) {
						t.Errorf("the waits %q of %q and %q hold the launch open (%v), want %q", unsent, first, next, err, tc.sent(first, next))
					}
					r.daemon.dispatchAway(false)
					if ends {
						if err := <-r.sendsWithoutAnAgent(); err != nil {
							t.Fatal(err)
						}
					}
					pass(time.Hour)
					if sent, want := r.waitsAtDispatch()[waits:], tc.sent(first, next); !slices.Equal(sent, want) {
						t.Errorf("Dispatch got the waits %q of %q and %q, want %q", sent, first, next, want)
					}
					if sent := r.daemon.reports[reports:]; !slices.Equal(sent, []string{reported}) {
						t.Errorf("Dispatch got the reports %q, want the one of the first turn, %s, once", sent, reported)
					}
				})
			})
		}
	}
}

func TestAWaitOnItsWayWhenTheNextTurnStartsIsNotSentAgain(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]error{"Dispatch's answer comes": nil, "Dispatch's answer is lost": errAway} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var first string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Work on." {
						return turn.Hold()
					}
					first = r.save(waitFor(24 * time.Hour))
					return agentruntest.Outcome{}
				}
				r.daemon.waitTakes = 10 * time.Second
				r.daemon.answerWait = func(launcherwire.SavedWait) (int, string, error) { return 200, `{"task_wait":{}}`, answer }
				r.launch()
				r.startTask(firstLaunch)
				r.turn("m1", "Do it.").next()
				pass(5 * time.Second)
				if got := r.waitsAtDispatch(); len(got) != 0 {
					t.Fatalf("Dispatch has the waits %q, and the test needs the wait on its way", got)
				}
				r.turn("m2", "Work on.").next()
				pass(6 * time.Second)
				if ends := r.daemon.ends(); len(ends) != 1 || !slices.Contains(ends[0].Saved, first) {
					t.Errorf("after Dispatch took the wait the daemon got the ends %+v, want the one of the turn that saved the wait %s, so that it can end that wait", ends, first)
				}
				pass(time.Hour)
				if got := r.waitsAtDispatch(); !slices.Equal(got, []string{first}) {
					t.Errorf("Dispatch got the waits %q, want %s once", got, first)
				}
			})
		})
	}
}

func TestAWaitThatDispatchCannotTakeYetIsSentAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.startTask(firstLaunch)
		r.daemon.set(func(d *daemon) {
			d.answerWait = func(launcherwire.SavedWait) (int, string, error) { return 0, "", agentrun.ErrNotYet }
		})
		key := r.save(wait())
		pass(time.Hour)
		tries := len(r.waitsAtDispatch())
		r.daemon.set(func(d *daemon) { d.answerWait = nil })
		pass(time.Hour)
		if sent := r.waitsAtDispatch(); tries < 2 || len(sent) != tries+1 || sent[tries] != key {
			t.Fatalf("Dispatch got the waits %q, %d of them before it could take one, want the same key again and again until its answer", sent, tries)
		}
	})
}

func TestARefusedWaitIsToldToTheAgentThatStillWaits(t *testing.T) {
	t.Parallel()
	for name, declaresAnew := range map[string]bool{"it waits on": false, "it has declared another wait": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var first, path string
				var unanswered error
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					if turn.Text() == "Do it." {
						first = r.save(wait())
						path = r.savedPath(first)
						if declaresAnew {
							time.Sleep(3 * time.Minute)
							_, unanswered = os.Stat(filepath.Join(r.settings.Saved, first+launcherwire.SavedAnswerSuffix))
							r.save(wait())
						}
					}
					return agentruntest.Outcome{}
				}
				var refused string
				r.daemon.answerWait = func(wait launcherwire.SavedWait) (int, string, error) {
					if refused == "" || refused == wait.Key {
						refused = wait.Key
						return 409, `{"code":"WAIT_REFUSED"}`, nil
					}
					return 200, `{"task_wait":{}}`, nil
				}
				r.launch()
				r.startTask(firstLaunch)
				r.turn("m1", "Do it.").next()
				pass(time.Hour)
				if declaresAnew {
					if unanswered != nil {
						t.Fatalf("Dispatch had not refused the first wait when the agent declared the second one: %v", unanswered)
					}
					wantPrompts(t, r, "Do it.")
					return
				}
				wantPrompts(t, r, "Do it.", "WAIT_REFUSED")
				if told := r.prompts()[1]; !strings.Contains(told, "Dispatch refused a wait") || !strings.Contains(told, path) {
					t.Fatalf("the agent was told %q, want that its wait in %s was refused", told, path)
				}
			})
		})
	}
}

func TestAWaitThatAStopLeftIsSentWithoutAnAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.startTask(firstLaunch)
		r.daemon.dispatchAway(true)
		ownJob := r.save(waitForOwnJob(24 * time.Hour))
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		atTheEnd := len(r.waitsAtDispatch())
		if err := <-r.sendsWithoutAnAgent(); err != nil {
			t.Fatal(err)
		}
		if got := r.waitsAtDispatch(); len(got) != atTheEnd {
			t.Fatalf("Dispatch got the wait %s %d times more after the job had ended with its agent", ownJob, len(got)-atTheEnd)
		}
		pass(time.Second)
		outside := r.save(wait())
		sent := r.sendsWithoutAnAgent()
		pass(time.Hour)
		before := len(r.waitsAtDispatch())
		r.daemon.dispatchAway(false)
		if err := <-sent; err != nil {
			t.Fatal(err)
		}
		if got := r.waitsAtDispatch(); before < 2 || !slices.Equal(got[before:], []string{outside}) {
			t.Fatalf("Dispatch got the waits %q, want at last %s", got, outside)
		}
	})
}

func TestOnlyTheLastSavedWaitCounts(t *testing.T) {
	t.Parallel()
	const old = 0 // The file of a command that writes no number.
	first := func(keys []string) string { return keys[0] }
	second := func(keys []string) string { return keys[1] }
	for name, tc := range map[string]struct {
		numbers [2]uint64
		later   time.Duration // The clock of the second save after that of the first.
		last    func(keys []string) string
	}{
		"two saves in one millisecond":          {numbers: [2]uint64{1, 2}, last: second},
		"a clock that steps back":               {numbers: [2]uint64{1, 2}, later: -time.Minute, last: second},
		"one number twice":                      {numbers: [2]uint64{5, 5}, later: time.Minute, last: second},
		"one number twice, read the other way":  {numbers: [2]uint64{5, 5}, later: -time.Minute, last: first},
		"one number twice at one moment":        {numbers: [2]uint64{5, 5}, last: slices.Max[[]string]},
		"a file without a number after one":     {numbers: [2]uint64{1, old}, later: time.Minute, last: first},
		"two files without a number":            {numbers: [2]uint64{old, old}, later: time.Minute, last: second},
		"two files without one, the other way":  {numbers: [2]uint64{old, old}, later: -time.Minute, last: first},
		"two files without one, at one moment":  {numbers: [2]uint64{old, old}, last: slices.Max[[]string]},
		"a file without a number before a save": {numbers: [2]uint64{old, 1}, later: -time.Minute, last: second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				for range 8 { // The directory gives two keys in either order.
					r := start(t)
					r.startTask(firstLaunch)
					r.daemon.dispatchAway(true)
					waits := []launcherwire.SavedWait{wait(), wait()}
					waits[1].SavedAt = waits[0].SavedAt.Add(tc.later)
					var keys []string
					for i, each := range waits {
						r.number = func() uint64 { return tc.numbers[i] }
						keys = append(keys, r.save(each))
					}
					last := tc.last(keys)
					pass(time.Hour)
					if sent := r.waitsAtDispatch(); len(sent) == 0 || len(slices.Compact(sent)) != 1 || sent[0] != last {
						t.Fatalf("Dispatch got the waits %q of %q, want only the last one, %s", sent, keys, last)
					}
					if err := r.end(); err != nil {
						t.Fatal(err)
					}
				}
			})
		})
	}
}

func TestAWaitThatEndsWhileAReportIsSentIsNotSent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lasts    time.Duration
		replaced bool
		sent     int // The place of the wait that Dispatch gets, and 2 for none.
	}{
		"its time passes":      {lasts: 5 * time.Second, sent: 2},
		"another one is saved": {lasts: time.Hour, replaced: true, sent: 1},
		"it counts all along":  {lasts: time.Hour, sent: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				r.startTask(firstLaunch)
				r.daemon.set(func(d *daemon) { d.sendTakes = 10 * time.Second })
				var waits []string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					r.save(report())
					waits = append(waits, r.save(waitFor(tc.lasts)))
					return agentruntest.Outcome{}
				}
				r.turn("m1", "Do it.").next()
				pass(5 * time.Second)
				if r.daemon.sent() != 1 || len(r.waitsAtDispatch()) != 0 {
					t.Fatal("the test needs the report on its way to Dispatch, and the wait behind it")
				}
				if tc.replaced {
					waits = append(waits, r.save(wait()))
				}
				pass(time.Minute)
				if sent := r.waitsAtDispatch(); !slices.Equal(sent, waits[min(tc.sent, len(waits)):]) {
					t.Errorf("Dispatch got the waits %q of %q, want none that was over when the report had its answer", sent, waits)
				}
			})
		})
	}
}

func TestASlowWaitTakesNoTimeFromAReport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.startTask(firstLaunch)
		r.daemon.set(func(d *daemon) { d.waitTakes = time.Hour })
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.save(wait())
			other := report() // Of another attempt, so the wait still counts.
			other.Attempt = "a2"
			r.save(other)
			return agentruntest.Outcome{}
		}
		r.turn("m1", "Do it.").next()
		pass(time.Second)
		if r.daemon.sent() != 1 {
			t.Fatalf("Dispatch got %d reports in the first second, want the report before the wait that nobody answers", r.daemon.sent())
		}
	})
}

func TestALaterLaunchNeverSendsAWaitAlsoWithTheSameLogin(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.keepsLogin = true
		r.launch()
		r.startTask(firstLaunch)
		r.turn("m1", "Do it.").next() // A conversation without a turn cannot be opened again.
		pass(time.Minute)
		r.daemon.set(func(d *daemon) {
			d.answerWait = func(launcherwire.SavedWait) (int, string, error) { return 0, "", agentrun.ErrNotYet }
		})
		key := r.save(wait())
		pass(time.Hour)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		before := len(r.waitsAtDispatch())
		r.launch()
		pass(time.Hour)
		second := firstLaunch
		second.Number, second.BindingID = 2, "b2"
		r.startTask(second)
		pass(time.Hour)
		if sent := r.waitsAtDispatch(); before == 0 || len(sent) != before {
			t.Fatalf("Dispatch got the wait %s %d times from its own launch and %d times from the next, want some and none", key, before, len(sent)-before)
		}
		if !r.keeps(key) {
			t.Fatalf("the wait %s is gone, want its file for the next launch", key)
		}
	})
}
