package main

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// brokerBoot is what the boot sequence does its work through: each collaborator a function field,
// so that a test drives the sequence - the first policy load, the reread listener, the wait on
// its first LISTEN, the catch-up load and the bind - against fakes of its own and reads back the
// order it ran them in. A row makes real only what the thing it pins is about: ordering_test.go's
// boot rows bind 127.0.0.1:0 for each port they take, and the catch-up row drives a real reread
// listener on a real Postgres, because the race it pins is one Postgres itself decides. main
// fills every field from the configuration it has loaded; boot calls each one exactly where main
// used to do that work itself.
type brokerBoot struct {
	// LoadPolicy takes the first whole-namespace policy load and starts the five-minute reload
	// behind it, on the serving context boot hands it. In production:
	// policy.NewCurrent(serving, loader, policyRefresh).
	LoadPolicy func(ctx context.Context) (*policy.Current, error)
	// StartListener starts the receiving half of the reread fan-out on ctx and returns at once,
	// the listener redialing behind it for the life of the process. current is the live policy
	// LoadPolicy answered, the one a reread refreshes a single name in: boot hands it over
	// rather than leaving a caller to carry it out of its own LoadPolicy, so nothing here
	// depends on the order boot calls these in. onConnected is what it calls once each LISTEN
	// statement has returned; the first of those calls is what the wait below is for. In
	// production: go (&reread.Listener{...}).Run(serving).
	StartListener func(ctx context.Context, current *policy.Current, onConnected func())
	// Listen binds the address callers reach this broker on. In production:
	// net.Listen("tcp", cfg.ListenAddr).
	Listen func() (net.Listener, error)
	// ListenAirlock binds the airlock's proxy port, and is nil for a deployment whose profiles
	// hold no proxy block and so has no airlock. In production: net.Listen("tcp",
	// cfg.AirlockListenAddr).
	ListenAirlock func() (net.Listener, error)
	// ListenAirlockTLS binds a second port for clients that reach the airlock over TLS.
	ListenAirlockTLS func() (net.Listener, error)
	// ListenEdge binds the broker's edge, and is nil for a deployment that names no edge
	// (BROKER_EDGE_LISTEN_ADDR unset), which binds nothing for one. In production:
	// net.Listen("tcp", cfg.EdgeListenAddr).
	ListenEdge func() (net.Listener, error)
	// ListenMetrics binds the metrics port, which serves GET /metrics and GET /livez (metricsHandler). In production:
	// net.Listen("tcp", cfg.MetricsListenAddr). Every deployment has that port, so a boot given
	// no ListenMetrics refuses before it runs anything.
	ListenMetrics func() (net.Listener, error)
	// ListenWait bounds how long the bind waits for that first LISTEN. In production:
	// rereadListenWait, whose own comment says what the bound is for and what reaching it costs.
	ListenWait time.Duration
	// Catchup takes the catch-up load, the one more whole-namespace load the boot takes once the
	// LISTEN is in place, into current, the same policy StartListener is given. In production:
	// current.Refresh.
	Catchup func(ctx context.Context, current *policy.Current) error
	// Log is where every line this sequence logs goes. In production: slog.Default().
	Log *slog.Logger
}

// booted is what a finished boot hands back: a bound socket, the live policy behind it, and the
// context the work that outlives the drain runs on, with the one call that ends it. A boot that
// was signalled before it had bound anything answers the zero booted and a nil error, so its
// caller reads a nil Serving as "there is nothing to serve, and nothing to stop".
type booted struct {
	// Serving is the context the work that has to outlive the drain runs on: the five-minute
	// policy reload and the reread listener under it. It is nil for a boot that returned early.
	Serving context.Context
	// EndServing ends that work, and is the stop sequence's to call once srv.Shutdown has
	// returned. boot calls it itself on every path that answers no Serving.
	EndServing context.CancelFunc
	// Policy is the live policy the first load built and the catch-up reloaded.
	Policy *policy.Current
	// Listener is the bound socket, which nothing is serving yet.
	Listener net.Listener
	// AirlockListener is the airlock proxy port's bound socket, nil when there is no airlock.
	// Nothing is serving it yet either.
	AirlockListener    net.Listener
	AirlockTLSListener net.Listener
	// EdgeListener is the edge's bound socket, nil when there is no edge. Nothing is serving it
	// yet either.
	EdgeListener net.Listener
	// MetricsListener is the metrics port's bound socket. Nothing is serving it yet either.
	MetricsListener net.Listener
}

