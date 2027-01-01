package builder

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

type phaseReceipt struct {
	Sequence                int64             `json:"sequence"`
	Event                   string            `json:"event"`
	Phase                   string            `json:"phase"`
	ObservedAt              time.Time         `json:"observed_at"`
	WallSeconds             float64           `json:"wall_seconds"`
	Counts                  map[string]int64  `json:"counts"`
	DiskPeak                string            `json:"diskPeak,omitempty"`
	DiskAllocatedLowerBound *int64            `json:"diskAllocatedLowerBound,omitempty"`
	Job                     string            `json:"job"`
	PodUID                  string            `json:"podUID"`
	RepositoryID            int64             `json:"repositoryId,omitempty"`
	Generation              string            `json:"generation,omitempty"`
	Source                  *SourceResolution `json:"source,omitempty"`
	TargetCommit            string            `json:"targetCommit,omitempty"`
	DefaultBranch           string            `json:"defaultBranch,omitempty"`
	engine                  bool
}

type listPhaseReceipt struct {
	phaseReceipt
	Run          string `json:"run"`
	Attempt      int    `json:"attempt"`
	ListRevision int64  `json:"listRevision"`
}

type phaseRecorder struct {
	mu          sync.Mutex
	write       func(context.Context, phaseReceipt) error
	allocations *diskAllocationSampler
	now         func() time.Time
	sequence    int64
	bytes       int64
	completed   int64
	failed      int64
	err         error
}

func (r *phaseRecorder) emit(ctx context.Context, receipt phaseReceipt, bytes int64, failed bool) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.sequence++
	r.bytes += bytes
	if receipt.Event == "complete" {
		r.completed++
		if failed {
			r.failed++
		}
	}
	if r.allocations != nil {
		phase := diskPhase{name: receipt.Phase, engine: receipt.engine}
		if receipt.Event == "start" {
			receipt.ObservedAt = r.now().UTC()
			r.allocations.begin(phase)
		} else if receipt.Event == "complete" {
			receipt.DiskPeak = "UNKNOWN"
			receipt.DiskAllocatedLowerBound = r.allocations.complete(phase)
			receipt.ObservedAt = r.now().UTC()
		}
	}
	receipt.Sequence = r.sequence
	counts := make(map[string]int64, len(receipt.Counts)+3)
	maps.Copy(counts, receipt.Counts)
	counts["bytes"] = r.bytes
	counts["completedPhases"] = r.completed
	counts["failedPhases"] = r.failed
	receipt.Counts = counts
	if err := r.write(ctx, receipt); err != nil {
		name := receipt.Phase
		if receipt.engine {
			name = "engine phase"
		}
		r.err = &typedReason{reason: fmt.Sprintf("write phase %d (%s %s): no receipt bucket accepted the phase receipt", receipt.Sequence, receipt.Event, name), err: err}
	}
	return r.err
}

func (j *buildJob) observePhase(ctx context.Context, name string, run func() (int64, error)) (codegraphbases.RunPhase, error) {
	if err := j.receipts.emit(ctx, phaseReceipt{Event: "start", Phase: name, ObservedAt: j.now().UTC()}, 0, false); err != nil {
		return codegraphbases.RunPhase{}, err
	}
	start := j.now()
	bytes, err := run()
	end := j.now()
	phase := codegraphbases.RunPhase{Step: name, Start: start.UTC(), End: end.UTC()}
	if ctx.Err() != nil {
		if err != nil {
			return codegraphbases.RunPhase{}, errors.Join(err, ctx.Err())
		}
		return phase, nil
	}
	receiptErr := j.receipts.emit(ctx, phaseReceipt{
		Event: "complete", Phase: name, ObservedAt: end.UTC(), WallSeconds: end.Sub(start).Seconds(),
	}, bytes, err != nil)
	return phase, errors.Join(err, receiptErr)
}

func (j *buildJob) phase(ctx context.Context, name string, run func() error) error {
	phase, err := j.observePhase(ctx, name, func() (int64, error) {
		before := j.result.Bytes
		err := run()
		return j.result.Bytes - before, err
	})
	if phase.Step != "" {
		j.result.Phases = append(j.result.Phases, phase)
	}
	return err
}

func (j *buildJob) phaseRecorder(store *codegraphbases.Store, allocations *diskAllocationSampler) *phaseRecorder {
	return &phaseRecorder{allocations: allocations, now: j.now, write: func(ctx context.Context, receipt phaseReceipt) error {
		receipt.Job, receipt.PodUID = j.result.Job, j.result.PodUID
		receipt.RepositoryID, receipt.Generation = j.result.RepositoryID, j.result.Generation
		if receipt.Event == "complete" && receipt.Phase == "resolve-source" {
			receipt.Source = j.sourceResolution
		}
		if receipt.Event == "complete" && receipt.Phase == "fetch" && j.result.TargetCommit != "" {
			receipt.TargetCommit, receipt.DefaultBranch = j.result.TargetCommit, j.request.DefaultBranch
		}
		var key string
		var err error
		payload := any(receipt)
		if j.kind == jobspec.List {
			key, err = codegraphbases.ListPhaseReceiptObjectName(j.request.Run, receipt.Job, receipt.PodUID, int(receipt.Sequence))
			payload = listPhaseReceipt{phaseReceipt: receipt, Run: j.request.Run, Attempt: j.result.Attempt, ListRevision: j.request.Sources.Revision}
		} else {
			key, err = codegraphbases.PhaseReceiptObjectName(j.request.Repo, receipt.RepositoryID, j.request.Engine.Hash, receipt.Job, receipt.PodUID, int(receipt.Sequence))
		}
		if err != nil {
			return err
		}
		return j.writePodReceipt(ctx, func(ctx context.Context, bucket string) error {
			return store.WriteReceipt(ctx, bucket, key, payload)
		})
	}}
}

func (j *buildJob) recordEnginePhase(ctx context.Context, phase enginePhase) error {
	return j.receipts.emit(ctx, phaseReceipt{
		Event: phase.Event, Phase: phase.Name, ObservedAt: j.now().UTC(),
		WallSeconds: phase.WallSeconds, Counts: phase.Counts, engine: true,
	}, 0, false)
}

func (j *buildJob) writePodReceipt(ctx context.Context, write func(context.Context, string) error) error {
	var errs []error
	for _, bucket := range j.receiptBuckets {
		if bucket == "" {
			continue
		}
		attemptCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		err := write(attemptCtx, bucket)
		cancel()
		if err == nil {
			return nil
		}
		errs = append(errs, fmt.Errorf("write pod receipt in %s: %w", bucket, err))
		if isGenerationPreconditionFailure(err) {
			break
		}
	}
	if len(errs) == 0 {
		return errors.New("no verified bucket for pod receipt")
	}
	return errors.Join(errs...)
}
