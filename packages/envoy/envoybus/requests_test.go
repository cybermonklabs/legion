//go:build unix

package envoybus_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolecaller"
)

const (
	rolesReplyPrefix = "_INBOX_envoy.dispatch.host%2Eexample"
	rolesSend        = "envoy.roles.v1.send.dispatch.host%2Eexample"
	rolesRead        = "envoy.roles.v1.read.dispatch.host%2Eexample"
	rolesHolders     = "envoy.roles.v1.holders.dispatch.host%2Eexample"
	rolesMaxPayload  = 1 << 20
)

func rolesUser(public string, replies ...string) testnats.GrantedUser {
	return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{rolesSend, rolesRead}},
		Subscribe: testnats.GrantRules{Allow: replies},
	}}
}

func hearRoles(t *testing.T, hub *testnats.Granted, hear func(*nats.Msg)) {
	t.Helper()
	service := testnats.Connect(t, hub.AdminURL)
	_, err := service.Subscribe(rolesSend, hear)
	require.NoError(t, err)
	require.NoError(t, service.Flush())
}

func connectRoles(t *testing.T, url, seed string, options ...envoybus.RoleServiceOption) *envoybus.RoleService {
	t.Helper()
	roles, err := envoybus.ConnectRoleService(t.Name(), []string{url}, testnats.SeedOnly(seed), rolesReplyPrefix, rolesSend, options...)
	require.NoError(t, err)
	t.Cleanup(roles.Close)
	return roles
}

type rolesResult struct {
	body   string
	answer envoybus.RoleServiceAnswer
	err    error
}

func askRoles(ctx context.Context, roles *envoybus.RoleService, body string, results chan<- rolesResult) {
	answer, err := roles.Request(ctx, []byte(body), nil)
	results <- rolesResult{body, answer, err}
}

type reachedContext struct {
	context.Context
	reached func()
}

func (c reachedContext) Done() <-chan struct{} {
	c.reached()
	return c.Context.Done()
}

func requireReplyState(t *testing.T, roles *envoybus.RoleService, want envoybus.ReplyState, when string) {
	t.Helper()
	state, words := roles.ReplyState()
	require.Equal(t, want, state, "the state of the replies %s; the server's words: %q", when, words)
	if want != envoybus.RepliesRefused {
		require.Empty(t, words, "the server's words %s", when)
		return
	}
	require.Contains(t, words, strconv.Quote(rolesReplyPrefix+".probe"), "the server's words %s", when)
}

func requireOnlyKind(t *testing.T, err, want error, what string) {
	t.Helper()
	require.ErrorIs(t, err, want, what)
	for _, kind := range []error{
		envoybus.ErrRefused, envoybus.ErrTooLarge, envoybus.ErrNobodyListens, envoybus.ErrReconnecting, envoybus.ErrClosed,
		envoybus.ErrLostWithConnection, context.DeadlineExceeded, context.Canceled,
	} {
		if kind != want {
			require.NotErrorIs(t, err, kind, "%s: an error of one request has one meaning", what)
		}
	}
}

