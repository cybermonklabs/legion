package agentrun_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

type jobs struct {
	agentrun.Program
	*script
	running *[]agentrun.Job
}

type script struct {
	slow   chan struct{}
	looks  func()
	took   []agentrun.Job
	failed atomic.Bool
	untold atomic.Value
	asked  atomic.Int64
	unread atomic.Bool
	unseen atomic.Bool
	looked func()
	silent bool
}

func (p jobs) Background() []agentrun.Job {
	if p.failed.Load() {
		return p.took
	}
	return *p.running
}

func (p jobs) Update(update acpclient.Update) agentrun.Signal {
	var line struct {
		Update struct {
			Meta struct {
				Runs *[]string `json:"runs"`
				Died bool      `json:"died"`
				Job  *struct {
					ID     string `json:"id"`
					Name   string `json:"name"`
					Text   string `json:"text"`
					Untold bool   `json:"untold"`
					Quiet  bool   `json:"quiet"`
				} `json:"job"`
			} `json:"_meta"`
		} `json:"update"`
	}
	_ = json.Unmarshal(update.Raw, &line)
	if line.Update.Meta.Died {
		lost := *p.running
		*p.running = nil
		return agentrun.Signal{Died: true, Lost: lost}
	}
	if names := line.Update.Meta.Runs; names != nil {
		*p.running = nil
		for _, name := range *names {
			*p.running = append(*p.running, agentrun.Job{ID: "job:" + name, Name: "job " + name})
		}
		return agentrun.Signal{}
	}
	if line.Update.Meta.Job != nil {
		*p.running = slices.DeleteFunc(*p.running, func(job agentrun.Job) bool { return job.ID == line.Update.Meta.Job.ID })
		told := line.Update.Meta.Job
		job := agentrun.Job{ID: told.ID, Name: told.Name, Quiet: told.Quiet}
		switch {
		case told.Untold:
			job.Untold = func() []acp.ContentBlock {
				p.asked.Add(1)
				if text, _ := p.untold.Load().(string); text != "" {
					return []acp.ContentBlock{acp.TextBlock(text)}
				}
				return nil
			}
		case !told.Quiet:
			job.Blocks = []acp.ContentBlock{acp.TextBlock(told.Text)}
		}
		return agentrun.Signal{Ended: []agentrun.Job{job}}
	}
	if p.silent {
		return agentrun.Signal{}
	}
	return p.Program.Update(update)
}

func (p jobs) Extension(method string, params json.RawMessage) agentrun.Signal {
	if p.silent {
		return agentrun.Signal{}
	}
	return p.Program.Extension(method, params)
}

func (p jobs) Ending(response acp.PromptResponse, failure error) journal.Ending {
	if failure != nil && p.took != nil {
		p.failed.Store(true)
	}
	switch {
	case !p.silent:
		return p.Program.Ending(response, failure)
	case failure != nil:
		return journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Message: failure.Error()}}
	case response.StopReason == acp.StopReasonCancelled:
		return journal.Ending{Reason: launcherwire.EndReasonStopped}
	default:
		return journal.Ending{Reason: launcherwire.EndReasonCompleted}
	}
}

func (p jobs) Shows(conversation string, sent []string) (agentrun.Shown, error) {
	if p.looks != nil {
		p.looks()
	}
	if p.unread.Load() {
		return agentrun.Shown{}, errors.New("the disk is away")
	}
	shown, err := p.Program.Shows(conversation, sent)
	if p.unseen.Load() {
		shown.Read = false
		if p.slow != nil && shown.ID != "" {
			<-p.slow
		}
	}
	if p.looked != nil {
		p.looked()
	}
	return shown, err
}

func (s *script) compacts(turn *agentruntest.Turn, takes time.Duration) agentruntest.Outcome {
	defer s.unseen.Store(s.unseen.Swap(false))
	turn.Say("This is a summary.")
	select {
	case <-time.After(takes):
		return agentruntest.Outcome{}
	case <-turn.Done():
		return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
	}
}

func (r *rig) sendJob(job map[string]any) {
	r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"job": job}})
}

func (r *rig) jobsRun(names ...string) {
	r.agent.Send(map[string]any{"sessionUpdate": "session_info_update", "_meta": map[string]any{"runs": append([]string{}, names...)}})
}

func (r *rig) jobEnds(id, text string) {
	r.sendJob(map[string]any{"id": id, "name": "command `" + id + "`", "text": text})
	synctest.Wait()
}

func withJobs(t *testing.T) *rig {
	t.Helper()
	r, _ := scripted(t)
	return r
}

func scripted(t *testing.T) (*rig, *script) {
	t.Helper()
	r, s := newRig(t), &script{}
	r.wrap = func(program agentrun.Program) agentrun.Program { return jobs{program, s, new([]agentrun.Job)} }
	return r, s
}

func wantHeld(t *testing.T, r *rig, want ...string) {
	t.Helper()
	kept, err := r.readJournal()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = kept.Close() }()
	var got []string
	for _, held := range kept.Held() {
		got = append(got, held.ID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the journal holds the jobs %q, want %q", got, want)
	}
}

