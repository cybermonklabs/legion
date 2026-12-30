package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"google.golang.org/api/option"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestSchedulerPublishesWestReceiptDuringCentralOutage(t *testing.T) {
	for _, tc := range []struct {
		name           string
		centralDown    bool
		runAdmittedJob bool
		wantRegion     string
	}{
		{"central-unreadable", true, false, "us-west1"},
		{"both-readable", false, false, "us-central1"},
		{"west-builder-control", true, true, "us-west1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			p, blocked := newRegionalSchedulerPorts(t)
			engine := publicationEngine()
			for _, bucket := range p.buckets {
				if err := p.store.InitializeIndex(ctx, bucket, publicationRepo, publicationRepositoryID, engine); err != nil {
					t.Fatal(err)
				}
			}
			db := storetest.Open(t).Pool
			now := p.store.Now()
			clock := func() time.Time { return now }
			admin := codegraphsched.NewAdmin(db, clock)
			source := codegraphsched.Source{Repo: publicationRepo, RepositoryID: publicationRepositoryID, DefaultBranch: "main", Test: true}
			if err := admin.AddSource(ctx, source); err != nil {
				t.Fatal(err)
			}
			registration := codegraphsched.Engine{Test: true, Hash: engine.Hash, Release: engine.Release, Settings: engine.Settings,
				JSON: json.RawMessage(publicationEngineJSON), ArchiveSHA256: strings.Repeat("a", 64)}
			if err := admin.AddEngine(ctx, registration); err != nil {
				t.Fatal(err)
			}
			push := func(commit string) {
				t.Helper()
				p.head = commit
				if marked, err := admin.MarkDue(ctx, source.Repo, source.DefaultBranch, source.RepositoryID); marked != 1 || err != nil {
					t.Fatalf("mark pushed commit %s due: chains=%d error=%v", commit, marked, err)
				}
			}
			s := codegraphsched.NewTestOnly(db, p, clock)
			for i := 1; i <= 2; i++ {
				if i == 2 {
					push(strings.Repeat("b", 40))
				}
				if err := s.Tick(ctx); err != nil || len(p.builds) != i || p.builds[i-1].RunSequence != int64(i) {
					t.Fatalf("prepare regional parent at sequence %d: jobs=%+v error=%v", i, p.builds, err)
				}
				if i == 2 {
					blocked.Store(publicationWest)
				}
				p.build(t, p.builds[i-1])
				blocked.Store("")
				if err := s.Tick(ctx); err != nil {
					t.Fatalf("settle preparation at sequence %d: %v", i, err)
				}
			}
			first, second := p.builds[0], p.builds[1]
			var issued int64
			var initialized bool
			if err := db.QueryRow(ctx, `select last_run_sequence, indexes_initialized_at is not null from codegraph_chains
				where test and chain_id = $1`, first.ChainID).Scan(&issued, &initialized); err != nil || !initialized || issued != 2 {
				t.Fatalf("regional scheduler fixture needs a completed initialization and issued sequence 2: initialized=%t sequence=%d error=%v", initialized, issued, err)
			}
			chain := codegraphsched.Chain{ID: first.ChainID, Source: source, Engine: registration}
			states, err := p.ReadState(ctx, chain)
			if err != nil || states[0].Newest == nil || states[1].Newest == nil ||
				states[0].Newest.Commit != first.Target || states[0].Newest.RunSequence != 1 ||
				states[1].Newest.Commit != second.Target || states[1].Newest.RunSequence != 2 {
				t.Fatalf("need a usable West predecessor and a newer Central-only generation: indexes=%+v error=%v", states, err)
			}
			wantParent := states[0].Newest.Generation
			if tc.centralDown {
				blocked.Store(publicationCentral)
				states, readErr := p.ReadState(ctx, chain)
				if readErr == nil || states[1].Readable || !states[0].Readable || states[0].Newest == nil || states[0].Newest.Generation != wantParent {
					t.Fatalf("fixture did not keep West readable while denying Central: indexes=%+v error=%v", states, readErr)
				}
			} else {
				wantParent = states[1].Newest.Generation
			}
			const workerWindow = 45 * time.Minute
			pushed := strings.Repeat("c", 40)
			var update codegraphsched.JobRequest
			var tickErr error
			if tc.runAdmittedJob {
				update = second
				update.Name, update.Target, update.RunSequence = "cgb-update-regional-control-1", pushed, 3
				update.Predecessor = states[1].Newest.Generation
				p.build(t, update)
				now = now.Add(2 * workerWindow)
			} else {
				push(pushed)
				for range 2 {
					tickErr = errors.Join(tickErr, s.Tick(ctx))
					if update.Name == "" {
						for _, job := range p.builds[2:] {
							if job.Target == pushed {
								update = job
								p.build(t, update)
								break
							}
						}
					}
					now = now.Add(workerWindow)
				}
			}
			if tc.centralDown {
				states, readErr := p.ReadState(ctx, chain)
				if readErr == nil || states[1].Readable {
					t.Fatalf("Central recovered before the end of both run windows: indexes=%+v error=%v", states, readErr)
				}
			}
			west, readErr := p.store.ReadIndexForEngine(ctx, publicationWest, source.Repo, source.RepositoryID, engine)
			if readErr != nil || len(west.Entries) == 0 || west.Entries[len(west.Entries)-1].Commit != pushed {
				t.Fatalf("West did not list exact pushed commit within two run windows: commit=%s jobs=%d entries=%+v error=%v tick=%v",
					pushed, len(p.builds), west.Entries, readErr, tickErr)
			}
			entry := west.Entries[len(west.Entries)-1]
			if err := p.store.CheckEntry(ctx, publicationWest, source.Repo, source.RepositoryID, engine.Hash, entry); err != nil {
				t.Fatalf("pushed commit was listed without usable West objects: %v", err)
			}
			receipt, err := p.store.ReadRunResult(ctx, publicationWest, source.Repo, source.RepositoryID, engine.Hash, update.Name, fixturePodUID)
			if err != nil || receipt.Parent == nil || receipt.Parent.Generation != wantParent || receipt.Parent.Bucket != tc.wantRegion ||
				receipt.Buckets["us-west1"].Result != "ok" || receipt.Buckets["us-west1"].Entry != entry.Generation ||
				entry.Parent == nil || *entry.Parent != wantParent || entry.Run != update.RunID ||
				entry.RunSequence != 3 || update.Kind != codegraphsched.KindUpdate ||
				(!tc.runAdmittedJob && update.Predecessor != wantParent) {
				t.Fatalf("West publication did not record its verified predecessor: want=%s/%s entry=%+v receipt=%+v job=%+v error=%v",
					tc.wantRegion, wantParent, entry, receipt, update, err)
			}
			wantCentral := "ok"
			if tc.centralDown {
				wantCentral = "upload"
			}
			if got := receipt.Buckets["us-central1"].Result; got != wantCentral {
				t.Fatalf("Central receipt status = %q, want %q: %+v", got, wantCentral, receipt.Buckets)
			}
			if !tc.runAdmittedJob {
				tickErr = errors.Join(tickErr, s.Tick(ctx))
				var saved codegraphsched.Result
				if err := db.QueryRow(ctx, `select result from codegraph_attempts where job_name = $1`, update.Name).Scan(&saved); err != nil ||
					saved.Buckets["us-west1"].Result != "ok" || saved.Parent != wantParent || saved.ParentBucket != tc.wantRegion {
					t.Fatalf("scheduler did not retain the West receipt: saved=%+v error=%v tick=%v", saved, err, tickErr)
				}
			}
		})
	}
}