func TestTheRoleServiceOperationReachesOnlyItsTwoEndpoints(t *testing.T) {
	t.Parallel()
	seed, key := testnats.User(t)
	deniedSeed, deniedKey := testnats.User(t)
	replies := testnats.GrantRules{Allow: []string{"_INBOX.>", rolesReplyPrefix + ".>"}}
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
	ask := func(seed, subject, body string) (envoybus.RoleServiceAnswer, error) {
		t.Helper()
		roles, err := connect(seed, rolesReplyPrefix, subject)
		require.NoError(t, err)
		defer roles.Close()
		return roles.Request(testwait.Context(t), []byte(body), nil)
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
		"envoy.roles.v1.claim.dispatch.host%2Eexample",
		"envoy.roles.v1.send.listener.host%2Eexample",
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
		roles, err := connect(seed, rolesReplyPrefix, subject)
		require.ErrorIs(t, err, envoybus.ErrNotRoleServiceEndpoint, "%q", subject)
		require.ErrorContains(t, err, "envoy.roles.v1.send.dispatch.<caller>", "%q", subject)
		require.ErrorContains(t, err, "envoy.roles.v1.read.dispatch.<caller>", "%q", subject)
		require.Nil(t, roles, "%q", subject)
	}
	for _, prefix := range []string{"", "a prefix"} {
		roles, err := connect(seed, prefix, rolesSend)
		require.ErrorContains(t, err, fmt.Sprintf("reply prefix %q", prefix))
		require.Nil(t, roles, "%q", prefix)
	}
	require.Len(t, hub.Connections(t), before, "a refused subject or prefix opened a connection")
	require.Empty(t, heard, "a refused subject or prefix reached the role service")

	prefixed := regexp.MustCompile(`^_INBOX_envoy\.dispatch\.host%2Eexample\.[^.]+$`)
	for _, endpoint := range []string{rolesSend, rolesRead} {
		answer, err := ask(seed, endpoint, "with headers")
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

	roles, err := connect(seed, rolesReplyPrefix, rolesRead)
	require.NoError(t, err)
	defer roles.Close()
	answer, err := roles.Request(testwait.Context(t), make([]byte, rolesMaxPayload+1), nil)
	requireOnlyKind(t, err, envoybus.ErrTooLarge, "a request past the max payload")
	require.ErrorContains(t, err, strconv.Itoa(rolesMaxPayload+1))
	require.ErrorContains(t, err, fmt.Sprintf("max payload of %d bytes", rolesMaxPayload))
	require.Empty(t, answer)
	answer, err = roles.Request(testwait.Context(t), []byte("bare"), nil)
	require.NoError(t, err)
	require.Equal(t, map[string][]string{}, answer.Headers)
	require.Equal(t, "bare", string(testwait.Receive(t, "the role service to hear the request after the too large one", heard).Data))

	answer, err = ask(deniedSeed, rolesRead, "denied")
	requireOnlyKind(t, err, envoybus.ErrRefused, "a request without the right to send")
	require.Empty(t, answer)

	named := regexp.MustCompile(`reply_subject (_INBOX_envoy\.dispatch\.host%2Eexample\.[^. ]+):`)
	require.NoError(t, everything.Unsubscribe())
	require.NoError(t, service.Flush())
	answer, err = ask(seed, rolesRead, "nobody")
	requireOnlyKind(t, err, envoybus.ErrNobodyListens, "a request that nobody listens for")
	require.Regexp(t, named, err.Error())
	require.Empty(t, answer)

	respond(rolesRead, func(*nats.Msg) {})
	fake := clocktest.New(time.Now())
	silence, cancel := fake.WithTimeout(testwait.Context(t), time.Hour)
	defer cancel()
	unanswered := make(chan error, 1)
	go func() {
		_, err := roles.Request(silence, []byte("silence"), nil)
		unanswered <- err
	}()
	request := testwait.Receive(t, "the silent role service to hear the request", heard)
	fake.Advance(time.Hour)
	err = testwait.Receive(t, "the request to end at its deadline", unanswered)
	requireOnlyKind(t, err, context.DeadlineExceeded, "a request without an answer")
	require.Equal(t, []string{request.Reply}, named.FindStringSubmatch(err.Error())[1:])
	require.Empty(t, heard, "the operation asked again by itself")
}

func TestTheRoleServiceReadsItsHoldersOnTheConnectionOfItsSends(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{rolesSend, rolesRead, rolesHolders}},
		Subscribe: testnats.GrantRules{Allow: []string{rolesReplyPrefix + ".>"}},
	}})
	service := testnats.Connect(t, hub.AdminURL)
	_, err := service.Subscribe("envoy.roles.v1.>", func(request *nats.Msg) {
		_ = request.Respond([]byte(request.Subject + " " + request.Header.Get(rolecaller.AuthorityHeader) + " " + string(request.Data)))
	})
	require.NoError(t, err)
	require.NoError(t, service.Flush())

	for _, endpoint := range []string{rolesSend, rolesRead} {
		roles, err := envoybus.ConnectRoleService(t.Name()+"-"+endpoint, []string{hub.URL()}, testnats.SeedOnly(seed), rolesReplyPrefix, endpoint)
		require.NoError(t, err)
		t.Cleanup(roles.Close)
		answer, err := roles.Request(testwait.Context(t), []byte("asked"), nil)
		require.NoError(t, err, "a request of a client for %s", endpoint)
		require.Equal(t, endpoint+"  asked", string(answer.Body), "a request of a client for %s", endpoint)
		for subject, read := range map[string]func(context.Context, string, []byte) (envoybus.RoleServiceAnswer, error){
			rolesRead: roles.Read, rolesHolders: roles.Holders,
		} {
			answer, err := read(testwait.Context(t), "my-scope", []byte("asked"))
			require.NoError(t, err, "%s of a client for %s", subject, endpoint)
			require.Equal(t, subject+" my-scope asked", string(answer.Body), "%s of a client for %s", subject, endpoint)
		}
		count := 0
		for _, connection := range hub.Connections(t) {
			if strings.HasPrefix(connection.Name, t.Name()+"-"+endpoint) {
				count++
			}
		}
		require.Equal(t, 1, count, "the connections of a client for %s", endpoint)
	}
}

