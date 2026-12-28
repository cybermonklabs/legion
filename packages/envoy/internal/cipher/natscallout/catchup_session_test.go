//go:build unix

package natscallout

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func heartbeatSubjects(t testing.TB, s *session) (heartbeat, inbox string) {
	t.Helper()
	contextID := roleContextID(t, s)
	return "envoy.catchup.v1.heartbeat.session." + s.id + "." + contextID, "_INBOX_envoy.session." + s.id + "." + contextID
}

func TestASessionSendsItsOwnHeartbeatAndHearsItsAnswerAlone(t *testing.T) {
	t.Parallel()
	a, b := newJobSession(t, "ses_a", time.Hour, "named", "INFRA"), newJobSession(t, "ses_b", time.Hour, "named", "INFRA")
	own, inbox := heartbeatSubjects(t, a)
	others, othersInbox := heartbeatSubjects(t, b)
	otherContext, otherContextInbox := heartbeatSubjects(t, newJobSession(t, "ses_a", time.Hour, "named", "INFRA", "LEGION"))
	publishes := []roleTarget{
		{"another-session", others},
		{"another-context", otherContext},
		{"below-its-own", own + ".extra"},
		{"another-verb", "envoy.catchup.v1.read.session.ses_a." + roleContextID(t, a)},
		{"its-own-answer", inbox + ".catchup.reply"},
		{"another-sessions-answer", othersInbox + ".catchup.reply"},
		{"the-address-of-an-imported-heartbeat", catchupImportReply},
		{"its-own-presence", presenceKey},
		{"the-read-services-key", readServiceKey},
	}
	subscribes := []roleTarget{
		{"its-own-heartbeat", own},
		{"its-whole-inbox", inbox + ".>"},
		{"another-reply-of-its-inbox", inbox + ".other.reply"},
		{"another-sessions-answer", othersInbox + ".catchup.reply"},
		{"its-answer-in-another-context", otherContextInbox + ".catchup.reply"},
	}
	var wide natsgrant.Permissions
	for _, target := range publishes {
		wide.Publish = append(wide.Publish, target.subject)
	}
	for _, target := range subscribes {
		wide.Subscribe = append(wide.Subscribe, target.subject)
	}
	for _, row := range []struct {
		name    string
		widened natsgrant.Permissions
		reaches bool
	}{
		{"as-answered", natsgrant.Permissions{}, false},
		{"control-a-wider-grant", wide, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCatchupHub(t, row.widened, a)
			option, _ := natscred.CatchupAnswer(hourLong(catchupAccount))
			service := connectWith(t, hub.url, option, "").Conn
			_, err := service.QueueSubscribe(natsgrant.CatchupHeartbeats, natsgrant.CatchupQueue, func(msg *nats.Msg) {
				_ = msg.Respond([]byte("answer to " + string(msg.Data)))
			})
			require.NoError(t, err)
			conn, err := connectSession(t, hub.url, a, make(chan error, 64))
			require.NoError(t, err)
			flushed(t, service, conn)

			answers := make(chan *nats.Msg, 1)
			_, err = conn.ChanSubscribe(inbox+".catchup.>", answers)
			require.NoError(t, err)
			require.NoError(t, conn.PublishRequest(own, inbox+".catchup.1", []byte("heartbeat")))
			require.Equal(t, "answer to heartbeat", string(testwait.Receive(t, "the answer to the session's heartbeat", answers).Data))
			require.NoError(t, conn.LastError())
			require.NoError(t, service.LastError())

			for _, target := range publishes {
				t.Run("publish/"+target.name, func(t *testing.T) {
					require.Equal(t, row.reaches, hub.publishes(t, conn, target.subject), target.subject)
				})
			}
			for _, key := range []string{presenceKey, readServiceKey} {
				require.Equal(t, row.reaches, hub.storesPresence(t, key), "%s is stored", key)
			}
			for _, target := range subscribes {
				t.Run("subscribe/"+target.name, func(t *testing.T) {
					probe := target.subject
					if target.name == "its-whole-inbox" {
						probe = inbox + ".other.reply"
					}
					require.Equal(t, row.reaches, hub.receives(t, conn, target.subject, "", probe), target.subject)
				})
			}
		})
	}
}

func TestASessionWithNoReadableAuthorityKeepsItsGrantAndSendsNoHeartbeat(t *testing.T) {
	t.Parallel()
	const readable = `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"service:job"}`
	for name, row := range map[string]struct{ id, authority string }{
		"no authority":                         {"ses_a", ""},
		"an authority with an unknown field":   {"ses_a", `{"later":1,` + readable[1:]},
		"a session id that no subject can end": {"ses:a", readable},
	} {
		t.Run(name, func(t *testing.T) {
			s := newJobSession(t, row.id, time.Hour, "named", "INFRA")
			s.answer.Authority = []byte(row.authority)
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s)}, nil, s.request(t, "nonce"))
			require.NoError(t, err)
			before, err := natsgrant.Session(row.id)
			require.NoError(t, err)
			require.Equal(t, before, decision.Grant)
		})
	}
}
