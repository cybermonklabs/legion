package beside

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/stretchr/testify/require"
)

// The agent ended before its program had signed in, and its conversation is nowhere.
func (p *pod) losesConversation(t *testing.T) {
	t.Helper()
	p.again = hubSession
	p.startProgram(t)
	p.program.WaitExit(t, "the end of the lost conversation")
	saved, waiting := p.texts()
	require.Empty(t, append(saved, waiting...))
}

func (p *pod) losing() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gone = true
}

func TestTheNextConversationHasTheMailOfOneThatNeverSignedIn(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t)
	p := podAt(t, server, server.URL, legionsRole, http.NotFoundHandler())
	p.throughListener(t, toThisSession("m1", "for the lost conversation"))
	p.losing()
	p.losesConversation(t)
	require.Equal(t, hubSession, p.registered(t).SessionID)
	require.Empty(t, p.holder(t, legionsRole).Holder, "a session with no agent has the role")

	p.mu.Lock()
	p.gone, p.again = false, ""
	p.mu.Unlock()
	p.startAs("conversation-2")
	p.begin()
	p.startProgram(t)
	p.awaitWaiting(t, 1)
	p.save()
	p.awaitRole(t, legionsRole)
	p.tellRole(t, legionsRole)
	p.awaitWaiting(t, 1)
	saved, _ := p.texts()
	require.Equal(t, []string{"for the lost conversation"}, saved)
}

func TestALostConversationHasItsListOfTheNativePathOnce(t *testing.T) {
	t.Parallel()
	h := startNativeHub(t, pathNative)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the program asks the listener for %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(listener.Close)
	p := h.pod(t, listener.URL, testnats.StartProxy(t, h.url))
	p.role = legionsRole
	h.brings(t, toThisSession("m1", "for the lost conversation"))
	p.losing()
	p.losesConversation(t)
	h.awaitGone(t)
	own, err := readAsked(Settings{StateDir: p.state}.askedFile())
	require.NoError(t, err)
	require.NotNil(t, own.Mail[hubSession].List, "the next session of the agent cannot show that this one was its own")
	require.Zero(t, h.mail.Handled(), "the message is confirmed, and no conversation has it")
	h.mu.Lock()
	traded := h.traded
	h.mu.Unlock()
	require.NotZero(t, traded)

	p.losesConversation(t)
	h.mu.Lock()
	defer h.mu.Unlock()
	require.Equal(t, traded, h.traded, "a session that had signed in signs in again for no agent")
}