func TestARoleReadWithoutItsRightLeavesTheSendsAlone(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, rolesUser(public, rolesReplyPrefix+".>"))
	hearRoles(t, hub, func(request *nats.Msg) { _ = request.Respond([]byte("answer")) })
	roles := connectRoles(t, hub.URL(), seed)

	answer, err := roles.Holders(testwait.Context(t), "my-scope", []byte("asked"))
	requireOnlyKind(t, err, envoybus.ErrRefused, "a read of the holders without its right")
	require.ErrorContains(t, err, rolesHolders)
	require.Empty(t, answer)
	_, err = roles.Read(testwait.Context(t), "my-scope", []byte("asked"))
	requireOnlyKind(t, err, envoybus.ErrNobodyListens, "a read that nobody listens for")
	require.ErrorContains(t, err, rolesRead)

	answer, err = roles.Request(testwait.Context(t), []byte("asked"), nil)
	require.NoError(t, err, "a send after both")
	require.Equal(t, "answer", string(answer.Body))
}

func TestManyRoleSendsAtOnceEachGetTheirOwnAnswer(t *testing.T) {
	t.Parallel()
	const requests, unanswered = 500, 50
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, rolesUser(public, rolesReplyPrefix+".>"))
	heard := make(chan *nats.Msg, 2*requests)
	hearRoles(t, hub, func(request *nats.Msg) { heard <- request })
	roles := connectRoles(t, hub.URL(), seed)
	ctx := testwait.Context(t)
	require.NoError(t, roles.AwaitReplies(ctx))
	fake := clocktest.New(time.Now())
	silence, cancel := fake.WithTimeout(ctx, time.Hour)
	defer cancel()
	silent := func(body string) bool {
		number, err := strconv.Atoi(body)
		require.NoError(t, err)
		return number < unanswered
	}

	results := make(chan rolesResult, requests)
	began := time.Now()
	for i := range requests {
		body, bound := strconv.Itoa(i), ctx
		if silent(body) {
			bound = silence
		}
		go askRoles(bound, roles, body, results)
	}
	held := make([]*nats.Msg, requests)
	for i := range held {
		held[i] = testwait.Receive(t, "the role service to hear every request", heard)
	}
	allHeard := time.Since(began)
	for _, request := range slices.Backward(held) {
		if !silent(string(request.Data)) {
			require.NoError(t, request.Respond([]byte("answer to "+string(request.Data))))
		}
	}
	for range requests - unanswered {
		result := testwait.Receive(t, "every answered request to return", results)
		require.NoError(t, result.err, "request %s", result.body)
		require.Equal(t, "answer to "+result.body, string(result.answer.Body))
	}
	t.Logf("%d requests at once on one connection: the role service had heard all of them after %s, and the last of the %d answers had returned after %s",
		requests, allHeard, requests-unanswered, time.Since(began))
	fake.Advance(time.Hour)
	for range unanswered {
		result := testwait.Receive(t, "every request without an answer to end at its deadline", results)
		requireOnlyKind(t, result.err, context.DeadlineExceeded, "request "+result.body)
		require.True(t, silent(result.body), "request %s, whose answer had returned, returned again", result.body)
	}
	require.Empty(t, heard, "a request reached the role service twice")
	testwait.Eventually(t, "the server to hold no subscription of the role connection", func() bool {
		for _, connection := range hub.Connections(t) {
			if strings.HasPrefix(connection.Name, t.Name()) && connection.NumSubs > 0 {
				return false
			}
		}
		return true
	})
}

