package bus_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSessionAccessWaitsForTheServiceAndPropagatesItsFailure(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		arrived <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return bus.DispatchSessionAccessAnswer{}, ctx.Err()
		}
		return bus.DispatchSessionAccessAnswer{}, errors.New("the transaction did not commit")
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	answered := make(chan error, 1)
	go func() {
		_, err := bus.NewDispatchSessionAccess(client).Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "receiving", Credential: &listenerwire.SessionCredential{Person: "alice@example.com"}})
		answered <- err
	}()
	testwait.Receive(t, "the session access request", arrived)
	select {
	case err := <-answered:
		t.Fatalf("session access answered before commit: %v", err)
	default:
	}
	close(release)
	if err := testwait.Receive(t, "the failed session access answer", answered); err == nil {
		t.Fatal("a failed report authorized the registration")
	}
}

func TestAnAbsentSessionAccessServiceNeverAuthorizes(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 20*time.Millisecond)
	defer cancel()
	answer, err := bus.NewDispatchSessionAccess(client).Request(ctx, bus.DispatchSessionAccessRequest{Session: "receiving", Credential: &listenerwire.SessionCredential{}})
	if err == nil || answer.Allowed {
		t.Fatalf("absent service answered %+v, %v; want no authorization", answer, err)
	}
}

func TestSessionAccessPoolsAreBoundedApart(t *testing.T) {
	t.Parallel()
	type pool struct{ atEdge, item bool }
	pools := []pool{{}, {item: true}, {atEdge: true}, {atEdge: true, item: true}}
	for _, held := range pools {
		t.Run(fmt.Sprintf("held at_edge=%t item=%t", held.atEdge, held.item), func(t *testing.T) {
			t.Parallel()
			client := keptClient(t)
			arrived, release := make(chan struct{}, 16), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				asks := request.Item != nil || request.Named != nil
				if (pool{request.AtEdge, asks}) == held {
					arrived <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
						return bus.DispatchSessionAccessAnswer{}, ctx.Err()
					}
				}
				return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: !asks}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stop)
			if err := client.Connection().Flush(); err != nil {
				t.Fatal(err)
			}
			cluster, edge := bus.NewDispatchSessionAccess(client), bus.NewEdgeDispatchSessionAccess(client, "edge-a")
			ask := func(ctx context.Context, from pool, named bool, id string) (bus.DispatchSessionAccessAnswer, error) {
				request := bus.DispatchSessionAccessRequest{Session: id, Credential: &listenerwire.SessionCredential{Person: "alice"}}
				switch {
				case from.item && named:
					request.Named = &listenerwire.SessionAccessItem{IssueKey: "INFRA-1"}
				case from.item:
					request.Item = &contracts.Envelope{Source: "dispatch"}
				}
				if from.atEdge {
					return edge.Request(ctx, request)
				}
				return cluster.Request(ctx, request)
			}
			type result struct {
				answer bus.DispatchSessionAccessAnswer
				err    error
			}
			completed := make(chan result, 16)
			for index := range 16 {
				go func() {
					answer, err := ask(t.Context(), held, index%2 == 1, fmt.Sprintf("held-%d", index))
					completed <- result{answer, err}
				}()
			}
			for range 16 {
				testwait.Receive(t, "an occupied request slot", arrived)
			}
			for _, other := range pools {
				for _, named := range []bool{false, true} {
					if named && !other.item {
						continue
					}
					answer, err := ask(testwait.Context(t), other, named, "one more")
					switch {
					case other == held && held.item:
						if !errors.Is(err, bus.ErrItemUndecided) || answer.Allowed {
							t.Errorf("the seventeenth question of the held pool, named=%t, = %+v, %v; want it undecided", named, answer, err)
						}
					case other == held:
						if err == nil || errors.Is(err, bus.ErrAuthorizationAnswerMissing) || err.Error() != "session access busy" || answer.Allowed {
							t.Errorf("the seventeenth use report of the held pool = %+v, %v; want it refused as busy", answer, err)
						}
					case err != nil || !answer.Allowed || answer.Settled == other.item:
						t.Errorf("a request of pool %+v, named=%t, = %+v, %v; want it answered", other, named, answer, err)
					}
				}
			}
			unblock()
			for range 16 {
				got := testwait.Receive(t, "a released request's own answer", completed)
				if got.err != nil || !got.answer.Allowed || got.answer.Settled == held.item {
					t.Fatalf("released request = %+v, %v", got.answer, got.err)
				}
			}
		})
	}
}

