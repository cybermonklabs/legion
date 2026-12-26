// Package agent claims Dispatch panel runs over the private agent/v1 listener.
// Code selects their reads; the prose service receives evidence but no tools.
// A separate renewal loop keeps leases live and cancels streams on Stop.
package agent

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
)

const retryAfter = time.Second

const stuckLimit = 3

const claimGate = 0.7

const exitWait = 500 * time.Millisecond

// Config names the prose model and process limits. Hooks and Watchdog are only
// set by a test server, to exercise process faults without a production model.
type Config struct {
	Model           agentloop.Model
	TokensPerMinute int
	Slots           int
	Hooks           bool
	Watchdog        time.Duration
	// PlanConfidence is the configured minimum probability for Do's judgments.
	// Zero leaves typed planning disabled.
	PlanConfidence float64
}

var errStuck = fmt.Errorf("%d goroutines of the agent's runs are stuck past their watchdog; the worker exits", stuckLimit)

type agent struct {
	client   agentwire.Client
	config   Config
	pacer    *going.Pacer
	instance string

	mu      sync.Mutex
	held    map[string]*worker
	claimed chan struct{}

	stuck    atomic.Int64
	exit     chan struct{}
	exitOnce sync.Once
	running  sync.WaitGroup
}

// Run works until ctx ends, when it returns nil. A refused hello, lost private
// connection, or exhausted watchdog makes it return an error for the process to exit.
func Run(ctx context.Context, client agentwire.Client, config Config) error {
	a := &agent{
		client: client, config: config, pacer: going.NewPacer(going.AgentTokensPerMinute(config.TokensPerMinute), nil), instance: uuid.NewString(),
		held: map[string]*worker{}, claimed: make(chan struct{}, 1), exit: make(chan struct{}),
	}
	if a.config.Slots <= 0 {
		a.config.Slots = 1
	}
	if a.pacer != nil {
		slog.Info("agent: paces its runs' model calls to its share of the chat quota", "pacer_tokens_a_minute", a.pacer.PerMinute())
	}
	if _, err := client.Hello(ctx, agentwire.HelloRequest{Instance: a.instance}); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("say hello to the server: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	renewed := make(chan error, 1)
	go func() {
		defer cancel()
		renewed <- a.renew(ctx)
	}()
	err := a.claim(ctx)
	cancel()
	renewErr := <-renewed
	if err != nil {
		return err
	}
	ran := make(chan struct{})
	go func() {
		a.running.Wait()
		close(ran)
	}()
	select {
	case <-ran:
	case <-time.After(exitWait):
	}
	if renewErr != nil {
		return renewErr
	}
	return nil
}

func (a *agent) claim(ctx context.Context) error {
	claims, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-a.exit:
			cancel()
		case <-claims.Done():
		}
	}()
	slots := make(chan struct{}, a.config.Slots)
	gated := false
	for {
		if a.exiting() {
			return errStuck
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		case <-a.exit:
			return errStuck
		}
		release := sync.OnceFunc(func() { <-slots })
		if over, used, limit := overMemory(); over {
			release()
			if !gated {
				slog.Warn("agent: its memory is above 70% of its limit, so it claims no run until it falls", "used", used, "limit", limit)
				gated = true
			}
			pause(claims)
			continue
		} else if gated {
			slog.Info("agent: its memory is under 70% of its limit again, so it claims runs", "used", used, "limit", limit)
			gated = false
		}
		if a.exiting() {
			release()
			return errStuck
		}
		answer, err := a.client.Claim(claims, agentwire.ClaimRequest{Instance: a.instance})
		if a.exiting() {
			release()
			return errStuck
		}
		if ctx.Err() != nil {
			release()
			return nil
		}
		if err != nil || answer.Run == nil {
			release()
			if err != nil && ctx.Err() == nil {
				slog.Warn("agent: claim a run", "error", err)
				pause(claims)
			}
			continue
		}
		w := newWorker(ctx, a, answer.Run, release)
		a.hold(w)
		a.running.Go(func() { a.work(w) })
	}
}