func TestALostConnectionEndsEachRequestOnce(t *testing.T) {
	t.Parallel()
	const requests, unanswered = 100, "unanswered "
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, rolesUser(public, rolesReplyPrefix+".>"))
	link := testnats.StartProxy(t, hub.URL())
	var mu sync.Mutex
	times := map[string]int{}
	heard := make(chan struct{}, 4*requests)
	hearRoles(t, hub, func(request *nats.Msg) {
		body := string(request.Data)
		mu.Lock()
		times[body]++
		repeated := times[body] > 1
		mu.Unlock()
		if repeated || !strings.HasPrefix(body, unanswered) {
			_ = request.Respond(request.Data)
		}
		heard <- struct{}{}
	})
	roles := connectRoles(t, link.URL(), seed)
	ctx := testwait.Context(t)

	results := make(chan rolesResult, requests)
	for i := range requests / 2 {
		go askRoles(ctx, roles, "answered "+strconv.Itoa(i), results)
		go askRoles(ctx, roles, unanswered+strconv.Itoa(i), results)
	}
	for range requests {
		testwait.Receive(t, "the role service to hear every request", heard)
	}
	for range requests / 2 {
		result := testwait.Receive(t, "every answered request to return", results)
		require.NoError(t, result.err, result.body)
		require.Equal(t, result.body, string(result.answer.Body))
	}
	link.Cut()
	link.Restore()
	lost := make([]rolesResult, requests/2)
	for i := range lost {
		lost[i] = testwait.Receive(t, "every request without an answer to return at the loss", results)
	}
	answer, err := roles.Request(ctx, []byte("after the reconnect"), nil)
	require.NoError(t, err)
	require.Equal(t, "after the reconnect", string(answer.Body))
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, times, requests+1)
	for body, count := range times {
		require.Equal(t, 1, count, "times the role service heard the request %q", body)
	}
	for _, result := range lost {
		requireOnlyKind(t, result.err, envoybus.ErrLostWithConnection, result.body)
	}
	require.Empty(t, results, "a request returned twice")
}

func TestARefusedReplySubscriptionIsNamedAndEndsWithTheGrant(t *testing.T) {
	t.Parallel()
	const every = 30 * time.Second
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, rolesUser(public, "example.unused"))
	link := testnats.StartProxy(t, hub.URL())
	link.Cut()
	heard := make(chan string, 16)
	hearRoles(t, hub, func(request *nats.Msg) {
		if body := string(request.Data); body != "cut" {
			_ = request.Respond(request.Data)
		}
		heard <- string(request.Data)
	})
	fake := clocktest.New(time.Now())
	began := fake.Now()
	roles := connectRoles(t, link.URL(), seed, envoybus.WithRoleServiceClock(fake))
	ctx := testwait.Context(t)
	requireReplyState(t, roles, envoybus.RepliesNotConnected, "before the first connection")

	link.Restore()
	require.NoError(t, roles.AwaitReplies(ctx))
	requireReplyState(t, roles, envoybus.RepliesRefused, "under a grant without the reply prefix")
	answer, err := roles.Request(ctx, []byte("refused"), nil)
	requireOnlyKind(t, err, envoybus.ErrRefused, "a request without the right to its reply")
	require.ErrorContains(t, err, strconv.Quote(rolesReplyPrefix+".probe"))
	require.Empty(t, answer)

	fake.AwaitArmedAt(t, "the first reopening", began.Add(every))
	fake.Advance(every)
	fake.AwaitArmedAt(t, "the second reopening, after the first was refused too", began.Add(2*every))
	requireReplyState(t, roles, envoybus.RepliesRefused, "after a reopening under the same grant")

	hub.Regrant(t, rolesUser(public, rolesReplyPrefix+".>"))
	fake.Advance(every)
	testwait.Eventually(t, "the reopening after the new grant to confirm the replies", func() bool {
		state, _ := roles.ReplyState()
		return state == envoybus.RepliesConfirmed
	})
	requireReplyState(t, roles, envoybus.RepliesConfirmed, "after the new grant")
	answer, err = roles.Request(ctx, []byte("granted"), nil)
	require.NoError(t, err)
	require.Equal(t, "granted", string(answer.Body))
	require.Equal(t, "granted", testwait.Receive(t, "the role service to hear its first request", heard))
	require.Empty(t, fake.Armed(), "a confirmed connection waits for a reopening")

	results := make(chan rolesResult, 1)
	go askRoles(ctx, roles, "cut", results)
	require.Equal(t, "cut", testwait.Receive(t, "the role service to hear the request before the cut", heard))
	link.Cut()
	require.ErrorIs(t, testwait.Receive(t, "the request to end with its connection", results).err, envoybus.ErrLostWithConnection)
	requireReplyState(t, roles, envoybus.RepliesConfirmed, "while the connection is lost")
	link.Restore()
	answer, err = roles.Request(ctx, []byte("reconnected"), nil)
	require.NoError(t, err)
	require.Equal(t, "reconnected", string(answer.Body))
	requireReplyState(t, roles, envoybus.RepliesConfirmed, "after the reconnect")
}