func TestAQuestionAboutAnItemAndANamedOneTogetherIsRefused(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	handled := make(chan string, 4)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		handled <- request.Session
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	})
	require.NoError(t, err)
	defer stop()
	require.NoError(t, client.Connection().Flush())
	access := bus.NewDispatchSessionAccess(client)
	item, named := &contracts.Envelope{Source: "dispatch"}, &listenerwire.SessionAccessItem{IssueKey: "INFRA-1"}

	answer, err := access.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "both", Item: item, Named: named})
	require.EqualError(t, err, "invalid session access request")
	require.False(t, answer.Allowed)

	for _, control := range []bus.DispatchSessionAccessRequest{{Session: "item alone", Item: item}, {Session: "named alone", Named: named}} {
		answer, err := access.Request(testwait.Context(t), control)
		require.NoError(t, err, control.Session)
		require.True(t, answer.Allowed, control.Session)
	}
	stop()
	close(handled)
	var sessions []string
	for session := range handled {
		sessions = append(sessions, session)
	}
	require.Equal(t, []string{"item alone", "named alone"}, sessions, "the questions that Dispatch judged")
}

func TestAnEdgeIsKnownByTheSubjectItAsksOnAndGetsAVerdictAlone(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	atEdge := make(chan bool, 1)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		atEdge <- request.AtEdge
		if request.Session == "sees everything" {
			return bus.DispatchSessionAccessAnswer{Allowed: true, SeesAll: true}, nil
		}
		return bus.DispatchSessionAccessAnswer{
			Allowed: true, Payload: `{"title":"private session title","ask_sessions":["private-follower"]}`,
			PayloadSummary: "private summary", OmitInReplyTo: true,
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	conn := client.Connection()
	for _, row := range []struct {
		name, session, subject, reply, claim, want string
		edge                                       bool
	}{
		{
			name: "the cluster", session: "asking", subject: "dispatch.session-access.v1", reply: "_INBOX_envoy._session_access.answer", claim: "true",
			want: `{"allowed":true,"settled":false,"payload":"{\"title\":\"private session title\",\"ask_sessions\":[\"private-follower\"]}","payload_summary":"private summary","omit_in_reply_to":true}`,
		},
		{
			name: "an edge", session: "asking", subject: "dispatch.session-access.edge.edge-a.v1", reply: "_INBOX_envoy._session_access_edge.edge-a.answer", claim: "false",
			want: `{"allowed":false,"settled":false,"part_hidden":true}`, edge: true,
		},
		{
			name: "the cluster, for who sees everything", session: "sees everything", subject: "dispatch.session-access.v1", reply: "_INBOX_envoy._session_access.answer", claim: "true",
			want: `{"allowed":true,"settled":false,"sees_all":true}`,
		},
		{
			name: "an edge, for who sees everything", session: "sees everything", subject: "dispatch.session-access.edge.edge-a.v1", reply: "_INBOX_envoy._session_access_edge.edge-a.answer", claim: "false",
			want: `{"allowed":true,"settled":false}`, edge: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			sub, err := conn.SubscribeSync(row.reply)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sub.Unsubscribe() }()
			claim := `{"session":"` + row.session + `","AtEdge":` + row.claim + `,"at_edge":` + row.claim + `,"atEdge":` + row.claim + `,"item":{"source":"dispatch"}}`
			if err := conn.PublishRequest(row.subject, row.reply, []byte(claim)); err != nil {
				t.Fatal(err)
			}
			message, err := sub.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "the served request", atEdge); got != row.edge {
				t.Errorf("a request that says %s is served with AtEdge %t, want %t", claim, got, row.edge)
			}
			if string(message.Data) != row.want {
				t.Errorf("a request that says %s is answered %s, want %s", claim, message.Data, row.want)
			}
		})
	}
}

