package beside

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

func (p *pod) admits(messages bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = !messages
}

// leaves asks the program to give back what it holds, and answers its status.
func (p *pod) leaves(t *testing.T) int {
	t.Helper()
	p.program.Terminate(t)
	p.program.WaitExit(t, "SIGTERM")
	return p.program.Cmd.ProcessState.ExitCode()
}

func TestAnOrderlyEndGivesRoleAndRegistrationBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, role, legions string
		freed, next         bool
	}{
		{"the agent's own role", "lead", "", false, false},
		{"Legion's role", legionsRole, legionsRole, false, false},
		{"Legion's role, which Envoy freed", legionsRole, legionsRole, true, false},
		{"the agent's own role, and a new conversation", "lead", "", false, true},
		{"Legion's role, and a new conversation", legionsRole, legionsRole, false, true},
		{"Legion's role, which Envoy freed, and a new conversation", legionsRole, legionsRole, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			role := row.role
			server := listenerservertest.Start(t, listenerservertest.WithRetryWindow(time.Second))
			p := newPodAt(t, server, server.URL, row.legions, http.NotFoundHandler(), (*hub).begin)
			testwait.Eventually(t, "the agent to be registered", func() bool { return p.registered(t).SessionID == hubSession })
			wakes, err := testnats.Connect(t, server.NATSURL()).SubscribeSync(bus.LegionWakeTopic)
			require.NoError(t, err)
			var said map[string]any
			require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/subscribe", map[string]any{"topics": []string{team}}, &said))
			if row.legions == "" {
				require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, "/role", map[string]any{"role": role}, &said))
			}
			p.awaitRole(t, role)
			before := p.holder(t, role).ClientInstanceID

			// Legion suspends an agent that has nothing to do, and that takes nothing more.
			p.end(acp.StopReasonEndTurn)
			p.admits(false)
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

			if row.freed {
				// Envoy does this when it has not heard of the session for an hour. A claim that still stands counts
				// again as soon as the session is registered.
				require.NoError(t, server.ReleaseRole(role))
			}
			p.resumed = !row.next
			if row.next {
				p.stop()
				p.startAs("conversation-2")
				p.begin()
			}
			began := time.Now()
			p.startProgram(t)
			p.awaitRole(t, role)
			require.Less(t, time.Since(began), 20*time.Second, "the role came only with a second look")
			require.Equal(t, before, p.holder(t, role).ClientInstanceID)
			p.admits(true)
			p.awaitWaiting(t, 2)
			_, waiting := p.texts()
			require.ElementsMatch(t, []string{"for the role", "for the session"}, waiting)
			require.Contains(t, p.described(t).Topics, followed{team, "both"})
		})
	}
}

func TestARegistrationThatStaysIsNotGivenBack(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) {
		return http.StatusOK, listenerwire.DeleteSessionResponse{Deleted: new(false), Reason: "the registration belongs to another client instance"}
	})
	require.ErrorContains(t, l.giveBack(t.Context()), "still registered")
}

// A launcher that asked for a give-back in that moment must not take this end for one.
func TestTheEndOfTheSessionIsNoGiveBack(t *testing.T) {
	t.Parallel()
	p := startLegionsPod(t)
	p.sayEnded()
	p.stop()
	p.program.WaitExit(t, "the end of the session")
	require.Equal(t, 1, p.program.Cmd.ProcessState.ExitCode(), "%s", p.program.Output.String())
	require.Equal(t, hubSession, p.registered(t).SessionID)
	require.Equal(t, hubSession, p.holder(t, legionsRole).Holder)
}

// Legion does not suspend the agent then: the launcher starts the program again.
func TestAnEndWithoutAnAnswerOfEnvoyLosesNothing(t *testing.T) {
	t.Parallel()
	for _, hangs := range []bool{true, false} {
		t.Run(fmt.Sprintf("Envoy hangs=%t", hangs), func(t *testing.T) {
			t.Parallel()
			server := listenerservertest.Start(t)
			target, err := url.Parse(server.URL)
			require.NoError(t, err)
			proxy := httputil.NewSingleHostReverseProxy(target)
			var away atomic.Bool
			met := make(chan struct{}, 100)
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !away.Load() {
					proxy.ServeHTTP(w, r)
					return
				}
				met <- struct{}{}
				if hangs {
					// With an unread request the server would not see that the caller is gone.
					_, _ = io.Copy(io.Discard, r.Body)
					<-r.Context().Done()
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(front.Close)
			p := newPodAt(t, server, front.URL, legionsRole, http.NotFoundHandler(), (*hub).begin)
			p.awaitRole(t, legionsRole)
			before := p.holder(t, legionsRole).ClientInstanceID

			away.Store(true)
			if hangs {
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
			_, waiting := p.texts()
			require.ElementsMatch(t, []string{"for the role", "for the session"}, waiting)
			p.awaitRole(t, legionsRole)
			require.Equal(t, before, p.holder(t, legionsRole).ClientInstanceID)
			require.False(t, strings.Contains(p.program.Output.String(), "no longer has the role"))
		})
	}
}
