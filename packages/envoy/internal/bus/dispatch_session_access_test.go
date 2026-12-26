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

func TestSessionAccessReportsItemsAndStatusHaveIndependentBoundedPools(t *testing.T) {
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
			}, func(context.Context) (bus.DispatchSessionAccessStatus, error) {
				return bus.DispatchSessionAccessStatus{Mode: bus.DispatchSessionAccessPublic, ObservedAt: time.Now()}, nil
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
			status, err := access.Status(testwait.Context(t))
			if err != nil || !status.Public() {
				t.Fatalf("status while the other pool is saturated = %+v, %v", status, err)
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
			t.Logf("held allowed=%d busy=%d independent allowed=1 status public=1", allowed, busy)
		})
	}
}

func TestSessionAccessStatusDoesNotRenewAnExpiredPublicSnapshot(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	status := bus.DispatchSessionAccessStatus{Mode: bus.DispatchSessionAccessPublic, ObservedAt: time.Now().Add(-10 * time.Second)}
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{}, errors.New("item authorization unavailable")
	}, func(context.Context) (bus.DispatchSessionAccessStatus, error) {
		return status, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	access := bus.NewDispatchSessionAccess(client)
	if got, err := access.Status(testwait.Context(t)); err == nil && got.Public() {
		t.Fatalf("expired database evidence was renewed by its reply: %+v", got)
	}
}

func TestSessionAccessInvalidationFencesAnInflightPublicStatusAnswer(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	arrived := make(chan struct{}, 1)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	}, func(ctx context.Context) (bus.DispatchSessionAccessStatus, error) {
		status := bus.DispatchSessionAccessStatus{Mode: bus.DispatchSessionAccessPublic, ObservedAt: time.Now()}
		arrived <- struct{}{}
		select {
		case <-release:
			return status, nil
		case <-ctx.Done():
			return bus.DispatchSessionAccessStatus{}, ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	access := bus.NewDispatchSessionAccess(client)
	type result struct {
		status bus.DispatchSessionAccessStatus
		err    error
	}
	answered := make(chan result, 1)
	go func() {
		status, err := access.Status(t.Context())
		answered <- result{status, err}
	}()
	testwait.Receive(t, "the in-flight authoritative status read", arrived)
	if err := bus.InvalidateDispatchSessionAccessStatus(client); err != nil {
		t.Fatal(err)
	}
	if err := client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	if err := client.Connection().Barrier(unblock); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the invalidated public status answer", answered)
	if got.err == nil || got.status.Public() {
		t.Fatalf("an invalidation allowed the old public answer to land: %+v, %v", got.status, got.err)
	}
}

func TestSessionAccessStatusCacheSharesOneReadAcrossRecipientBatches(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	reads := make(chan struct{}, 10)
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{}, errors.New("item authorization unavailable")
	}, func(context.Context) (bus.DispatchSessionAccessStatus, error) {
		reads <- struct{}{}
		return bus.DispatchSessionAccessStatus{Mode: bus.DispatchSessionAccessPublic, ObservedAt: time.Now()}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	access := bus.NewDispatchSessionAccess(client)
	for range 8 {
		status, err := access.Status(testwait.Context(t))
		if err != nil || !status.Public() || !access.StatusCurrent(status) {
			t.Fatalf("cached public evidence = %+v, %v", status, err)
		}
	}
	if count := len(reads); count != 1 {
		t.Fatalf("eight batches read authoritative status %d times, want one", count)
	}
}
