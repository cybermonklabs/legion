package core_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func roleSendOn(t *testing.T, step natslayout.Step) (*natsgo.Msg, error) {
	t.Helper()
	const id = "layout-role-session"
	h := newRigHub(t, step)
	l := h.layout(t, nil)
	occupant := natslayout.Occupant{Kind: natsgrant.KindRoleService, User: natscred.RoleServiceUser}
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
	require.NoError(t, listener.FlushWithContext(testnats.Context(t)))
	require.NoError(t, roles.FlushWithContext(testnats.Context(t)))

	session, err := callout.sessionClient(t, s.url, id)
	require.NoError(t, err)
	contextID, err := sessionAuthority.ContextID(id)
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
			answer, err := roleSendOn(t, step)
			require.NoError(t, err)
			require.Equal(t, "stored a send", string(answer.Data))
		})
	}
}

// Each call of a role's holder reaches the role service from the session that makes it and is answered
// in the session's own reply prefix, at each step and with none, under the grants that the auth service
// gives both. What the role service pushes on the session's live subject arrives there. The session is
// refused another session's call.
func TestAHoldersCallsReachTheRoleServiceAndAreAnswered(t *testing.T) {
	t.Parallel()
	for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run("step-"+string(step), func(t *testing.T) {
			t.Parallel()
			const id = "layout-role-holder"
			h := newRigHub(t, step)
			var l natslayout.Layout
			if step != natslayout.StepNone {
				l = h.layout(t, nil)
			}
			s := startRigServer(t, "layout-"+string(step), "", h.text(t, l))
			callout := h.startCallout(t, []string{s.url}, "")
			roles, err := service(t, s.url, natsgrant.KindRoleService, "", "")
			require.NoError(t, err)
			session, err := callout.sessionClient(t, s.url, id)
			require.NoError(t, err)
			contextID, err := sessionAuthority.ContextID(id)
			require.NoError(t, err)
			reply, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, id, contextID)
			require.NoError(t, err)
			live, err := native.SessionLiveSubject(id, contextID)
			require.NoError(t, err)
			pushes, err := session.SubscribeSync(live)
			require.NoError(t, err)
			answers, err := session.SubscribeSync(reply + ".>")
			require.NoError(t, err)
			ctx := rigContext(t)
			for _, verb := range []string{"claim", "read", "catchup", "receipt", "refuse", "release", "holders", "successors"} {
				_, err := roles.QueueSubscribe(native.RoleServicePrefix+verb+".>", native.RoleServiceName, func(m *natsgo.Msg) { _ = m.Respond([]byte(verb)) })
				require.NoError(t, err)
			}
			require.NoError(t, roles.FlushWithContext(ctx))
			for _, verb := range []string{"claim", "read", "catchup", "receipt", "refuse", "release"} {
				call, err := native.RoleCallSubject(verb, id, contextID)
				require.NoError(t, err)
				require.NoError(t, session.PublishRequest(call, reply+"."+verb, nil))
				answer, err := answers.NextMsgWithContext(ctx)
				require.NoError(t, err, "%s was not answered", verb)
				require.Equal(t, verb, string(answer.Data))
			}
			require.NoError(t, roles.Publish(live, []byte("mail waits")))
			push, err := pushes.NextMsgWithContext(ctx)
			require.NoError(t, err, "the push did not arrive")
			require.Equal(t, "mail waits", string(push.Data))
			require.Empty(t, roles.errs.String(), "the server refused the role service")
			require.Empty(t, session.errs.String(), "the server refused the session")
			foreign, err := native.RoleCallSubject("claim", "another-session", contextID)
			require.NoError(t, err)
			requireRefusedPublish(t, session, foreign, reply+".foreign", nil)
		})
	}
}