// boot takes the broker from its first policy load to a bound socket, in the one order that
// holds: the policy before the listener that rereads into it, that listener's first LISTEN before
// the catch-up load which pairs with it, and both before the bind, so that an address the load
// balancer can reach is an address a retag has already reached.
//
// It owns the serving context. It makes it here, cancels it itself on every error and on both
// early returns, and hands it to its caller otherwise, where the stop sequence ends it once
// srv.Shutdown has returned. ctx is the signal's own context, read only for whether a signal has
// arrived: nothing this sequence runs is cancelled by it.
func boot(ctx context.Context, b brokerBoot) (booted, error) {
	if b.ListenMetrics == nil {
		return booted{}, errors.New("broker: the boot was given no metrics port to bind")
	}
	serving, endServing := context.WithCancel(context.WithoutCancel(ctx))

	current, err := b.LoadPolicy(serving)
	if err != nil {
		endServing()
		return booted{}, err
	}
	if ctx.Err() != nil {
		b.Log.Info("broker: signalled while starting up, before it had bound anything", "stage", "the first policy load")
		endServing()
		return booted{}, nil
	}

	firstListen := make(chan struct{}, 1)
	b.StartListener(serving, current, func() {
		select {
		case firstListen <- struct{}{}:
		default:
		}
	})
	select {
	case <-firstListen:
		if err := b.Catchup(serving, current); err != nil {
			b.Log.Warn("broker: serving without the boot's catch-up policy load, so a retag another pod served while this one was starting may not be in force here until its five-minute reload", "error", err)
		}
		if ctx.Err() != nil {
			b.Log.Info("broker: signalled while starting up, before it had bound anything", "stage", "the catch-up policy load")
			endServing()
			return booted{}, nil
		}
	case <-time.After(b.ListenWait):
		b.Log.Warn("broker: binding before the reread listener has had an answer", "waited", b.ListenWait)
	}

	var bound []net.Listener
	bind := func(listen func() (net.Listener, error)) (net.Listener, error) {
		listener, err := listen()
		if err == nil {
			bound = append(bound, listener)
		}
		return listener, err
	}
	refuse := func(err error) (booted, error) {
		for _, listener := range bound {
			listener.Close()
		}
		endServing()
		return booted{}, err
	}

	listener, err := bind(b.Listen)
	if err != nil {
		return refuse(err)
	}
	var airlockListener net.Listener
	if b.ListenAirlock != nil {
		if airlockListener, err = bind(b.ListenAirlock); err != nil {
			return refuse(err)
		}
	}
	var airlockTLSListener net.Listener
	if b.ListenAirlockTLS != nil {
		if airlockTLSListener, err = bind(b.ListenAirlockTLS); err != nil {
			return refuse(err)
		}
	}
	var edgeListener net.Listener
	if b.ListenEdge != nil {
		if edgeListener, err = bind(b.ListenEdge); err != nil {
			return refuse(err)
		}
	}
	metricsListener, err := bind(b.ListenMetrics)
	if err != nil {
		return refuse(err)
	}
	return booted{Serving: serving, EndServing: endServing, Policy: current, Listener: listener,
		AirlockListener: airlockListener, AirlockTLSListener: airlockTLSListener,
		EdgeListener: edgeListener, MetricsListener: metricsListener}, nil
}

// listenTCP is brokerBoot.Listen in production: the bind on addr, which boot runs synchronously,
// right after every guard that can still refuse to boot has already run (config, the port-0
// public-URL guard, migrations, the first policy load) — the only way any caller, dev-broker.sh
// included, can learn which process holds an address is the line main logs once this exact Listen
// call has already succeeded. With a shared fixed
// dev port, a losing instance's own readiness curl could see a different, already-running
// instance's healthz answer and report "ready" pointing at the wrong broker; splitting Listen
// from Serve and logging only after a real bind closes that regardless of how the address is
// chosen, and dev-broker.sh's BROKER_LISTEN_ADDR=127.0.0.1:0 makes a same-port collision between
// two dev instances impossible in the first place — the kernel never hands out an address a live
// listener already holds.
func listenTCP(addr string) func() (net.Listener, error) {
	return func() (net.Listener, error) { return net.Listen("tcp", addr) }
}