func wantShown(t *testing.T, r *rig, text string, want int) {
	t.Helper()
	shown := r.agent.Shown(r.opened)
	if got := len(shown) - len(slices.DeleteFunc(slices.Clone(shown), func(message string) bool { return message == text })); got != want {
		t.Fatalf("the conversation shows the message %d times, want %d: %q", got, want, shown)
	}
}

const (
	result  = "The background command `sleep 30; echo BGW7A3F` ended after your turn, with exit code 0. Its output:\n\nBGW7A3F"
	stopped = ", so it does not run any more and gives no result."
)

func (r *rig) stopEnds(name string) {
	r.sendJob(map[string]any{"id": "job:" + name, "name": "subagent " + name, "quiet": true})
}

func (r *rig) stoppedTurn() {
	r.t.Helper()
	play := r.agent.Play
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		outcome := turn.Hold()
		r.stopEnds("One")
		return outcome
	}
	turn := r.turn("m-stopped", "Do it.").next().(launcherwire.TurnStarted).Turn
	r.agent.Play = play
	wantStop(r.t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
}

// The stop of a turn also ends the subagents of Codex, and Codex does not tell the model.
func TestAQuietJobStartsNoTurnAndGoesBeforeTheNextPrompt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const one, two = "The stop ended your background subagent One" + stopped, "The stop ended your background subagent Two" + stopped
		r := withJobs(t)
		r.settings.NewTries = 0
		r.agent.Refuse = func(prompt string) *acp.RequestError {
			if strings.HasSuffix(prompt, "Refused.") {
				return agentruntest.Overloaded().Error
			}
			return nil
		}
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if strings.HasSuffix(turn.Text(), "Fail.") {
				turn.Show()
				return agentruntest.Overloaded()
			}
			return turn.Reply("Done.")
		}
		v := r.view("watch")
		r.stoppedTurn()
		r.stopEnds("Two")
		pass(time.Hour)
		wantHeld(t, r, "job:One", "job:Two")
		for i, text := range []string{"/status", "Refused.", "Fail.", "Go on."} {
			r.turn("m-"+strconv.Itoa(i), text)
			if synctest.Wait(); text != "Fail." {
				pass(time.Minute)
			}
		}
		want := []string{"Do it.", "/status", one + "\n" + two + "\nRefused.", one + "\n" + two + "\nFail.", "Go on."}
		if got := r.prompts(); !slices.Equal(got, want) {
			t.Fatalf("the prompts are %q, want %q", got, want)
		}
		wantHeld(t, r)
		v.mu.Lock()
		defer v.mu.Unlock()
		for _, line := range []string{one, two} {
			if told := len(v.lines) - len(slices.DeleteFunc(slices.Clone(v.lines), func(seen string) bool { return seen == "in from legion: "+line })); told != 1 {
				t.Errorf("the client sees %d times what the agent was told, %q, want once: %q", told, line, v.lines)
			}
		}
	})
}

type hides struct {
	agentrun.Program
	prompts atomic.Bool
}

func (p *hides) Shows(conversation string, sent []string) (agentrun.Shown, error) {
	if p.prompts.Load() {
		return agentrun.Shown{}, nil
	}
	return p.Program.Shows(conversation, sent)
}

func TestANoteThatTheConversationDoesNotShowGoesOutOnceWhenATurnHadIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, hidden := withJobs(t), &hides{}
		wrap := r.wrap
		r.wrap = func(program agentrun.Program) agentrun.Program {
			hidden.Program = wrap(program)
			return hidden
		}
		r.launch()
		r.starts("Two")
		r.stoppedTurn()
		r.jobEnds("job:call_1", result)
		r.dies()
		v := r.view("watch")
		pass(time.Minute)
		v.wantStates("job:One")
		hidden.prompts.Store(true)
		r.turn("m-2", "Go on.")
		pass(time.Minute)
		wantHeld(t, r)
		hidden.prompts.Store(false)
		r.turn("m-3", "Once more.").next()
		pass(time.Minute)
		got := r.prompts()
		if len(got) != 4 || !strings.Contains(got[2], "The stop ended your background subagent One") || !strings.Contains(got[2], ran+"\n- job Two") || !strings.Contains(got[2], agentrun.UnreadNote+result) || got[3] != "Once more." {
			t.Fatalf("the prompts are %q, want the words about the three jobs in the third one alone", got)
		}
		v.wantStates("job:One", "saved")
		v.wantStates("job:call_1", "saved")
	})
}

func TestAQuietJobIsForgottenWhenNoPersonStoppedTheTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "End it." {
				r.stopEnds("One")
				time.Sleep(time.Second)
			}
			return turn.Reply("Done.")
		}
		r.turn("m-1", "End it.").next()
		pass(time.Minute)
		r.stopEnds("Two")
		r.turn("m-2", "Go on.").next()
		pass(time.Minute)
		if got, want := r.prompts(), []string{"End it.", "Go on."}; !slices.Equal(got, want) {
			t.Fatalf("the prompts are %q, want %q", got, want)
		}
		wantHeld(t, r)
	})
}

