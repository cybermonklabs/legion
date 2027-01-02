package daemon

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheArchitectHearsOncePerAttemptThatTheBrokerRefusesTheAgentsKey(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		outages int32
		told    int
	}{
		"the broker refuses for good":                 {told: 1},
		"the broker refuses for good after an outage": {outages: 1, told: 1},
		"the broker has an outage":                    {outages: math.MaxInt32},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if asked.Add(1) <= tc.outages {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":"unavailable"}`))
					return
				}
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"access_denied"}`))
			}))
			defer server.Close()
			clock := newWaveClock()
			r := newOldPodRigWithRegistrar(t, true, onClaudeCode, testWorkerRegistrar(t, server), clock)
			r.w.records = record.NewStore()
			wantTold := func(when string) {
				t.Helper()
				testwait.Eventually(t, "the agent to be ready "+when, func() bool { return r.machine.Published().State == supervise.StateReady })
				testwait.Returns(t, "the first registration to settle "+when, r.machine.Wait)
				clock.advance(time.Minute)
				testwait.Returns(t, "the later registration to settle "+when, r.machine.Wait)
				r.pass()
				r.pass()
				notices := noticesOfKind(t, r.st.Pool(), custodyTestIssue, record.MessageRefusedNotice)
				if len(notices) != tc.told {
					t.Fatalf("%s, the architect was told %d times, want %d: %+v", when, len(notices), tc.told, notices)
				}
				if r.launch().Session != "" {
					t.Fatalf("%s, the task was bound to an agent without a registered key", when)
				}
			}

			worker, _ := r.startConvertedTaskWorker(r.pass)
			wantTold("after the first process")
			first, asks := r.launch(), asked.Load()
			for _, notice := range noticesOfKind(t, r.st.Pool(), custodyTestIssue, record.MessageRefusedNotice) {
				if notice.Role != claim.RoleArchitect {
					t.Errorf("the notice goes to %s, want the architect", notice.Role)
				}
				for _, part := range []string{"implementer of " + custodyTestIssue, "task " + r.task, r.attempt, "access_denied"} {
					if !strings.Contains(notice.Reason, part) {
						t.Errorf("the notice does not name %q: %s", part, notice.Reason)
					}
				}
			}

			const pod, generation = "worker-key-pod", 2
			next := fake.SpawnResult{Locator: runtime.Locator{
				Runtime: runtime.RuntimeSandbox, Claim: r.token, Incarnation: runtime.SandboxIncarnation(pod, generation),
				Sandbox: &runtime.SandboxLocator{Namespace: "example", Name: pod, PodUID: pod, Container: runtime.IssuePodContainer, Generation: generation},
			}}
			r.rt.ScriptSpawn(next)
			r.rt.ScriptResume(next)
			r.dies()
			r.pass()
			r.w.agentRuns.AgentStateTold(r.token, pod, 1, shimwire.LauncherChild{
				Generation: generation, PID: 43,
				Agent:        &shimwire.LauncherAgent{Session: worker, Conversation: worker},
				AgentSecrets: &shimwire.AgentSecretsHello{Thumbprint: "the-key-of-the-second-process"},
			})
			wantTold("after the second process")
			if second := r.launch(); second.Launch == first.Launch || asked.Load() == asks {
				t.Fatalf("no second process asked the broker: launch %d after %d, %d requests after %d", second.Launch, first.Launch, asked.Load(), asks)
			}
		})
	}
}

func TestATaskStartsInItsLiveAgentOnceTheBrokerTakesTheKeyItRefused(t *testing.T) {
	t.Parallel()
	var repaired atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !repaired.Load() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"access_denied"}`))
			return
		}
		var asked struct {
			Session    string `json:"session"`
			Thumbprint string `json:"thumbprint"`
			Generation int64  `json:"generation"`
		}
		if err := json.NewDecoder(req.Body).Decode(&asked); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"pod_uid": "worker-key-pod", "session": asked.Session, "thumbprint": asked.Thumbprint,
			"generation": asked.Generation, "expires_at": time.Now().Add(24 * time.Hour)})
	}))
	defer server.Close()
	clock := newWaveClock()
	r := newOldPodRigWithRegistrar(t, true, onClaudeCode, testWorkerRegistrar(t, server), clock)
	r.w.records = record.NewStore()
	worker, _ := r.startConvertedTaskWorker(r.pass)
	testwait.Eventually(t, "the agent to be ready", func() bool { return r.machine.Published().State == supervise.StateReady })
	testwait.Returns(t, "the refusal to settle", r.machine.Wait)
	r.pass()
	if told := len(noticesOfKind(t, r.st.Pool(), custodyTestIssue, record.MessageRefusedNotice)); told != 1 || r.launch().Session != "" {
		t.Fatalf("after the refusal the architect was told %d times and the task is in session %q, want once and none", told, r.launch().Session)
	}
	process := r.machine.Published().Locator.Incarnation

	repaired.Store(true)
	clock.advance(5 * time.Minute)
	testwait.Returns(t, "the next registration to settle", r.machine.Wait)
	r.pass()

	if got := r.launch().Session; got != worker || r.machine.Published().Locator.Incarnation != process {
		t.Fatalf("once the broker takes the key, the task is in session %q of process %s, want %s of %s", got, r.machine.Published().Locator.Incarnation, worker, process)
	}
}