type regionalSchedulerPorts struct {
	codegraphsched.Ports
	store   *codegraphbases.Store
	buckets codegraphbases.BucketPair
	head    string
	jobs    map[string]codegraphsched.Job
	builds  []codegraphsched.JobRequest
}

func newRegionalSchedulerPorts(t *testing.T) (*regionalSchedulerPorts, *atomic.Value) {
	t.Helper()
	storageFixture, _ := newPublicationStore(t)
	var blocked atomic.Value
	blocked.Store("")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.EscapedPath(), "/upload")
		bucket, _, _ := strings.Cut(strings.TrimPrefix(path, "/storage/v1/b/"), "/")
		if bucket == blocked.Load().(string) {
			publicationStorageError(w, http.StatusForbidden)
			return
		}
		storageFixture.serve(w, r)
	}))
	t.Cleanup(server.Close)
	client, err := codegraphbases.NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &regionalSchedulerPorts{
		store:   &codegraphbases.Store{Client: client, Now: storageFixture.now},
		buckets: codegraphbases.BucketPair{"us-west1": publicationWest, "us-central1": publicationCentral},
		head:    strings.Repeat("a", 40),
		jobs:    make(map[string]codegraphsched.Job),
	}, &blocked
}

func (p *regionalSchedulerPorts) Head(context.Context, codegraphsched.Source) (string, error) {
	return p.head, nil
}