// The note goes out in the prompt of a later message, and the model reads both with a message that waited.
func TestANoteAfterAMessageInOneRowIsNotOfItsWriter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const one = "The stop ended your background subagent One" + stopped
		r := withJobs(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() != "Do it." {
				turn.ShowAfter("Yes.")
				turn.Say("Done.")
				return agentruntest.Outcome{}
			}
			turn.Show()
			outcome := turn.Hold()
			r.stopEnds("One")
			return outcome
		}
		a := r.viewAs(ana, "write")
		began := time.Now().UnixMilli()
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Second)
		steered := time.Now().UnixMilli()
		a.steer("m-2", "Yes.", legionacp.OutcomeInjected)
		wantStop(t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
		pass(100 * time.Millisecond)
		went := time.Now().UnixMilli()
		r.turn("m-3", "Go on.").next()
		pass(time.Minute)
		r.dies()
		wantLines(t, r.view("watch").messages(), message("m-1", "Do it.", "", began), message("m-2", "Yes.\n", ana, steered),
			message("job:One", one, legionacp.ActorLegion, went), message("m-3", "Go on.", "", went))
	})
}

// A note that the journal does not know would get the name of a message before it in the row.
func TestANoteThatTheJournalCannotSaveWaitsForTheNextPrompt(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root can write into each directory, so the save of the note cannot fail here")
	}
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		t.Cleanup(func() { _ = os.Chmod(r.settings.Journal, 0o700) })
		var mu sync.Mutex
		var refuses, went bool
		r.watch = func() {
			mu.Lock()
			defer mu.Unlock()
			kept, _ := os.ReadFile(filepath.Join(r.settings.Journal, "state.json"))
			if !refuses && bytes.Contains(kept, []byte(`"m-2"`)) {
				refuses = os.Chmod(r.settings.Journal, 0o500) == nil
			}
		}
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			mu.Lock()
			went = went || refuses
			_ = os.Chmod(r.settings.Journal, 0o700)
			mu.Unlock()
			return turn.Reply("Done.")
		}
		r.stoppedTurn()
		pass(time.Second)
		for i, text := range []string{"Go on.", "Once more."} {
			r.turn("m-"+strconv.Itoa(i+2), text).next()
			pass(time.Minute)
		}
		want := []string{"Do it.", "Go on.", "The stop ended your background subagent One" + stopped + "\nOnce more."}
		if got := r.prompts(); !slices.Equal(got, want) || !went {
			t.Fatalf("the prompts are %q, want %q, and the disk refused a write: %t", got, want, went)
		}
		wantHeld(t, r)
	})
}

func TestAQuietJobOutlastsTheLauncher(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.stoppedTurn()
		pass(time.Second)
		r.dies()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.")
		r.turn("m-1", "Go on.").next()
		pass(time.Minute)
		if got, want := r.prompts()[1], "The stop ended your background subagent One"+stopped+"\nGo on."; got != want {
			t.Fatalf("the prompt after the restart is %q, want %q", got, want)
		}
		r.dies()
		r.turn("m-2", "And on.").next()
		pass(time.Minute)
		if got := r.prompts()[2]; got != "And on." {
			t.Fatalf("the prompt after the second restart is %q, and the agent knows of the subagent already", got)
		}
	})
}

func TestAJobThatEndsWhileTheAgentIsIdleStartsATurnWithItsResult(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("BGW7A3F") }
		v := r.view("watch")
		r.jobEnds("job:call_1", result)
		pass(time.Second)
		wantPrompts(t, r, "BGW7A3F")
		if got := r.prompts()[0]; got != result {
			t.Fatalf("the prompt is %q, want the job's result %q", got, result)
		}
		wantReasons(t, r, launcherwire.EndReasonCompleted)
		turn := r.daemon.ends()[0].Turn
		v.wants("session_info_update", `begins `+turn+` for "job:call_1"`, "in from legion: "+result, "out: BGW7A3F", "ends "+turn+" with end_turn")
	})
}

func TestAJobThatEndsInATurnGoesIntoIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering = true
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			select {
			case steered := <-turn.Steers():
				time.Sleep(time.Second)
				turn.Say("got " + steered[len(steered)-7:])
			case <-turn.Done():
				return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
			}
			return agentruntest.Outcome{}
		}
		v := r.view("watch")
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		r.jobEnds("job:call_1", result)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.")
		wantReasons(t, r, launcherwire.EndReasonCompleted)
		v.wants(`begins `+turn+` for "m-1"`, "in: Do it.", "session_info_update", "in from legion: "+result, "out: got BGW7A3F", "ends "+turn+" with end_turn")
	})
}

func TestAJobThatEndsInATurnThatTakesNoMessageWaitsForItsEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				turn.Show()
				turn.Until(finish)
				return agentruntest.Outcome{}
			}
			return turn.Reply("BGW7A3F")
		}
		r.turn("m-1", "Do it.").next()
		r.jobEnds("job:call_1", result)
		pass(time.Minute)
		wantPrompts(t, r, "Do it.")
		close(finish)
		pass(time.Second)
		wantPrompts(t, r, "Do it.", result)
		wantReasons(t, r, launcherwire.EndReasonCompleted, launcherwire.EndReasonCompleted)
	})
}

