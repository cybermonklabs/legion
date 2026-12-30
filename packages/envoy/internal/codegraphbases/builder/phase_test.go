package builder

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

func TestBuildJobPublishesPhaseReceiptsDuringRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const fetchedBytes = 27
		const fetchDuration = 3 * time.Second
		j := testBuildJob(jobspec.FetchProbe)
		j.now = time.Now
		startedAt := j.now()
		var log phaseReceiptLog
		j.receipts = &phaseRecorder{write: log.write}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		fetchEntered := make(chan []phaseReceipt, 1)
		releaseFetch := make(chan struct{})
		ops := jobOperations{
			writeSources: func(context.Context, string) error { return nil },
			fetchProbe: func(ctx context.Context) (int64, error) {
				fetchEntered <- log.forPhase("fetch")
				select {
				case <-releaseFetch:
					time.Sleep(fetchDuration)
					return fetchedBytes, nil
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			},
			maintain: func(context.Context, string) error {
				receipts := log.forPhase("fetch")
				if len(receipts) != 2 || receipts[1].Event != "complete" {
					t.Errorf("regional work started before the fetch completion was written: %+v", receipts)
				}
				return nil
			},
		}
		done := make(chan error, 1)
		go func() { done <- j.run(ctx, ops) }()

		synctest.Wait()
		select {
		case receipts := <-fetchEntered:
			if len(receipts) != 1 || receipts[0].Event != "start" || receipts[0].WallSeconds != 0 || !receipts[0].ObservedAt.Equal(startedAt) {
				t.Fatalf("receipts when fetch entered = %+v, want only a start at %v with zero wall seconds", receipts, startedAt)
			}
		default:
			t.Fatal("run did not reach the blocked fetch")
		}
		close(releaseFetch)
		if err := <-done; err != nil {
			t.Fatal(err)
		}

		wantEvent := map[string]string{
			"fetch":                    "start",
			"list-example-east":        "start",
			"list-example-west":        "start",
			"fetch-probe-example-east": "start",
			"fetch-probe-example-west": "start",
		}
		var completed, bytes int64
		for i, receipt := range log.snapshot() {
			if receipt.Sequence != int64(i+1) {
				t.Fatalf("receipt %d has sequence %d: %+v", i+1, receipt.Sequence, receipt)
			}
			event, ok := wantEvent[receipt.Phase]
			if !ok || receipt.Event != event {
				t.Fatalf("unexpected phase receipt: %+v", receipt)
			}
			if event == "start" {
				if receipt.WallSeconds != 0 {
					t.Errorf("start receipt has wall seconds: %+v", receipt)
				}
				wantEvent[receipt.Phase] = "complete"
			} else {
				delete(wantEvent, receipt.Phase)
				completed++
				if receipt.Phase == "fetch" {
					bytes = fetchedBytes
					if receipt.WallSeconds != fetchDuration.Seconds() || !receipt.ObservedAt.Equal(startedAt.Add(fetchDuration)) {
						t.Errorf("fetch completion = %+v, want %v seconds and timestamp %v", receipt, fetchDuration.Seconds(), startedAt.Add(fetchDuration))
					}
				}
			}
			wantCounts := map[string]int64{"bytes": bytes, "completedPhases": completed, "failedPhases": 0}
			if !maps.Equal(receipt.Counts, wantCounts) {
				t.Errorf("receipt %d counts = %v, want %v", receipt.Sequence, receipt.Counts, wantCounts)
			}
		}
		if len(wantEvent) != 0 {
			t.Errorf("missing phase events: %v", wantEvent)
		}
	})
}

func TestBuildJobReturnsPhaseReceiptUploadErrors(t *testing.T) {
	t.Parallel()
	for _, refusedEvent := range []string{"start", "complete"} {
		t.Run(refusedEvent, func(t *testing.T) {
			t.Parallel()
			j := testBuildJob(jobspec.FetchProbe)
			refused := errors.New("phase receipt upload refused")
			j.receipts = &phaseRecorder{write: func(_ context.Context, receipt phaseReceipt) error {
				if receipt.Phase == "fetch" && receipt.Event == refusedEvent {
					return refused
				}
				return nil
			}}
			fetched := false
			ops := jobOperations{
				writeSources: func(context.Context, string) error { return nil },
				fetchProbe: func(context.Context) (int64, error) {
					fetched = true
					return 27, nil
				},
				maintain: func(context.Context, string) error { return nil },
			}
			if err := j.run(t.Context(), ops); !errors.Is(err, refused) {
				t.Fatalf("run error = %v, want %v", err, refused)
			}
			if wantFetch := refusedEvent == "complete"; fetched != wantFetch {
				t.Errorf("fetch ran = %t after %s receipt refusal, want %t", fetched, refusedEvent, wantFetch)
			}
		})
	}
}