func (a *agent) exiting() bool {
	select {
	case <-a.exit:
		return true
	default:
		return false
	}
}

func (a *agent) work(w *worker) {
	defer w.release()
	defer a.drop(w)
	defer w.cancel()
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("agent: a run's goroutine panicked; the run fails and the agent goes on", "run", w.run.ID, "panic", recovered,
				"stack", string(debug.Stack()))
			w.end(agentwire.StateFailed, fmt.Sprintf("%s: the agent's goroutine of this run panicked: %v", codeAgentFailed, recovered), nil)
		}
	}()
	w.work()
}

func (a *agent) hold(w *worker) {
	a.mu.Lock()
	a.held[w.run.ID] = w
	a.mu.Unlock()
	select {
	case a.claimed <- struct{}{}:
	default:
	}
}

func (a *agent) drop(w *worker) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.held[w.run.ID] == w {
		delete(a.held, w.run.ID)
	}
}

func (a *agent) leases() []agentwire.Lease {
	a.mu.Lock()
	defer a.mu.Unlock()
	leases := make([]agentwire.Lease, 0, len(a.held))
	for _, w := range a.held {
		leases = append(leases, agentwire.Lease{Run: w.run.ID, LeaseToken: w.run.LeaseToken})
	}
	return leases
}

func (a *agent) worker(run string) *worker {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.held[run]
}

func (a *agent) renew(ctx context.Context) error {
	for ctx.Err() == nil {
		leases := a.leases()
		if a.client.Private() && len(leases) == 0 {
			select {
			case <-a.claimed:
			case <-ctx.Done():
			}
			continue
		}
		health := agentwire.RuntimeHealth()
		health.Working, health.StuckGoroutines = len(leases), int(a.stuck.Load())
		waiting, cancel := context.WithCancel(ctx)
		answered := make(chan struct{})
		var answer agentwire.RenewAnswer
		var err error
		go func() {
			defer close(answered)
			answer, err = a.client.Renew(waiting, agentwire.RenewRequest{Instance: a.instance, Leases: leases, Health: health})
		}()
		select {
		case <-answered:
		case <-a.claimed:
			cancel()
			<-answered
			continue
		}
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				if a.client.Private() {
					return fmt.Errorf("lost the private Dispatch connection: %w", err)
				}
				slog.Warn("agent: renew", "error", err)
				pause(ctx)
			}
			continue
		}
		for _, run := range answer.Stopped {
			if w := a.worker(run); w != nil {
				slog.Info("agent: its person stopped a run", "run", run)
				w.cancel()
			}
		}
		for _, run := range answer.Lost {
			if w := a.worker(run); w != nil {
				slog.Warn("agent: a run is no longer held under its lease; the agent gives it up", "run", run)
				w.lose()
			}
		}
	}
	return nil
}

func (a *agent) watch(w *worker, within time.Duration) func() bool {
	gaveUp := make(chan struct{})
	timer := time.AfterFunc(within, func() {
		defer close(gaveUp)
		w.lose()
		a.drop(w)
		w.release()
		stuck := a.stuck.Add(1)
		slog.Warn("agent: the watchdog gave up a run whose step ran past its time; its goroutine is counted stuck",
			"run", w.run.ID, "within", within, "stuck", stuck)
		if stuck >= stuckLimit {
			a.exitOnce.Do(func() { close(a.exit) })
		}
	})
	return func() bool {
		if timer.Stop() {
			return true
		}
		<-gaveUp
		a.stuck.Add(-1)
		return false
	}
}

func overMemory() (bool, uint64, uint64) {
	limit := debug.SetMemoryLimit(-1)
	if limit <= 0 || limit == math.MaxInt64 {
		return false, 0, 0
	}
	samples := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	metrics.Read(samples)
	var used uint64
	if samples[0].Value.Kind() == metrics.KindUint64 && samples[1].Value.Kind() == metrics.KindUint64 {
		used = samples[0].Value.Uint64() - samples[1].Value.Uint64()
	}
	return float64(used) > claimGate*float64(limit), used, uint64(limit)
}

func pause(ctx context.Context) {
	timer := time.NewTimer(retryAfter)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}