// A person who stops the agent wants it to rest. So the launcher starts no turn for the end of a job then, and the
// next prompt brings it. The cancel by the controller is no such wish.
// The disk can refuse a save and take the next one.
func TestAResultThatTheDiskRefusedIsSavedLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Do it." {
				turn.Show()
				return turn.Hold()
			}
			return turn.Reply("BGW7A3F")
		}
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		wantStop(t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
		away := r.settings.Journal + ".away"
		if err := os.Rename(r.settings.Journal, away); err != nil {
			t.Fatal(err)
		}
		r.jobEnds("job:call_1", result)
		pass(time.Minute)
		if err := os.Rename(away, r.settings.Journal); err != nil {
			t.Fatal(err)
		}
		r.jobEnds("job:call_2", "The second one ended.")
		pass(time.Minute)
		r.dies()
		pass(time.Hour)
		r.turn("m-2", "Go on.").next()
		pass(time.Minute)
		if got := r.prompts(); len(got) != 2 || !strings.Contains(got[1], agentrun.UnreadNote+result) || !strings.Contains(got[1], agentrun.UnreadNote+"The second one ended.") {
			t.Fatalf("the prompts are %q, want both results in front of the second one", got)
		}
		wantHeld(t, r)
	})
}

func TestAJobThatEndsAfterAStopIsNotLost(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ during, steered, dies, command, cancel, client bool }{
		"after the stop":                                    {},
		"after the stop of a client":                        {client: true},
		"after the stop, and a command comes next":          {command: true},
		"in the turn, before the stop":                      {during: true},
		"after the stop, and the launcher dies":             {dies: true},
		"in the turn, and the launcher dies after the stop": {during: true, dies: true},
		"steered, and the launcher dies with the stop":      {during: true, steered: true, dies: true},
		"after the cancel":                                  {cancel: true},
		"in the turn, before the cancel":                    {during: true, cancel: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				r.agent.Steering, r.agent.Unshown = tc.steered, tc.steered
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "Do it." {
						turn.Show()
						return turn.Hold()
					}
					return turn.Reply("BGW7A3F")
				}
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				if tc.during {
					r.jobEnds("job:call_1", result)
				}
				if tc.steered {
					pass(10 * time.Minute)
				}
				switch {
				case tc.cancel:
					if ok, err := r.daemon.orders().CancelTurn(t.Context(), r.opened, turn); !ok || err != nil {
						t.Fatalf("the cancel of the turn gave %v and the error %v", ok, err)
					}
				case tc.client:
					r.view("write").stop(turn)
					pass(time.Second)
				default:
					wantStop(t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
				}
				if !tc.during {
					r.jobEnds("job:call_1", result)
				}
				if !tc.steered {
					pass(time.Hour)
				}
				if tc.cancel {
					wantPrompts(t, r, "Do it.", result)
					return
				}
				if tc.dies {
					r.dies()
					pass(time.Hour)
				}
				wantPrompts(t, r, "Do it.")
				wantHeld(t, r, "job:call_1")
				next, want := "Go on.", []string{"Do it.", agentrun.UnreadNote + result + "\nGo on."}
				if tc.command {
					next, want = "/status", []string{"Do it.", "/status", result}
				}
				r.turn("m-2", next).next()
				pass(time.Hour)
				if got := r.prompts(); !slices.Equal(got, want) {
					t.Fatalf("the prompts are %q, want %q", got, want)
				}
				wantHeld(t, r)
				wantMarks(t, r)
			})
		})
	}
}

// The program took the result and did not answer yet when a person stopped the turn and wrote again.
func TestAResultWhoseSteerHasNoAnswerYetIsNotInTheNextPrompt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering = true
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() != "Do it." {
				return turn.Reply("Done.")
			}
			turn.Show()
			return turn.Hold()
		}
		r.turn("m-1", "Do it.").next()
		pass(time.Second)
		var sent string
		var answer func(string)
		r.agent.Aside(func(id string, answers func(string)) { sent, answer = id, answers })
		r.jobEnds("job:call_1", result)
		if answer == nil {
			t.Fatal("the result did not go into the turn")
		}
		r.agent.Write(sent, result)
		wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
		r.agent.Aside(nil)
		r.turn("m-2", "Go on.").next()
		pass(time.Second)
		answer(legionacp.OutcomeInjected)
		pass(time.Hour)
		if got, want := r.prompts(), []string{"Do it.", "Go on."}; !slices.Equal(got, want) {
			t.Fatalf("the prompts are %q, want %q", got, want)
		}
		wantShown(t, r, result, 1)
		wantHeld(t, r)
	})
}

func TestAResultThatAStoppedTurnDroppedGoesIntoTheNextOneOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering, r.agent.Unshown = true, true
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if turn.Text() == "Do it." {
				turn.Forget(<-turn.Steers())
				return turn.Hold()
			}
			select {
			case text := <-turn.Steers():
				turn.ShowSteered(text)
			case <-time.After(time.Minute):
			}
			return agentruntest.Outcome{}
		}
		turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
		r.jobEnds("job:call_1", result)
		wantStop(t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
		r.turn("m-2", "Go on.").next()
		pass(time.Hour)
		wantPrompts(t, r, "Do it.", "Go on.")
		wantShown(t, r, result, 1)
		wantHeld(t, r)
		wantMarks(t, r)
	})
}

func TestEachJobGoesInOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("BGW7A3F") }
		r.jobEnds("job:call_1", result)
		r.jobEnds("job:call_1", result)
		pass(time.Second)
		r.jobEnds("job:call_1", result)
		pass(time.Second)
		wantPrompts(t, r, result)
		r.dies()
		r.jobEnds("job:call_1", result)
		pass(time.Second)
		wantPrompts(t, r, result)
		r.jobEnds("job:call_2", strings.ReplaceAll(result, "BGW7A3F", "BGW8B4C"))
		pass(time.Second)
		wantPrompts(t, r, result, "BGW8B4C")
	})
}

func TestAJobStartsNoTurnAfterTheLastNewTry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.settings.NewTries = 0
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Fail." {
				turn.Show()
				return agentruntest.Overloaded()
			}
			return turn.Reply("Done.")
		}
		r.turn("m-1", "Fail.").next()
		pass(time.Second)
		r.jobEnds("job:call_1", result)
		pass(time.Hour)
		wantPrompts(t, r, "Fail.")
		r.turn("m-2", "Go on.").next()
		pass(time.Second)
		wantPrompts(t, r, "Fail.", "Go on.", result)
	})
}

// A launcher that dies loses the results that it holds. One message names all their jobs, so that a restart
// does not start a turn for each.
func TestTheResultsThatADeadLauncherHeldAreToldAsLostOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.settings.NewTries = 0
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == "Fail." {
				turn.Show()
				return agentruntest.Overloaded()
			}
			return turn.Reply("Done.")
		}
		r.turn("m-1", "Fail.").next()
		pass(time.Second)
		r.jobEnds("job:call_1", result)
		r.jobEnds("job:call_2", result)
		pass(time.Second)
		r.dies()
		pass(time.Second)
		r.turn("m-2", "Go on.").next()
		pass(time.Minute)
		wantPrompts(t, r, "Fail.", "- command `job:call_1`\n- command `job:call_2`\n")
		if next := r.prompts()[1]; !strings.HasSuffix(next, "\nGo on.") || strings.Contains(next, "BGW7A3F") {
			t.Errorf("the message after the restart is %q, want the names of the jobs and no result, which the launcher did not keep", next)
		}
		wantHeld(t, r)
		r.dies()
		pass(time.Second)
		r.turn("m-3", "And on.").next()
		pass(time.Minute)
		wantPrompts(t, r, "Fail.", "job:call_1", "And on.")
	})
}

// The launcher can die after it began the turn of a result and before the program has its prompt.
func TestAResultWhoseTurnBeganWhenTheLauncherDiedIsToldAsLost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if turn.Text() == result {
				return turn.Hold()
			}
			return turn.Reply("Done.")
		}
		r.turn("m-0", "Begin.").next()
		pass(time.Second)
		r.jobEnds("job:call_1", result)
		pass(time.Second)
		wantHeld(t, r, "job:call_1")
		r.dies()
		pass(time.Hour)
		wantPrompts(t, r, "Begin.", result, "- command `job:call_1`\n")
		if next := r.prompts()[2]; !strings.Contains(next, "was interrupted") {
			t.Errorf("the new try after the death is %q, want the name of the job before it", next)
		}
		wantHeld(t, r)
	})
}

// The launcher holds a result until the conversation shows it: the start of its turn and the program's
// answer to a steer say only that the program will take it.
func TestAResultGoesInAgainWhenItsOwnTurnDidNotShowIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refuse func(string) *acp.RequestError
	}{
		"the program refused the prompt":                   {refusesResult()},
		"a person stopped the turn before it had a result": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				s.silent = true
				r.settings.NewTries = 0
				r.agent.Refuse = tc.refuse
				r.launch()
				hold := tc.refuse == nil
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if hold && turn.Text() == result {
						hold = false
						return turn.Hold().WithoutRow()
					}
					time.Sleep(time.Second)
					return turn.Reply("Done.")
				}
				r.turn("m-0", "Begin.").next()
				pass(time.Second)
				r.jobEnds("job:call_1", result)
				if tc.refuse == nil {
					wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
				}
				pass(time.Hour)
				wantPrompts(t, r, "Begin.", result)
				wantHeld(t, r, "job:call_1")
				r.turn("m-1", "Go on.").next()
				pass(time.Minute)
				wantPrompts(t, r, "Begin.", result, "Go on.", result)
				wantShown(t, r, result, 1)
				wantHeld(t, r)
			})
		})
	}
}

// A program can write a prompt in another way than the runner gave it. The model has answered it all the same.
func TestAnItemThatTheModelAnsweredGoesInOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, s := scripted(t)
		s.silent = true
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			time.Sleep(time.Second)
			switch turn.Text() {
			case "Begin.":
				turn.Show()
			case "Do it.":
				turn.Show()
				return turn.Hold()
			}
			return agentruntest.Outcome{}
		}
		r.turn("m-0", "Begin.").next()
		pass(time.Minute)
		r.jobEnds("job:call_1", result)
		pass(time.Minute)
		wantPrompts(t, r, "Begin.", result)
		wantHeld(t, r)
		wantStop(t, r.stopTurn(r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn).next(), launcherwire.StopOutcomeStopped)
		r.stopEnds("One")
		pass(time.Minute)
		r.turn("m-2", "Go on.")
		pass(time.Minute)
		r.turn("m-3", "And on.")
		pass(time.Minute)
		want := []string{"Begin.", result, "Do it.", "The stop ended your background subagent One" + stopped + "\nGo on.", "And on."}
		if got := r.prompts(); !slices.Equal(got, want) {
			t.Fatalf("the prompts are %q, want %q", got, want)
		}
		wantHeld(t, r)
	})
}

