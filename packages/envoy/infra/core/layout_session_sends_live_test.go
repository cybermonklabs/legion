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

func programOnNative(t *testing.T, l natslayout.Layout, name string, topics ...string) sendingSession {
	t.Helper()
	contextID := strings.Repeat("a", 64)
	grant, err := natsgrant.Program(name, contextID)
	require.NoError(t, err)
	grant.Publish = append(grant.Publish, topics...)
	login := &rigStatic{name: "program/" + name, account: l.Place(natslayout.Occupant{Kind: natslayout.KindProgram}), grant: grant}
	return sendingSession{login, native.SessionSender{Session: name}, contextID}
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
// answer that it has aimed there. No answer of the log is stored a second time, wherever its sender aims it, and
// whoever hears one that was aimed at them hears the log's own words and no address to answer. A program stores a
// message only on the topics that it has the right to.
func TestASessionStoresItsOwnMessagesAtNative(t *testing.T) {
	t.Parallel()
	h := newNativeHub(t)
	l := h.layout(t, nil)
	sends := sessionOnNative(t, l, "ses-sends", native.TokenMemberFull, true, "P1", "P2")
	limited := sessionOnNative(t, l, "ses-limited", "", true, "P1")
	without := sessionOnNative(t, l, "ses-without", native.TokenMemberFull, false, "P1")
	other := sessionOnNative(t, l, "ses-other", native.TokenMemberFull, false, "P3")
	publishes := programOnNative(t, l, "program_billing_watch_0123456789abcdef0123456789abcdef", native.ProgramTopicPrefix+"billing.>")
	follows := programOnNative(t, l, "program_billing_watch_fedcba9876543210fedcba9876543210")
	reads := nativeLogin(l, natsgrant.KindCatchupAnswer, natscred.CatchupAnswerUser, natsgrant.CatchupAnswer())
	roles := nativeLogin(l, natsgrant.KindRoleService, natscred.RoleServiceUser, natsgrant.RoleService())
	admin := everythingIn(natslayout.JetStreamAccount)
	logins := append(loginsOfTheLogAtNative(t, l), reads, roles, admin)
	for _, sender := range []sendingSession{sends, limited, without, other, publishes, follows} {
		logins = append(logins, sender.rigStatic)
	}
	c := startRigCluster(t, withStatic(t, h.text(t, l), logins...))
	c.awaitMetaLeader(t)
	log, err := rigJetStream(t, static(t, c.servers[0].url, admin.name, admin.seed).Conn).CreateStream(rigContext(t), jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCapturableSubjects(), Storage: jetstream.MemoryStorage, Replicas: 3,
	})
	require.NoError(t, err)
	c.awaitWhatIsDecided(t)
	dispatch := logins[0]
	require.True(t, strings.HasPrefix(dispatch.name, natsgrant.KindDispatch+"/"))

	const ownProject, team = "notifications.agent.P1.ses-other", "notifications.team.reviews"
	for from, s := range c.servers {
		near, far := s.url, c.servers[(from+1)%len(c.servers)].url
		id := func(n int) string { return fmt.Sprintf("%032x", 100*from+n) }
		t.Run(fmt.Sprintf("stored once from server %d", from), func(t *testing.T) {
			sending := static(t, near, sends.name, sends.seed)
			answers, err := sending.SubscribeSync(sends.address(t))
			require.NoError(t, err)
			toTeam, err := native.TeamSend(sends.sender, team, native.SessionSendText{Text: "done"}, native.SessionSendNames{ID: id(3), At: 1})
			require.NoError(t, err)
			for _, send := range []native.SessionSend{sends.toAgent(t, id(0), "P1"), sends.toAgent(t, id(1), "P2"), sends.toAgent(t, id(2), "_"), toTeam} {
				for try := range 2 {
					before := streamMsgs(t, log)
					publishSend(t, sending, send, sends.address(t))
					answer, err := answers.NextMsgWithContext(testwait.Context(t))
					require.NoError(t, err)
					outcome := native.AgentSendOutcome(native.SessionSendReply{Status: answer.Header.Get("Status"), Body: answer.Data})
					require.Equal(t, native.SessionSendStored, outcome.State, "%s was answered %q", send.Subject, answer.Data)
					require.Equal(t, try == 1, outcome.Repeat, "try %d of %s was answered %q", try, send.Subject, answer.Data)
					require.Equal(t, before+uint64(1-try), streamMsgs(t, log), "try %d of %s", try, send.Subject)
				}
			}
		})
		t.Run(fmt.Sprintf("refused from server %d", from), func(t *testing.T) {
			before := streamMsgs(t, log)
			for _, row := range []struct {
				by       sendingSession
				subjects []string
			}{
				{sends, []string{"notifications.agent.P3.ses-other", "notifications.agent.P1.ses-other.more", "notifications.team.program.x",
					"notifications.role.reviews", "notifications.dispatch.P1.x", "notifications.envoy.mailbox.session.ses-other." + other.context}},
				{limited, []string{team}},
				{without, []string{ownProject, "notifications.agent._.ses-other", team}},
			} {
				conn := static(t, near, row.by.name, row.by.seed)
				for _, subject := range row.subjects {
					requireRefusedPublish(t, conn, subject, row.by.address(t), []byte("{}"))
				}
			}
			require.Equal(t, before, streamMsgs(t, log), "a refused send is stored")
		})
		t.Run(fmt.Sprintf("a program from server %d", from), func(t *testing.T) {
			const topic = native.ProgramTopicPrefix + "billing.day"
			sending, before := static(t, near, publishes.name, publishes.seed), streamMsgs(t, log)
			answers, err := sending.SubscribeSync(publishes.address(t))
			require.NoError(t, err)
			require.NoError(t, sending.PublishRequest(topic, publishes.address(t), []byte("{}")))
			answer, err := answers.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err)
			require.Equal(t, native.SessionSendStored, native.AgentSendOutcome(native.SessionSendReply{Body: answer.Data}).State, "%q", answer.Data)
			for _, subject := range []string{native.ProgramTopicPrefix + "other", team, ownProject} {
				requireRefusedPublish(t, sending, subject, publishes.address(t), []byte("{}"))
			}
			requireRefusedPublish(t, static(t, near, follows.name, follows.seed), topic, follows.address(t), []byte("{}"))
			require.Equal(t, before+1, streamMsgs(t, log), "a refused message is stored")
		})
		t.Run(fmt.Sprintf("a service's answer aimed at the log from server %d", from), func(t *testing.T) {
			asking := static(t, near, without.name, without.seed)
			type service struct {
				login          *rigStatic
				subject, queue string
				conn           *rigClient
				asked          *natsgo.Subscription
			}
			services := []*service{
				{login: reads, subject: listCall(t, without), queue: natsgrant.CatchupQueue},
				{login: roles, subject: roleCall(t, without), queue: native.RoleServiceName},
			}
			for _, service := range services {
				service.conn = static(t, far, service.login.name, service.login.seed)
				service.asked = service.conn.hears(t, service.subject, service.queue)
			}
			testwait.Span(t, noAnswer, "the servers tell each other who listens")
			before := streamMsgs(t, log)
			for _, service := range services {
				for _, aimed := range []string{ownProject, "notifications.agent._.ses-other", team} {
					require.NoError(t, asking.PublishRequest(service.subject, aimed, []byte("{}")))
					question, err := service.asked.NextMsgWithContext(testwait.Context(t))
					require.NoError(t, err)
					require.NoError(t, question.Respond([]byte(service.login.name)))
				}
				require.NoError(t, service.conn.Flush())
			}
			testwait.Span(t, noAnswer, "the answers arrive")
			require.Empty(t, storedAfter(t, log, before), "an answer of a service is stored where its asker aimed it")
		})
		t.Run(fmt.Sprintf("the log's answer aimed elsewhere from server %d", from), func(t *testing.T) {
			sending := static(t, near, sends.name, sends.seed)
			live, err := native.SessionLiveSubject(other.sender.Session, other.context)
			require.NoError(t, err)
			type ear struct {
				login          *rigStatic
				subject, queue string
				hearing        *natsgo.Subscription
			}
			ears := []*ear{
				{login: other.rigStatic, subject: live},
				{login: reads, subject: listCall(t, other), queue: natsgrant.CatchupQueue},
				{login: roles, subject: roleCall(t, other), queue: native.RoleServiceName},
				{login: dispatch, subject: contracts.AgentStreamFramesSubject(other.sender.Session)},
				{subject: ownProject},
				{subject: "notifications.agent.P3.ses-other"},
				{subject: "notifications.team.program.x"},
				{subject: "notifications.dispatch.P1.x"},
			}
			for _, ear := range ears {
				if ear.login != nil {
					ear.hearing = static(t, far, ear.login.name, ear.login.seed).hears(t, ear.subject, ear.queue)
				}
			}
			testwait.Span(t, noAnswer, "the servers tell each other who listens")
			before := streamMsgs(t, log)
			var sent []string
			for n, ear := range ears {
				send := sends.toAgent(t, id(10+n), "P1")
				publishSend(t, sending, send, ear.subject)
				sent = append(sent, fmt.Sprintf("%s %s", send.Subject, send.Body))
				if ear.hearing == nil {
					continue
				}
				heard, err := ear.hearing.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				require.Empty(t, heard.Reply, "%s hears an address to answer", ear.subject)
				require.Equal(t, native.SessionSendStored, native.AgentSendOutcome(native.SessionSendReply{Body: heard.Data}).State, "%s hears %q", ear.subject, heard.Data)
			}
			testwait.Span(t, noAnswer, "the answers arrive")
			require.Equal(t, sent, storedAfter(t, log, before), "the log holds more than what the session sent")
		})
	}
}

func (c *rigClient) hears(t *testing.T, subject, queue string) *natsgo.Subscription {
	t.Helper()
	hearing, err := c.QueueSubscribeSync(subject, queue)
	require.NoError(t, err)
	require.NoError(t, c.Flush())
	return hearing
}

func storedAfter(t *testing.T, log jetstream.Stream, last uint64) []string {
	t.Helper()
	var stored []string
	for number := range streamMsgs(t, log) - last {
		message, err := log.GetMsg(rigContext(t), last+number+1)
		require.NoError(t, err)
		stored = append(stored, fmt.Sprintf("%s %s", message.Subject, message.Data))
	}
	return stored
}

func listCall(t *testing.T, s sendingSession) string {
	t.Helper()
	call, err := native.SessionServiceSubject(native.SessionCallVerbList, s.sender.Session, s.context)
	require.NoError(t, err)
	return call
}

func roleCall(t *testing.T, s sendingSession) string {
	t.Helper()
	call, err := native.RoleServiceSubject(native.RoleSendVerb, native.RoleCallerSession, s.sender.Session, s.context)
	require.NoError(t, err)
	return call
}
