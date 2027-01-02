package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"google.golang.org/api/option"
)

func TestCodegraphInitializerRetainsWestWhenCentralReceiptReadRefuses(t *testing.T) {
	t.Parallel()
	checkCodegraphWestReceiptDuringCentralMediaRefusal(t, codegraphsched.KindInitializeIndex)
}

func TestCodegraphRetirementRetainsWestWhenCentralReceiptReadRefuses(t *testing.T) {
	t.Parallel()
	checkCodegraphWestReceiptDuringCentralMediaRefusal(t, codegraphsched.KindRetire)
}

func checkCodegraphWestReceiptDuringCentralMediaRefusal(t *testing.T, kind codegraphsched.JobKind) {
	t.Helper()
	f := newMaintenanceReceiptRecovery(t, kind)
	ctx := t.Context()
	backend := f.ports.codegraphBackend
	f.setPairIndexStatus(backend.config.test, http.StatusOK)
	central := f.buckets[receiptCenter].receipt.Load()
	if central == nil {
		t.Fatal("fixture has no Central receipt to list")
	}
	centralPrefix := strings.TrimSuffix(central.name, central.result.PodUID+".json")
	var denyMedia atomic.Bool
	var listings, deniedReads atomic.Int32
	denyMedia.Store(true)
	mux := http.NewServeMux()
	for _, bucket := range backend.config.test {
		path := "/storage/v1/b/" + bucket + "/o"
		serve := f.buckets[bucket].handler(t, path)
		if bucket == receiptCenter {
			mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Query().Get("prefix") == centralPrefix {
					listings.Add(1)
				}
				serve(w, r)
			})
			mux.HandleFunc(path+"/", func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if denyMedia.Load() && r.Method == http.MethodGet && r.URL.Path == path+"/"+central.name &&
					q.Get("alt") == "media" && q.Get("generation") == central.generation {
					deniedReads.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusForbidden)
					if err := json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
						"code": http.StatusForbidden, "message": "fixture refused Central receipt media",
					}}); err != nil {
						t.Error(err)
					}
					return
				}
				serve(w, r)
			})
			continue
		}
		mux.Handle(path, serve)
		mux.Handle(path+"/", serve)
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	client, err := storage.NewClient(ctx, option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	backend.store.Client = client

	result, err := backend.RunResult(ctx, f.request)
	if listings.Load() == 0 || deniedReads.Load() == 0 {
		t.Fatalf("fixture did not list and then refuse the exact Central receipt version: listings=%d denied GETs=%d", listings.Load(), deniedReads.Load())
	}
	if result == nil {
		t.Errorf("Central receipt media refusal discarded West's verified result: %v", err)
	} else if west, central := result.Buckets["us-west1"], result.Buckets["us-central1"]; west.Result != "ok" ||
		west.Receipt != f.proofs[0] || central.Result != "unresolved" || result.Outcome != "" ||
		!reflect.DeepEqual(result.Receipts, map[string]int64{f.proofs[0]: 17}) ||
		!reflect.DeepEqual(result.Pods, []string{receiptPodWest}) || f.buckets[receiptWest].indexReads.Load() == 0 {
		t.Errorf("Central receipt media refusal obscured regional evidence: result=%+v error=%v", result, err)
	}

	before := deniedReads.Load()
	tickErr := f.scheduler.Tick(ctx)
	if deniedReads.Load() <= before {
		t.Fatalf("scheduler did not reach the refused exact-version Central receipt: %v", tickErr)
	}
	open := f.readAttempt(t)
	if open.state != "open" || open.finished || !open.terminal || open.initialized || open.retired || open.attempts != 1 {
		t.Fatalf("refused Central receipt closed or replaced the maintenance attempt: %+v, tick error=%v", open, tickErr)
	}

	denyMedia.Store(false)
	if err := f.scheduler.Tick(ctx); err != nil {
		t.Fatalf("restoring the exact-version Central GET did not settle the maintenance attempt: %v", err)
	}
	f.requireSettlement(t, f.readAttempt(t))
}
