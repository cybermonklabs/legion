package beside

import (
	"maps"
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
// role service refuses it while the other session holds it, the program notes the loss, and the agent hears of it
// in its next turn, as any agent whose role another session took does (news is quiet and starts no turn). The other
// session keeps the role through the next registrations.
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
	p.admits(true)
	p.startProgram(t)
	testwait.Eventually(t, "the agent to be registered again", func() bool { return p.registered(t).SessionID == hubSession })
	want := "This session does not have the role " + legionsRole + " now, and the role's mail does not come here: " + legionsRole + " is held by session session-other"
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		require.Equal(t, "session-other", p.holder(t, legionsRole).Holder, "the resumed program took the other session's role over")
		own, err := readAsked(Settings{StateDir: p.state}.askedFile())
		if err == nil && own.Lost != "" && slices.ContainsFunc(own.News, func(one news) bool { return strings.Contains(one.Text, want) }) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a minute after the resume the program has not noted that session-other holds %s: it saved %+v (error %v), and the session says %+v",
				legionsRole, own, err, p.described(t))
		}
	}
	p.send(t, 1)
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		p.mu.Lock()
		turn, taken, texts := p.turn, append(slices.Clone(p.conversation), p.waiting...), maps.Clone(p.hub.texts)
		p.mu.Unlock()
		// The news has no sender's header, so it is read whole, as the other tests of role news read it.
		if slices.ContainsFunc(taken, func(id string) bool { return strings.Contains(texts[id], want) }) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a minute after a message came the agent's turn %q has not told it that session-other holds %s: the turn took %q, and the program sent %q",
				turn, legionsRole, taken, texts)
		}
	}
	p.passes(t)
	require.Equal(t, "session-other", p.holder(t, legionsRole).Holder, "the other session's claim was taken over")
	require.Empty(t, p.described(t).Role)
}
