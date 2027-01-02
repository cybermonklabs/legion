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
}

func (s *toldSaves) Unsaved() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.missed
}

func (s *toldSaves) say(missed error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.missed = missed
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
			program.say(missed)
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
