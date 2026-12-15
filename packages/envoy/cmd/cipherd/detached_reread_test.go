package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// thePeersTold is the reread's notice to the other pods, and theDetachedWaitBegan the stop's call
// of WaitDetached, as TestStopWaitsForARereadRunAfterItsAnswer records them beside the stop's own
// steps.
const (
	thePeersTold         = "the other pods were told to reread"
	theDetachedWaitBegan = "the stop began waiting for the work run after its answer"
)

// TestStopWaitsForARereadRunAfterItsAnswer: a reread the API answered 202 for runs after its
// answer, which srv.Shutdown does not wait for. With the store holding that reread, the stop
// sequence shuts the server down and then waits: it does not end the serving context or close the
// store while the reread is still held, and its wait spends the shutdown's own budget. Once the
// store answers, the reread tells the other pods, and only then does the serving context end
// and the store close.
//
// The named reverts: drop the WaitDetached call from stop; or hand it a budget of its own, a
// shorter timeout or none, in place of the shutdown's.
func TestStopWaitsForARereadRunAfterItsAnswer(t *testing.T) {
	t.Parallel()
	local := memory.New(policytest.Secret("WORKER_TOKEN", policy.OwnerShared, policy.TierAgent, "v1"))
	entered := make(chan string, 1)
	release := make(chan struct{})
	loader := policytest.Loader(secretstoretest.Held{Store: local, Entered: entered, Release: release})
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var ran steps
	detached := &api.Detached{}
	mux := http.NewServeMux()
	api.Register(mux, api.Deps{Policy: current, SecretsStore: aws.Name, SecretsPrefix: policytest.Prefix,
		Detached: detached, NotifyReread: func(context.Context, string, []string) { ran.record(thePeersTold) }})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	// A failed request must release the held store before closing its server.
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, srv.URL+"/v1/secrets/WORKER_TOKEN/reread", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := brokerHTTP.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("a reread with no proof = %d; want 202", resp.StatusCode)
	}
	testwait.Receive(t, "the reread run after the 202 to reach the store", entered)

	shutdownReturned, stopped := make(chan struct{}), make(chan struct{})
	var shutdownDeadline, waitDeadline time.Time
	var shutdownHasDeadline, waitHasDeadline bool
	go func() {
		defer close(stopped)
		stop(t.Context(), brokerStop{
			DrainNow: make(chan struct{}),
			Draining: func(bool) {},
			Shutdown: func(ctx context.Context) error {
				shutdownDeadline, shutdownHasDeadline = ctx.Deadline()
				err := srv.Config.Shutdown(ctx)
				ran.record(theShutdownReturned)
				close(shutdownReturned)
				return err
			},
			WaitDetached: func(ctx context.Context) error {
				waitDeadline, waitHasDeadline = ctx.Deadline()
				ran.record(theDetachedWaitBegan)
				return detached.Wait(ctx)
			},
			EndServing: func() { ran.record(theServingEnded) },
			CloseStore: func() { ran.record(theStoreClosed) },
			Log:        orderingLog(),
		})
	}()
	testwait.Receive(t, "the stop's shutdown of the API port to return", shutdownReturned)
	// The stop's wait for the held reread begins at its call of WaitDetached, which the test sees
	// rather than holding a span of its own: a stop that does not wait has nothing left to do
	// once its shutdown returns, and returns at once, before any such call. The order check below
	// shows the wait held until the reread had told the other pods.
	testwait.Until(t, "the stop to begin waiting for the held reread", func() (string, bool) {
		select {
		case <-stopped:
			t.Fatalf("the stop ran %s and returned with the reread still held in the store; want it to wait for that reread and its notice to the other pods", &ran)
		default:
		}
		return ran.String(), ran.has(theDetachedWaitBegan)
	})
	close(release)
	testwait.Receive(t, "the stop to return once the store answered the held reread", stopped)
	// The wait for the held reread spends the shutdown's own budget: the two receive one
	// deadline. The row releases the reread as soon as the wait begins, so a wait on a shorter
	// budget of its own, or on none, would still see it finish in order; the deadlines alone
	// tell those stops apart from this one.
	if !shutdownHasDeadline || !waitHasDeadline || !waitDeadline.Equal(shutdownDeadline) {
		t.Fatalf("Shutdown deadline = %v (set=%t), WaitDetached deadline = %v (set=%t); want the same deadline for both",
			shutdownDeadline, shutdownHasDeadline, waitDeadline, waitHasDeadline)
	}
	want := []string{theShutdownReturned, theDetachedWaitBegan, thePeersTold, theServingEnded, theStoreClosed}
	if !ran.is(want...) {
		t.Fatalf("the stop ran %s; want %s: the reread run after its answer finishes, and tells the other pods, before the serving context ends and the store closes", &ran, strings.Join(want, " -> "))
	}
}
