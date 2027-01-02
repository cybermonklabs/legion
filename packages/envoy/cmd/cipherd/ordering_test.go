package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/reread"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	theFirstLoad               = "the first policy load"
	theCatchUpReturned         = "the catch-up policy load returned"
	theBind                    = "the bind"
	theAirlockBind             = "the airlock proxy port's bind"
	theMetricsBind             = "the metrics port's bind"
	theShutdownBegan           = "the shutdown began"
	theShutdownReturned        = "the shutdown returned"
	theAirlockShutdownReturned = "the airlock proxy's shutdown returned"
	theMetricsShutdownBegan    = "the metrics port's shutdown began"
	theMetricsShutdownReturned = "the metrics port's shutdown returned"
	theServingEnded            = "the serving context ended"
	theStoreClosed             = "the store closed"
)

type steps struct {
	mu   sync.Mutex
	seen []string
}

func (s *steps) record(step string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, step)
}

func (s *steps) order() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

func (s *steps) is(want ...string) bool { return slices.Equal(s.order(), want) }

func (s *steps) has(step string) bool { return slices.Contains(s.order(), step) }

func (s *steps) String() string { return strings.Join(s.order(), " -> ") }

func orderingLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

func noLateWrites(context.Context) error { return nil }

const bootListenWait = 30 * time.Second

const listenHangGuard = 5 * time.Minute

const stopDrain = 50 * time.Millisecond

const retaggedWhileBooting = "RETAGGED_WHILE_BOOTING"

const narrowedOwner = "ada@example.com"

func TestBootLoadsThePolicyAgainAfterTheFirstListen(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	secretStore := memory.New(policytest.Secret(retaggedWhileBooting, policy.OwnerShared, policy.TierAgent, "v1"))
	loader := policytest.Loader(secretStore)

	readTheStore := make(chan struct{})
	releaseTheLoad := make(chan struct{})
	listening := make(chan struct{})
	listenerStopped := make(chan struct{})
	closeListening := sync.OnceFunc(func() { close(listening) })

	type finished struct {
		started booted
		err     error
	}
	done := make(chan finished, 1)
	go func() {
		started, err := boot(t.Context(), brokerBoot{
			LoadPolicy: func(ctx context.Context) (*policy.Current, error) {
				cur, err := policy.NewCurrent(ctx, loader, time.Hour)
				close(readTheStore)
				<-releaseTheLoad
				return cur, err
			},
			StartListener: func(ctx context.Context, current *policy.Current, onConnected func()) {
				go func() {
					defer close(listenerStopped)
					(&reread.Listener{
						Sender: "this-pod",
						Dial:   st.Listener,
						Refresh: func(ctx context.Context, name string) error {
							_, err := current.RefreshOne(ctx, name)
							return err
						},
						OnConnected: func() {
							closeListening()
							onConnected()
						},
					}).Run(ctx)
				}()
			},
			Listen:        func() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") },
			ListenMetrics: listenTCP("127.0.0.1:0"),
			ListenWait:    listenHangGuard,
			Catchup:       func(ctx context.Context, current *policy.Current) error { return current.Refresh(ctx) },
			Log:           orderingLog(),
		})
		done <- finished{started, err}
	}()

	testwait.Receive(t, "the boot's first policy load to read the secret store", readTheStore)
	secretStore.Put(policytest.Secret(retaggedWhileBooting, narrowedOwner, policy.TierHuman, "v1"))
	if err := reread.Notifier(st.Pool, "the-pod-that-served-the-retag")(t.Context(), retaggedWhileBooting); err != nil {
		t.Fatalf("commit the other pod's reread notification: %v", err)
	}
	close(releaseTheLoad)

	answer := <-done
	started, err := answer.started, answer.err
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	if started.Serving == nil {
		t.Fatal("boot answered no serving context: it returned early, so nothing below is about the catch-up")
	}
	t.Cleanup(func() {
		started.EndServing()
		testwait.Receive(t, "the policy listener's run to return once serving ended", listenerStopped)
	})
	defer started.Listener.Close()
	defer started.MetricsListener.Close()

	select {
	case <-listening:
	default:
		t.Fatalf("the boot bound its address without its reread listener's first LISTEN: either nothing started that listener, or it did not connect within the %v boot waits for it, so the boot took the arm that skips the catch-up by design and this row proves nothing about the catch-up", listenHangGuard)
	}
	served, ok := started.Policy.Get().Secrets[retaggedWhileBooting]
	if !ok {
		t.Fatalf("the booted broker serves no %s at all; want it served as owner=%q tier=%q", retaggedWhileBooting, narrowedOwner, policy.TierHuman)
	}
	if served.Owner != narrowedOwner || served.Tier != policy.TierHuman {
		t.Fatalf("the booted broker serves %s as owner=%q tier=%q, the tags from before the retag; want owner=%q tier=%q. A retag committed while this process took its first policy load reaches it through nothing else: the load had already read the store, and Postgres delivers no notification committed before this process's LISTEN. The catch-up load after that LISTEN is what reads it, and without it this pod hands out a secret the retag took away until its five-minute reload",
			retaggedWhileBooting, served.Owner, served.Tier, narrowedOwner, policy.TierHuman)
	}
}

