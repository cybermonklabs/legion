package launcher

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheLauncherFollowsTheSavesOfARunOfOhMyPi(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	command.Agent.Program = shimwire.AgentProgramOhMyPi
	env = append(env, "HOME="+t.TempDir(), ompsessions.StorageVariable+"="+ompsessions.SQLStorage,
		ompsessions.DSNFileVariable+"="+t.TempDir()+"/sessions-url")
	missing := func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return !active.missedSince.IsZero()
	}
	m.cfg.runAgent = func(_ context.Context, _ agentrun.Settings, program agentrun.Program, _ agentrun.Host, _ agentrun.Daemon, _ agentrun.Dispatch) error {
		program.Extension("_omp/session/persistence", json.RawMessage(`{"sessionId":"","failed":true,"error":"25006"}`))
		testwait.Eventually(t, "the launcher hears that the store refuses the conversation", missing)
		program.Extension("_omp/session/persistence", json.RawMessage(`{"sessionId":"","failed":false}`))
		testwait.Eventually(t, "the launcher hears that the conversation is saved again", func() bool { return !missing() })
		return nil
	}
	_ = m.startAgentRun(t.Context(), command, env, dir, active, startMark{stopped: make(chan struct{})})
}

type toldSaves struct {
	mu     sync.Mutex
	missed error
	since  time.Time
}

func (s *toldSaves) Unsaved() (since time.Time, why error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.since, s.missed
}

func (s *toldSaves) say(missed error, since time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.missed, s.since = missed, since
}

func TestTheMinuteOfARefusalRunsFromTheWriteThatTheStoreRefused(t *testing.T) {
	t.Parallel()
	const agentAge, late = 10 * time.Minute, 48 * time.Second
	for name, tc := range map[string]struct {
		since func(told time.Time) time.Time
		tells time.Duration
		back  time.Duration
	}{
		"the program hears of the refusal 48 seconds late":       {since: func(told time.Time) time.Time { return told.Add(-late) }, tells: time.Minute - late},
		"it hears later than a minute":                           {since: func(told time.Time) time.Time { return told.Add(-2 * time.Minute) }, tells: ompSavesEvery},
		"the store takes the write again before the minute ends": {since: func(told time.Time) time.Time { return told.Add(-late) }, tells: time.Minute - late, back: 10 * time.Second},
		"the program does not say since when":                    {since: func(time.Time) time.Time { return time.Time{} }, tells: time.Minute},
		"it names a time to come":                                {since: func(told time.Time) time.Time { return told.Add(time.Hour) }, tells: time.Minute},
		"it names a time before the agent started":               {since: func(told time.Time) time.Time { return told.Add(-agentAge - time.Minute) }, tells: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				out := &lockedBuffer{}
				m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out)}
				active := &child{generation: 9, pid: 42, runEnded: make(chan struct{}),
					agentRun: &shimwire.LauncherAgent{Session: "ses-1", Conversation: "ses-1"}}
				m.child = active
				program := &toldSaves{}
				go m.followSaves(active, program)
				defer close(active.runEnded)
				time.Sleep(agentAge)
				told := time.Now()
				program.say(ompsessions.ErrStaleKeeper, tc.since(told))
				if tc.back != 0 {
					time.Sleep(tc.back)
					program.say(nil, time.Time{})
				}
				time.Sleep(tc.tells - time.Since(told) - time.Millisecond)
				synctest.Wait()
				if out.String() != "" {
					t.Fatalf("the launcher said %q before %s passed", out.String(), tc.tells)
				}
				time.Sleep(2*ompSavesEvery + time.Millisecond)
				synctest.Wait()
				if tc.back != 0 {
					if out.String() != "" {
						t.Errorf("the launcher said %q of a write that the store took in the end", out.String())
					}
					return
				}
				states := decodeStates(t, out.String())
				if len(states) != 1 || states[0].Child.Agent.Unsaved == nil {
					t.Fatalf("the launcher said %+v %s after the program did, want one unsaved conversation", states, tc.tells)
				}
				want := tc.since(told)
				if tc.tells == time.Minute {
					want = told
				}
				if off := states[0].Child.Agent.Unsaved.Since.Sub(want); off < 0 || off > ompSavesEvery {
					t.Errorf("the conversation is unsaved since %s, want %s", states[0].Child.Agent.Unsaved.Since, want)
				}
			})
		})
	}
}

func TestARefusalThatLastsAMinuteIsToldOnceAndItsEndToo(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		out := &lockedBuffer{}
		m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}, writer: shimwire.NewWriter(out)}
		active := &child{generation: 9, pid: 42, runEnded: make(chan struct{}),
			agentRun: &shimwire.LauncherAgent{Session: "ses-1", Conversation: "ses-1"}}
		m.child = active
		program := &toldSaves{}
		go m.followSaves(active, program)
		after := func(passed time.Duration, missed error) []shimwire.LauncherState {
			program.say(missed, time.Time{})
			time.Sleep(passed)
			synctest.Wait()
			if out.String() == "" {
				return nil
			}
			return decodeStates(t, out.String())
		}
		refused := ompsessions.ErrStaleKeeper
		began := time.Now()
		if states := after(time.Minute, refused); len(states) != 0 {
			t.Fatalf("within a minute the launcher said %+v, want nothing", states)
		}
		states := after(5*time.Minute, refused)
		if len(states) != 1 || states[0].Child.Agent.Unsaved == nil {
			t.Fatalf("after a minute of refusals the launcher said %+v, want one state with an unsaved conversation", states)
		}
		unsaved := states[0].Child.Agent.Unsaved
		if since := unsaved.Since.Sub(began); since < 0 || since > ompSavesEvery || !strings.Contains(unsaved.Error, refused.Error()) {
			t.Errorf("the state says %+v, want the refusal since %s", unsaved, began)
		}
		states = after(time.Minute, nil)
		if len(states) != 2 || states[1].Child.Agent.Unsaved != nil {
			t.Fatalf("once the conversation is saved the launcher said %+v, want one more state, without the refusal", states)
		}
		close(active.runEnded)
		if states := after(5*time.Minute, refused); len(states) != 2 {
			t.Errorf("after the run ended the launcher said %+v, want nothing more", states[2:])
		}
	})
}