func refusesResult() func(string) *acp.RequestError {
	refused := false
	return func(prompt string) *acp.RequestError {
		if refused || prompt != result {
			return nil
		}
		refused = true
		return agentruntest.Overloaded().Error
	}
}

func TestASteeredResultIsHeldUntilTheConversationShowsIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		outcome      string
		writes, stop bool
		again        bool
		later        bool
	}{
		"the next request takes it":                          {legionacp.OutcomeInjected, true, false, false, false},
		"a person stops the turn before the next request":    {legionacp.OutcomeInjected, false, true, true, false},
		"the turn ends without it":                           {legionacp.OutcomeInjected, false, false, true, false},
		"an answer that does not say it, and it went in":     {"queuedForLater", true, false, false, false},
		"an answer that does not say it, and it went not in": {"queuedForLater", false, false, true, false},
		"the program did not take it":                        {"failed", false, false, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				r.agent.Steering = true
				r.agent.Steered = func(string) string { return tc.outcome }
				r.launch()
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() != "Do it." {
						return turn.Reply("Done.")
					}
					turn.Show()
					steered := <-turn.Steers()
					select {
					case <-finish:
					case <-turn.Done():
						return agentruntest.Outcome{Stop: acp.StopReasonCancelled}
					}
					if tc.writes {
						turn.Write(steered)
						time.Sleep(time.Second)
					}
					return agentruntest.Outcome{}
				}
				v := r.view("watch")
				turn := r.turn("m-1", "Do it.").next().(launcherwire.TurnStarted).Turn
				r.jobEnds("job:call_1", result)
				pass(10 * time.Minute)
				wantPrompts(t, r, "Do it.")
				wantHeld(t, r, "job:call_1")
				if tc.stop {
					wantStop(t, r.stopTurn(turn).next(), launcherwire.StopOutcomeStopped)
					pass(time.Hour)
					wantPrompts(t, r, "Do it.")
					r.turn("m-2", "Go on.").next()
				} else {
					close(finish)
				}
				pass(time.Minute)
				shown := result
				switch {
				case tc.stop:
					shown = agentrun.UnreadNote + result + "\nGo on."
					wantPrompts(t, r, "Do it.", shown)
				case tc.again:
					wantPrompts(t, r, "Do it.", result)
				default:
					wantPrompts(t, r, "Do it.")
				}
				wantShown(t, r, shown, 1)
				wantHeld(t, r)
				v.mu.Lock()
				defer v.mu.Unlock()
				over := slices.IndexFunc(v.lines, func(line string) bool { return strings.HasPrefix(line, "ends "+turn) })
				if got := slices.Index(v.lines, "in from legion: "+result) > over; got != tc.later {
					t.Errorf("the client sees the result after that turn: %t, want %t: %q", got, tc.later, v.lines)
				}
			})
		})
	}
}

// The launcher can send the end of a job before the program began the turn of the prompt that the launcher sent. The
// program then says that no turn runs.
func TestAResultGoesIntoATurnThatTheProgramBeginsLate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		idle, asked  int64
		again, fails bool
	}{
		"it says once that no turn runs":            {idle: 1, asked: 2},
		"it says so four times":                     {idle: 4, asked: 5},
		"it says so four times, also in a new turn": {idle: 4, asked: 5, fails: true},
		"it says so each time":                      {idle: 100, asked: 6, again: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := withJobs(t)
				var asked atomic.Int64
				r.agent.Steering = true
				r.agent.Steered = func(string) string {
					if asked.Add(1)%(tc.idle+1) != 0 {
						return legionacp.OutcomePromptRequired
					}
					return legionacp.OutcomeInjected
				}
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == result {
						return turn.Reply("Done.")
					}
					turn.Show()
					time.Sleep(2 * time.Minute)
					if tc.fails && turn.Text() == "Do it." {
						turn.Lose(result)
						return agentruntest.Overloaded()
					}
					if !tc.again {
						turn.Write(result)
						time.Sleep(time.Second)
					}
					return agentruntest.Outcome{}
				}
				r.turn("m-1", "Do it.").next()
				r.jobEnds("job:call_1", result)
				pass(time.Minute)
				wantPrompts(t, r, "Do it.")
				if got := asked.Load(); got != tc.asked {
					t.Errorf("the launcher sent the result into the turn %d times, want %d", got, tc.asked)
				}
				pass(10 * time.Minute)
				want := []string{"Do it."}
				if tc.fails {
					want = append(want, newTry)
				}
				if tc.again {
					want = append(want, result)
				}
				wantPrompts(t, r, want...)
				wantShown(t, r, result, 1)
				wantHeld(t, r)
			})
		})
	}
}

