package builder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"cloud.google.com/go/compute/metadata"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/codegraphbases/testguard"
)

const fetchProbeResult = "fetch-probe"

// Execute runs one Job in its main container and saves the outcome in both regions.
func Execute(ctx context.Context, kind jobspec.Kind, req Request, stderr io.Writer) error {
	if err := req.Validate(kind); err != nil {
		return err
	}
	if req.MeasureCompression && !req.Test {
		fmt.Fprintln(stderr, "builder measurements ignored for production buckets")
	}
	client, err := codegraphbases.NewClient(ctx)
	if err != nil {
		return fmt.Errorf("open Cloud Storage: %w", err)
	}
	defer client.Close()
	store := &codegraphbases.Store{Client: client}
	fault, err := resolveFault(ctx, store, kind, req, os.Getenv("CODEGRAPH_BASES_FAULT"))
	if err != nil {
		return err
	}

	generation := uuid.NewString()
	result, err := runIdentity(ctx, metadata.NewClient(nil), os.Getenv)
	if err != nil {
		return err
	}
	result.Attempt = req.Attempt
	result.Pods = []string{generation}
	result.Buckets = make(map[string]codegraphbases.BucketResult)
	result.Phases = []codegraphbases.RunPhase{}

	scratch, err := os.MkdirTemp("", "codegraph-builder-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	task := buildJob{kind: kind, request: req, fault: fault, result: &result, now: time.Now}
	report := task.measurementReport()
	backend := jobStorage{store: store, request: req, stderr: stderr, scratch: scratch, measurements: report}
	runErr := task.run(ctx, backend.operations(kind, generation, result.Job))
	return errors.Join(runErr, task.saveReceipts(ctx, generation, store, report, stderr))
}

func (j *buildJob) saveReceipts(ctx context.Context, generation string, store *codegraphbases.Store, report *measurementReport, stderr io.Writer) error {
	resultEngine := j.request.Engine.Hash
	if j.kind == jobspec.FetchProbe {
		resultEngine = fetchProbeResult
	}
	reportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	var resultErr error
	var receipts sync.WaitGroup
	receipts.Go(func() {
		resultErr = j.saveResult(reportCtx, resultEngine, store.WriteRunResult)
	})
	measurementErr := j.saveMeasurements(reportCtx, generation, store, report, stderr)
	receipts.Wait()
	return errors.Join(resultErr, measurementErr)
}

func resolveFault(ctx context.Context, store *codegraphbases.Store, kind jobspec.Kind, req Request, value string) (jobFault, error) {
	if !req.Test && kind != jobspec.FetchProbe {
		return jobFault{}, nil
	}
	if err := testguard.VerifyMarkers(ctx, store.Client, req.Buckets); err != nil {
		return jobFault{}, &TestBucketRoleRefusal{err: err}
	}
	fault, err := parseFault(value)
	if err != nil {
		return jobFault{}, err
	}
	if fault.region != "" && req.Buckets[fault.region] == "" {
		return jobFault{}, fmt.Errorf("builder fault names unknown region %q", fault.region)
	}
	return fault, nil
}

// TestBucketRoleRefusal identifies a failed read or a role other than test.
type TestBucketRoleRefusal struct{ err error }

func (r *TestBucketRoleRefusal) Error() string {
	return "test bucket role check (decision 33, v1/bucket-role.json): " + r.err.Error()
}

func (r *TestBucketRoleRefusal) Unwrap() error { return r.err }

type buildJob struct {
	kind    jobspec.Kind
	request Request
	fault   jobFault
	result  *codegraphbases.RunResult
	now     func() time.Time
}

type jobOperations struct {
	writeSources func(context.Context, string) error
	fetchProbe   func(context.Context) error
	build        func(context.Context, *buildJob) (preparedBuild, error)
	publish      func(context.Context, string, preparedBuild) (codegraphbases.BucketResult, int64, error)
	maintain     func(context.Context, string) error
}

type stageFailure struct {
	outcome string
	err     error
}

func (e *stageFailure) Error() string { return e.err.Error() }
func (e *stageFailure) Unwrap() error { return e.err }

func (j *buildJob) run(ctx context.Context, ops jobOperations) error {
	regions := j.request.Buckets.Regions()
	hold := (j.kind == jobspec.Full || j.kind == jobspec.Update) && j.fault.holds(j.now())
	var lists map[string]<-chan regionOutcome
	var listReady <-chan bool
	if !hold {
		lists, listReady = j.startLists(ctx, regions, ops.writeSources)
	}

	var prepared preparedBuild
	var err error
	switch j.kind {
	case jobspec.Full, jobspec.Update:
		if !hold {
			ready := false
			for range regions {
				if <-listReady {
					ready = true
					break
				}
			}
			if !ready {
				return j.publishRegions(ctx, regions, lists, ops, prepared)
			}
		}
		prepared, err = ops.build(ctx, j)
		if prepared.generation != nil {
			defer prepared.generation.Close()
		}
	case jobspec.FetchProbe:
		err = j.phase("fetch", func() error { return ops.fetchProbe(ctx) })
	}
	if err != nil {
		for _, region := range regions {
			if list, ok := lists[region]; ok {
				outcome := <-list
				j.result.Phases = append(j.result.Phases, outcome.phase)
				if outcome.err != nil {
					j.result.Buckets[region] = codegraphbases.BucketResult{Result: "upload"}
				}
			}
		}
		j.result.Reason = err.Error()
		var failure *stageFailure
		switch {
		case ctx.Err() != nil:
			j.result.Outcome = "preempted"
		case errors.As(err, &failure):
			j.result.Outcome = failure.outcome
		default:
			j.result.Outcome = "source"
		}
		return err
	}
	if hold && j.fault.holds(j.now()) {
		for _, region := range regions {
			j.result.Buckets[region] = codegraphbases.BucketResult{Result: "held"}
		}
		return nil
	}
	if lists == nil {
		lists, _ = j.startLists(ctx, regions, ops.writeSources)
	}
	return j.publishRegions(ctx, regions, lists, ops, prepared)
}

type regionOutcome struct {
	list   codegraphbases.RunPhase
	phase  codegraphbases.RunPhase
	result codegraphbases.BucketResult
	bytes  int64
	err    error
}

func parallelRegions(regions []string, work func(string) regionOutcome) []regionOutcome {
	outcomes := make([]regionOutcome, len(regions))
	var wg sync.WaitGroup
	for i, region := range regions {
		wg.Go(func() { outcomes[i] = work(region) })
	}
	wg.Wait()
	return outcomes
}

func (j *buildJob) startLists(ctx context.Context, regions []string, write func(context.Context, string) error) (map[string]<-chan regionOutcome, <-chan bool) {
	lists := make(map[string]<-chan regionOutcome, len(regions))
	ready := make(chan bool, len(regions))
	for _, region := range regions {
		done := make(chan regionOutcome, 1)
		lists[region] = done
		go func() {
			start := j.now().UTC()
			listCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			err := write(listCtx, j.request.Buckets[region])
			done <- regionOutcome{
				phase: codegraphbases.RunPhase{Step: "list-" + region, Start: start, End: j.now().UTC()},
				err:   err,
			}
			ready <- err == nil
		}()
	}
	return lists, ready
}

func (j *buildJob) publishRegions(ctx context.Context, regions []string, lists map[string]<-chan regionOutcome, ops jobOperations, prepared preparedBuild) error {
	outcomes := parallelRegions(regions, func(region string) regionOutcome {
		list := <-lists[region]
		if list.err != nil {
			return regionOutcome{list: list.phase, err: fmt.Errorf("publish sources: %w", list.err)}
		}
		start := j.now().UTC()
		result, bytes, err := j.publishRegion(ctx, region, ops, prepared)
		return regionOutcome{
			list:   list.phase,
			phase:  codegraphbases.RunPhase{Step: string(j.kind) + "-" + region, Start: start, End: j.now().UTC()},
			result: result, bytes: bytes, err: err,
		}
	})
	var errs []error
	for i, outcome := range outcomes {
		region := regions[i]
		j.result.Phases = append(j.result.Phases, outcome.list)
		if outcome.phase.Step != "" {
			j.result.Phases = append(j.result.Phases, outcome.phase)
		}
		j.result.Bytes += outcome.bytes
		if outcome.err != nil {
			j.result.Buckets[region] = codegraphbases.BucketResult{Result: "upload"}
			errs = append(errs, fmt.Errorf("%s: %w", region, outcome.err))
			continue
		}
		j.result.Buckets[region] = outcome.result
	}
	err := errors.Join(errs...)
	if err != nil {
		j.result.Reason = err.Error()
		if ctx.Err() != nil {
			j.result.Outcome = "preempted"
		}
	}
	return err
}

func (j *buildJob) publishRegion(ctx context.Context, region string, ops jobOperations, prepared preparedBuild) (codegraphbases.BucketResult, int64, error) {
	bucket := j.request.Buckets[region]
	if j.kind == jobspec.Full || j.kind == jobspec.Update {
		if j.fault.failsUpload(region) {
			return codegraphbases.BucketResult{}, 0, errors.New("injected upload failure")
		}
		if delay := j.fault.delayFor(region); delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return codegraphbases.BucketResult{}, 0, ctx.Err()
			case <-timer.C:
			}
		}
		publishCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		return ops.publish(publishCtx, bucket, prepared)
	}
	return codegraphbases.BucketResult{Result: "ok"}, 0, ops.maintain(ctx, bucket)
}

func (j *buildJob) phase(name string, run func() error) error {
	start := j.now().UTC()
	err := run()
	j.result.Phases = append(j.result.Phases, codegraphbases.RunPhase{Step: name, Start: start, End: j.now().UTC()})
	return err
}

func (j *buildJob) saveResult(ctx context.Context, engine string, write func(context.Context, string, string, string, codegraphbases.RunResult) error) error {
	return j.writeToBuckets(func(bucket string) error {
		return write(ctx, bucket, j.request.Repo, engine, *j.result)
	}, "write run result")
}

func (j *buildJob) writeToBuckets(write func(string) error, action string) error {
	regions := j.request.Buckets.Regions()
	outcomes := parallelRegions(regions, func(region string) regionOutcome {
		return regionOutcome{err: write(j.request.Buckets[region])}
	})
	var errs []error
	for i, outcome := range outcomes {
		if outcome.err != nil {
			errs = append(errs, fmt.Errorf("%s in %s: %w", action, regions[i], outcome.err))
		}
	}
	return errors.Join(errs...)
}