// If this test fails because it is brittle, delete it.
func TestBootBindsOnlyAfterTheCatchUp(t *testing.T) {
	t.Parallel()
	var ran steps
	started, err := boot(t.Context(), brokerBoot{
		LoadPolicy: func(context.Context) (*policy.Current, error) {
			ran.record(theFirstLoad)
			return nil, nil
		},
		StartListener: func(_ context.Context, _ *policy.Current, onConnected func()) { onConnected() },
		Listen: func() (net.Listener, error) {
			ran.record(theBind)
			return net.Listen("tcp", "127.0.0.1:0")
		},
		ListenMetrics: listenTCP("127.0.0.1:0"),
		ListenWait:    bootListenWait,
		Catchup: func(context.Context, *policy.Current) error {
			ran.record(theCatchUpReturned)
			return nil
		},
		Log: orderingLog(),
	})
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	if started.Serving == nil {
		t.Fatal("boot answered no serving context: it returned early, and nothing below is about the order of a finished boot")
	}
	t.Cleanup(started.EndServing)
	defer started.Listener.Close()
	defer started.MetricsListener.Close()

	if !ran.is(theFirstLoad, theCatchUpReturned, theBind) {
		t.Fatalf("the boot ran %s; want %s. A pod that binds before its catch-up load has returned is a pod the load balancer sends callers to while it still serves the tags it read before the catch-up, which is the whole window the catch-up exists to close",
			&ran, strings.Join([]string{theFirstLoad, theCatchUpReturned, theBind}, " -> "))
	}
}

func TestBootReportsAFirstLoadFailureASignalMet(t *testing.T) {
	t.Parallel()
	ctx, signal := context.WithCancel(t.Context())
	defer signal()
	refused := errors.New("the secret store refused the first policy load")
	started, err := boot(ctx, brokerBoot{
		LoadPolicy: func(context.Context) (*policy.Current, error) {
			signal()
			return nil, refused
		},
		StartListener: func(_ context.Context, _ *policy.Current, onConnected func()) { onConnected() },
		Listen:        listenTCP("127.0.0.1:0"),
		ListenMetrics: listenTCP("127.0.0.1:0"),
		ListenWait:    bootListenWait,
		Catchup:       func(context.Context, *policy.Current) error { return nil },
		Log:           orderingLog(),
	})
	if !errors.Is(err, refused) || started.Serving != nil {
		t.Fatalf("boot whose first load failed as a signal arrived = %v, serving %t; want the load's error %q and no serving context", err, started.Serving != nil, refused)
	}
}

// If this test fails because it is brittle, delete it.
func TestStopDrainsBeforeShutdown(t *testing.T) {
	t.Parallel()
	var shutdownRan bool
	var shutdownAfter time.Duration
	began := time.Now()
	stop(t.Context(), brokerStop{
		Drain:    stopDrain,
		DrainNow: make(chan struct{}),
		Draining: func(bool) {},
		Shutdown: func(context.Context) error {
			shutdownRan, shutdownAfter = true, time.Since(began)
			return nil
		},
		WaitKept:   noLateWrites,
		EndServing: func() {},
		CloseStore: func() {},
		Log:        orderingLog(),
	})
	if !shutdownRan {
		t.Fatal("the stop never shut the server down: the requests in flight at the signal were neither answered nor refused")
	}
	if shutdownAfter < stopDrain {
		t.Fatalf("the broker shut down %v after the signal, before its %v drain had run out; want the shutdown only once the drain has. A pod that shuts down at the signal cuts the callers the kubelet is still routing to it, which is exactly what the drain is for",
			shutdownAfter, stopDrain)
	}
}

