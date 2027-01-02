package beside

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/stretchr/testify/require"
)

func offered(t *testing.T, c *Conversation, m Message, settled func(string)) (*entry, map[string]any, bool) {
	t.Helper()
	c.Put(m, settled)
	e, _, _ := c.next()
	require.NotNil(t, e)
	e.state = sending
	meta := map[string]any{}
	return e, meta, c.offers(t.Context(), e, meta)
}

func TestAMessageOfARoleGoesWithTheEpochOfTheClaim(t *testing.T) {
	t.Parallel()
	c := NewConversation(nil, nil)
	c.AnswerRoles(func(_ context.Context, role string) (bool, uint64, error) { return role == "lead", 7, nil })
	_, meta, goes := offered(t, c, Message{ID: "m1", Role: "lead"}, func(string) { t.Error("the message was settled") })
	require.True(t, goes)
	require.Equal(t, map[string]any{legionacp.KeyRole: "lead", legionacp.KeyHolderEpoch: uint64(7)}, meta)
}

func TestAMessageOfARoleThatMovedNeverGoesIn(t *testing.T) {
	t.Parallel()
	c := NewConversation(nil, nil)
	c.AnswerRoles(func(context.Context, string) (bool, uint64, error) { return false, 3, nil })
	refused := make(chan string, 1)
	_, _, goes := offered(t, c, Message{ID: "m1", Role: "lead"}, func(reason string) { refused <- reason })
	require.False(t, goes)
	require.Equal(t, legionacp.ReasonRoleMoved, <-refused)
	require.Nil(t, c.entry("m1"))
}

func TestAClaimThatCannotBeReadSendsTheMessageAgainLater(t *testing.T) {
	t.Parallel()
	c := NewConversation(nil, nil)
	c.AnswerRoles(func(context.Context, string) (bool, uint64, error) { return false, 0, errors.New("no answer") })
	e, _, goes := offered(t, c, Message{ID: "m1", Role: "lead"}, func(string) { t.Error("the message was settled") })
	require.False(t, goes)
	require.Equal(t, toSend, e.state)
	require.True(t, e.after.After(time.Now()))
}

func TestAMessageWithoutARoleOrClaimsIsNotChecked(t *testing.T) {
	t.Parallel()
	failing := func(context.Context, string) (bool, uint64, error) { return false, 0, errors.New("no answer") }
	for name, tc := range map[string]struct {
		claims func(context.Context, string) (bool, uint64, error)
		role   string
	}{"no role": {failing, ""}, "no claims": {nil, "lead"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := NewConversation(nil, nil)
			c.AnswerRoles(tc.claims)
			_, meta, goes := offered(t, c, Message{ID: "m1", Role: tc.role}, func(string) { t.Error("the message was settled") })
			require.True(t, goes)
			require.Empty(t, meta)
		})
	}
}

func TestTheLauncherHearsWhetherTheClaimStillStands(t *testing.T) {
	t.Parallel()
	c := NewConversation(nil, nil)
	require.True(t, c.joined("s1"))
	ask := func(session string, epoch uint64) (any, *acp.RequestError) {
		params, err := json.Marshal(legionacp.RoleHeldParams{SessionID: session, Role: "lead", HolderEpoch: epoch})
		require.NoError(t, err)
		return c.roleHeld(t.Context(), params)
	}
	_, refusal := ask("s1", 7)
	require.NotNil(t, refusal, "a program that reads no claims answers no question of them")
	c.AnswerRoles(func(context.Context, string) (bool, uint64, error) { return true, 7, nil })
	got, refusal := ask("s1", 7)
	require.Nil(t, refusal)
	require.Equal(t, legionacp.RoleHeldResult{Held: true}, got)
	got, refusal = ask("s1", 6)
	require.Nil(t, refusal)
	require.Equal(t, legionacp.RoleHeldResult{Held: false}, got, "a later claim of the same session is another claim")
	_, refusal = ask("s2", 7)
	require.NotNil(t, refusal)
}

func TestTheClaimOfALapsedHolderStillNamesIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status int
		body   string
		held   bool
		epoch  uint64
	}{
		"live":    {http.StatusOK, `{"holder":"s1","holder_epoch":5}`, true, 5},
		"another": {http.StatusOK, `{"holder":"s2","holder_epoch":6}`, false, 6},
		"lapsed":  {http.StatusNotFound, `{"holder":"s1","holder_epoch":5,"reason":"lapsed"}`, true, 5},
		"none":    {http.StatusNotFound, `{"error":"no holder for role lead","reason":"unclaimed"}`, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "/v1/roles/lead", r.URL.Path)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)
			l := &link{Settings: Settings{ListenerURL: server.URL}, session: "s1", http: server.Client()}
			held, epoch, err := l.claim(t.Context(), "lead")
			require.NoError(t, err)
			require.Equal(t, tc.held, held)
			require.Equal(t, tc.epoch, epoch)
		})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	t.Cleanup(server.Close)
	l := &link{Settings: Settings{ListenerURL: server.URL}, session: "s1", http: server.Client()}
	_, _, err := l.claim(t.Context(), "lead")
	require.Error(t, err)
}
