package beside

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

const (
	legionsRole = "infra-lead"
	plugin      = "plugin-1"
)

// pluginClaims is how the agent's plugin takes Legion's role: from no other process.
func (p *pod) pluginClaims(t *testing.T, process string) {
	t.Helper()
	status, answer := p.call(t, http.MethodPost, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: hubSession, Role: legionsRole, Soft: true, ClientInstanceID: process})
	require.Equal(t, http.StatusOK, status, "%s", answer)
}

// sendBoth sends one message to the session and one to the role.
func (p *pod) sendBoth(t *testing.T, role string) {
	t.Helper()
	status, answer := p.call(t, http.MethodPost, "/v1/messages/send", listenerwire.SendRequest{
		TargetSession: hubSession, MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: "session-2", Message: "for the session"},
	})
	require.Equal(t, http.StatusOK, status, "%s", answer)
	p.tellRole(t, role)
}

// leaves asks the program to give back what it holds, and answers its status.
func (p *pod) leaves(t *testing.T) int {
	t.Helper()
	p.program.Terminate(t)
	p.program.WaitExit(t, "SIGTERM")
	return p.program.Cmd.ProcessState.ExitCode()
}

func (p *pod) saved(t *testing.T) asked {
	t.Helper()
	a, err := readAsked(Settings{StateDir: p.state}.askedFile())
	require.NoError(t, err)
	return a
}

func TestAnOrderlyEndGivesRoleAndRegistrationBack(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{false, true} {
		name, role := "Legion's role", legionsRole
		if own {
			name, role = "a role of the agent", "lead"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := listenerservertest.Start(t, listenerservertest.WithRetryWindow(time.Second))
			p := newPodAt(t, server, server.URL, http.NotFoundHandler(), func(*hub) {})
			testwait.Eventually(t, "the agent to be registered", func() bool { return p.registered(t).SessionID == hubSession })
			p.begin()
			wakes, err := testnats.Connect(t, server.NATSURL()).SubscribeSync(bus.LegionWakeTopic)
			require.NoError(t, err)
			var said map[string]any
			require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
			if own {
				require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": role}, &said))
			} else {
				p.pluginClaims(t, plugin)
			}
			holder := p.holder(t, role)
			require.Equal(t, hubSession, holder.Holder)

			require.Zero(t, p.leaves(t), "%s", p.program.Output.String())
			require.Empty(t, p.registered(t).SessionID)
			require.Empty(t, p.holder(t, role).Holder)
			// Nothing of the agent runs, and each message to it has Legion's daemon wake it.
			p.sendBoth(t, role)
			woken := map[string]bool{}
			testwait.Eventually(t, "a wake for the session and one for the role", func() bool {
				wake, err := wakes.NextMsg(50 * time.Millisecond)
				if err != nil {
					require.ErrorIs(t, err, nats.ErrTimeout)
					return false
				}
				var item listenerwire.Envelope
				require.NoError(t, json.Unmarshal(wake.Data, &item))
				var report listenerwire.LegionWakeReport
				require.NoError(t, json.Unmarshal([]byte(item.Payload), &report))
				woken[report.Session+report.Role] = true
				return woken[hubSession] && woken[role]
			})

			p.resumed = true
			began := time.Now()
			p.startProgram(t)
			testwait.Eventually(t, "the agent to have its role again", func() bool { return p.holder(t, role).Holder == hubSession })
			require.Less(t, time.Since(began), 20*time.Second, "the role came only with a second look")
			require.Equal(t, holder.ClientInstanceID, p.holder(t, role).ClientInstanceID)
			p.awaitWaiting(t, 2)
			require.Contains(t, p.described(t).Topics, followed{team, "both"})
			testwait.Eventually(t, "nothing to be given back any more", func() bool { return p.saved(t).Given == claimed{} })
		})
	}
}

// A launcher that asked for a give-back in that moment must not take this end for one.
func TestTheEndOfTheSessionIsNoGiveBack(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	p.pluginClaims(t, plugin)
	p.sayEnded()
	p.stop()
	p.program.WaitExit(t, "the end of the session")
	require.Equal(t, 1, p.program.Cmd.ProcessState.ExitCode(), "%s", p.program.Output.String())
	require.Equal(t, hubSession, p.registered(t).SessionID)
	require.Equal(t, hubSession, p.holder(t, legionsRole).Holder)
}

// The plugin starts again too then, and would wait minutes for a role that the program claimed before it.
func TestAStartOfTheWholeAgentLeavesLegionsRoleToThePlugin(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	p.pluginClaims(t, plugin)
	require.Zero(t, p.leaves(t), "%s", p.program.Output.String())
	require.Equal(t, claimed{legionsRole, plugin}, p.saved(t).Given)
	p.startProgram(t)
	testwait.Eventually(t, "the first look at the roles", func() bool { return p.saved(t).Given == claimed{} })
	require.Empty(t, p.holder(t, legionsRole).Holder)
	p.pluginClaims(t, "plugin-2")
}

// Legion does not suspend the agent then: the launcher starts the program again.
func TestAnEndWithoutAnAnswerOfEnvoyLosesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		away  func(r *http.Request) bool
		hangs bool
	}{
		{"Envoy hangs", func(*http.Request) bool { return true }, true},
		{"Envoy hangs when the role is back", func(r *http.Request) bool { return r.Method == http.MethodDelete }, true},
		{"Envoy refuses", func(*http.Request) bool { return true }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := listenerservertest.Start(t)
			target, err := url.Parse(server.URL)
			require.NoError(t, err)
			proxy := httputil.NewSingleHostReverseProxy(target)
			var away atomic.Bool
			met := make(chan struct{}, 100)
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !away.Load() || !row.away(r) {
					proxy.ServeHTTP(w, r)
					return
				}
				met <- struct{}{}
				if row.hangs {
					<-r.Context().Done()
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(front.Close)
			p := newPodAt(t, server, front.URL, http.NotFoundHandler(), func(*hub) {})
			testwait.Eventually(t, "the agent to be registered", func() bool { return p.registered(t).SessionID == hubSession })
			p.begin()
			p.pluginClaims(t, plugin)

			away.Store(true)
			if row.hangs {
				p.program.Terminate(t)
				testwait.Receive(t, "the program to ask Envoy", met)
				// The launcher's limit.
				p.killProgram(t)
			} else {
				require.Equal(t, 1, p.leaves(t))
			}
			require.Equal(t, hubSession, p.registered(t).SessionID)
			p.sendBoth(t, legionsRole)
			away.Store(false)
			p.resumed = true
			p.startProgram(t)
			p.awaitWaiting(t, 2)
			testwait.Eventually(t, "the agent to have its role", func() bool { return p.holder(t, legionsRole).Holder == hubSession })
			require.Equal(t, plugin, p.holder(t, legionsRole).ClientInstanceID)
			require.False(t, strings.Contains(p.program.Output.String(), "no longer has the role"))
		})
	}
}