// Codex can write a message into the conversation at the very end of a turn, and ask the model nothing more.
func TestASteeredResultThatTheModelDidNotSeeGetsATurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ends     agentruntest.Outcome
		stops    string
		compacts bool
		later    []string
	}{
		"the turn ends well":                      {later: []string{"What came in before this message, at the very end of your turn"}},
		"the turn fails, and the new try sees it": {ends: agentruntest.Overloaded(), later: []string{"This is a new try."}},
		"a person stops the turn":                 {ends: agentruntest.Outcome{Stop: acp.StopReasonCancelled}, stops: "Do it."},
		"a person stops the next turn":            {stops: "And now?", later: []string{"And now?"}},
		"a compaction comes first":                {compacts: true, later: []string{"/compact", "What came in before this message, at the very end of your turn"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				s.unseen.Store(true)
				r.agent.Steering = true
				r.launch()
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					switch {
					case turn.Text() == "Do it.":
					case turn.Text() == "And now?":
						return turn.Hold()
					case strings.HasPrefix(turn.Text(), "/compact"):
						return s.compacts(turn, time.Minute)
					default:
						s.unseen.Store(false)
						return turn.Reply("BGW7A3F")
					}
					turn.Show()
					<-turn.Steers()
					turn.Until(finish)
					return tc.ends
				}
				r.turn("m-1", "Do it.").next()
				r.jobEnds("job:call_1", result)
				pass(time.Minute)
				wantShown(t, r, result, 1)
				wantHeld(t, r)
				var stopped *stream[launcherwire.StopAnswer]
				if tc.stops == "Do it." {
					stopped = r.stopTurn(r.running())
					pass(time.Second)
				}
				close(finish)
				pass(time.Second)
				if tc.stops == "And now?" {
					r.turn("m-2", tc.stops)
					pass(time.Second)
					stopped = r.stopTurn(r.running())
				}
				if tc.compacts {
					r.compact()
				}
				if stopped != nil {
					wantStop(t, stopped.next(), launcherwire.StopOutcomeStopped)
				}
				pass(time.Hour)
				wantPrompts(t, r, append([]string{"Do it."}, tc.later...)...)
				wantShown(t, r, result, 1)
				wantHeld(t, r)
			})
		})
	}
}

func TestAResultThatMeetsACompactionGetsOneTurn(t *testing.T) {
	t.Parallel()
	const unread, lost = "What came in before this message, at the very end of your turn", "their results may not have reached you"
	for name, tc := range map[string]struct {
		late, dies, stops, again bool
		want                     []string
	}{
		"it came before":                        {want: []string{"/compact", unread}},
		"it came before, and one more follows":  {again: true, want: []string{"/compact", unread, "/compact"}},
		"it came before, and the launcher dies": {dies: true, want: []string{"/compact", unread}},
		"it came before, and a person stops it": {stops: true, want: []string{"/compact"}},
		"it comes during it":                    {late: true, want: []string{"/compact", result}},
		"it comes during it, one more follows":  {late: true, again: true, want: []string{"/compact", result, "/compact"}},
		"it comes during it, the launcher dies": {late: true, dies: true, want: []string{"/compact", lost}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				s.unseen.Store(true)
				r.agent.Steering = true
				r.launch()
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					switch {
					case strings.HasPrefix(turn.Text(), "/compact"):
						return s.compacts(turn, time.Minute)
					case turn.Text() != "Do it.":
						s.unseen.Store(false)
						return turn.Reply("BGW7A3F")
					}
					turn.Show()
					if !tc.late {
						<-turn.Steers()
					}
					turn.Until(finish)
					return agentruntest.Outcome{}
				}
				r.turn("m-1", "Do it.").next()
				if !tc.late {
					r.jobEnds("job:call_1", result)
					pass(time.Minute)
				}
				s.unread.Store(true)
				close(finish)
				pass(time.Second)
				r.compact()
				s.unread.Store(false)
				if tc.late {
					r.jobEnds("job:call_1", result)
				}
				pass(30 * time.Second)
				if tc.late {
					wantHeld(t, r, "job:call_1")
				} else {
					wantHeld(t, r)
				}
				switch {
				case tc.dies:
					r.dies()
				case tc.stops:
					wantStop(t, r.stopTurn(r.running()).next(), launcherwire.StopOutcomeStopped)
				}
				pass(time.Hour)
				if tc.again {
					r.compact()
					pass(time.Hour)
				}
				wantPrompts(t, r, append([]string{"Do it."}, tc.want...)...)
				wantHeld(t, r)
			})
		})
	}
}

