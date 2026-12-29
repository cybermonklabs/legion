package builder

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

func testBuildJob(kind jobspec.Kind) *buildJob {
	return &buildJob{
		kind:    kind,
		request: Request{Buckets: codegraphbases.BucketPair{"example-east": "example-store-east", "example-west": "example-store-west"}},
		result:  &codegraphbases.RunResult{Buckets: make(map[string]codegraphbases.BucketResult)},
		now:     func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) },
	}
}

func TestPublicationDoesNotWaitForOtherRegionsSourceList(t *testing.T) {
	t.Parallel()
	j := testBuildJob(jobspec.Full)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	published := make(chan struct{})
	stuck := errors.New("storage refused east region")
	ops := jobOperations{
		writeSources: func(ctx context.Context, bucket string) error {
			if bucket == "example-store-west" {
				return nil
			}
			select {
			case <-published:
				return stuck
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		build: func(context.Context, *buildJob) (preparedBuild, error) { return preparedBuild{}, nil },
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
	fault, err := resolveFault(t.Context(), nil, j.kind, j.request, "hold-publish-until:not-a-deadline")
	if err != nil || fault.kind != "" {
		t.Fatalf("production Job honored its fault environment: %+v, %v", fault, err)
	}
}
