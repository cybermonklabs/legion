package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

func savedInitializerOnPair(t *testing.T, f *maintenanceReceiptRecovery, pair codegraphbases.BucketPair, runID string) codegraphsched.JobRequest {
	t.Helper()
	sealer := *f.ports.codegraphBackend
	sealer.config.test = pair
	request := f.request
	request.RunID = runID
	request.Name = "cgb-" + string(request.Kind) + "-" + strings.ReplaceAll(runID, "-", "") + "-" + strconv.Itoa(request.Attempt)
	request.JobUID = request.Name + "-uid"
	manifest, err := sealer.RenderJob(request)
	if err != nil {
		t.Fatal(err)
	}
	request.JobManifest = manifest
	chain := codegraphsched.Chain{ID: f.request.ChainID, Source: f.request.Source, Engine: f.request.Engine}
	if buckets, err := f.ports.codegraphBackend.initializerBucketsForChain(chain, request); err != nil || !maps.Equal(buckets, pair) {
		t.Fatalf("fixture did not seal initializer %s to %v: buckets=%v error=%v", request.Name, pair, buckets, err)
	}
	return request
}

func TestCodegraphGroupedInitializerReadback(t *testing.T) {
	t.Parallel()
	f := newMaintenanceReceiptRecovery(t, codegraphsched.KindInitializeIndex)
	b := f.ports.codegraphBackend
	otherWest, otherCentral := f.replacement["us-west1"], f.replacement["us-central1"]
	samePair := savedInitializerOnPair(t, f, b.config.test, "55555555-5555-4555-8555-555555555555")
	otherPair := savedInitializerOnPair(t, f, f.replacement, "66666666-6666-4666-8666-666666666666")
	otherPairAgain := savedInitializerOnPair(t, f, f.replacement, "77777777-7777-4777-8777-777777777777")
	chain := func(first *codegraphsched.JobRequest, additional ...codegraphsched.JobRequest) codegraphsched.Chain {
		return codegraphsched.Chain{
			ID: f.request.ChainID, Source: f.request.Source, Engine: f.request.Engine,
			InitializerReadback: first, AdditionalInitializerReadbacks: additional,
		}
	}
	read := func(ctx context.Context, requests ...codegraphsched.JobRequest) ([2]codegraphsched.BucketState, error) {
		first := requests[0]
		return b.ReadState(ctx, chain(&first, requests[1:]...))
	}
	reset := func(statuses map[string]int) {
		for name, bucket := range f.buckets {
			status, ok := statuses[name]
			if !ok {
				status = http.StatusOK
			}
			bucket.indexStatus.Store(int32(status))
			bucket.indexReads.Store(0)
		}
	}
	requireReads := func(t *testing.T, want map[string]int32) {
		t.Helper()
		for name, bucket := range f.buckets {
			if got := bucket.indexReads.Load(); got != want[name] {
				t.Errorf("index reads in %s = %d, want %d", name, got, want[name])
			}
		}
	}
	present := func(state codegraphsched.BucketState, bucket string) bool {
		return state.Readable && !state.IndexMissing && state.Index != nil && state.Index.Bucket == bucket
	}
	allPairsOnce := map[string]int32{receiptWest: 1, receiptCenter: 1, otherWest: 1, otherCentral: 1}

	t.Run("matching-pair-valid-seals", func(t *testing.T) {
		reset(nil)
		state, err := read(t.Context(), f.request, samePair)
		if err != nil || !present(state[0], receiptWest) || !present(state[1], receiptCenter) {
			t.Fatalf("two valid seals on one pair did not read both indexes: %+v, %v", state, err)
		}
		requireReads(t, map[string]int32{receiptWest: 1, receiptCenter: 1})
	})

	for _, mutation := range []string{"missing", "malformed", "unbound", "repository-mismatch", "seal-hash-mismatch"} {
		for position := range 2 {
			t.Run(fmt.Sprintf("matching-pair-%s-seal-%d", mutation, position+1), func(t *testing.T) {
				requests := []codegraphsched.JobRequest{f.request, samePair}
				bad := &requests[position]
				switch mutation {
				case "missing":
					bad.JobManifest = nil
				case "malformed":
					bad.JobManifest = json.RawMessage(`{"spec":`)
				case "unbound":
					bad.JobUID = ""
				case "repository-mismatch":
					bad.Source.RepositoryID++
				case "seal-hash-mismatch":
					job, err := b.sealedJob(*bad)
					if err != nil {
						t.Fatal(err)
					}
					job.Labels["tampered"] = "true"
					if bad.JobManifest, err = json.Marshal(job); err != nil {
						t.Fatal(err)
					}
				}
				reset(nil)
				state, err := read(t.Context(), requests...)
				if err == nil || !strings.Contains(err.Error(), bad.Name) || state[0].Readable || state[1].Readable {
					t.Fatalf("invalid seal %s on a matching pair reached index state: %+v, %v", bad.Name, state, err)
				}
				requireReads(t, nil)
			})
		}
	}

	t.Run("distinct-pairs-each-read-once", func(t *testing.T) {
		reset(nil)
		state, err := read(t.Context(), f.request, otherPair, otherPairAgain)
		if err != nil || !present(state[0], receiptWest) || !present(state[1], receiptCenter) {
			t.Fatalf("valid seals on two pairs did not read every index: %+v, %v", state, err)
		}
		for i, want := range [2][2]string{{receiptWest, otherWest}, {receiptCenter, otherCentral}} {
			got := state[i].ObservedIndexes
			if len(got) != len(want) || got[0].Bucket != want[0] || got[1].Bucket != want[1] {
				t.Fatalf("index observation addresses in %s = %+v, want %v", codegraphRegions[i], got, want)
			}
		}
		requireReads(t, allPairsOnce)
	})

	t.Run("distinct-pairs-later-central-missing", func(t *testing.T) {
		reset(map[string]int{otherCentral: http.StatusNotFound})
		state, err := read(t.Context(), f.request, otherPair)
		if err != nil || !present(state[0], receiptWest) || !state[1].Readable || !state[1].IndexMissing {
			t.Fatalf("missing Central index in the later pair was hidden by the first pair: %+v, %v", state, err)
		}
		requireReads(t, allPairsOnce)
	})

	t.Run("distinct-pairs-first-central-missing", func(t *testing.T) {
		reset(map[string]int{receiptCenter: http.StatusNotFound})
		state, err := read(t.Context(), f.request, otherPair)
		if err != nil || !present(state[0], receiptWest) || !state[1].Readable || !state[1].IndexMissing {
			t.Fatalf("missing Central index in the first pair was hidden by the later pair: %+v, %v", state, err)
		}
		requireReads(t, allPairsOnce)
	})

	t.Run("distinct-pairs-later-west-unreadable", func(t *testing.T) {
		reset(map[string]int{otherWest: http.StatusForbidden})
		state, err := read(t.Context(), f.request, otherPair)
		if err == nil || !strings.Contains(err.Error(), otherWest) || state[0].Readable || !present(state[1], receiptCenter) {
			t.Fatalf("unreadable West index in the later pair did not block the readback: %+v, %v", state, err)
		}
		requireReads(t, allPairsOnce)
	})

	t.Run("distinct-pairs-unbound-later-seal", func(t *testing.T) {
		unbound := otherPairAgain
		unbound.JobUID = ""
		reset(nil)
		state, err := read(t.Context(), f.request, otherPair, unbound)
		if err == nil || !strings.Contains(err.Error(), unbound.Name) || state[0].Readable || state[1].Readable {
			t.Fatalf("unbound seal on a pair already listed reached index state: %+v, %v", state, err)
		}
		requireReads(t, nil)
	})

	t.Run("no-first-seal", func(t *testing.T) {
		reset(nil)
		state, err := b.ReadState(t.Context(), chain(nil, f.request))
		if err == nil || state[0].Readable || state[1].Readable {
			t.Fatalf("grouped readback without its first seal reached index state: %+v, %v", state, err)
		}
		requireReads(t, nil)
	})
}
