package core_test

import (
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func roleSendOn(t *testing.T, step natslayout.Step, account string) (*natsgo.Msg, error) {
	t.Helper()
	const id = "layout-role-session"
	h := newRigHub(t, step)
	l := h.layout(t, nil)
	occupant := natslayout.Occupant{Kind: natsgrant.KindRoleService, User: natscred.RoleServiceUser}
	if account != "" {
		i := slices.IndexFunc(l.Placements, func(p natslayout.Placement) bool { return p.Occupant == occupant })
		require.GreaterOrEqual(t, i, 0, "%s places no role service", step)
		l.Placements[i].Account = account
	}
	s := startRigServer(t, "layout-"+string(step), "", h.text(t, l))
	callout := h.startCallout(t, []string{s.url}, "")

	roles, err := service(t, s.url, natsgrant.KindRoleService, "", "")
	require.NoError(t, err)
	require.Equal(t, l.Place(occupant), s.account(t, roles.Conn))
	listener, err := service(t, s.url, natsgrant.KindListener, "", "")
	require.NoError(t, err)
	_, err = listener.QueueSubscribe(native.RolePassSubject, native.RolePassQueue, func(m *natsgo.Msg) {
		_ = m.Respond([]byte("stored " + string(m.Data)))
	})
	require.NoError(t, err)
	ctx := rigContext(t)
	_, err = roles.QueueSubscribe(native.RoleServicePrefix+native.RoleSendVerb+".>", native.RoleServiceName, func(m *natsgo.Msg) {
		answer, err := roles.RequestWithContext(ctx, native.RolePassSubject, m.Data)
		if err != nil {
			_ = m.Respond([]byte("no listener: " + err.Error()))
			return
		}
		_ = m.Respond(answer.Data)
	})
	require.NoError(t, err)
	require.NoError(t, listener.FlushWithContext(ctx))
	require.NoError(t, roles.FlushWithContext(ctx))

	session, err := callout.sessionClient(t, s.url, id)
	require.NoError(t, err)
	contextID, err := native.TokenAnswer{Scope: sessionProjectScope}.ContextID(id)
	require.NoError(t, err)
	send, err := native.RoleSendSubject(native.RoleCallerSession, id, contextID)
	require.NoError(t, err)
	reply, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, id, contextID)
	require.NoError(t, err)
	inbox := reply + ".send"
	answers, err := session.SubscribeSync(inbox)
	require.NoError(t, err)
	require.NoError(t, session.PublishRequest(send, inbox, []byte("a send")))
	answer, err := answers.NextMsgWithContext(ctx)
	require.Empty(t, roles.errs.String(), "the server refused the role service")
	require.Empty(t, listener.errs.String(), "the server refused the listener")
	require.Empty(t, session.errs.String(), "the server refused the session")
	return answer, err
}

func TestARoleSendCrossesTheRoleServiceOnThePlacedLayout(t *testing.T) {
	t.Parallel()
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			answer, err := roleSendOn(t, step, "")
			require.NoError(t, err)
			require.Equal(t, "stored a send", string(answer.Data))
		})
		t.Run(string(step)+"/control: placed in the serving account", func(t *testing.T) {
			t.Parallel()
			_, err := roleSendOn(t, step, natslayout.ServingAccount)
			require.ErrorIs(t, err, natsgo.ErrNoResponders)
		})
	}
}