func (p *regionalSchedulerPorts) ReadState(ctx context.Context, chain codegraphsched.Chain) ([2]codegraphsched.BucketState, error) {
	var states [2]codegraphsched.BucketState
	var errs []error
	for i, region := range [...]string{"us-west1", "us-central1"} {
		bucket := p.buckets[region]
		engine := codegraphbases.Engine{Hash: chain.Engine.Hash, Release: chain.Engine.Release, Settings: chain.Engine.Settings}
		index, err := p.store.ReadIndexForEngine(ctx, bucket, chain.Source.Repo, chain.Source.RepositoryID, engine)
		state := &states[i]
		if errors.Is(err, storage.ErrObjectNotExist) {
			state.Readable, state.IndexMissing = true, true
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", region, err))
			continue
		}
		state.Readable = true
		state.Index = &codegraphsched.IndexObservation{Bucket: bucket, Entries: index.Entries, Retired: index.Retired}
		state.RunSequences = make(map[string]int64)
		state.Withdrawn = index.Withdrawn
		for _, entry := range index.Retired {
			state.RunSequences[entry.Generation] = entry.RunSequence
			state.HighestRunSequence = max(state.HighestRunSequence, entry.RunSequence)
		}
		for _, entry := range index.Entries {
			state.RunSequences[entry.Generation] = entry.RunSequence
			state.HighestRunSequence = max(state.HighestRunSequence, entry.RunSequence)
			if !codegraphbases.EntryWithdrawn(index, entry) && p.store.CheckEntry(ctx, bucket, chain.Source.Repo, chain.Source.RepositoryID, index.Engine.Hash, entry) == nil {
				state.Newest = &codegraphsched.Entry{Generation: entry.Generation, Commit: entry.Commit, RunSequence: entry.RunSequence}
			}
		}
	}
	return states, errors.Join(errs...)
}

func (p *regionalSchedulerPorts) ReadSeedReceipts(ctx context.Context, chain codegraphsched.Chain) (codegraphsched.SeedReceipts, error) {
	var receipts codegraphsched.SeedReceipts
	for i, region := range [...]string{"us-west1", "us-central1"} {
		var err error
		receipts[i], err = p.store.ReadSeedReceipts(ctx, p.buckets[region], chain.Source.Repo, chain.Source.RepositoryID, chain.Engine.Hash)
		if err != nil {
			return receipts, err
		}
	}
	return receipts, nil
}

func (p *regionalSchedulerPorts) RenderJob(request codegraphsched.JobRequest) (json.RawMessage, error) {
	return json.Marshal(struct{ Name string }{request.Name})
}

func (p *regionalSchedulerPorts) CreateJob(_ context.Context, req codegraphsched.JobRequest, ownsLease func() error) (codegraphsched.Job, error) {
	if err := ownsLease(); err != nil {
		return codegraphsched.Job{}, err
	}
	job := codegraphsched.Job{UID: req.Name + "-uid"}
	p.jobs[req.Name] = job
	if req.Kind == codegraphsched.KindFull || req.Kind == codegraphsched.KindUpdate {
		p.builds = append(p.builds, req)
	}
	return job, nil
}

func (p *regionalSchedulerPorts) ListJobs(context.Context) (map[string]struct{}, error) {
	jobs := make(map[string]struct{}, len(p.jobs))
	for name := range p.jobs {
		jobs[name] = struct{}{}
	}
	return jobs, nil
}

func (p *regionalSchedulerPorts) AdoptJob(_ context.Context, req codegraphsched.JobRequest, _ func() error) (codegraphsched.Job, error) {
	if job, exists := p.jobs[req.Name]; exists {
		return job, nil
	}
	return codegraphsched.Job{}, codegraphsched.ErrJobMissing
}

