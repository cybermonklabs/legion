package builder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/compute/metadata"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/codegraphbases/testguard"
)

// Execute runs one Job in its main container and saves the outcome for that Pod. main prints its
// error to the pod's stderr, so the error reads like a run reason (ruling 145) and unwraps to the
// original.
func Execute(ctx context.Context, kind jobspec.Kind, req Request, stderr io.Writer) error {
	return withheld(execute(ctx, kind, req, stderr))
}

func execute(ctx context.Context, kind jobspec.Kind, req Request, stderr io.Writer) error {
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
	originalBuckets := req.Buckets
	var roleErr error
	if !req.Test && kind != jobspec.FetchProbe {
		req.Buckets, roleErr = verifyProductionBuckets(ctx, store, originalBuckets)
		if len(req.Buckets) == 0 || (kind == jobspec.InitializeIndex && roleErr != nil) {
			return roleErr
		}
	}

	var generation string
	if kind != jobspec.List {
		generation = uuid.NewString()
	}
	metadataClient := metadata.NewClient(nil)
	result, err := runIdentity(ctx, metadataClient, os.Getenv)
	if err != nil {
		return err
	}
	result.Attempt = req.Attempt
	result.RepositoryID = req.RepositoryID
	result.Generation = generation
	result.Buckets = make(map[string]codegraphbases.BucketResult)
	result.Phases = []codegraphbases.RunPhase{}
	receiptBuckets, err := resultBuckets(ctx, metadataClient, originalBuckets)
	if err != nil {
		return err
	}
	for region, bucket := range originalBuckets {
		if req.Buckets[region] == "" {
			result.Buckets[region] = codegraphbases.BucketResult{Result: "upload"}
			for i := range receiptBuckets {
				if receiptBuckets[i] == bucket {
					receiptBuckets[i] = ""
				}
			}
		}
	}

	scratch, err := os.MkdirTemp("", "codegraph-builder-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	task := buildJob{kind: kind, request: req, fault: fault, result: &result, now: time.Now, receiptBuckets: receiptBuckets}
	store.Now = task.now
	report := task.measurementReport()
	var allocations *diskAllocationSampler
	if report != nil {
		allocations = newDiskAllocationSampler(scratch)
		stop := allocations.run(ctx)
		defer stop()
	}
	task.receipts = task.phaseRecorder(store, allocations)
	backend := jobStorage{store: store, request: req, stderr: stderr, scratch: scratch, measurements: report, job: &task}
	var runErr error
	if req.RequiredDiskBytes > 0 {
		runErr = task.phase(ctx, "disk", func() error {
			return checkRequiredDiskSpace(scratch, req.RequiredDiskBytes)
		})
	}
	if runErr == nil {
		runErr = task.run(ctx, backend.operations(kind, generation, result.Job, result.PodUID))
	}
	runErr = errors.Join(roleErr, runErr)
	reasons := slices.Clone(task.indexReasons)
	if runErr != nil {
		reasons = append(reasons, runReason(runErr))
	}
	result.Reason = strings.Join(reasons, "\n")
	return errors.Join(runErr, task.saveReceipts(ctx, generation, store, report, stderr))
}

func (j *buildJob) saveReceipts(ctx context.Context, generation string, store *codegraphbases.Store, report *measurementReport, stderr io.Writer) error {
	reportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	var resultErr error
	var receipts sync.WaitGroup
	receipts.Go(func() {
		if j.kind == jobspec.List {
			resultErr = j.writePodReceipt(reportCtx, func(ctx context.Context, bucket string) error {
				return store.WriteListRunResult(ctx, bucket, j.request.Run, j.request.Sources.Revision, *j.result)
			})
			return
		}
		resultErr = j.saveResult(reportCtx, store.WriteRunResult)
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

func verifyProductionBuckets(ctx context.Context, store *codegraphbases.Store, buckets codegraphbases.BucketPair) (codegraphbases.BucketPair, error) {
	regions := buckets.Regions()
	outcomes := parallelRegions(regions, func(region string) regionOutcome {
		readCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		return regionOutcome{err: testguard.VerifyRoles(readCtx, store.Client, map[string]string{region: buckets[region]}, "production")}
	})
	verified := make(codegraphbases.BucketPair, len(buckets))
	var errs []error
	for i, region := range regions {
		if outcomes[i].err != nil {
			errs = append(errs, &typedReason{reason: "verify " + region + " production bucket: its role could not be verified", err: outcomes[i].err})
		} else {
			verified[region] = buckets[region]
		}
	}
	return verified, errors.Join(errs...)
}

// TestBucketRoleRefusal identifies a failed read or a role other than test. Its text becomes the
// pod's termination message, so the failed read appears as in a run reason (ruling 145).
type TestBucketRoleRefusal struct{ err error }

func (r *TestBucketRoleRefusal) Error() string {
	return "test bucket role check (decision 33, v1/bucket-role.json): " + runReason(r.err)
}

func (r *TestBucketRoleRefusal) Unwrap() error { return r.err }

type buildJob struct {
	kind             jobspec.Kind
	request          Request
	fault            jobFault
	result           *codegraphbases.RunResult
	now              func() time.Time
	receipts         *phaseRecorder
	receiptBuckets   [2]string
	sourceResolution *SourceResolution
	indexReasons     []string
}

type jobOperations struct {
	writeSources func(context.Context, string) error
	fetchProbe   func(context.Context) (int64, error)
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
	if j.kind == jobspec.InitializeIndex {
		return j.publishRegions(ctx, regions, nil, ops, preparedBuild{})
	}
	build := j.kind == jobspec.Full || j.kind == jobspec.Update
	hold := build && j.fault.holds(j.now())
	var lists map[string]<-chan regionOutcome
	var listReady <-chan bool
	if !hold {
		lists, listReady = j.startLists(ctx, regions, ops.writeSources)
		if build || j.kind == jobspec.FetchProbe {
			ready := false
			for range regions {
				if <-listReady {
					ready = true
					break
				}
			}
			if !ready {
				return j.publishRegions(ctx, regions, lists, ops, preparedBuild{})
			}
		}
	}

	var prepared preparedBuild
	var err error
	switch j.kind {
	case jobspec.Full, jobspec.Update:
		prepared, err = ops.build(ctx, j)
		if prepared.generation != nil {
			defer prepared.generation.Close()
		}
	case jobspec.FetchProbe:
		err = j.phase(ctx, "fetch", func() error {
			bytes, err := ops.fetchProbe(ctx)
			j.result.Bytes += bytes
			return err
		})
	}
	if err != nil {
		for _, region := range regions {
			if list, ok := lists[region]; ok {
				outcome := <-list
				if outcome.phase.Step != "" {
					j.result.Phases = append(j.result.Phases, outcome.phase)
				}
				if outcome.err != nil {
					j.result.Buckets[region] = codegraphbases.BucketResult{Result: "upload"}
				}
			}
		}
		j.result.Reason = runReason(err)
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
			phase, err := j.observePhase(ctx, "list-"+region, func() (int64, error) {
				listCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				return 0, write(listCtx, j.request.Buckets[region])
			})
			done <- regionOutcome{phase: phase, err: err}
			ready <- err == nil
		}()
	}
	return lists, ready
}

func (j *buildJob) publishRegions(ctx context.Context, regions []string, lists map[string]<-chan regionOutcome, ops jobOperations, prepared preparedBuild) error {
	outcomes := parallelRegions(regions, func(region string) regionOutcome {
		var list regionOutcome
		if lists != nil {
			list = <-lists[region]
			if list.err != nil {
				return regionOutcome{list: list.phase, err: fmt.Errorf("publish sources: %w", list.err)}
			}
		}
		if j.kind == jobspec.List {
			return regionOutcome{list: list.phase, result: codegraphbases.BucketResult{Result: "ok"}}
		}
		if prepared.skipped {
			return regionOutcome{list: list.phase, result: codegraphbases.BucketResult{Result: "skipped"}}
		}
		var result codegraphbases.BucketResult
		var bytes int64
		phase, err := j.observePhase(ctx, string(j.kind)+"-"+region, func() (int64, error) {
			var err error
			result, bytes, err = j.publishRegion(ctx, region, ops, prepared)
			return bytes, err
		})
		return regionOutcome{list: list.phase, phase: phase, result: result, bytes: bytes, err: err}
	})
	var errs []error
	for i, outcome := range outcomes {
		region := regions[i]
		if outcome.list.Step != "" {
			j.result.Phases = append(j.result.Phases, outcome.list)
		}
		if outcome.phase.Step != "" {
			j.result.Phases = append(j.result.Phases, outcome.phase)
		}
		j.result.Bytes += outcome.bytes
		if outcome.result.Result == "" {
			outcome.result = codegraphbases.BucketResult{Result: "upload"}
		}
		j.result.Buckets[region] = outcome.result
		if outcome.err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", region, outcome.err))
		}
	}
	err := errors.Join(errs...)
	if err != nil {
		j.result.Reason = runReason(err)
		if ctx.Err() != nil {
			j.result.Outcome = "preempted"
		}
	}
	return err
}

func (j *buildJob) publishRegion(ctx context.Context, region string, ops jobOperations, prepared preparedBuild) (codegraphbases.BucketResult, int64, error) {
	bucket := j.request.Buckets[region]
	failed := fmt.Sprintf("%s in gs://%s: ", j.kind, bucket)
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
		result, bytes, err := ops.publish(publishCtx, bucket, prepared)
		return result, bytes, withheldIntegrity(failed, err)
	}
	if err := ops.maintain(ctx, bucket); err != nil {
		return codegraphbases.BucketResult{}, 0, withheldIntegrity(failed, err)
	}
	return codegraphbases.BucketResult{Result: "ok"}, 0, nil
}

func (j *buildJob) saveResult(ctx context.Context, write func(context.Context, string, string, string, codegraphbases.RunResult) error) error {
	return j.writePodReceipt(ctx, func(ctx context.Context, bucket string) error {
		return write(ctx, bucket, j.request.Repo, j.request.Engine.Hash, *j.result)
	})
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
