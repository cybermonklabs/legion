package bus_test

import (
	"context"
	"errors"
	"fmt"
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