func TestAnAnswerThatArrivesWithTheLossOfItsConnectionIsReturned(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, frame string
		want        error
	}{
		{"an answer", "MSG %s %s 6\r\nanswer\r\n", nil},
		{"the server's word that nobody listens", "HMSG %s %s 16 16\r\nNATS/1.0 503\r\n\r\n\r\n", envoybus.ErrNobodyListens},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			roles := connectRoles(t, scriptedNATS(t, func(seen natsTraffic) (string, bool) {
				if len(seen.published) == 0 {
					return "PONG\r\n", false
				}
				return fmt.Sprintf(row.frame, seen.published[0].reply, seen.published[0].sid), true
			}), "")
			answer, err := roles.Request(testwait.Context(t), []byte("request"), nil)
			require.ErrorIs(t, err, row.want)
			if row.want == nil {
				require.Equal(t, "answer", string(answer.Body))
			}
		})
	}
}

func TestARefusalOfTheRepliesBehindAnotherErrorIsStillNamed(t *testing.T) {
	t.Parallel()
	violation := func(operation, subject string) string {
		return fmt.Sprintf("-ERR 'Permissions Violation for %s to %q'\r\n", operation, subject)
	}
	refused := violation("Subscription", rolesReplyPrefix+".probe")
	roles := connectRoles(t, scriptedNATS(t, func(seen natsTraffic) (string, bool) {
		switch seen.probes {
		case 0:
			return "PONG\r\n", false
		case 1:
			return refused + violation("Publish", "example.other") + "PONG\r\n", false
		default:
			return refused + "PONG\r\n", false
		}
	}), "")
	require.NoError(t, roles.AwaitReplies(testwait.Context(t)))
	requireReplyState(t, roles, envoybus.RepliesRefused, "whose first refusal another error followed")
}

func TestARoleClientKnowsThatItsRepliesWereConfirmedOnce(t *testing.T) {
	t.Parallel()
	const refused = "-ERR 'Permissions Violation for Subscription to \"" + rolesReplyPrefix + ".probe\"'\r\n"
	for _, row := range []struct {
		name      string
		confirmed bool
	}{
		{"refused from the first connection on", false},
		{"confirmed, then refused on a new connection before anybody read the state", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var refusing atomic.Bool
			refusing.Store(!row.confirmed)
			roles := connectRoles(t, scriptedNATS(t, func(seen natsTraffic) (string, bool) {
				switch {
				case len(seen.published) > 0:
					refusing.Store(true)
					return "", true
				case seen.probes > 0 && refusing.Load():
					return refused + "PONG\r\n", false
				default:
					return "PONG\r\n", false
				}
			}), "")
			ctx := testwait.Context(t)
			if row.confirmed {
				_, err := roles.Request(ctx, []byte("on the confirmed connection"), nil)
				require.ErrorIs(t, err, envoybus.ErrLostWithConnection)
			}
			_, err := roles.Request(ctx, []byte("on the refused connection"), nil)
			require.ErrorIs(t, err, envoybus.ErrRefused)
			require.Equal(t, row.confirmed, roles.WasConfirmed(), "whether the replies were confirmed at any time")
			requireReplyState(t, roles, envoybus.RepliesRefused, "on the last connection")
		})
	}
}

