package envoybus_test

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const requestInboxPrefix = "_INBOX_envoy.dispatch.host%2Eexample"

func connectSessionReplies(t *testing.T, hub *testnats.Granted, seed, inboxPrefix string) *envoybus.SessionReplies {
	t.Helper()
	replies, err := envoybus.ConnectSessionReplies(t.Name(), []string{hub.URL()}, testnats.SeedOnly(seed), inboxPrefix)
	require.NoError(t, err)
	t.Cleanup(replies.Close)
	return replies
}

func requestSession(ctx context.Context, replies *envoybus.SessionReplies, sessionID string, family envoybus.SessionReplyFamily, body string) (string, error) {
	answer, err := replies.RequestSessionReply(ctx, ctx, envoybus.SessionRequest{SessionID: sessionID, Family: family, Body: []byte(body)})
	return string(answer), err
}

func TestASessionReplyArrivesOnlyOnTheFamilyItsRequestSelects(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_family"
	control := testnats.GrantRules{Allow: []string{"agentstream.*.control"}}
	wideSeed, wideKey := testnats.User(t)
	pinnedSeed, pinnedKey := testnats.User(t)
	hub := testnats.StartGranted(t,
		testnats.GrantedUser{Public: wideKey, Grant: testnats.Grant{Publish: control, Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>", requestInboxPrefix + ".>"}}}},
		testnats.GrantedUser{Public: pinnedKey, Grant: testnats.Grant{Publish: control, Subscribe: testnats.GrantRules{Allow: []string{requestInboxPrefix + ".>"}}}},
	)
	session := testnats.Connect(t, hub.AdminURL)
	asked := make(chan *nats.Msg, 16)
	subscription, err := session.Subscribe("agentstream.*.control", func(request *nats.Msg) {
		asked <- request
		_ = request.Respond(append([]byte("answer to "), request.Data...))
	})
	require.NoError(t, err)
	require.NoError(t, session.Flush())
	heard := func(body string) string {
		t.Helper()
		request := testwait.Receive(t, "the session to hear "+body, asked)
		require.Equal(t, body, string(request.Data), "the session's next request")
		require.Equal(t, "agentstream."+sessionID+".control", request.Subject)
		return request.Reply
	}
	inbox := regexp.MustCompile(`^_INBOX\.[^.]+\.ses_family\.[A-Z2-7]{26}$`)
	prefixed := regexp.MustCompile(`^_INBOX_envoy\.dispatch\.host%2Eexample\.session\.ses_family\.[A-Z2-7]{26}$`)

	wide := connectSessionReplies(t, hub, wideSeed, requestInboxPrefix)
	ctx := testwait.Context(t)
	testwait.Eventually(t, "the connection to carry a request", func() bool {
		answer, err := requestSession(ctx, wide, sessionID, envoybus.SessionReplyInbox, "first")
		return err == nil && answer == "answer to first"
	})
	require.Regexp(t, inbox, heard("first"))
	answer, err := requestSession(ctx, wide, sessionID, envoybus.SessionReplyPrefixed, "second")
	require.NoError(t, err)
	require.Equal(t, "answer to second", answer)
	require.Regexp(t, prefixed, heard("second"))

	pinned := connectSessionReplies(t, hub, pinnedSeed, requestInboxPrefix)
	testwait.Eventually(t, "the connection without _INBOX.> to carry a prefixed request", func() bool {
		answer, err := requestSession(ctx, pinned, sessionID, envoybus.SessionReplyPrefixed, "third")
		return err == nil && answer == "answer to third"
	})
	require.Regexp(t, prefixed, heard("third"))
	ungranted, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		answer string
		err    error
	}
	refused := make(chan result, 1)
	go func() {
		answer, err := requestSession(ungranted, pinned, sessionID, envoybus.SessionReplyInbox, "fourth")
		refused <- result{answer, err}
	}()
	require.Regexp(t, inbox, heard("fourth"))
	require.NoError(t, session.Flush())
	_, err = requestSession(ctx, pinned, sessionID, envoybus.SessionReplyPrefixed, "past the fourth's answer")
	require.NoError(t, err)
	heard("past the fourth's answer")
	cancel()
	require.Equal(t, result{err: context.Canceled}, testwait.Receive(t, "the request whose reply subscription the server refused to end", refused))

	unprefixed := connectSessionReplies(t, hub, wideSeed, "")
	testwait.Eventually(t, "the connection with no prefix to carry a request", func() bool {
		answer, err := requestSession(ctx, unprefixed, sessionID, envoybus.SessionReplyInbox, "fifth")
		return err == nil && answer == "answer to fifth"
	})
	require.Regexp(t, inbox, heard("fifth"))
	for _, row := range []struct {
		name      string
		replies   *envoybus.SessionReplies
		sessionID string
		family    envoybus.SessionReplyFamily
	}{
		{"no family", wide, sessionID, ""},
		{"an unknown family", wide, sessionID, "outbox"},
		{"the prefixed family on a connection with no prefix", unprefixed, sessionID, envoybus.SessionReplyPrefixed},
		{"no session", wide, "", envoybus.SessionReplyInbox},
		{"a session of two tokens", wide, "ses.family", envoybus.SessionReplyInbox},
		{"a wildcard session", wide, "*", envoybus.SessionReplyPrefixed},
	} {
		answer, err := requestSession(ctx, row.replies, row.sessionID, row.family, row.name)
		require.Error(t, err, row.name)
		require.NotErrorIs(t, err, context.DeadlineExceeded, row.name)
		require.Empty(t, answer, row.name)
	}
	_, err = requestSession(ctx, wide, sessionID, envoybus.SessionReplyInbox, "last")
	require.NoError(t, err)
	heard("last")

	require.NoError(t, subscription.Unsubscribe())
	require.NoError(t, session.Flush())
	_, err = requestSession(ctx, wide, sessionID, envoybus.SessionReplyInbox, "nobody")
	require.ErrorIs(t, err, envoybus.ErrNobodyListens)
}

func TestTheRoleServiceOperationReachesOnlyItsTwoEndpoints(t *testing.T) {
	t.Parallel()
	const caller = "host%2Eexample"
	seed, key := testnats.User(t)
	deniedSeed, deniedKey := testnats.User(t)
	replies := testnats.GrantRules{Allow: []string{"_INBOX.>", requestInboxPrefix + ".>"}}
	hub := testnats.StartGranted(t,
		testnats.GrantedUser{Public: key, Grant: testnats.Grant{Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: replies}},
		testnats.GrantedUser{Public: deniedKey, Grant: testnats.Grant{Publish: testnats.GrantRules{Allow: []string{"example.unused"}}, Subscribe: replies}},
	)
	service := testnats.Connect(t, hub.AdminURL)
	heard := make(chan *nats.Msg, 16)
	respond := func(subject string, answer func(request *nats.Msg)) *nats.Subscription {
		t.Helper()
		subscription, err := service.Subscribe(subject, func(request *nats.Msg) {
			heard <- request
			answer(request)
		})
		require.NoError(t, err)
		require.NoError(t, service.Flush())
		return subscription
	}
	connect := func(seed, inboxPrefix, subject string) (*envoybus.RoleService, error) {
		return envoybus.ConnectRoleService(t.Name(), []string{hub.URL()}, testnats.SeedOnly(seed), inboxPrefix, subject)
	}
	ask := func(seed, inboxPrefix, subject, body string) (envoybus.RoleServiceAnswer, error) {
		t.Helper()
		roles, err := connect(seed, inboxPrefix, subject)
		require.NoError(t, err)
		defer roles.Close()
		return roles.Request(testwait.Context(t), []byte(body))
	}

	body := []byte{'p', 0xff, 0x00, 'g'}
	everything := respond("envoy.roles.v1.>", func(request *nats.Msg) {
		answer := &nats.Msg{Subject: request.Reply, Data: body}
		if string(request.Data) == "with headers" {
			answer.Header = nats.Header{"X-Example": {"second", "first"}, "x-lower": {"kept"}}
		}
		_ = service.PublishMsg(answer)
	})
	before := len(hub.Connections(t))
	for _, subject := range []string{
		"envoy.roles.v1.execute",
		"envoy.roles.v1.claim.dispatch." + caller,
		"envoy.roles.v1.send.listener." + caller,
		"envoy.roles.v1.send.dispatch.host.example",
		"envoy.roles.v1.read.dispatch.host.example",
		"envoy.roles.v1.send.dispatch.*",
		"envoy.roles.v1.read.dispatch.>",
		"envoy.roles.v1.send.dispatch.",
		"envoy.roles.v1.send.dispatch",
		"envoy.roles.v1.send.dispatch.a b",
		"$JS.API.INFO",
		"",
	} {
		roles, err := connect(seed, requestInboxPrefix, subject)
		require.ErrorIs(t, err, envoybus.ErrNotRoleServiceEndpoint, "%q", subject)
		require.ErrorContains(t, err, "envoy.roles.v1.send.dispatch.<caller>", "%q", subject)
		require.ErrorContains(t, err, "envoy.roles.v1.read.dispatch.<caller>", "%q", subject)
		require.Nil(t, roles, "%q", subject)
	}
	require.Len(t, hub.Connections(t), before, "a refused subject opened a connection")
	require.Empty(t, heard, "a refused subject reached the role service")

	prefixed := regexp.MustCompile(`^_INBOX_envoy\.dispatch\.host%2Eexample\.[^.]+$`)
	for _, endpoint := range []string{"envoy.roles.v1.send.dispatch." + caller, "envoy.roles.v1.read.dispatch." + caller} {
		answer, err := ask(seed, requestInboxPrefix, endpoint, "with headers")
		require.NoError(t, err)
		request := testwait.Receive(t, "the role service to hear the request on "+endpoint, heard)
		require.Equal(t, endpoint, request.Subject)
		require.Equal(t, "with headers", string(request.Data))
		require.Regexp(t, prefixed, request.Reply)
		require.Equal(t, envoybus.RoleServiceAnswer{
			ReplySubject: request.Reply, Subject: request.Reply,
			Headers: map[string][]string{"X-Example": {"second", "first"}, "x-lower": {"kept"}}, Body: body,
		}, answer)
	}
	endpoint := "envoy.roles.v1.read.dispatch." + caller
	answer, err := ask(seed, "", endpoint, "bare")
	require.NoError(t, err)
	require.Regexp(t, `^_INBOX\.[^.]+$`, answer.ReplySubject)
	require.Equal(t, testwait.Receive(t, "the role service to hear the unprefixed request", heard).Reply, answer.ReplySubject)
	require.Equal(t, map[string][]string{}, answer.Headers)

	answer, err = ask(deniedSeed, requestInboxPrefix, endpoint, "denied")
	require.ErrorIs(t, err, envoybus.ErrRefused)
	require.Empty(t, answer)

	named := regexp.MustCompile(`reply_subject (_INBOX_envoy\.dispatch\.host%2Eexample\.[^. ]+):`)
	require.NoError(t, everything.Unsubscribe())
	require.NoError(t, service.Flush())
	answer, err = ask(seed, requestInboxPrefix, endpoint, "nobody")
	require.ErrorIs(t, err, envoybus.ErrNobodyListens)
	require.Regexp(t, named, err.Error())
	require.Empty(t, answer)

	respond(endpoint, func(*nats.Msg) {})
	roles, err := connect(seed, requestInboxPrefix, endpoint)
	require.NoError(t, err)
	defer roles.Close()
	fake := clocktest.New(time.Now())
	silence, cancel := fake.WithTimeout(testwait.Context(t), time.Hour)
	defer cancel()
	unanswered := make(chan error, 1)
	go func() {
		_, err := roles.Request(silence, []byte("silence"))
		unanswered <- err
	}()
	request := testwait.Receive(t, "the silent role service to hear the request", heard)
	fake.Set(fake.Now().Add(time.Hour))
	err = testwait.Receive(t, "the request to end at its deadline", unanswered)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, []string{request.Reply}, named.FindStringSubmatch(err.Error())[1:])
	require.Empty(t, heard, "the operation asked again by itself")
}
