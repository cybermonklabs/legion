package builder

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

const fixturePodUID = "5a16a63c-aea1-4da0-92ae-1beaaeda77e1"

func testBuildJob(kind jobspec.Kind) *buildJob {
	return &buildJob{
		kind: kind,
		request: Request{
			Repo: publicationRepo, RepositoryID: publicationRepositoryID,
			Buckets: codegraphbases.BucketPair{"example-east": "example-store-east", "example-west": "example-store-west"},
		},
		result: &codegraphbases.RunResult{
			RepositoryID: publicationRepositoryID, PodUID: fixturePodUID, Generation: fixtureGeneration,
			Attempt: 1, Buckets: make(map[string]codegraphbases.BucketResult),
		},
		now: func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) },
	}
}

func TestPublicationDoesNotWaitForOtherRegionsSourceList(t *testing.T) {
	t.Parallel()
	j := testBuildJob(jobspec.Full)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	published := make(chan struct{})
	var westListed atomic.Bool
	stuck := errors.New("storage refused east region")
	ops := jobOperations{
		writeSources: func(ctx context.Context, bucket string) error {
			if bucket == "example-store-west" {
				westListed.Store(true)
				return nil
			}
			select {
			case <-published:
				return stuck
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		build: func(context.Context, *buildJob) (preparedBuild, error) {
			if !westListed.Load() {
				return preparedBuild{}, errors.New("build began before a regional source list finished")
			}
			return preparedBuild{}, nil
		},
		publish: func(ctx context.Context, bucket string, _ preparedBuild) (codegraphbases.BucketResult, int64, error) {
			if bucket != "example-store-west" || ctx.Err() != nil {
				return codegraphbases.BucketResult{}, 0, errors.New("healthy region was unable to publish independently")
			}
			close(published)
			return codegraphbases.BucketResult{Result: "ok", Entry: "the-west-generation"}, 27, nil
		},
	}
	if err := j.run(ctx, ops); !errors.Is(err, stuck) {
		t.Fatalf("expected independent east failure, got %v", err)
	}
	if j.result.Buckets["example-east"].Result != "upload" || j.result.Buckets["example-west"].Entry != "the-west-generation" || j.result.Bytes != 27 {
		t.Fatalf("regional result = %+v", j.result)
	}
}

func TestBuildSkipsEngineWhenBothRegionalSourceListsFail(t *testing.T) {
	t.Parallel()
	j := testBuildJob(jobspec.Update)
	denied := errors.New("source list write denied")
	built := false
	ops := jobOperations{
		writeSources: func(context.Context, string) error { return denied },
		build: func(context.Context, *buildJob) (preparedBuild, error) {
			built = true
			return preparedBuild{}, nil
		},
	}
	if err := j.run(t.Context(), ops); !errors.Is(err, denied) || built {
		t.Fatalf("build ran=%v with both source lists denied (error=%v)", built, err)
	}
	for region, result := range j.result.Buckets {
		if result.Result != "upload" {
			t.Fatalf("region %s result = %q", region, result.Result)
		}
	}
	if len(j.result.Buckets) != 2 {
		t.Fatalf("reported %d regional results", len(j.result.Buckets))
	}
}

func TestHoldDeadlineDoesNotPublishAnyObjects(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		deadline string
		writes   int32
		result   string
	}{
		{"2027-01-01T00:00:01Z", 0, "held"},
		{"2026-12-31T23:59:59Z", 4, "ok"},
	} {
		t.Run(tt.deadline, func(t *testing.T) {
			t.Parallel()
			j := testBuildJob(jobspec.Update)
			fault, err := parseFault("hold-publish-until:" + tt.deadline)
			if err != nil {
				t.Fatal(err)
			}
			j.fault = fault
			var writes atomic.Int32
			built := false
			ops := jobOperations{
				writeSources: func(context.Context, string) error { writes.Add(1); return nil },
				build: func(context.Context, *buildJob) (preparedBuild, error) {
					built = true
					return preparedBuild{}, nil
				},
				publish: func(context.Context, string, preparedBuild) (codegraphbases.BucketResult, int64, error) {
					writes.Add(1)
					return codegraphbases.BucketResult{Result: "ok"}, 0, nil
				},
			}
			if err := j.run(t.Context(), ops); err != nil {
				t.Fatal(err)
			}
			if !built || writes.Load() != tt.writes || len(j.result.Buckets) != 2 {
				t.Fatalf("built=%v writes=%d result=%+v", built, writes.Load(), j.result)
			}
			for _, result := range j.result.Buckets {
				if result.Result != tt.result {
					t.Fatalf("bucket outcome = %q, want %q", result.Result, tt.result)
				}
			}
		})
	}
}

func TestEngineMismatchKeepsItsSchedulerOutcome(t *testing.T) {
	t.Parallel()
	j := testBuildJob(jobspec.Full)
	mismatch := errors.New("the extracted engine has a different hash")
	ops := jobOperations{
		writeSources: func(context.Context, string) error { return nil },
		build: func(context.Context, *buildJob) (preparedBuild, error) {
			return preparedBuild{}, &stageFailure{outcome: "engine-mismatch", err: mismatch}
		},
	}
	if err := j.run(t.Context(), ops); !errors.Is(err, mismatch) || j.result.Outcome != "engine-mismatch" || j.result.Reason != mismatch.Error() {
		t.Fatalf("scheduler would read %+v after %v", j.result, err)
	}
}

func TestProductionJobDoesNotParseFaultEnvironment(t *testing.T) {
	t.Parallel()
	j := testBuildJob(jobspec.Update)
	fake, store := newPublicationStore(t)
	for _, bucket := range j.request.Buckets {
		fake.put(bucket, "v1/bucket-role.json", []byte(`{"role":"production"}`), j.now())
	}
	fault, err := resolveFault(t.Context(), store, j.kind, j.request, "hold-publish-until:not-a-deadline")
	if err != nil || fault.kind != "" {
		t.Fatalf("production Job honored its fault environment: %+v, %v", fault, err)
	}
}

type testParentStore struct {
	indexes  map[string]codegraphbases.Index
	download func(context.Context, string, string) (int64, error)
}

func (s testParentStore) ReadParentCandidates(_ context.Context, bucket, _ string, _ int64, _ string) (codegraphbases.Index, error) {
	return s.indexes[bucket], nil
}

func (s testParentStore) Download(ctx context.Context, bucket, _ string, _ int64, _ string, _ codegraphbases.Entry, stage string) (int64, error) {
	return s.download(ctx, bucket, stage)
}

func TestStalledPredecessorLeavesTimeToDownloadFromOtherRegion(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	jobDeadline, _ := ctx.Deadline()
	req := Request{
		Repo:         publicationRepo,
		RepositoryID: publicationRepositoryID,
		Engine:       publicationEngine(),
		Buckets:      codegraphbases.BucketPair{"us-west1": "fixture-west", "us-central1": "fixture-central"},
		Predecessor:  "d23154e9-0609-42dc-9c55-63c0ef56bd33",
	}
	otherGeneration := "419ee310-4cba-457c-98a1-3f0c7a1ce86d"
	var attempts []string
	store := testParentStore{
		indexes: map[string]codegraphbases.Index{
			"fixture-west":    {Entries: []codegraphbases.Entry{{RepositoryID: publicationRepositoryID, Generation: req.Predecessor, RunSequence: 2}}},
			"fixture-central": {Entries: []codegraphbases.Entry{{RepositoryID: publicationRepositoryID, Generation: otherGeneration, RunSequence: 1}}},
		},
		download: func(transferCtx context.Context, bucket, stage string) (int64, error) {
			attempts = append(attempts, bucket)
			if bucket == "fixture-west" {
				deadline, ok := transferCtx.Deadline()
				if !ok || !deadline.Before(jobDeadline) {
					cancel()
				}
				return 0, context.DeadlineExceeded
			}
			if transferCtx.Err() != nil {
				return 0, transferCtx.Err()
			}
			return 15, os.WriteFile(filepath.Join(stage, "codegraph.db"), []byte("verified parent"), 0600)
		},
	}
	scratch := t.TempDir()
	engineStore := filepath.Join(scratch, "store")
	parent, _, bytes, err := installParent(ctx, store, req, scratch, engineStore)
	if err != nil {
		t.Fatalf("stalled predecessor prevented fallback after %v: %v", attempts, err)
	}
	if parent.Generation != otherGeneration || parent.Bucket != "us-central1" || bytes != 15 {
		t.Fatalf("installed parent = %+v, %d bytes", parent, bytes)
	}
	if len(attempts) != 2 || attempts[0] != "fixture-west" || attempts[1] != "fixture-central" {
		t.Fatalf("download attempts = %v", attempts)
	}
	got, err := os.ReadFile(filepath.Join(engineStore, req.Repo, "bases", otherGeneration, "codegraph.db"))
	if err != nil || string(got) != "verified parent" {
		t.Fatalf("installed parent contents = %q, %v", got, err)
	}
}

func TestPublishCancellationPreservesHealthyRegionalResult(t *testing.T) {
	t.Parallel()
	j := testBuildJob(jobspec.Full)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	published := make(chan struct{})
	ops := jobOperations{
		writeSources: func(context.Context, string) error { return nil },
		build:        func(context.Context, *buildJob) (preparedBuild, error) { return preparedBuild{}, nil },
		publish: func(ctx context.Context, bucket string, _ preparedBuild) (codegraphbases.BucketResult, int64, error) {
			if bucket == "example-store-west" {
				close(published)
				return codegraphbases.BucketResult{Result: "ok", Entry: "west-generation"}, 27, nil
			}
			<-published
			cancel()
			return codegraphbases.BucketResult{}, 0, ctx.Err()
		},
	}
	if err := j.run(ctx, ops); !errors.Is(err, context.Canceled) {
		t.Fatalf("publication error = %v", err)
	}
	if j.result.Outcome != "preempted" || j.result.Buckets["example-west"].Entry != "west-generation" {
		t.Fatalf("canceled publication result = %+v", j.result)
	}
}

func TestRegionalPublicationTimeoutLeavesTimeToReport(t *testing.T) {
	t.Parallel()
	j := testBuildJob(jobspec.Full)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	jobDeadline, _ := ctx.Deadline()
	ops := jobOperations{
		writeSources: func(context.Context, string) error { return nil },
		build:        func(context.Context, *buildJob) (preparedBuild, error) { return preparedBuild{}, nil },
		publish: func(regionCtx context.Context, bucket string, _ preparedBuild) (codegraphbases.BucketResult, int64, error) {
			if bucket == "example-store-west" {
				return codegraphbases.BucketResult{Result: "ok", Entry: "west-generation"}, 27, nil
			}
			if deadline, ok := regionCtx.Deadline(); !ok || !deadline.Before(jobDeadline) {
				cancel()
			}
			return codegraphbases.BucketResult{}, 0, context.DeadlineExceeded
		},
	}
	if err := j.run(ctx, ops); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("regional publication error = %v", err)
	}
	if ctx.Err() != nil || j.result.Outcome != "" || j.result.Buckets["example-west"].Entry != "west-generation" ||
		j.result.Buckets["example-east"].Result != "upload" {
		t.Fatalf("regional timeout exhausted the Job or hid the completed write: %+v", j.result)
	}
}
