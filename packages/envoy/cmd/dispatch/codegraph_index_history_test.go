package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
)

func TestCodegraphConflictingIndexStillCarriesHistory(t *testing.T) {
	for _, surface := range []string{"state", "receipt"} {
		t.Run(surface, func(t *testing.T) {
			f := newReceiptStorage(t)
			f.centralRetired = []codegraphbases.RetiredEntry{{Generation: receiptGenCenter, RunSequence: 6, LeftAt: time.Unix(100, 0).UTC()}}
			request := receiptRequest()
			request.Source.Test = true
			var history *codegraphsched.IndexObservation
			var problem string
			switch surface {
			case "state":
				chain := codegraphsched.Chain{Source: request.Source, Engine: request.Engine}
				state, err := f.backend.ReadState(t.Context(), chain)
				if err == nil || !state[0].Readable || state[1].Readable || state[1].Newest != nil {
					t.Fatalf("conflicting index supplied a Central predecessor or lost West: %+v, %v", state, err)
				}
				history, problem = state[1].Index, err.Error()
			case "receipt":
				result, err := f.backend.RunResult(t.Context(), request)
				if err != nil || result == nil || result.Buckets["us-west1"].Result != "ok" || result.Buckets["us-central1"].Result != "unresolved" {
					t.Fatalf("conflicting index supplied a Central publication or lost West: %+v, %v", result, err)
				}
				central := result.Buckets["us-central1"]
				history, problem = central.ObservedIndex, central.Reason
			}
			if !strings.Contains(problem, "conflicting index sequences") {
				t.Fatalf("did not detect the conflicting Central records: %q", problem)
			}
			if history == nil || history.Bucket != receiptCenter || len(history.Entries) != 1 || len(history.Retired) != 1 ||
				history.Entries[0].RunSequence != 7 || history.Entries[0].Run != receiptRun || history.Entries[0].Commit != receiptCommit ||
				history.Retired[0].RunSequence != 6 {
				t.Fatalf("conflicting Central index lost its issued-run evidence: %+v", history)
			}
		})
	}
}

func TestCodegraphRetirementReceiptCarriesIndexHistory(t *testing.T) {
	f := newReceiptStorage(t)
	f.centralIndexEmpty = true
	f.centralRetired = []codegraphbases.RetiredEntry{{Generation: receiptGenCenter, RunSequence: 42, LeftAt: time.Unix(100, 0).UTC()}}
	f.centralReceipt["buckets"] = map[string]any{"us-central1": map[string]string{"result": "ok"}}
	request := receiptRequest()
	request.Source.Test = true
	request.Kind = codegraphsched.KindRetire
	result, err := f.backend.RunResult(t.Context(), request)
	if err != nil || result == nil || result.Buckets["us-central1"].Result != "ok" {
		t.Fatalf("fixture did not verify an empty retirement index: %+v, %v", result, err)
	}
	history := result.Buckets["us-central1"].ObservedIndex
	if history == nil || history.Bucket != receiptCenter || len(history.Entries) != 0 ||
		len(history.Retired) != 1 || history.Retired[0] != f.centralRetired[0] {
		t.Fatalf("verified retirement receipt lost its retired index history: %+v", history)
	}
}
