package catchup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
)

// DispatchStep reads whether Dispatch reports its native removal step on, and where it does not,
// why.
type DispatchStep interface {
	StepOn(ctx context.Context) (on bool, why string)
}

// PartitionOwnership reads whether fan-out owns its partitions, and where it does not, why.
type PartitionOwnership interface {
	Owned(ctx context.Context) (owned bool, why string)
}

const (
	// StartWaitingSeries is 1 while the replica waits at its start for Dispatch's step or fan-out's
	// ownership, and 0 otherwise.
	StartWaitingSeries = "envoy_catchup_start_waiting"
	// startCheckEvery is how often the start check reads both facts again while the replica waits:
	// neither Dispatch's turn-on nor fan-out's ownership announces itself to catch-up.
	startCheckEvery = 5 * time.Second
	// dispatchHealthWait bounds one read of Dispatch's /healthz, so a Dispatch that does not answer
	// reads as the step off within a check.
	dispatchHealthWait = 5 * time.Second
	// dispatchHealthBytes bounds the /healthz body the start check decodes.
	dispatchHealthBytes = 1 << 20
)

// The facts the start check reads, as its log lines name them.
const (
	factDispatchStep    = "dispatch_step"
	factFanoutOwnership = "fanout_ownership"
)

// dispatchHealthStep is the program's DispatchStep: one GET of Dispatch's /healthz at url, read for
// native_removal.step alone, as Dispatch's handler writes api.NativeRemovalState. An unset url, an
// address that refuses or does not answer within dispatchHealthWait, an answer other than 200, a
// body that does not decode, and a body with no native_removal member or no step each read as off,
// and a step reported off names the turn-on's pending facts where Dispatch lists them.
type dispatchHealthStep struct {
	url    string
	client *http.Client
}

func newDispatchHealthStep(url string) dispatchHealthStep {
	// A transport of its own, whose nil Proxy reads no proxy setting from the environment.
	return dispatchHealthStep{url: url, client: &http.Client{Transport: &http.Transport{}}}
}

func (d dispatchHealthStep) StepOn(ctx context.Context) (bool, string) {
	if d.url == "" {
		return false, DispatchHealthURLSetting + " is unset"
	}
	ctx, cancel := context.WithTimeout(ctx, dispatchHealthWait)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url, nil)
	if err != nil {
		return false, fmt.Sprintf("the request to Dispatch's /healthz at %s: %v", DispatchHealthURLSetting, err)
	}
	response, err := d.client.Do(request)
	if err != nil {
		return false, fmt.Sprintf("Dispatch's /healthz at %s did not answer: %v", DispatchHealthURLSetting, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("Dispatch's /healthz at %s answered %d", DispatchHealthURLSetting, response.StatusCode)
	}
	var body struct {
		NativeRemoval *struct {
			Step    *bool           `json:"step"`
			Pending json.RawMessage `json:"pending"`
		} `json:"native_removal"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, dispatchHealthBytes)).Decode(&body); err != nil {
		return false, fmt.Sprintf("Dispatch's /healthz at %s does not decode: %v", DispatchHealthURLSetting, err)
	}
	switch removal := body.NativeRemoval; {
	case removal == nil:
		return false, fmt.Sprintf("Dispatch's /healthz at %s reports no native_removal", DispatchHealthURLSetting)
	case removal.Step == nil:
		return false, fmt.Sprintf("Dispatch's /healthz at %s reports no native_removal.step", DispatchHealthURLSetting)
	case !*removal.Step:
		var pending []json.RawMessage
		if json.Unmarshal(removal.Pending, &pending) == nil && len(pending) > 0 {
			return false, fmt.Sprintf("Dispatch reports turn-on pending: %s", removal.Pending)
		}
		return false, "Dispatch reports the native removal step off"
	}
	return true, ""
}

// fanoutOwnership is the program's PartitionOwnership: fanoutready.Read on the replica's storage
// connection, on the replica's clock. A read the connection failed reads as not owned, with its
// error.
type fanoutOwnership struct{ s *Service }

func (o fanoutOwnership) Owned(ctx context.Context) (bool, string) {
	o.s.mu.Lock()
	store := o.s.store
	o.s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	ownership, err := fanoutready.Read(ctx, store, o.s.now())
	if err != nil {
		return false, fmt.Sprintf("the read of fan-out's readiness entry failed: %v", err)
	}
	return ownership.Owned, ownership.Reason
}

// startCheck reads Dispatch's step and fan-out's ownership once, both each time, and reports whether
// both hold. While either fails, envoy_catchup_start_waiting is 1 and a line names each fact that
// fails.
func (s *Service) startCheck(ctx context.Context) bool {
	on, whyStep := s.step.StepOn(ctx)
	owned, whyOwned := s.ownership.Owned(ctx)
	if on && owned {
		s.startWaiting.Store(0)
		return true
	}
	s.startWaiting.Store(1)
	if !on {
		s.logger.Warn("catch-up waits at its start: Dispatch does not report the native removal step on", "fact", factDispatchStep, "reason", whyStep)
	}
	if !owned {
		s.logger.Warn("catch-up waits at its start: fan-out does not own its partitions", "fact", factFanoutOwnership, "reason", whyOwned)
	}
	return false
}

// waitAtStart reads both facts every startCheckEvery until both hold (startCheck), then begins
// serving (beginServing), on a goroutine of its own that the stop channel ends and Stop waits for.
// It never reads them again in the process.
func (s *Service) waitAtStart(ctx context.Context) {
	ctx, cancel := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	waiting := make(chan struct{})
	s.mu.Lock()
	s.startWaitDone = waiting
	s.mu.Unlock()
	go func() {
		defer close(waiting)
		defer cancel()
		ticker := time.NewTicker(startCheckEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if !s.startCheck(ctx) {
				continue
			}
			if err := s.beginServing(ctx); err != nil && ctx.Err() == nil {
				s.report(listenerwire.HealthUnhealthy, err.Error())
				s.logger.Error("catch-up start refused", "error", err)
			}
			return
		}
	}()
}

// beginServing ends the start wait (setServing), which adds the endpoints, and while the replica
// then serves starts what takes work: the queue's consumption, the owner retirements' consumption
// and the collection.
func (s *Service) beginServing(ctx context.Context) error {
	s.setServing(servingStartWait, true, "")
	if !s.serving() {
		return nil
	}
	s.mu.Lock()
	store := s.store
	s.mu.Unlock()
	if err := s.consume(ctx, store); err != nil {
		return err
	}
	if err := s.consumeRetirements(ctx); err != nil {
		return err
	}
	s.startCollection(ctx)
	return nil
}