// While the runner looks, a whole turn can begin and end. The first request of that turn has the result.
func TestASteeredResultThatATurnReadDuringTheLookGetsNoTurn(t *testing.T) {
	t.Parallel()
	for name, runs := range map[string]bool{"a whole turn": false, "the end of a turn": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				r.agent.Steering = true
				r.launch()
				finish, next, slow := make(chan struct{}), make(chan struct{}), make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() != "Do it." {
						turn.Until(next)
						s.unseen.Store(false)
						return turn.Reply("BGW7A3F")
					}
					turn.Show()
					<-turn.Steers()
					turn.Until(finish)
					return agentruntest.Outcome{}
				}
				r.turn("m-1", "Do it.").next()
				pass(time.Second)
				s.unseen.Store(true)
				s.unread.Store(true)
				r.jobEnds("job:call_1", result)
				pass(time.Minute)
				s.slow = slow
				close(finish)
				pass(time.Minute)
				looks := func() {
					s.unread.Store(false)
					pass(time.Minute)
				}
				if !runs {
					looks()
				}
				r.turn("m-2", "And now?")
				pass(time.Minute)
				if runs {
					looks()
				}
				close(next)
				pass(time.Minute)
				wantHeld(t, r, "job:call_1")
				close(slow)
				pass(time.Hour)
				wantPrompts(t, r, "Do it.", "And now?")
				wantHeld(t, r)
			})
		})
	}
}

// A program can start a turn of its own for a steered message, also when it was asked not to. The end of the
// turn that ran then says nothing of it.
func TestASteeredResultThatTheProgramTakesIntoAnotherTurnGoesInOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.agent.Steering = true
		r.agent.Steered = func(string) string { return legionacp.OutcomeStartedNewTurn }
		r.launch()
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			<-turn.Steers()
			return agentruntest.Outcome{}
		}
		r.turn("m-1", "Do it.").next()
		r.jobEnds("job:call_1", result)
		pass(time.Minute)
		wantHeld(t, r, "job:call_1")
		r.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Write(result)
			return agentruntest.Outcome{}
		})
		pass(time.Minute)
		wantPrompts(t, r, "Do it.")
		wantShown(t, r, result, 1)
		wantHeld(t, r)
	})
}

func TestAResultIsHeldWhileNobodyCanReadTheConversation(t *testing.T) {
	t.Parallel()
	for name, steering := range map[string]bool{"in a turn of its own": false, "in a turn that ran": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				s.silent = true
				r.agent.Steering = steering
				r.launch()
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "Do it." {
						turn.Show()
						<-turn.Steers()
						return agentruntest.Outcome{}
					}
					return turn.Reply("Done.")
				}
				want := result
				if steering {
					want = "Do it."
					r.turn("m-1", want).next()
				}
				s.unread.Store(true)
				r.jobEnds("job:call_1", result)
				pass(time.Hour)
				wantPrompts(t, r, want)
				wantHeld(t, r, "job:call_1")
				s.unread.Store(false)
				pass(time.Minute)
				wantPrompts(t, r, want)
				wantShown(t, r, result, 1)
				wantHeld(t, r)
			})
		})
	}
}

// Codex itself brings the result of a subagent to the model, but starts no turn for it.
func TestAJobWhoseResultTheProgramBringsStartsATurnOnlyWhenTheModelLacksIt(t *testing.T) {
	t.Parallel()
	const line = "Your background subagent One ended."
	for name, untold := range map[string]string{"the model has it": "", "the model lacks it": line} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, s := scripted(t)
				s.untold.Store(line)
				r.agent.Steering = true
				r.launch()
				finish := make(chan struct{})
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() == "Do it." {
						turn.Show()
						turn.Until(finish)
						return agentruntest.Outcome{}
					}
					return turn.Reply("Done.")
				}
				r.turn("m-1", "Do it.").next()
				r.sendJob(map[string]any{"id": "job:One", "name": "subagent One", "untold": true})
				pass(time.Minute)
				if asked := s.asked.Load(); asked != 0 {
					t.Errorf("the runner asked %d times what the model lacks while a turn ran, which can still bring it", asked)
				}
				for _, request := range r.agent.Requests() {
					if strings.Contains(request.Method, "steering") {
						t.Errorf("the turn that ran got %s", request.Params)
					}
				}
				wantShown(t, r, line, 0)
				wantHeld(t, r, "job:One")
				s.untold.Store(untold)
				close(finish)
				pass(time.Hour)
				if untold == "" {
					wantPrompts(t, r, "Do it.")
				} else {
					wantPrompts(t, r, "Do it.", line)
					wantHeld(t, r, "job:One")
					r.turn("m-2", "Go on.").next()
					pass(time.Minute)
					wantHeld(t, r, "job:One")
					s.untold.Store("")
					r.turn("m-3", "And on.").next()
					pass(time.Minute)
					wantPrompts(t, r, "Do it.", line, "Go on.", "And on.")
				}
				wantHeld(t, r)
			})
		})
	}
}

type subagents struct{ agentrun.Program }

func (subagents) Capabilities() acp.ClientCapabilities {
	return acp.ClientCapabilities{Subagents: &acp.SubagentCapabilities{}}
}

func TestTheProgramGetsItsCapabilities(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.wrap = func(program agentrun.Program) agentrun.Program { return subagents{program} }
		r.launch()
		var initialized acp.InitializeRequest
		if err := json.Unmarshal(r.agent.Requests()[0].Params, &initialized); err != nil {
			t.Fatal(err)
		}
		if initialized.ClientCapabilities.Subagents == nil {
			t.Fatalf("the program was told %+v, without the program's capabilities", initialized.ClientCapabilities)
		}
	})
}