func (p *regionalSchedulerPorts) RunResult(ctx context.Context, req codegraphsched.JobRequest) (*codegraphsched.Result, error) {
	for _, bucket := range []string{publicationWest, publicationCentral} {
		stored, err := p.store.ReadRunResult(ctx, bucket, req.Source.Repo, req.Source.RepositoryID, req.Engine.Hash, req.Name, fixturePodUID)
		if err != nil {
			continue
		}
		result := &codegraphsched.Result{Outcome: stored.Outcome, Buckets: make(map[string]codegraphsched.BucketResult)}
		for region, regional := range stored.Buckets {
			result.Buckets[region] = codegraphsched.BucketResult{Result: regional.Result, Entry: regional.Entry}
		}
		if stored.Parent != nil {
			result.Parent, result.ParentBucket = stored.Parent.Generation, stored.Parent.Bucket
		}
		return result, nil
	}
	return nil, errors.New("no readable terminal receipt for fixture Job " + req.Name)
}

func (*regionalSchedulerPorts) ObserveFailures([]codegraphsched.ChainFailure) {}

func (*regionalSchedulerPorts) ObserveFailure(codegraphsched.Chain, string) {}

func (p *regionalSchedulerPorts) build(t *testing.T, job codegraphsched.JobRequest) {
	t.Helper()
	engine := publicationEngine()
	entry := publicationEntry(int(job.RunSequence), int(job.RunSequence), p.store.Now())
	entry.Commit, entry.Run, entry.Kind = job.Target, job.RunID, string(job.Kind)
	req := Request{Repo: job.Source.Repo, RepositoryID: job.Source.RepositoryID, Engine: engine, Buckets: p.buckets,
		Predecessor: job.Predecessor, Sources: codegraphbases.Sources{Revision: job.List.Revision,
			Sources: []codegraphbases.Source{{Repo: job.Source.Repo, RepositoryID: job.Source.RepositoryID, DefaultBranch: job.Source.DefaultBranch}}}}
	task := buildJob{kind: jobspec.Kind(job.Kind), request: req, now: p.store.Now,
		receiptBuckets: [2]string{publicationWest, publicationCentral}, result: &codegraphbases.RunResult{
			Job: job.Name, Attempt: job.Attempt, PodUID: fixturePodUID, Generation: entry.Generation, RepositoryID: req.RepositoryID,
			Cluster: "example-worker", KubernetesServiceAccount: "example-builds/example-builder", GoogleAccount: "example-builder@example.invalid",
			Buckets: make(map[string]codegraphbases.BucketResult),
		}}
	scratch := t.TempDir()
	backend := jobStorage{store: p.store, request: req, stderr: io.Discard, scratch: scratch, job: &task}
	ops := backend.operations(task.kind, entry.Generation, job.Name, fixturePodUID)
	var artifacts *codegraphbases.PreparedGeneration
	publish := ops.publish
	ops.publish = func(ctx context.Context, bucket string, prepared preparedBuild) (codegraphbases.BucketResult, int64, error) {
		prepared.generation = artifacts
		return publish(ctx, bucket, prepared)
	}
	ops.build = func(ctx context.Context, task *buildJob) (preparedBuild, error) {
		if task.kind == jobspec.Update {
			parent, bytes, err := installParent(ctx, p.store, req, scratch, filepath.Join(scratch, "engine"))
			if err != nil {
				return preparedBuild{}, err
			}
			task.result.Parent, task.result.Bytes = parent, bytes
			entry.Parent = &parent.Generation
		}
		artifacts = preparePublicationFixture(t, entry, "fixture codegraph database")
		return preparedBuild{entry: entry}, nil
	}
	runErr := task.run(t.Context(), ops)
	if err := task.saveReceipts(t.Context(), entry.Generation, p.store, nil, io.Discard); err != nil {
		t.Fatalf("save terminal builder receipt: run=%v receipt=%v", runErr, err)
	}
	if task.result.Buckets["us-west1"].Result != "ok" && task.result.Buckets["us-central1"].Result != "ok" {
		t.Fatalf("builder did not publish in either region: run=%v receipt=%+v", runErr, task.result)
	}
	p.jobs[job.Name] = codegraphsched.Job{UID: job.Name + "-uid", Finished: true}
}