func TestARoleClientTellsWhatItsConnectionTakesOnceItHasOne(t *testing.T) {
	t.Parallel()
	const takes = 512 << 10
	_, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", takes), []string{"-js"}, true)
	link := testnats.StartProxy(t, url)
	link.Cut()
	roles := connectRoles(t, link.URL(), "")
	require.Zero(t, roles.MaxPayload(), "before the first connection")
	link.Restore()
	require.NoError(t, roles.AwaitReplies(testwait.Context(t)))
	require.EqualValues(t, takes, roles.MaxPayload())
	link.Cut()
	bounded, cancel := context.WithTimeout(testwait.Context(t), 100*time.Millisecond)
	defer cancel()
	_, err := roles.Request(bounded, []byte("cut"), nil)
	require.Error(t, err, "the control: the connection is lost")
	require.EqualValues(t, takes, roles.MaxPayload(), "while the connection is lost")
}

func TestAServerOutOfSubscriptionsReadsAsRefusedReplies(t *testing.T) {
	t.Parallel()
	roles := connectRoles(t, scriptedNATS(t, func(seen natsTraffic) (string, bool) {
		if seen.probes == 0 {
			return "PONG\r\n", false
		}
		return "-ERR 'maximum subscriptions exceeded'\r\nPONG\r\n", false
	}), "")
	require.NoError(t, roles.AwaitReplies(testwait.Context(t)))
	state, words := roles.ReplyState()
	require.Equal(t, envoybus.RepliesRefused, state)
	require.Contains(t, words, "maximum subscriptions exceeded")
}

func TestARoleClientDialsAgainAfterItsConnectionIsClosedForGood(t *testing.T) {
	t.Parallel()
	const lowered = 1024
	server, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", rolesMaxPayload), []string{"-js"}, true)
	service := testnats.Connect(t, url)
	_, err := service.Subscribe(rolesSend, func(request *nats.Msg) { _ = request.Respond(request.Data) })
	require.NoError(t, err)
	require.NoError(t, service.Flush())
	roles := connectRoles(t, url, "")
	ctx := testwait.Context(t)
	require.NoError(t, roles.AwaitReplies(ctx))
	require.NoError(t, server.Reload(t, fmt.Sprintf("max_payload: %d\n", lowered)))

	_, err = roles.Request(ctx, make([]byte, lowered+1), nil)
	require.ErrorIs(t, err, envoybus.ErrLostWithConnection, "the control: the server closes the connection on a body past its new max payload")
	answer, err := roles.Request(ctx, []byte("after the close"), nil)
	require.NoError(t, err, "a request after nats.go closed the connection for good")
	require.Equal(t, "after the close", string(answer.Body))
	requireReplyState(t, roles, envoybus.RepliesConfirmed, "on the connection dialled again")
	_, err = roles.Request(ctx, make([]byte, lowered+1), nil)
	require.ErrorIs(t, err, envoybus.ErrTooLarge)
}

