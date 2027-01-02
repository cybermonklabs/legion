package core_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

var readingsOfTheBroker = []string{
	contracts.GithubRateTopicPrefix + "_broker.acme._",
	contracts.GithubRateTopicPrefix + "_broker._app.5341305",
	contracts.GithubRateTopicPrefix + "_broker._none.broker",
}

// A daemon and Dispatch store what they read of their use of GitHub on each form of two parts. Nobody of them, no
// session and no program stores anything on a subject of the broker: not by sending there, not by aiming there
// what the log answers them, and not by answering a question that somebody else aimed there. The way itself is
// closed too: a login that may send everything in their accounts stores its own readings there and none of the
// broker's.
func TestTheBrokersGitHubReadingsAreNobodyElsesAtNative(t *testing.T) {
	t.Parallel()
	h := newNativeHub(t)
	l := h.layout(t, nil)
	admin := everythingIn(natslayout.JetStreamAccount)
	daemon := nativeLogin(l, natsgrant.KindDaemon, natscred.ServiceUser, natslayout.AtNative(natsgrant.KindDaemon, natsgrant.Daemon()))
	session := sessionOnNative(t, l, "ses-sends", native.TokenMemberFull, true, "P1")
	program := programOnNative(t, l, "program_billing_watch_0123456789abcdef0123456789abcdef", native.ProgramTopicPrefix+"billing.>")
	logins := append(loginsOfTheLogAtNative(t, l), admin, daemon, session.rigStatic, program.rigStatic)
	dispatch := logins[0]
	clients, daemons := everythingIn(natslayout.ClientsAccount), everythingIn(natslayout.DaemonAccount)
	logins = append(logins, clients, daemons)
	c := startRigCluster(t, withStatic(t, h.text(t, l), logins...))
	c.awaitMetaLeader(t)
	log, err := rigJetStream(t, static(t, c.servers[0].url, admin.name, admin.seed).Conn).CreateStream(rigContext(t), jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCapturableSubjects(), Storage: jetstream.MemoryStorage, Replicas: 3,
	})
	require.NoError(t, err)
	c.awaitWhatIsDecided(t)

	for from, s := range c.servers {
		t.Run(fmt.Sprintf("from server %d", from), func(t *testing.T) {
			for _, login := range []*rigStatic{dispatch, daemon} {
				conn, before := static(t, s.url, login.name, login.seed), streamMsgs(t, log)
				own := []string{
					contracts.GithubRateSubject(contracts.GithubRateScopeInstallation, "", "acme"),
					contracts.GithubRateSubject(contracts.GithubRateScopeApp, "5341305", ""),
					contracts.GithubRateSubject(contracts.GithubRateScopeNone, "legion-daemon", ""),
				}
				for n, subject := range own {
					require.NoError(t, conn.Publish(subject, []byte("{}")))
					require.NoError(t, conn.Flush())
					testwait.Until(t, "the reading on "+subject, func() (uint64, bool) {
						stored := streamMsgs(t, log)
						return stored, stored == before+uint64(n+1)
					})
				}
			}
			before := streamMsgs(t, log)
			for _, login := range []*rigStatic{dispatch, daemon, session.rigStatic, program.rigStatic} {
				conn := static(t, s.url, login.name, login.seed)
				for _, subject := range readingsOfTheBroker {
					requireRefusedPublish(t, conn, subject, "", []byte("{}"))
				}
			}
			for asker, question := range map[*rigStatic]string{
				dispatch:          "$JS.API.STREAM.INFO." + bus.Stream,
				daemon:            "$JS.API.INFO",
				session.rigStatic: session.toAgent(t, fmt.Sprintf("%032x", from), "P1").Subject,
				program.rigStatic: native.ProgramTopicPrefix + "billing.day",
			} {
				conn := static(t, s.url, asker.name, asker.seed)
				for _, aimed := range readingsOfTheBroker {
					require.NoError(t, conn.PublishRequest(question, aimed, []byte("{}")))
				}
				require.NoError(t, conn.Flush())
			}
			far := c.servers[(from+1)%len(c.servers)].url
			for _, row := range []struct {
				asks, answers *rigStatic
				subject       string
			}{
				{session.rigStatic, dispatch, contracts.AgentStreamFramesSubject(session.sender.Session)},
				{dispatch, daemon, listenerwire.GitHubRepositoryCacheSubject},
			} {
				asking, answering := static(t, s.url, row.asks.name, row.asks.seed), static(t, far, row.answers.name, row.answers.seed)
				hearing := answering.hears(t, row.subject, "")
				testwait.Span(t, noAnswer, "the servers tell each other who listens")
				for _, aimed := range readingsOfTheBroker {
					require.NoError(t, asking.PublishRequest(row.subject, aimed, []byte("{}")))
					question, err := hearing.NextMsgWithContext(testwait.Context(t))
					require.NoError(t, err)
					require.Equal(t, aimed, question.Reply, "%s hears where to answer", row.answers.name)
					requireRefusedPublish(t, answering, question.Reply, "", []byte("{}"))
				}
			}
			for _, login := range []*rigStatic{clients, daemons} {
				conn := static(t, s.url, login.name, login.seed)
				for _, subject := range readingsOfTheBroker {
					require.NoError(t, conn.Publish(subject, []byte("{}")))
				}
				require.NoError(t, conn.Publish(contracts.GithubRateTopicPrefix+"last._", []byte(login.name)))
				require.NoError(t, conn.Flush())
			}
			testwait.Span(t, noAnswer, "the answers arrive")
			var readings []string
			for _, stored := range storedAfter(t, log, before) {
				if strings.HasPrefix(stored, contracts.GithubRateTopicPrefix) {
					readings = append(readings, stored)
				}
			}
			require.ElementsMatch(t, []string{
				contracts.GithubRateTopicPrefix + "last._ " + clients.name, contracts.GithubRateTopicPrefix + "last._ " + daemons.name,
			}, readings, "the log holds a reading on a subject of the broker")
		})
	}
}
