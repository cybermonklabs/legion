//go:build natslive

package catchup_test

import (
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestEachHeartbeatGetsTheAnswerOfTheContract(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	r := startReplica(t, h.url)
	session := h.signIn(t, sessionA)
	stored := func(instance string) native.Presence {
		key, err := native.PresenceKey(string(sessionA), instance)
		require.NoError(t, err)
		message, err := h.kv.Get(testnats.Context(t), key)
		require.NoError(t, err)
		record, err := native.DecodePresence(message.Value())
		require.NoError(t, err)
		return record
	}

	require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
	require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "").Presence)
	require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a2").Presence)
	require.ElementsMatch(t, []string{"a1", "", "a2"}, h.instances(t, sessionA))

	renamed := presenceOf(sessionA, "a1")
	renamed.Title = "Another title"
	require.Equal(t, native.HeartbeatPresenceStands, session.ask(t, native.HeartbeatRequest{Presence: &renamed}).Presence)
	h.store.AwaitReplicated(t, presenceStream)
	require.Equal(t, "Another title", stored("a1").Title)

	for _, instance := range []string{"a1", "a1", "never"} {
		require.Equal(t, native.HeartbeatPresenceEnded, session.ask(t, native.HeartbeatRequest{End: instance}).Presence)
	}
	require.ElementsMatch(t, []string{"", "a2"}, h.instances(t, sessionA))
	r.awaitOutcomes(t, "stands", 4)
	r.awaitOutcomes(t, "ended", 3)

	own, err := native.EncodePresence(presenceOf(sessionA, "a3"))
	require.NoError(t, err)
	other, err := native.EncodePresence(presenceOf(sessionB, "b1"))
	require.NoError(t, err)
	before := r.outcomes(t, "bad_request")
	refused := map[string]string{
		"the presence of another session": fmt.Sprintf(`"presence":%s`, other),
		"an empty end":                    `"end":""`,
		"a presence and an end":           fmt.Sprintf(`"presence":%s,"end":"a1"`, own),
		"neither a presence nor an end":   `"mail":{}`,
		"an end that is no text":          `"end":7`,
	}
	for name, fields := range refused {
		id := newRequestID()
		answer := session.send(t, id, fmt.Appendf(nil, `{"request_id":%q,%s}`, id, fields))
		require.Equal(t, native.HeartbeatAnswer{RequestID: id, Refusal: &native.HeartbeatRefusal{Code: native.HeartbeatRefusalBadRequest}}, answer, name)
	}
	r.awaitOutcomes(t, "bad_request", before+float64(len(refused)))
	require.ElementsMatch(t, []string{"", "a2"}, h.instances(t, sessionA), "a refused heartbeat changed a presence")
	require.Empty(t, h.instances(t, sessionB), "a session wrote the presence of another")

	for _, body := range []string{"", "{", `{"end":"a2"}`, `{"request_id":"short","end":"a2"}`} {
		require.NoError(t, session.conn.Publish(heartbeatSubject(t, sessionA), []byte(body)))
	}
	testwait.Until(t, "the requests without an id to be counted", func() (float64, bool) {
		counted := r.outcomes(t, "no_request_id")
		return counted, counted == 4
	})
	require.ElementsMatch(t, []string{"", "a2"}, h.instances(t, sessionA))
}

func TestAnAnswerGoesToTheCallingSessionWhateverAddressItNames(t *testing.T) {
	t.Parallel()
	s := startHeldStore(t)
	startReplica(t, s.url)
	heard := make(chan *natsgo.Msg, 64)
	for _, subject := range []string{"_INBOX.>", "_INBOX_envoy.session.>", "_INBOX_envoy.listener.>", "notifications.>"} {
		_, err := s.admin.ChanSubscribe(subject, heard)
		require.NoError(t, err)
	}
	own, err := native.SessionReplyPrefix(string(sessionA), sessionContext)
	require.NoError(t, err)
	other, err := native.SessionServiceReplyPrefix(string(sessionB), sessionContext)
	require.NoError(t, err)
	victim, err := native.PresenceKeySubject(string(sessionB), "b1")
	require.NoError(t, err)

	for _, named := range []string{"", other + ".x", own + ".roles.x", own + ".x", "_INBOX.x", "_INBOX_envoy.listener.x", "notifications.agent.ses_b", victim} {
		record, id := presenceOf(sessionA, "a1"), newRequestID()
		body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, Presence: &record})
		require.NoError(t, err)
		require.NoError(t, s.admin.PublishMsg(&natsgo.Msg{Subject: heartbeatSubject(t, sessionA), Reply: named, Data: body}))
		confirm(t, testwait.Receive(t, "the write of the heartbeat that names "+named, s.writes))
		answer := testwait.Receive(t, "the answer to the heartbeat that names "+named, heard)
		require.Equal(t, own+".catchup."+id, answer.Subject, "the heartbeat names %q", named)
	}
	require.Empty(t, heard)
	require.Empty(t, s.writes, "an answer was sent to a key of the store")
}