// A server refuses a send by its subject alone, so the refusal of one request reaches every request
// on its way beside it, and the refusal of a request that has already returned reaches the next one.
func TestARefusedSendIsTakenForNoOtherRequest(t *testing.T) {
	t.Parallel()
	const refused = "-ERR 'Permissions Violation for Publish to \"" + rolesSend + "\"'\r\n"
	const besideIt = "-ERR 'Permissions Violation for Publish to \"example.beside\"'\r\n"
	unanswered := make(chan string, 3)
	pings, read, withheld, late := 0, 0, false, ""
	roles := connectRoles(t, scriptedNATS(t, func(seen natsTraffic) (string, bool) {
		pings++
		if len(seen.published) == read && withheld {
			return "", false
		}
		refusal, answer := "", ""
		if len(seen.published) > read {
			read = len(seen.published)
			if late == "" {
				refusal = refused
			}
			switch request := seen.published[read-1]; request.body {
			case "refused beside another", "refused after its return":
				withheld = true
				unanswered <- request.body
				return "", false
			case "taken":
				answer = late + fmt.Sprintf("MSG %s %s 5\r\ntaken\r\n", request.reply, request.sid)
				late = ""
			case "taken beside two refusals":
				late = fmt.Sprintf("MSG %s %s 5\r\ntaken\r\n", request.reply, request.sid)
				unanswered <- request.body
				return refused + besideIt + "PONG\r\n", false
			}
		}
		pongs := strings.Repeat("PONG\r\n", pings)
		pings, withheld = 0, false
		return refusal + pongs + answer, false
	}), "")
	ctx := testwait.Context(t)
	require.NoError(t, roles.AwaitReplies(ctx))
	untilRefusedAlone := func() {
		t.Helper()
		testwait.Eventually(t, "a request that is refused alone to read the refusal as its own", func() bool {
			bounded, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			_, err := roles.Request(bounded, []byte("refused alone"), nil)
			return errors.Is(err, envoybus.ErrRefused)
		})
	}
	requireTaken := func(when string) {
		t.Helper()
		answer, err := roles.Request(ctx, []byte("taken"), nil)
		require.NoError(t, err, "a request that the service took %s", when)
		require.Equal(t, "taken", string(answer.Body))
	}
	_, err := roles.Request(ctx, []byte("refused alone"), nil)
	requireOnlyKind(t, err, envoybus.ErrRefused, "a request refused alone")

	for _, body := range []string{"refused beside another", "refused after its return"} {
		bounded, cancel := context.WithCancel(ctx)
		defer cancel()
		results := make(chan rolesResult, 1)
		go askRoles(bounded, roles, body, results)
		require.Equal(t, body, testwait.Receive(t, "the server to read "+body, unanswered))
		if body == "refused beside another" {
			requireTaken("beside a refused one")
			untilRefusedAlone()
			cancel()
			result := testwait.Receive(t, "the refused request to end with its context", results)
			requireOnlyKind(t, result.err, context.Canceled, "a refused request that cannot tell whose refusal it read")
			require.ErrorContains(t, result.err, "Permissions Violation for Publish", "the server's words")
			continue
		}
		cancel()
		result := testwait.Receive(t, "the request to return before its refusal", results)
		requireOnlyKind(t, result.err, context.Canceled, "a request that returned before its refusal")
		requireTaken("after a refused one had returned")
		untilRefusedAlone()
	}

	const body = "taken beside two refusals"
	results := make(chan rolesResult, 1)
	go askRoles(ctx, roles, body, results)
	require.Equal(t, body, testwait.Receive(t, "the server to read "+body, unanswered))
	requireTaken("after one that has no answer yet")
	result := testwait.Receive(t, "the earlier request to end", results)
	require.NoError(t, result.err, "a request whose subject was refused before another subject was, and which the service took")
	require.Equal(t, "taken", string(result.answer.Body))
}

func TestARefusedSendRightIsNamedBesideADeadline(t *testing.T) {
	t.Parallel()
	const sends = 50
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{"example.unused"}},
		Subscribe: testnats.GrantRules{Allow: []string{rolesReplyPrefix + ".>"}},
	}})
	roles := connectRoles(t, hub.URL(), seed)
	ctx := testwait.Context(t)
	require.NoError(t, roles.AwaitReplies(ctx))
	requireReplyState(t, roles, envoybus.RepliesConfirmed, "without the right to send")

	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	start, results := make(chan struct{}), make(chan rolesResult, sends)
	for i := range sends {
		go func() {
			<-start
			askRoles(bounded, roles, strconv.Itoa(i), results)
		}()
	}
	close(start)
	atDeadline := 0
	for range sends {
		err := testwait.Receive(t, "each send without the right to end", results).err
		kind := envoybus.ErrRefused
		if errors.Is(err, context.DeadlineExceeded) {
			kind = context.DeadlineExceeded
			atDeadline++
		}
		requireOnlyKind(t, err, kind, "a send without the right")
		words, refused := envoybus.ServerRefusal(err)
		require.True(t, refused, "the server's refusal is not in %v", err)
		require.Equal(t, "nats: permissions violation: Permissions Violation for Publish to "+strconv.Quote(rolesSend), words)
	}
	require.NotZero(t, atDeadline, "no send was refused beside another, so none hid its refusal behind the deadline")
}

