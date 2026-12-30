package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/client-go/rest"
)

type managerObservedInitializerPorts struct {
	*initializerReceiptPorts
}

func (p *managerObservedInitializerPorts) RenderJob(request codegraphsched.JobRequest) (json.RawMessage, error) {
	if request.Kind == codegraphsched.KindInitializeIndex {
		return p.codegraphBackend.RenderJob(request)
	}
	return p.initializerReceiptPorts.RenderJob(request)
}

func (p *managerObservedInitializerPorts) AdoptJob(ctx context.Context, request codegraphsched.JobRequest, ownsLease func() error) (codegraphsched.Job, error) {
	if request.Kind == codegraphsched.KindInitializeIndex {
		return p.codegraphBackend.AdoptJob(ctx, request, ownsLease)
	}
	return p.initializerReceiptPorts.AdoptJob(ctx, request, ownsLease)
}

func TestCodegraphRetirementRecoversMatchingManagerJobAfterMismatch(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mismatch bool
	}{
		{"matching-spec", false},
		{"restored-spec-on-original-uid", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReceiptStorage(t)
			f.westIndexEmpty, f.centralIndexEmpty, f.centralIndexMissing, f.noSeedReceipts = true, true, true, true
			b := &f.backend
			b.metrics = &codegraphMetrics{}
			b.config.image, b.config.queue = "example.test/builder:fixture", "example"
			b.config.spotClass, b.config.onDemandClass = "example-spot", "example-full"
			b.config.production = codegraphbases.BucketPair{"us-west1": "fixture-prod-west", "us-central1": "fixture-prod-central"}
			profiles, err := codegraphsched.ParseDiskProfiles(fixtureDiskProfilesJSON(receiptRepoID, receiptEngine,
				b.config.spotClass, b.config.onDemandClass, codegraphsched.KindInitializeIndex))
			if err != nil {
				t.Fatal(err)
			}
			b.config.diskProfiles = profiles
			var live atomic.Pointer[batchv1.Job]
			var deletes atomic.Int32
			manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				job := live.Load()
				w.Header().Set("Content-Type", "application/json")
				if job == nil || r.URL.Path != "/apis/batch/v1/namespaces/proof-builds/jobs/"+job.Name {
					t.Errorf("unexpected manager request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				switch r.Method {
				case http.MethodGet:
					if err := json.NewEncoder(w).Encode(job); err != nil {
						t.Error(err)
					}
				case http.MethodDelete:
					deletes.Add(1)
					w.WriteHeader(http.StatusForbidden)
				default:
					t.Errorf("unexpected manager method %s", r.Method)
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			}))
			t.Cleanup(manager.Close)
			client, err := batchclient.NewForConfig(&rest.Config{Host: manager.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
			if err != nil {
				t.Fatal(err)
			}
			b.jobs = client.Jobs(b.config.namespace)
			ctx := t.Context()
			db := storetest.Open(t).Pool
			clock := func() time.Time { return time.Unix(1000000, 0).UTC() }
			admin := codegraphsched.NewAdmin(db, clock)
			request := receiptRequest()
			request.Source.Test, request.Source.DefaultBranch, request.Engine.Test = true, "main", true
			request.Engine.JSON, request.Engine.ArchiveSHA256 = json.RawMessage(`{}`), receiptEngine
			if err := admin.AddEngine(ctx, request.Engine); err != nil {
				t.Fatal(err)
			}
			if err := admin.AddSource(ctx, request.Source); err != nil {
				t.Fatal(err)
			}
			ports := &managerObservedInitializerPorts{&initializerReceiptPorts{codegraphBackend: b, jobs: make(map[string]codegraphsched.Job)}}
			scheduler := codegraphsched.NewTestOnly(db, ports, clock)
			if err := scheduler.Tick(ctx); err != nil || len(ports.initializers) != 1 {
				t.Fatalf("fixture did not schedule one initializer: initializers=%d error=%v", len(ports.initializers), err)
			}
			var initializer codegraphsched.JobRequest
			if err := db.QueryRow(ctx, `select request from codegraph_attempts where job_name = $1`, ports.initializers[0].Name).Scan(&initializer); err != nil {
				t.Fatal(err)
			}
			matching, err := b.sealedJob(initializer)
			if err != nil || initializer.JobUID == "" {
				t.Fatalf("fixture could not recover the sealed initializer and UID: error=%v", err)
			}
			matching.UID, matching.ResourceVersion = types.UID(initializer.JobUID), "100"
			if err := admin.RetireEngine(ctx, request.Engine.Hash, true); err != nil {
				t.Fatal(err)
			}
			if tc.mismatch {
				mismatching := matching.DeepCopy()
				mismatching.Labels["kueue.x-k8s.io/prebuilt-workload-name"] = "unexpected-fixture-workload"
				live.Store(mismatching)
				if err := scheduler.Tick(ctx); err == nil || deletes.Load() != 1 {
					t.Fatalf("fixture did not reach refused mismatch deletion: deletes=%d error=%v", deletes.Load(), err)
				}
				var stored codegraphsched.JobRequest
				if err := db.QueryRow(ctx, `select request from codegraph_attempts where job_name = $1`, initializer.Name).Scan(&stored); err != nil || stored.JobMismatch == nil || stored.JobMismatch.UID != initializer.JobUID {
					t.Fatalf("fixture did not persist a mismatch for the original UID: error=%v mismatch=%+v", err, stored.JobMismatch)
				}
			}
			matching.ResourceVersion = "101"
			matching.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
			live.Store(matching)
			if job, err := b.AdoptJob(ctx, initializer, func() error { return nil }); err != nil || job.UID != initializer.JobUID || !job.Finished {
				t.Fatalf("real adapter could not verify the matching terminal Job: job=%+v error=%v", job, err)
			}
			f.centralIndexMissing = false
			f.prefix, _, err = codegraphReceiptLocation(initializer)
			if err != nil {
				t.Fatal(err)
			}
			for region, body := range map[string]map[string]any{"us-west1": f.westReceipt, "us-central1": f.centralReceipt} {
				body["job"], body["attempt"] = initializer.Name, initializer.Attempt
				body["buckets"] = map[string]any{region: map[string]string{"result": "ok"}}
			}
			scheduler = codegraphsched.NewTestOnly(db, ports, clock)
			tickErr := scheduler.Tick(ctx)
			var state string
			var retirementJobs int
			if err := db.QueryRow(ctx, `select r.state, (select count(*) from codegraph_runs where test and kind = 'retire')
				from codegraph_runs r join codegraph_attempts a using (run_id) where a.job_name = $1`, initializer.Name).Scan(&state, &retirementJobs); err != nil {
				t.Fatal(err)
			}
			if state != "done" || retirementJobs != 1 {
				t.Fatalf("scheduler lost the real adapter's verified terminal Job: state=%q retireJobs=%d error=%v", state, retirementJobs, tickErr)
			}
		})
	}
}
