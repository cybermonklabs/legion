package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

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
		name, reply string
		edge        bool
	}{
		{"cluster", "_INBOX_envoy._session_access.answer", false},
		{"edge", "_INBOX_envoy._session_access_edge.edge-a.answer", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			sub, err := conn.SubscribeSync(row.reply)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sub.Unsubscribe() }()
			if err := conn.PublishRequest(bus.DispatchSessionAccessSubject, row.reply, []byte(`{"session":"another-persons-session","item":{"source":"dispatch"}}`)); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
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

func TestSessionAccessAnswersNoReplyAddressOutsideItsTwoForms(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	conn := client.Connection()
	handled := make(chan string, 16)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		handled <- request.Session
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	replies, err := conn.SubscribeSync(">")
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	ask := func(session, reply string) {
		t.Helper()
		asked = append(asked, reply)
		if err := conn.PublishRequest(bus.DispatchSessionAccessSubject, reply, []byte(`{"session":"`+session+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	for _, reply := range []string{
		"_INBOX.answer", "elsewhere.answer", "_INBOX_envoy_edge_edge-a._session_access.answer",
		"_INBOX_envoy._session_access", "_INBOX_envoy._session_access_edge.answer", "_INBOX_envoy._session_access_edge.edge-a",
		"_INBOX_envoy._session_access_other.edge-a.answer",
	} {
		ask("refused at "+reply, reply)
	}
	ask("cluster", "_INBOX_envoy._session_access.answer")
	ask("edge", "_INBOX_envoy._session_access_edge.edge-a.answer")
	served := []string{testwait.Receive(t, "the first served request", handled), testwait.Receive(t, "the second served request", handled)}
	slices.Sort(served)
	stop()
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	close(handled)
	for session := range handled {
		t.Errorf("Dispatch judged a request that came with no answerable address: %s", session)
	}
	if want := []string{"cluster", "edge"}; !slices.Equal(served, want) {
		t.Errorf("Dispatch served %q, want %q", served, want)
	}
	var answered []string
	for {
		message, err := replies.NextMsg(time.Millisecond)
		if err != nil {
			break
		}
		if slices.Contains(asked, message.Subject) {
			answered = append(answered, message.Subject)
		}
	}
	slices.Sort(answered)
	if want := []string{"_INBOX_envoy._session_access.answer", "_INBOX_envoy._session_access_edge.edge-a.answer"}; !slices.Equal(answered, want) {
		t.Errorf("answers went to %q, want %q", answered, want)
	}
}
