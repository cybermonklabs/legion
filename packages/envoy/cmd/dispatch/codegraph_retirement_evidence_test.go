package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCodegraphRetirementReceiptRequiresCurrentStorage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rename bool
	}{
		{"matching-path", false},
		{"old-path-same-repository-id", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReceiptStorage(t)
			f.westIndexEmpty, f.centralIndexEmpty = true, true
			f.backend.metrics = &codegraphMetrics{}
			db := storetest.Open(t).Pool
			ctx := t.Context()
			clock := func() time.Time { return time.Unix(1000000, 0).UTC() }
			admin := codegraphsched.NewAdmin(db, clock)
			request := receiptRequest()
			request.Source.Test, request.Source.DefaultBranch, request.Engine.Test = true, "main", true
			request.Source.Enabled = true
			request.Engine.JSON, request.Engine.ArchiveSHA256 = json.RawMessage(`{}`), receiptEngine
			if err := admin.AddEngine(ctx, request.Engine); err != nil {
				t.Fatal(err)
			}
			if err := admin.AddSource(ctx, request.Source); err != nil {
				t.Fatal(err)
			}
			if err := admin.RetireEngine(ctx, request.Engine.Hash, true); err != nil {
				t.Fatal(err)
			}
			ports := &initializerReceiptPorts{codegraphBackend: &f.backend, jobs: make(map[string]codegraphsched.Job)}
			scheduler := codegraphsched.NewTestOnly(db, ports, clock)
			if err := scheduler.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			var retirement codegraphsched.JobRequest
			if err := db.QueryRow(ctx, `select a.request from codegraph_attempts a join codegraph_runs r using (run_id)
				where r.test and r.kind = 'retire'`).Scan(&retirement); err != nil {
				t.Fatal(err)
			}
			if retirement.Source != request.Source || retirement.JobUID == "" {
				t.Fatalf("retirement was not sealed for the original repository: %+v", retirement)
			}
			prefix, _, err := codegraphReceiptLocation(retirement)
			if err != nil {
				t.Fatal(err)
			}
			f.prefix = prefix
			for region, body := range map[string]map[string]any{"us-west1": f.westReceipt, "us-central1": f.centralReceipt} {
				body["job"], body["attempt"] = retirement.Name, retirement.Attempt
				body["buckets"] = map[string]any{region: map[string]string{"result": "ok"}}
			}
			proof, err := f.backend.RunResult(ctx, retirement)
			if err != nil || proof == nil || len(proof.Receipts) != 2 || proof.Buckets["us-west1"].Result != "ok" || proof.Buckets["us-central1"].Result != "ok" {
				t.Fatalf("fixture could not verify both receipts for the sealed path: proof=%+v error=%v", proof, err)
			}
			current := request.Source
			if tc.rename {
				current.Repo = "github.com/example/current-fixture"
				if err := admin.AddSource(ctx, current); err != nil {
					t.Fatal(err)
				}
			}
			job := ports.jobs[retirement.Name]
			job.Finished = true
			ports.jobs[retirement.Name] = job
			scheduler = codegraphsched.NewTestOnly(db, ports, clock)
			tickErr := scheduler.Tick(ctx)
			var retired bool
			var repo string
			var repositoryID int64
			if err := db.QueryRow(ctx, `select c.retired_at is not null, s.repo, c.repository_id
				from codegraph_chains c join codegraph_sources s using (test, repository_id)
				where c.test and c.chain_id = $1`, retirement.ChainID).Scan(&retired, &repo, &repositoryID); err != nil {
				t.Fatal(err)
			}
			if repo != current.Repo || repositoryID != current.RepositoryID {
				t.Fatalf("fixture read the wrong current repository: %s id=%d", repo, repositoryID)
			}
			if tc.rename && retired {
				t.Fatalf("old-path retirement receipt marked the current storage retired: sealed=%s current=%s repositoryID=%d retired=%t error=%v", retirement.Source.Repo, repo, repositoryID, retired, tickErr)
			}
			if !tc.rename && (!retired || tickErr != nil) {
				t.Fatalf("matching-path retirement receipt did not settle: retired=%t error=%v", retired, tickErr)
			}
		})
	}
}