func TestBuildJobCancellationKeepsStartReceipt(t *testing.T) {
	t.Parallel()
	j := testBuildJob(jobspec.FetchProbe)
	var log phaseReceiptLog
	j.receipts = &phaseRecorder{write: log.write}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ops := jobOperations{
		writeSources: func(context.Context, string) error { return nil },
		fetchProbe: func(ctx context.Context) (int64, error) {
			cancel()
			return 0, ctx.Err()
		},
		maintain: func(context.Context, string) error { return nil },
	}
	if err := j.run(ctx, ops); !errors.Is(err, context.Canceled) {
		t.Fatalf("run error = %v, want context.Canceled", err)
	}
	if receipts := log.forPhase("fetch"); len(receipts) != 1 || receipts[0].Event != "start" || receipts[0].WallSeconds != 0 {
		t.Fatalf("fetch receipts after cancellation = %+v, want only a start with zero wall seconds", receipts)
	}
}

func TestPodPhaseReceiptsUseExactIdentityAndCreateOnlyStorage(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	j := testBuildJob(jobspec.FetchProbe)
	j.request.Repo, j.request.RepositoryID, j.request.Engine = publicationRepo, publicationRepositoryID, publicationEngine()
	j.result.Job = "example-fetch-probe"
	j.receiptBuckets = [2]string{publicationWest, publicationCentral}
	j.receipts = j.phaseRecorder(store, nil)
	prefix := publicationRunPrefix + j.request.Engine.Hash + "/example-fetch-probe/" + fixturePodUID
	fake.refuseWrite(publicationWest, prefix+".phase-1.json")
	resolved := SourceResolution{
		RepositoryID: publicationRepositoryID, ResolvedRepositoryID: publicationRepositoryID,
		ResolvedName: "github.com/example/renamed", Commit: "0000000000000000000000000000000000000001",
	}
	if err := j.phase(t.Context(), "resolve-source", func() error {
		obj, ok := fake.object(publicationCentral, prefix+".phase-1.json")
		var start phaseReceipt
		if !ok || json.Unmarshal(obj.body, &start) != nil || start.Sequence != 1 ||
			start.PodUID != fixturePodUID || start.Event != "start" || start.Source != nil {
			t.Errorf("start missing in the fallback bucket before resolution: %s", obj.body)
		}
		j.sourceResolution = &resolved
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	obj, ok := fake.object(publicationWest, prefix+".phase-2.json")
	var finished phaseReceipt
	if !ok || json.Unmarshal(obj.body, &finished) != nil || finished.Sequence != 2 ||
		finished.Event != "complete" || finished.RepositoryID != publicationRepositoryID ||
		finished.Generation != fixtureGeneration || finished.Source == nil || *finished.Source != resolved ||
		finished.DiskPeak != "" || finished.DiskAllocatedLowerBound != nil {
		t.Fatalf("completed source audit evidence absent or wrong: %s", obj.body)
	}
	if _, ok := fake.object(publicationWest, prefix+".json"); ok {
		t.Fatal("writing a phase unexpectedly changed the terminal result key")
	}
	previous := fake.put(publicationWest, prefix+".phase-3.json", []byte("existing receipt"), fake.now())
	if err := j.phase(t.Context(), "fetch", func() error {
		t.Error("fetch ran after its start receipt hit a create conflict")
		return nil
	}); !isGenerationPreconditionFailure(err) {
		t.Fatalf("phase write conflict = %v, want HTTP 412", err)
	}
	if obj, ok := fake.object(publicationWest, prefix+".phase-3.json"); !ok || obj.generation != previous.generation {
		t.Fatalf("duplicate phase changed the immutable object: %+v", obj)
	}
	if _, ok := fake.object(publicationCentral, prefix+".phase-3.json"); ok {
		t.Fatal("a create conflict caused a second phase object in the fallback region")
	}
}

type phaseReceiptLog struct {
	mu       sync.Mutex
	receipts []phaseReceipt
}

func (l *phaseReceiptLog) write(_ context.Context, receipt phaseReceipt) error {
	receipt.Counts = maps.Clone(receipt.Counts)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.receipts = append(l.receipts, receipt)
	return nil
}

func (l *phaseReceiptLog) snapshot() []phaseReceipt {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.receipts)
}

func (l *phaseReceiptLog) forPhase(phase string) []phaseReceipt {
	l.mu.Lock()
	defer l.mu.Unlock()
	var receipts []phaseReceipt
	for _, receipt := range l.receipts {
		if receipt.Phase == phase {
			receipts = append(receipts, receipt)
		}
	}
	return receipts
}
