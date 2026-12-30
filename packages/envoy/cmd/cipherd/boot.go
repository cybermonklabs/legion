package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

type brokerBoot struct {
	LoadPolicy       func(ctx context.Context) (*policy.Current, error)
	StartListener    func(ctx context.Context, current *policy.Current, onConnected func())
	Listen           func() (net.Listener, error)
	ListenAirlock    func() (net.Listener, error)
	ListenAirlockTLS func() (net.Listener, error)
	ListenEdge       func() (net.Listener, error)
	ListenMetrics    func() (net.Listener, error)
	ListenWait       time.Duration
	Catchup          func(ctx context.Context, current *policy.Current) error
	Log              *slog.Logger
}

type booted struct {
	Serving            context.Context
	EndServing         context.CancelFunc
	Policy             *policy.Current
	Listener           net.Listener
	AirlockListener    net.Listener
	AirlockTLSListener net.Listener
	EdgeListener       net.Listener
	MetricsListener    net.Listener
}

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

type brokerStop struct {
	Drain           time.Duration
	DrainNow        <-chan struct{}
	Draining        func(bool)
	Shutdown        func(ctx context.Context) error
	WaitDetached    func(ctx context.Context) error
	ShutdownAirlock func(ctx context.Context) error
	ShutdownEdge    func(ctx context.Context) error
	ShutdownMetrics func(ctx context.Context) error
	EndServing      func()
	CloseStore      func()
	ActLines        *api.ActLines
	// TestSecond is how long a second of the shutdown lasts in a test. Zero is a second.
	TestSecond time.Duration
	Log        *slog.Logger
}

// logStopped writes the line by which the reader of a log sees whether it holds each line of this copy on a stored act.
func logStopped(log *slog.Logger, acts *api.ActLines) {
	log.Info("broker stopped", "act_lines", acts.Written())
}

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
	shutdownCtx, cancel := context.WithTimeout(ctx, shutdownTimeout/time.Second*cmp.Or(s.TestSecond, time.Second))
	defer cancel()
	airlockDrained := drainBeside(shutdownCtx, s.ShutdownAirlock)
	edgeDrained := drainBeside(shutdownCtx, s.ShutdownEdge)
	metricsDrained := drainBeside(shutdownCtx, s.ShutdownMetrics)
	overran := s.Shutdown(shutdownCtx)
	if overran != nil {
		s.Log.Warn("broker: shutdown", "error", overran)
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
	// A request that still runs can store one more act.
	if overran == nil {
		logStopped(s.Log, s.ActLines)
	}
}

func drainBeside(ctx context.Context, shutdown func(context.Context) error) <-chan error {
	drained := make(chan error, 1)
	if shutdown == nil {
		drained <- nil
		return drained
	}
	go func() { drained <- shutdown(ctx) }()
	return drained
}
