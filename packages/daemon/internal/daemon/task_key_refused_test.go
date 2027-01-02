package daemon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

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
		status int
		body   string
		told   int
	}{
		"the broker refuses for good": {status: http.StatusForbidden, body: `{"error":"access_denied"}`, told: 1},
		"the broker has an outage":    {status: http.StatusServiceUnavailable, body: `{"error":"unavailable"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asked.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			r := newOldPodRigWithRegistrar(t, true, onClaudeCode, testWorkerRegistrar(t, server), nil)
			r.w.records = record.NewStore()
			wantTold := func(when string) {
				t.Helper()
				testwait.Eventually(t, "the agent to be ready "+when, func() bool { return r.machine.Published().State == supervise.StateReady })
				testwait.Returns(t, "the refused registration to settle "+when, r.machine.Wait)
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
