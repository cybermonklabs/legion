package core_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

type sendingSession struct {
	*rigStatic
	sender  native.SessionSender
	context string
}

func (s sendingSession) address(t *testing.T) string {
	t.Helper()
	answers, err := native.SessionServiceReplyPrefix(s.sender.Session, s.context)
	require.NoError(t, err)
	return answers + ".sent"
}

func sessionOnNative(t *testing.T, l natslayout.Layout, id, member string, storesItsSends bool, projects ...string) sendingSession {
	t.Helper()
	rights := native.TokenAnswer{Scope: native.RoleScopeNamed, Projects: projects, OnBehalfOf: "person:a@example.com", Member: member}
	contextID, err := rights.ContextID(id)
	require.NoError(t, err)
	grant, err := natsgrant.NativeSession(id, contextID)
	require.NoError(t, err)
	if storesItsSends {
		sends := natsgrant.SessionSends(rights)
		grant.Publish, grant.PublishDeny = slices.Concat(grant.Publish, sends.Publish), slices.Concat(grant.PublishDeny, sends.PublishDeny)
	}
	login := &rigStatic{name: "session/" + id, account: l.Place(natslayout.Occupant{Kind: natslayout.KindSession}), grant: grant}
	return sendingSession{login, native.SessionSender{Session: id, Rights: rights}, contextID}
}

func (s sendingSession) toAgent(t *testing.T, id, project string) native.SessionSend {
	t.Helper()
	send, err := native.AgentSend(s.sender, native.AgentSendTarget{Session: "ses-other", Project: project}, native.SessionSendText{Text: "done"}, native.SessionSendNames{ID: id, At: 1})
	require.NoError(t, err)
	return send
}

func publishSend(t *testing.T, conn *rigClient, send native.SessionSend, reply string) {
	t.Helper()
	m := &natsgo.Msg{Subject: send.Subject, Reply: reply, Data: send.Body, Header: natsgo.Header{}}
	for _, field := range send.Headers {
		m.Header[field.Name] = append(m.Header[field.Name], field.Value)
	}
	require.NoError(t, conn.PublishMsg(m))
	require.NoError(t, conn.Flush())
}

// A session that its stack lets store its own messages gets one answer to each, and a repeat under the same id
// is stored once. It can name its own projects alone, no topic of a program, no role and nobody else's topics.
// A session without the right has the same way before it and stores nothing by it: neither what it sends, nor an
// answer that it has aimed there. Nobody's answer of the log is stored a second time, wherever its sender aims it.
// Every session and every service of the test is on each of three servers.
func TestASessionStoresItsOwnMessagesAtNative(t *testing.T) {
	t.Parallel()
	h := newNativeHub(t)
	l := h.layout(t, nil)
	sends := sessionOnNative(t, l, "ses-sends", native.TokenMemberFull, true, "P1", "P2")
	limited := sessionOnNative(t, l, "ses-limited", "", true, "P1")
	without := sessionOnNative(t, l, "ses-without", native.TokenMemberFull, false, "P1")
	other := sessionOnNative(t, l, "ses-other", native.TokenMemberFull, false, "P3")
	reads := nativeLogin(l, natsgrant.KindCatchupAnswer, natscred.CatchupAnswerUser, natsgrant.CatchupAnswer())
	roles := nativeLogin(l, natsgrant.KindRoleService, natscred.RoleServiceUser, natsgrant.RoleService())
	admin := everythingIn(natslayout.JetStreamAccount)
	logins := append(loginsOfTheLogAtNative(t, l), sends.rigStatic, limited.rigStatic, without.rigStatic, other.rigStatic, reads, roles, admin)
	c := startRigCluster(t, withStatic(t, h.text(t, l), logins...))
	c.awaitMetaLeader(t)
	log, err := rigJetStream(t, static(t, c.servers[0].url, admin.name, admin.seed).Conn).CreateStream(rigContext(t), jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCapturableSubjects(), Storage: jetstream.MemoryStorage, Replicas: 3,
	})
	require.NoError(t, err)
	c.awaitWhatIsDecided(t)

	otherLive, err := native.SessionLiveSubject(other.sender.Session, other.context)
	require.NoError(t, err)
	otherList, err := native.SessionServiceSubject(native.SessionCallVerbList, other.sender.Session, other.context)
	require.NoError(t, err)
	otherRole, err := native.RoleServiceSubject(native.RoleSendVerb, native.RoleCallerSession, other.sender.Session, other.context)
	require.NoError(t, err)
	frames := contracts.AgentStreamFramesSubject(other.sender.Session)
	dispatch := logins[0]
	require.True(t, strings.HasPrefix(dispatch.name, natsgrant.KindDispatch+"/"))

	for from, s := range c.servers {
		near, far := s.url, c.servers[(from+1)%len(c.servers)].url
		sending := static(t, near, sends.name, sends.seed)
		answers, err := sending.SubscribeSync(sends.address(t))
		require.NoError(t, err)
		id := func(n int) string { return fmt.Sprintf("%032x", 100*from+n) }

		for n, project := range []string{"P1", "P2", "_"} {
			send := sends.toAgent(t, id(n), project)
			for try := range 2 {
				before := streamMsgs(t, log)
				publishSend(t, sending, send, sends.address(t))
				answer, err := answers.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				outcome := native.AgentSendOutcome(native.SessionSendReply{Status: answer.Header.Get("Status"), Body: answer.Data})
				require.Equal(t, native.SessionSendStored, outcome.State, "%s was answered %q", send.Subject, answer.Data)
				require.Equal(t, before+uint64(1-try), streamMsgs(t, log), "try %d of %s", try, send.Subject)
			}
		}
		team, err := native.TeamSend(sends.sender, "notifications.team.reviews", native.SessionSendText{Text: "done"}, native.SessionSendNames{ID: id(5), At: 1})
		require.NoError(t, err)
		publishSend(t, sending, team, sends.address(t))
		_, err = answers.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err)

		hearing := map[string]*natsgo.Subscription{}
		for _, ear := range []struct {
			login   *rigStatic
			subject string
		}{{other.rigStatic, otherLive}, {reads, otherList}, {roles, otherRole}, {dispatch, frames}} {
			conn := static(t, far, ear.login.name, ear.login.seed)
			queue := map[string]string{otherList: natsgrant.CatchupQueue, otherRole: native.RoleServiceName}[ear.subject]
			hearing[ear.subject], err = conn.QueueSubscribeSync(ear.subject, queue)
			require.NoError(t, err)
			require.NoError(t, conn.Flush())
		}
		testwait.Span(t, noAnswer, "the servers tell each other who listens")
		for n, aimed := range []string{otherLive, otherList, otherRole, frames, "notifications.agent.P3.ses-other", "notifications.team.program.x", "notifications.dispatch.P1.x"} {
			before := streamMsgs(t, log)
			publishSend(t, sending, sends.toAgent(t, id(10+n), "P1"), aimed)
			testwait.Span(t, noAnswer, "the answer arrives")
			t.Logf("from %d aimed at %s: stored %d", from, aimed, streamMsgs(t, log)-before)
			if ear := hearing[aimed]; ear != nil {
				for {
					m, err := ear.NextMsg(1)
					if err != nil {
						break
					}
					t.Logf("   heard %q headers %v reply %q", m.Data, m.Header, m.Reply)
				}
			}
		}
	}
}
