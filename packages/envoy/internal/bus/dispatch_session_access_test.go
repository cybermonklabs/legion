package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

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

func TestSessionAccessReportsAndItemsHaveIndependentBoundedPools(t *testing.T) {
	t.Parallel()
	for _, heldItems := range []bool{true, false} {
		t.Run(fmt.Sprintf("held_items=%t", heldItems), func(t *testing.T) {
			client := keptClient(t)
			arrived := make(chan struct{}, 16)
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if (request.Item != nil) == heldItems {
					arrived <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
						return bus.DispatchSessionAccessAnswer{}, ctx.Err()
					}
				}
				return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: request.Item == nil}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stop)
			if err := client.Connection().Flush(); err != nil {
				t.Fatal(err)
			}
			access := bus.NewDispatchSessionAccess(client)
			request := func(item bool, id string) bus.DispatchSessionAccessRequest {
				result := bus.DispatchSessionAccessRequest{Session: id, Credential: &listenerwire.SessionCredential{Person: "alice"}}
				if item {
					result.Item = &contracts.Envelope{Source: "dispatch"}
				}
				return result
			}
			type result struct {
				answer bus.DispatchSessionAccessAnswer
				err    error
			}
			completed := make(chan result, 16)
			for index := range 16 {
				go func() {
					answer, err := access.Request(t.Context(), request(heldItems, fmt.Sprintf("held-%d", index)))
					completed <- result{answer, err}
				}()
			}
			for range 16 {
				testwait.Receive(t, "an occupied request slot", arrived)
			}
			independent, err := access.Request(testwait.Context(t), request(!heldItems, "independent"))
			if err != nil || !independent.Allowed || independent.Settled != heldItems {
				t.Fatalf("independent request = %+v, %v", independent, err)
			}
			busy := 0
			if answer, err := access.Request(testwait.Context(t), request(heldItems, "seventeenth")); err != nil && err.Error() == "session access busy" && !answer.Allowed {
				busy++
			} else {
				t.Fatalf("the seventeenth request = %+v, %v; want the existing busy error", answer, err)
			}
			unblock()
			allowed := 0
			for range 16 {
				got := testwait.Receive(t, "a released request's own answer", completed)
				if got.err != nil || !got.answer.Allowed || got.answer.Settled == heldItems {
					t.Fatalf("released request = %+v, %v", got.answer, got.err)
				}
				allowed++
			}
			t.Logf("held allowed=%d busy=%d independent allowed=1", allowed, busy)
		})
	}
}

func TestSessionAccessEdgeAnswersContainOnlyAVerdict(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	want := bus.DispatchSessionAccessAnswer{
		Allowed: true, Payload: `{"title":"private session title","ask_sessions":["private-follower"]}`,
		PayloadSummary: "private summary", OmitInReplyTo: true,
	}
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return want, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	conn := client.Connection()
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, subject, reply string
		edge                 bool
	}{
		{"cluster", "dispatch.session-access.v1", "_INBOX_envoy._session_access.answer", false},
		{"edge", "dispatch.session-access.edge.edge-a.v1", "_INBOX_envoy._session_access_edge.edge-a.answer", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			sub, err := conn.SubscribeSync(row.reply)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sub.Unsubscribe() }()
			if err := conn.PublishRequest(row.subject, row.reply, []byte(`{"session":"another-persons-session","item":{"source":"dispatch"}}`)); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			message, err := sub.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !row.edge {
				var answer bus.DispatchSessionAccessAnswer
				if err := json.Unmarshal(message.Data, &answer); err != nil || answer != want {
					t.Fatalf("cluster answer = %s, %v; want %+v", message.Data, err, want)
				}
				return
			}
			var answer map[string]any
			if err := json.Unmarshal(message.Data, &answer); err != nil {
				t.Fatal(err)
			}
			if len(answer) != 3 || answer["allowed"] != false || answer["settled"] != false || answer["part_hidden"] != true {
				t.Fatalf("edge answer = %s; want only a refusal with part_hidden", message.Data)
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

func TestSessionAccessKnowsAnEdgeByTheSubjectItAsksOnAlone(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	atEdge := make(chan bool, 4)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		atEdge <- request.AtEdge
		return bus.DispatchSessionAccessAnswer{Allowed: true, PayloadSummary: "content"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	for _, row := range []struct {
		name, subject, reply, claim string
		edge                        bool
	}{
		{"the cluster", "dispatch.session-access.v1", "_INBOX_envoy._session_access.answer", `true`, false},
		{"an edge", "dispatch.session-access.edge.edge-a.v1", "_INBOX_envoy._session_access_edge.edge-a.answer", `false`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := client.Connection()
			sub, err := conn.SubscribeSync(row.reply)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sub.Unsubscribe() }()
			claim := `{"session":"asking","AtEdge":` + row.claim + `,"at_edge":` + row.claim + `,"atEdge":` + row.claim + `,"item":{"source":"dispatch"}}`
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
			if holds := strings.Contains(string(message.Data), "content"); holds == row.edge {
				t.Errorf("a request that says %s is answered %s, want content %t", claim, message.Data, !row.edge)
			}
		})
	}
}

// A Dispatch of the release before subscribes the cluster's subject alone, in the same queue.
func TestDispatchesOfTwoReleasesServeEachSessionAccessRequestOnce(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	var later, earlier atomic.Int32
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		later.Add(1)
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	before, err := client.Connection().QueueSubscribe("dispatch.session-access.v1", bus.DispatchSessionAccessQueue, func(message *nats.Msg) {
		earlier.Add(1)
		_ = message.Respond([]byte(`{"allowed":true,"settled":false}`))
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = before.Unsubscribe() })
	const requests = 64
	access := bus.NewDispatchSessionAccess(client)
	for range requests {
		if answer, err := access.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "asking"}); err != nil || !answer.Allowed {
			t.Fatalf("a request between two releases = %+v, %v", answer, err)
		}
	}
	if err := client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	if later.Load()+earlier.Load() != requests || later.Load() == 0 || earlier.Load() == 0 {
		t.Errorf("the later release served %d requests and the earlier %d, want both to share %d", later.Load(), earlier.Load(), requests)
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
