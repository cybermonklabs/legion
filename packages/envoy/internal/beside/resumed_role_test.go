package beside

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/stretchr/testify/require"
)

// Legion's v-no-restart-release, the third run: another session claims the role that Legion gave the agent while
// the agent is suspended. The program that starts again at the resume claims the role at once, and softly: the
// role service refuses it while the other session holds it, the agent is told so, as any agent whose role another
// session took is, and the other session keeps the role through the next registrations.
//
// Control (run first): a program that claims the role outright at the resume takes it back over the other
// session's claim, and the case fails.
func TestAResumedAgentDoesNotTakeItsRoleBackFromAnotherHolder(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t, listenerservertest.WithRetryWindow(time.Second))
	p := newPodAt(t, server, server.URL, legionsRole, http.NotFoundHandler(), (*hub).begin)
	testwait.Eventually(t, "the agent to be registered", func() bool { return p.registered(t).SessionID == hubSession })
	p.awaitRole(t, legionsRole)

	p.end(acp.StopReasonEndTurn)
	p.admits(false)
	require.Zero(t, p.leaves(t), "%s", p.program.Output.String())
	require.Empty(t, p.holder(t, legionsRole).Holder)

	server.Register(t, "session-other", "INFRA-12 another implementer")
	server.Claim(t, "session-other", legionsRole)
	require.Equal(t, "session-other", p.holder(t, legionsRole).Holder)

	p.resumed = true
	p.startProgram(t)
	testwait.Eventually(t, "the agent to be registered again", func() bool { return p.registered(t).SessionID == hubSession })
	p.admits(true)
	want := "This session does not have the role " + legionsRole + " now, and the role's mail does not come here: " + legionsRole + " is held by session session-other"
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		saved, waiting := p.texts()
		if slices.ContainsFunc(append(saved, waiting...), func(text string) bool { return strings.Contains(text, want) }) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a minute after the resume the agent was not told that session-other holds %s: the role's holder is %+v, the session says %+v, the agent got %q and waits on %q",
				legionsRole, p.holder(t, legionsRole), p.described(t), saved, waiting)
		}
	}
	p.passes(t)
	require.Equal(t, "session-other", p.holder(t, legionsRole).Holder, "the other session's claim was taken over")
	require.Empty(t, p.described(t).Role)
}
