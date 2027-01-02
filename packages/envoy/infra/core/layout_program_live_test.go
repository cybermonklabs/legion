package core_test

import (
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// A program and an agent are on each of three servers, in the accounts that the layout gives them. The
// program's stored mail and the read service's answers reach the program once, wherever it and the service
// are. The same answer also leaves CLIENTS for the sessions' account, as the tap there shows, and there the
// agent's own rights keep the agent from it: the server refuses each subscription that would bring it. The
// operator's question with the program's address for the answer brings the program nothing.
func TestAProgramAloneHearsItsMailAndAnswersAtNative(t *testing.T) {
	t.Parallel()
	const (
		name  = "program_billing_watch_0123456789abcdef0123456789abcdef"
		other = "program_billing_watch_fedcba9876543210fedcba9876543210"
		agent = "ses-layout"
	)
	contextID := strings.Repeat("a", 64)
	h := newNativeHub(t)
	l := h.layout(t, nil)
	login := func(label, kind, id string, grant func(string, string) (natsgrant.Permissions, error)) *rigStatic {
		right, err := grant(id, contextID)
		require.NoError(t, err)
		return &rigStatic{name: label, account: l.Place(natslayout.Occupant{Kind: kind}), grant: right}
	}
	program, another := login("program", natslayout.KindProgram, name, natsgrant.Program), login("another-program", natslayout.KindProgram, other, natsgrant.Program)
	session := login("session", natslayout.KindSession, agent, natsgrant.NativeSession)
	require.NotEqual(t, session.account, program.account)
	reads := nativeLogin(l, natsgrant.KindCatchupAnswer, natscred.CatchupAnswerUser, natsgrant.CatchupAnswer())
	operator := nativeLogin(l, natsgrant.KindOperator, natscred.ServiceUser, natslayout.OperatorAtNative())
	fanout := nativeLogin(l, natsgrant.KindFanout, natscred.FanoutUser, natsgrant.Fanout())
	admin := everythingIn(natslayout.MailboxesAccount)
	hearsAll := natsgrant.Permissions{Publish: []string{"layout.none"}, Subscribe: []string{native.SessionInboxPrefix + ">", native.SessionLivePrefix + ">"}}
	sessionsTap := &rigStatic{name: "fixture-sessions-tap", account: session.account, grant: hearsAll}
	clientsTap := &rigStatic{name: "fixture-clients-tap", account: natslayout.ClientsAccount, grant: hearsAll}
	c := startRigCluster(t, withStatic(t, h.text(t, l), program, another, session, reads, operator, fanout, admin, sessionsTap, clientsTap))
	c.awaitMetaLeader(t)
	_, err := rigJetStream(t, static(t, c.servers[0].url, admin.name, admin.seed).Conn).CreateStream(rigContext(t), jetstream.StreamConfig{
		Name: native.MailboxStream, Subjects: []string{"notifications.envoy.mailbox.session.>"}, Storage: jetstream.MemoryStorage, Replicas: 3,
		RePublish: &jetstream.RePublish{Source: "notifications.envoy.mailbox.session.>", Destination: native.SessionLivePrefix + ">"},
	})
	require.NoError(t, err)

	live, err := native.SessionLiveSubject(name, contextID)
	require.NoError(t, err)
	answers, err := native.SessionServiceReplyPrefix(name, contextID)
	require.NoError(t, err)
	answer := answers + ".r1"
	call, err := native.SessionServiceSubject(native.SessionCallVerbList, name, contextID)
	require.NoError(t, err)
	mail := "notifications.envoy.mailbox.session." + name + "." + contextID

	type listening struct {
		program, agent, another              *rigClient
		mail, answers, atSessions, atClients *natsgo.Subscription
	}
	hears := func(conn *rigClient, subject string) *natsgo.Subscription {
		sub, err := conn.SubscribeSync(subject)
		require.NoError(t, err)
		return sub
	}
	at := make([]listening, len(c.servers))
	for i, s := range c.servers {
		ear := listening{
			program: static(t, s.url, program.name, program.seed), agent: static(t, s.url, session.name, session.seed), another: static(t, s.url, another.name, another.seed),
		}
		inSessions, inClients := static(t, s.url, sessionsTap.name, sessionsTap.seed), static(t, s.url, clientsTap.name, clientsTap.seed)
		ear.mail, ear.answers, ear.atSessions, ear.atClients = hears(ear.program, live), hears(ear.program, answer), hears(inSessions, answer), hears(inClients, answer)
		for _, conn := range []*rigClient{ear.program, inSessions, inClients} {
			require.NoError(t, conn.Flush())
			require.NoError(t, conn.LastError())
		}
		for _, conn := range []*rigClient{ear.agent, ear.another} {
			for _, subject := range []string{answer, answers + ".>", native.SessionInboxPrefix + "*.*." + native.CatchupReplyToken + ".>", live, native.SessionLivePrefix + ">"} {
				before := conn.LastError()
				hears(conn, subject)
				requireNewViolation(t, conn, before, "Subscription", subject)
			}
		}
		at[i] = ear
	}
	drain := func(sub *natsgo.Subscription) []string {
		var got []string
		for {
			m, err := sub.NextMsg(1)
			if err != nil {
				return got
			}
			got = append(got, string(m.Data))
		}
	}
	const warmUp = "first"
	next := func(what string, sub *natsgo.Subscription) *natsgo.Msg {
		return testwait.Until(t, what, func() (*natsgo.Msg, bool) {
			for {
				m, err := sub.NextMsg(1)
				if err != nil {
					return nil, false
				}
				if string(m.Data) != warmUp {
					return m, true
				}
			}
		})
	}

	for from, s := range c.servers {
		storing := rigJetStream(t, fanout.connect(t, s.url).Conn)
		for to := range at {
			testwait.Until(t, "the program's mail reaches it", func() (int, bool) {
				_, err := storing.Publish(rigContext(t), mail, []byte(warmUp))
				require.NoError(t, err)
				n, _, err := at[to].mail.Pending()
				require.NoError(t, err)
				return n, n > 0
			})
		}
		once := "once from " + c.names[from]
		_, err := storing.Publish(rigContext(t), mail, []byte(once))
		require.NoError(t, err)

		serving, asker := reads.connect(t, s.url), at[(from+1)%len(at)].program
		calls, err := serving.QueueSubscribeSync(call, natsgrant.CatchupQueue)
		require.NoError(t, err)
		require.NoError(t, serving.Flush())
		testwait.Until(t, "the read service's answers reach both accounts on every server", func() (reached int, all bool) {
			require.NoError(t, asker.PublishRequest(call, answer, []byte(warmUp)))
			for {
				question, err := calls.NextMsg(1)
				if err != nil {
					break
				}
				require.NoError(t, question.Respond([]byte(warmUp)))
			}
			for to := range at {
				for _, sub := range []*natsgo.Subscription{at[to].answers, at[to].atSessions} {
					n, _, err := sub.Pending()
					require.NoError(t, err)
					reached += min(n, 1)
				}
			}
			return reached, reached == 2*len(at)
		})
		require.NoError(t, asker.PublishRequest(call, answer, []byte(once)))
		question := next("the read service hears the program's question", calls)
		require.Equal(t, once, string(question.Data))
		require.NoError(t, question.Respond([]byte(once)))
		require.NoError(t, serving.Flush())
		type heard struct {
			what string
			by   *natsgo.Subscription
		}
		var copies []heard
		for to, name := range c.names {
			copies = append(copies, heard{"the mail of the program on " + name, at[to].mail}, heard{"the answer to the program on " + name, at[to].answers},
				heard{"the answer in the account of the agents on " + name, at[to].atSessions})
		}
		for _, first := range copies {
			require.Equal(t, once, string(next(first.what, first.by).Data), first.what)
		}
		testwait.Span(t, noAnswer, "a second copy comes as fast as the first")
		require.Empty(t, drain(calls), "the read service heard one call twice")
		for _, second := range copies {
			require.Empty(t, drain(second.by), "%s came twice", second.what)
		}
		for to := range at {
			drain(at[to].atClients)
		}
		require.NoError(t, calls.Unsubscribe())
		require.NoError(t, serving.Flush())
	}

	require.True(t, slices.Contains(operator.grant.Publish, "$JS.API.INFO"))
	for _, s := range c.servers {
		asking := static(t, s.url, operator.name, operator.seed)
		require.NoError(t, asking.PublishRequest("$JS.API.INFO", answer, nil))
		require.NoError(t, asking.Flush())
	}
	for to := range at {
		testwait.Until(t, "the server's answers in CLIENTS", func() (int, bool) {
			n, _, err := at[to].atClients.Pending()
			require.NoError(t, err)
			return n, n >= len(c.servers)
		})
	}
	testwait.Span(t, noAnswer, "an answer that crosses comes as fast as the one that the tap heard")
	for to := range at {
		require.Empty(t, drain(at[to].answers), "the program on %s heard an answer of the server to somebody else's question", c.names[to])
	}
}
