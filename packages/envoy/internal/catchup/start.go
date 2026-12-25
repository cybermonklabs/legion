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
	"github.com/sjawhar/envoy/listenerwire/native"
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
	// StartWaitingSeries is 1 while the replica waits at its start for a fact its start check
	// reads, and 0 otherwise.
	StartWaitingSeries = "envoy_catchup_start_waiting"
	// startCheckEvery is how often the start check reads every fact again while the replica waits:
	// neither Dispatch's turn-on, fan-out's ownership nor a restore of the bucket announces itself
	// to catch-up.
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
	factBucketRecovery  = "bucket_recovery"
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

// fanoutOwnership is the program's PartitionOwnership: one fanoutready.Reader on the replica's
// storage connection, on the replica's clock, across every start check. A read the connection
// failed reads as not owned, with its error.
type fanoutOwnership struct {
	s      *Service
	reader fanoutready.Reader
}

func (o *fanoutOwnership) Owned(ctx context.Context) (bool, string) {
	o.s.mu.Lock()
	store := o.s.store
	o.s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	ownership, err := o.reader.Read(ctx, store, o.s.now())
	if err != nil {
		return false, fmt.Sprintf("the read of fan-out's readiness entry failed: %v", err)
	}
	return ownership.Owned, ownership.Reason
}

// startCheck reads Dispatch's step, fan-out's ownership and the bucket's recovery records once,
// each of them each time, and reports whether every one lets the replica serve. While one does not,
// envoy_catchup_start_waiting is 1 and a line names each fact that fails.
func (s *Service) startCheck(ctx context.Context) bool {
	on, whyStep := s.step.StepOn(ctx)
	owned, whyOwned := s.ownership.Owned(ctx)
	oldForm, err := s.unservedOldFormRecord(ctx)
	if on && owned && oldForm == "" && err == nil {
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
	if err != nil {
		s.logger.Warn("catch-up waits at its start: its read of the context bucket's recovery records failed", "fact", factBucketRecovery, "error", err)
	}
	if oldForm != "" {
		s.logger.Warn("catch-up waits at its start: a recovery record of the context bucket lacks what dates a retirement", "fact", factBucketRecovery, "record", oldForm)
	}
	return false
}

func (s *Service) unservedOldFormRecord(ctx context.Context) (string, error) {
	conn, err := s.pinned()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	served, err := conn.ReadKeyFromLeader(ctx, native.ContextRecordsBucket, listenerwire.CatchupServedKey)
	if err != nil || isServedMarker(served) {
		return "", err
	}
	bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return "", err
	}
	chain, err := listenerwire.DecodeRecoveryChain(contextRecordsStream, bucket.ID, bucket.Metadata)
	if err != nil {
		return "", err
	}
	record, held := heldOldFormRecord(chain)
	if !held {
		return "", nil
	}
	return listenerwire.CatchupRecoveryMetadataPrefix + record.To, nil
}

// waitAtStart goes on with the start in the background, on a goroutine of its own that the stop
// channel ends and Stop waits for: unless checked says the start check has passed already, it
// reads every fact every startCheckEvery until all hold (startCheck), and it never reads them
// again in the process; then it stores the served marker, trying every servedRetry until it
// stands (storeServed), and begins serving (beginServing). checked also says Start's own try of
// the store has just failed.
func (s *Service) waitAtStart(ctx context.Context, checked bool) {
	ctx, cancel := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	waiting := make(chan struct{})
	s.mu.Lock()
	s.startWaitDone = waiting
	s.mu.Unlock()
	go func() {
		defer close(waiting)
		defer cancel()
		if !checked {
			ticker := time.NewTicker(startCheckEvery)
			defer ticker.Stop()
			for !checked {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
				checked = s.startCheck(ctx)
			}
			if s.servedStored(ctx) {
				s.begin(ctx)
				return
			}
		}
		if s.storeServed(ctx, true) == nil {
			s.begin(ctx)
		}
	}()
}

// begin is beginServing on the start's background goroutine, which reports a failure as Start
// reports its own.
func (s *Service) begin(ctx context.Context) {
	if err := s.beginServing(ctx); err != nil && ctx.Err() == nil {
		s.report(listenerwire.HealthUnhealthy, err.Error())
		s.logger.Error("catch-up start refused", "error", err)
	}
}

// beginServing follows the store of the served marker: it starts the served key's reads once a
// minute (keepServed), ends the start wait (setServing), which adds the endpoints while the hub
// check passes, begins the collection, whose passes run only while the replica serves, and starts
// the queue's and the owner retirements' consumptions while it serves (takeWork). The first timer
// of the served key's reads is made before the endpoints are added.
func (s *Service) beginServing(ctx context.Context) error {
	keepCtx, stopKeeping := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
	due, stop := s.hooks.servedTick(keepCtx, servedEvery)
	s.goTracked(func() {
		defer stopKeeping()
		s.keepServed(keepCtx, due, stop)
	})
	s.setServing(servingStartWait, true, "")
	s.startCollection(ctx)
	return s.takeWork(ctx)
}
