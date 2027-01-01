package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	thePeersTold         = "the other pods were told to reread"
	theDetachedWaitBegan = "the stop began waiting for the work run after its answer"
	theKeptWaitBegan     = "the stop began waiting for the answers handed out before they were stored"
)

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
	var shutdownDeadline, waitDeadline, keptDeadline time.Time
	var shutdownHasDeadline, waitHasDeadline, keptHasDeadline bool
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
			WaitKept: func(ctx context.Context) error {
				keptDeadline, keptHasDeadline = ctx.Deadline()
				ran.record(theKeptWaitBegan)
				return nil
			},
			EndServing: func() { ran.record(theServingEnded) },
			CloseStore: func() { ran.record(theStoreClosed) },
			Log:        orderingLog(),
		})
	}()
	testwait.Receive(t, "the stop's shutdown of the API port to return", shutdownReturned)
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
	if !shutdownHasDeadline || !waitHasDeadline || !waitDeadline.Equal(shutdownDeadline) {
		t.Fatalf("Shutdown deadline = %v (set=%t), WaitDetached deadline = %v (set=%t); want the same deadline for both",
			shutdownDeadline, shutdownHasDeadline, waitDeadline, waitHasDeadline)
	}
	want := []string{theShutdownReturned, theDetachedWaitBegan, thePeersTold, theKeptWaitBegan, theServingEnded, theStoreClosed}
	if !ran.is(want...) {
		t.Fatalf("the stop ran %s; want %s: the reread run after its answer finishes, and tells the other pods, and the answers handed out first are stored, before the serving context ends and the store closes", &ran, strings.Join(want, " -> "))
	}
	if !keptHasDeadline || !keptDeadline.Equal(shutdownDeadline) {
		t.Fatalf("WaitKept deadline = %v (set=%t); want the shutdown's %v", keptDeadline, keptHasDeadline, shutdownDeadline)
	}
}