func listenAirlockTLS(addr string, cert tls.Certificate) (net.Listener, error) {
	return tls.Listen("tcp", addr, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
		NextProtos:   []string{"http/1.1"},
	})
}

// brokerStop is what the stop sequence does its work through, the same shape brokerBoot has and
// for the same reason: a test drives the order these run in with no server to shut down and no
// store to close.
type brokerStop struct {
	// Drain is how long the broker goes on answering requests after the signal, failing
	// readiness throughout. In production: BROKER_DRAIN_SECONDS.
	Drain time.Duration
	// DrainNow ends the drain at once; the watchdog hands a second signal over on it.
	DrainNow <-chan struct{}
	// Draining fails GET /healthz. In production: the atomic flag api.Deps.Draining reads.
	Draining func(bool)
	// Shutdown finishes the in-flight requests. In production: srv.Shutdown.
	Shutdown func(ctx context.Context) error
	// WaitDetached waits for the work a route started that outlives its answer, the reread run
	// after a 202, which Shutdown does not wait for. It is nil in a row of ordering_test.go about
	// another step. In production: api.Detached.Wait.
	WaitDetached func(ctx context.Context) error
	// ShutdownAirlock drains the airlock's proxy port, and is nil for a deployment with no
	// airlock. In production: proxy.Server.Shutdown.
	ShutdownAirlock func(ctx context.Context) error
	// ShutdownEdge drains the broker's edge, and is nil for a deployment with no edge. In
	// production: the edge server's Shutdown.
	ShutdownEdge func(ctx context.Context) error
	// ShutdownMetrics drains the metrics port, which every broker binds. It is nil only in a row
	// of ordering_test.go about another step, for which drainBeside answers nil at once. In
	// production: the metrics server's Shutdown.
	ShutdownMetrics func(ctx context.Context) error
	// EndServing ends the work that outlived the drain. In production: booted.EndServing.
	EndServing func()
	// CloseStore releases the database pools. In production: store.Store.Close.
	CloseStore func()
	// Log is where every line this sequence logs goes. In production: slog.Default().
	Log *slog.Logger
}

// stop takes the broker from the signal it has already read to a process with nothing of its own
// left running: the drain, the shutdown, and then - in that order, which is a dependency - the
// end of the work that outlived the drain and the close of the store behind it.
//
// ctx is what the shutdown's own budget hangs off, and it is context.Background() in production:
// nothing in a stop may be cancelled by the signal that began it, least of all the shutdown that
// is finishing the last requests.
func stop(ctx context.Context, s brokerStop) {
	s.Log.Info("broker draining", "drain", wholeSeconds(s.Drain))
	s.Draining(true)
	if s.Drain > 0 {
		timer := time.NewTimer(s.Drain)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-s.DrainNow:
			s.Log.Info("broker: a second signal ended the drain early")
		}
	}
	s.Log.Info("broker shutting down")
	shutdownCtx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()
	airlockDrained := drainBeside(shutdownCtx, s.ShutdownAirlock)
	edgeDrained := drainBeside(shutdownCtx, s.ShutdownEdge)
	metricsDrained := drainBeside(shutdownCtx, s.ShutdownMetrics)
	if err := s.Shutdown(shutdownCtx); err != nil {
		s.Log.Warn("broker: shutdown", "error", err)
	}
	if s.WaitDetached != nil {
		if err := s.WaitDetached(shutdownCtx); err != nil {
			s.Log.Warn("broker: a reread run after its answer was still running when the shutdown's budget ran out", "error", err)
		}
	}
	if err := <-airlockDrained; err != nil {
		s.Log.Warn("broker: airlock proxy shutdown", "error", err)
	}
	if err := <-edgeDrained; err != nil {
		s.Log.Warn("broker: edge shutdown", "error", err)
	}
	if err := <-metricsDrained; err != nil {
		s.Log.Warn("broker: metrics shutdown", "error", err)
	}
	s.EndServing()
	s.CloseStore()
}

// drainBeside runs shutdown on ctx on a goroutine of its own and answers the channel its error
// arrives on, so that stop drains a port beside the API rather than after it. A nil shutdown, a
// port this process does not have, answers nil at once.
func drainBeside(ctx context.Context, shutdown func(context.Context) error) <-chan error {
	drained := make(chan error, 1)
	if shutdown == nil {
		drained <- nil
		return drained
	}
	go func() { drained <- shutdown(ctx) }()
	return drained
}