func TestARequestThatNamesNoValidIDOrContextIsCountedAlone(t *testing.T) {
	t.Parallel()
	s := startHeldStore(t)
	r := startReplica(t, s.url)
	heard, err := s.admin.SubscribeSync("_INBOX_envoy.>")
	require.NoError(t, err)
	noContext := strings.TrimSuffix(heartbeatSubject(t, sessionA), sessionContext) + "no-context"
	require.NoError(t, s.admin.Publish(noContext, fmt.Appendf(nil, `{"request_id":%q,"end":"a1"}`, newRequestID())))
	require.NoError(t, s.admin.Publish(heartbeatSubject(t, sessionA), []byte(`{"request_id":"a.b","end":"a1"}`)))
	r.awaitOutcomes(t, "no_request_id", 2)

	id := newRequestID()
	require.NoError(t, s.admin.Publish(heartbeatSubject(t, sessionA), fmt.Appendf(nil, `{"request_id":%q}`, id)))
	first, err := heard.NextMsgWithContext(testnats.Context(t))
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(first.Subject, ".catchup."+id), "a request without an id or a context was answered on %s", first.Subject)
	require.Empty(t, s.writes)
}

// With the accounts split, a session's heartbeat reaches the service through an import. The server then puts
// an address of its own in place of the one that the session named, and answers wherever that one leads.
func TestASessionOfAnotherAccountIsAnsweredAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	list := func(users ...string) string { return "users: [\n" + strings.Join(users, "\n") + "\n]" }
	named := natsgrant.Permissions{Publish: []string{heartbeatSubject(t, sessionA)}, Subscribe: sessionGrant(t, sessionA).Subscribe}
	_, url := testnats.StartConfig(t, fmt.Sprintf(`accounts {
  $SYS: { users: [ { user: system, password: system } ] }
  SERVING: { %s, exports: [ { service: "%[2]s" }, { stream: "%[3]s" } ] }
  CLIENTS: { %[4]s, imports: [ { service: { account: SERVING, subject: "%[2]s" } }, { stream: { account: SERVING, subject: "%[3]s" } } ] }
}
no_auth_user: admin
`, list(`{ user: "admin", password: "admin" }`,
		userEntry(natsgrant.KindCatchupAnswer, serviceToken, natsgrant.CatchupAnswer()),
		userEntry(natsgrant.KindCatchupStore, serviceToken, natsgrant.CatchupStore())),
		bus.CatchupSessionSubjects, natsgrant.CatchupAnswer().Publish[0],
		list(userEntry(string(sessionA), "session", named), userEntry(string(sessionB), "session", sessionGrant(t, sessionB)))), nil, true)
	s := heldStoreOf(t, url)
	startReplica(t, url)
	caller, other := signIn(t, url, sessionA), signIn(t, url, sessionB)
	s.requireStands(t, caller, 1)

	record, id := presenceOf(sessionA, "a1"), newRequestID()
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, Presence: &record})
	require.NoError(t, err)
	answered := make(chan *natsgo.Msg, 1)
	caller.mu.Lock()
	caller.waiting[id] = answered
	caller.mu.Unlock()
	require.NoError(t, caller.conn.PublishRequest(heartbeatSubject(t, sessionA), other.replies+"x", body))
	confirm(t, testwait.Receive(t, "the write of the heartbeat that names another session's inbox", s.writes))
	testwait.Receive(t, "the answer at the caller's own address", answered)
	s.requireStands(t, other, 1)
	other.mu.Lock()
	defer other.mu.Unlock()
	require.Len(t, other.answered, 1, "the other session hears the answer to its own heartbeat alone")
}