func TestStopEndsServingOnlyAfterShutdownReturns(t *testing.T) {
	t.Parallel()
	var ran steps
	stop(t.Context(), brokerStop{
		Drain:    stopDrain,
		DrainNow: make(chan struct{}),
		Draining: func(bool) {},
		Shutdown: func(context.Context) error {
			ran.record(theShutdownBegan)
			if ran.has(theServingEnded) {
				t.Error("the stop ended the serving context before its shutdown returned: the reread listener and the five-minute policy reload stop under requests the broker is still answering, so the last callers of a draining pod are served tags a retag has already changed")
			}
			ran.record(theShutdownReturned)
			return nil
		},
		WaitKept:   noLateWrites,
		EndServing: func() { ran.record(theServingEnded) },
		CloseStore: func() {},
		Log:        orderingLog(),
	})
	if !ran.is(theShutdownBegan, theShutdownReturned, theServingEnded) {
		t.Fatalf("the stop ran %s; want %s. Ending the serving context before the shutdown returns stops the reread listener and the policy reload under requests the broker is still answering, so the last callers of a draining pod are served tags a retag has already changed",
			&ran, strings.Join([]string{theShutdownBegan, theShutdownReturned, theServingEnded}, " -> "))
	}
}

func TestStopClosesTheStoreOnlyAfterServingEnds(t *testing.T) {
	t.Parallel()
	serving, endServing := context.WithCancel(context.Background())
	defer endServing()
	var ran steps
	stop(t.Context(), brokerStop{
		Drain:    stopDrain,
		DrainNow: make(chan struct{}),
		Draining: func(bool) {},
		Shutdown: func(context.Context) error { return nil },
		WaitKept: noLateWrites,
		EndServing: func() {
			ran.record(theServingEnded)
			endServing()
		},
		CloseStore: func() {
			ran.record(theStoreClosed)
			if serving.Err() == nil {
				t.Error("the stop closed the store while the serving context was still live: the five-minute policy reload and the reread listener's rereads read through the pools this close is releasing, so each of them is left reading a pool that is shutting under it")
			}
		},
		Log: orderingLog(),
	})
	if !ran.is(theServingEnded, theStoreClosed) {
		t.Fatalf("the stop ran %s; want %s", &ran, strings.Join([]string{theServingEnded, theStoreClosed}, " -> "))
	}
}

func TestStopDrainsTheAirlockBesideTheAPI(t *testing.T) {
	t.Parallel()
	var ran steps
	stop(t.Context(), brokerStop{
		Drain:    stopDrain,
		DrainNow: make(chan struct{}),
		Draining: func(bool) {},
		Shutdown: func(context.Context) error {
			ran.record(theShutdownBegan)
			ran.record(theShutdownReturned)
			return nil
		},
		ShutdownAirlock: func(context.Context) error {
			if ran.has(theServingEnded) {
				t.Error("the stop ended the serving context before the airlock had drained: a command still being answered through the proxy is answered out of the pools that close next")
			}
			ran.record(theAirlockShutdownReturned)
			return nil
		},
		WaitKept:   noLateWrites,
		EndServing: func() { ran.record(theServingEnded) },
		CloseStore: func() {},
		Log:        orderingLog(),
	})
	if !ran.has(theAirlockShutdownReturned) {
		t.Fatalf("the stop ran %s; it never drained the airlock's proxy port, so every tunnel it held is cut by the kubelet rather than closed", &ran)
	}
	order := ran.order()
	if len(order) == 0 || order[len(order)-1] != theServingEnded {
		t.Fatalf("the stop ran %s; want both shutdowns before %s", &ran, theServingEnded)
	}
}