func TestSessionAccessAnswersASubjectOnlyAtItsOwnAddress(t *testing.T) {
	t.Parallel()
	const (
		cluster, edgeA     = "dispatch.session-access.v1", "dispatch.session-access.edge.edge-a.v1"
		toCluster, toEdgeA = "_INBOX_envoy._session_access.answer", "_INBOX_envoy._session_access_edge.edge-a.answer"
	)
	client := keptClient(t)
	conn := client.Connection()
	handled := make(chan string, 64)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		handled <- request.Session
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	watched, err := conn.SubscribeSync(">")
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	ask := func(session, subject, reply string) {
		t.Helper()
		asked = append(asked, reply)
		if err := conn.PublishMsg(&nats.Msg{Subject: subject, Reply: reply, Data: []byte(`{"session":"` + session + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	for subject, replies := range map[string][]string{
		cluster: {
			"", "_INBOX.answer", "elsewhere.answer", "$JS.ACK.ENVOY_NOTIFICATIONS.consumer.1.1.1.1.0", "_INBOX_envoy._session_access",
			"_INBOX_envoy._session_access.answer.more", "_INBOX_envoy._session_access_other.edge-a.answer", toEdgeA,
		},
		edgeA: {
			"", "_INBOX.answer", "_INBOX_envoy_edge_edge-a.answer", "$JS.ACK.ENVOY_NOTIFICATIONS.consumer.1.1.1.1.0", "_INBOX_envoy._session_access_edge.answer",
			"_INBOX_envoy._session_access_edge.edge-a", "_INBOX_envoy._session_access_edge.edge-a.answer.more", "_INBOX_envoy._session_access_edge.edge-b.answer", toCluster,
		},
		"dispatch.session-access.v2":                {toCluster},
		"dispatch.session-access.edge.v1":           {toCluster, "_INBOX_envoy._session_access_edge.v1.answer"},
		"dispatch.session-access.edge.edge-a.v2":    {toCluster, toEdgeA},
		"dispatch.session-access.edge.edge-a.b.v1":  {toCluster, toEdgeA, "_INBOX_envoy._session_access_edge.edge-a.b.answer"},
		"dispatch.session-access.other.edge-a.v1":   {toCluster, toEdgeA},
		"dispatch.session-access.edge.edge-a.v1.v1": {toCluster, toEdgeA},
	} {
		for _, reply := range replies {
			ask("asked on "+subject+" for "+reply, subject, reply)
		}
	}
	ask("cluster", cluster, toCluster)
	ask("edge", edgeA, toEdgeA)
	served := []string{testwait.Receive(t, "the first served request", handled), testwait.Receive(t, "the second served request", handled)}
	slices.Sort(served)
	stop()
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	close(handled)
	for session := range handled {
		t.Errorf("Dispatch also judged a request %s", session)
	}
	if want := []string{"cluster", "edge"}; !slices.Equal(served, want) {
		t.Errorf("Dispatch served %q, want %q", served, want)
	}
	var answered []string
	for {
		message, err := watched.NextMsg(time.Millisecond)
		if err != nil {
			break
		}
		if slices.Contains(asked, message.Subject) {
			answered = append(answered, message.Subject)
		}
	}
	slices.Sort(answered)
	if want := []string{toCluster, toEdgeA}; !slices.Equal(answered, want) {
		t.Errorf("answers went to %q, want %q", answered, want)
	}
}

func TestSessionAccessReplyAddressesShareNothingPastTheirPrefix(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	for _, row := range []struct {
		name, prefix string
		access       *bus.DispatchSessionAccess
	}{
		{"cluster", "_INBOX_envoy._session_access.", bus.NewDispatchSessionAccess(client)},
		{"edge", "_INBOX_envoy._session_access_edge.edge-a.", bus.NewEdgeDispatchSessionAccess(client, "edge-a")},
	} {
		t.Run(row.name, func(t *testing.T) {
			asked := make(chan string, 16)
			tap, err := client.Connection().Subscribe("dispatch.session-access.>", func(message *nats.Msg) {
				asked <- message.Reply
				_ = message.Respond([]byte(`{"allowed":true}`))
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tap.Unsubscribe() }()
			var replies []string
			for range cap(asked) {
				if _, err := row.access.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "asking"}); err != nil {
					t.Fatal(err)
				}
				replies = append(replies, testwait.Receive(t, "the request's reply address", asked))
			}
			shared := replies[0]
			for _, reply := range replies {
				for !strings.HasPrefix(reply, shared) {
					shared = shared[:len(shared)-1]
				}
				if token := strings.TrimPrefix(reply, row.prefix); len(token) != 26 {
					t.Errorf("the reply address %q ends in %q, want the 26 characters of 128 random bits", reply, token)
				}
			}
			if shared != row.prefix {
				t.Errorf("16 reply addresses share %q, want nothing past %q", shared, row.prefix)
			}
		})
	}
}

func TestAnUnreadableSessionAccessAnswerQuotesNoneOfItsText(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	service, err := client.Connection().Subscribe(bus.DispatchSessionAccessSubject, func(message *nats.Msg) {
		_ = message.Respond([]byte(`{"allowed":true,"payload_summary":Ж}`))
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Unsubscribe() })
	answer, err := bus.NewDispatchSessionAccess(client).Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "asking", Item: &contracts.Envelope{Source: "dispatch"}})
	if err == nil || answer.Allowed || !strings.Contains(err.Error(), "the JSON is malformed at byte") || strings.Contains(err.Error(), "Ж") {
		t.Fatalf("an answer that is no JSON = %+v, %v; want an error that says where it is malformed and quotes nothing", answer, err)
	}
}

// TestAStoppedSessionAccessServiceTakesNoRequestAfterAReconnect: control: let stop end the subscription and leave it
// registered with its client.
func TestAStoppedSessionAccessServiceTakesNoRequestAfterAReconnect(t *testing.T) {
	t.Parallel()
	stopped := keptClient(t)
	restored := make(chan struct{}, 1)
	stopped.AddReconnectHook(func(context.Context, *nats.Conn) error {
		select {
		case restored <- struct{}{}:
		default:
		}
		return nil
	})
	handle := func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	}
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), stopped, handle)
	require.NoError(t, err)
	stop()
	require.NoError(t, stopped.Connection().ForceReconnect())
	testwait.Receive(t, "the stopped service's client to have restored its subscriptions", restored)
	require.NoError(t, stopped.Connection().Flush())

	asker := connectTo(t, stopped)
	access := bus.NewDispatchSessionAccess(asker)
	_, err = access.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "asking"})
	require.ErrorIs(t, err, nats.ErrNoResponders, "with the one service stopped")

	again, err := bus.ServeDispatchSessionAccess(t.Context(), stopped, handle)
	require.NoError(t, err, "the client takes a new service")
	t.Cleanup(again)
	require.NoError(t, stopped.Connection().Flush())
	answer, err := access.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "asking"})
	require.NoError(t, err)
	require.True(t, answer.Allowed)
}

func connectTo(t *testing.T, client *bus.Client) *bus.Client {
	t.Helper()
	other, err := bus.Connect([]string{client.Connection().ConnectedUrl()})
	require.NoError(t, err)
	t.Cleanup(other.Close)
	return other
}