type natsPublish struct {
	reply, sid, body string
}

type natsTraffic struct {
	probes    int
	published []natsPublish
}

func scriptedNATS(t *testing.T, onPing func(natsTraffic) (frames string, drop bool)) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serveScripted(conn, onPing)
		}
	}()
	return "nats://" + listener.Addr().String()
}

func serveScripted(conn net.Conn, onPing func(natsTraffic) (frames string, drop bool)) {
	defer conn.Close()
	_, _ = fmt.Fprintf(conn, "INFO {\"server_id\":\"scripted\",\"version\":\"2.15.4\",\"proto\":1,\"headers\":true,\"max_payload\":%d}\r\n", rolesMaxPayload)
	lines := bufio.NewScanner(conn)
	sids := map[string]string{}
	var seen natsTraffic
	for lines.Scan() {
		switch fields := strings.Fields(lines.Text()); {
		case len(fields) == 3 && fields[0] == "SUB":
			sids[fields[1]] = fields[2]
			if strings.HasSuffix(fields[1], ".probe") {
				seen.probes++
			}
		case len(fields) == 4 && fields[0] == "PUB":
			if !lines.Scan() {
				return
			}
			seen.published = append(seen.published, natsPublish{reply: fields[2], sid: sids[fields[2]], body: lines.Text()})
		case len(fields) == 1 && fields[0] == "PING":
			frames, drop := onPing(seen)
			if _, err := io.WriteString(conn, frames); err != nil || drop {
				return
			}
		}
	}
}

func TestCloseEndsEachWaitingRoleRequest(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	refusedSeed, refusedPublic := testnats.User(t)
	hub := testnats.StartGranted(t, rolesUser(public, rolesReplyPrefix+".>"), rolesUser(refusedPublic, "example.unused"))
	heard := make(chan string, 16)
	hearRoles(t, hub, func(request *nats.Msg) { heard <- string(request.Data) })
	link := testnats.StartProxy(t, hub.URL())
	link.Cut()
	connected, unconnected := connectRoles(t, hub.URL(), seed), connectRoles(t, link.URL(), seed)
	ctx := testwait.Context(t)
	ended, cancel := context.WithCancel(ctx)
	cancel()
	_, err := unconnected.Request(ended, []byte("ended"), nil)
	requireOnlyKind(t, err, envoybus.ErrReconnecting, "a request that ended before its connection")
	require.ErrorIs(t, unconnected.AwaitReplies(ended), context.Canceled)

	results, awaited := make(chan rolesResult, 2), make(chan error, 1)
	waiting := make(chan struct{}, 2)
	reporting := func() context.Context {
		return reachedContext{ctx, sync.OnceFunc(func() { waiting <- struct{}{} })}
	}
	go askRoles(reporting(), unconnected, "unconnected", results)
	go func() { awaited <- unconnected.AwaitReplies(reporting()) }()
	for range 2 {
		testwait.Receive(t, "the request and the wait for the replies to wait for the first connection", waiting)
	}
	go askRoles(ctx, connected, "connected", results)
	require.Equal(t, "connected", testwait.Receive(t, "the role service to hear the request on the connection", heard))
	testwait.Returns(t, "the close of the connection to return", connected.Close)
	testwait.Returns(t, "the close before the first connection to return", unconnected.Close)
	for range 2 {
		result := testwait.Receive(t, "each waiting request to end with the close", results)
		requireOnlyKind(t, result.err, envoybus.ErrLostWithConnection, result.body)
	}
	require.ErrorIs(t, testwait.Receive(t, "the wait for the replies to end with the close", awaited), envoybus.ErrLostWithConnection)
	refused := connectRoles(t, hub.URL(), refusedSeed)
	require.NoError(t, refused.AwaitReplies(ctx))
	requireReplyState(t, refused, envoybus.RepliesRefused, "before the close")
	refused.Close()
	for _, closed := range []*envoybus.RoleService{connected, unconnected, refused} {
		_, err = closed.Request(ctx, []byte("after the close"), nil)
		requireOnlyKind(t, err, envoybus.ErrClosed, "a request made after the close")
	}
	require.Empty(t, heard, "a closed connection reached the role service")
}