// TestStopSaysWhetherAHandlerStillRuns: before the serving context ends, which takes this process's
// row off, the stop says whether anything of the process can still answer a caller. A call the proxy
// cut in time cannot, and neither can the metrics port or a reread run after its answer.
func TestStopSaysWhetherAHandlerStillRuns(t *testing.T) {
	t.Parallel()
	outlasted := func(context.Context) error { return context.DeadlineExceeded }
	for _, row := range []struct {
		name string
		with func(*brokerStop)
		all  bool
	}{
		{"every port drained", func(*brokerStop) {}, true},
		{"a request of the API outlasted it", func(s *brokerStop) { s.Shutdown = outlasted }, false},
		{"a request of the edge outlasted it", func(s *brokerStop) { s.ShutdownEdge = outlasted }, false},
		{"the proxy cut a call", func(s *brokerStop) { s.ShutdownAirlock = outlasted }, true},
		{"a call of the proxy still runs", func(s *brokerStop) {
			s.ShutdownAirlock = func(context.Context) error {
				return fmt.Errorf("%w: %w", proxy.ErrStillAnswering, context.DeadlineExceeded)
			}
		}, false},
		{"a scrape and a reread outlasted it", func(s *brokerStop) { s.ShutdownMetrics, s.WaitDetached = outlasted, outlasted }, true},
	} {
		var said []bool
		s := brokerStop{
			DrainNow: make(chan struct{}),
			Draining: func(bool) {},
			Shutdown: func(context.Context) error { return nil },
			Answered: func(all bool) { said = append(said, all) },
			EndServing: func() {
				if len(said) != 1 || said[0] != row.all {
					t.Errorf("%s: as the serving context ends, the stop has said %v; want %t once", row.name, said, row.all)
				}
			},
			CloseStore: func() {},
			Log:        orderingLog(),
		}
		row.with(&s)
		stop(t.Context(), s)
	}
}

func TestBootRefusesWithNoMetricsPort(t *testing.T) {
	t.Parallel()
	var ran steps
	started, err := boot(t.Context(), brokerBoot{
		LoadPolicy: func(context.Context) (*policy.Current, error) {
			ran.record(theFirstLoad)
			return nil, nil
		},
		StartListener: func(_ context.Context, _ *policy.Current, onConnected func()) { onConnected() },
		Listen: func() (net.Listener, error) {
			ran.record(theBind)
			return net.Listen("tcp", "127.0.0.1:0")
		},
		ListenWait: bootListenWait,
		Catchup: func(context.Context, *policy.Current) error {
			ran.record(theCatchUpReturned)
			return nil
		},
		Log: orderingLog(),
	})
	if err == nil {
		t.Fatal("a boot given no metrics port to bind answered no error; want it refused, since main serves that port's listener on every deployment")
	}
	if started.Serving != nil || started.Listener != nil || started.AirlockListener != nil || started.MetricsListener != nil {
		t.Fatalf("the refused boot answered %+v; want nothing to serve and nothing to stop", started)
	}
	if order := ran.order(); len(order) != 0 {
		t.Fatalf("the refused boot ran %s; want it refused before its first load", &ran)
	}
}

func TestStopDrainsTheMetricsPortBesideTheAPI(t *testing.T) {
	t.Parallel()
	var ran steps
	metricsBegan := make(chan struct{})
	stop(t.Context(), brokerStop{
		Drain:    stopDrain,
		DrainNow: make(chan struct{}),
		Draining: func(bool) {},
		Shutdown: func(context.Context) error {
			ran.record(theShutdownBegan)
			testwait.Receive(t, "the metrics port's shutdown to begin beside the API's: a stop that drains the ports one after another hands the second whatever the first left of the budget", metricsBegan)
			ran.record(theShutdownReturned)
			return nil
		},
		ShutdownMetrics: func(context.Context) error {
			ran.record(theMetricsShutdownBegan)
			close(metricsBegan)
			if ran.has(theServingEnded) {
				t.Error("the stop ended the serving context before the metrics port had drained")
			}
			ran.record(theMetricsShutdownReturned)
			return nil
		},
		WaitKept:   noLateWrites,
		EndServing: func() { ran.record(theServingEnded) },
		CloseStore: func() {},
		Log:        orderingLog(),
	})
	if !ran.has(theMetricsShutdownReturned) {
		t.Fatalf("the stop ran %s; it never drained the metrics port", &ran)
	}
	order := ran.order()
	if len(order) == 0 || order[len(order)-1] != theServingEnded {
		t.Fatalf("the stop ran %s; want both shutdowns before %s", &ran, theServingEnded)
	}
}
