package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/builder"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/client-go/rest"
)

const (
	s5ManagerOriginalUID = "matrix-original-uid"
	s5ManagerForeignUID  = "matrix-foreign-uid"
	s5ManagerNextUID     = "matrix-next-uid"
	s5ManagerJobsPath    = "/apis/batch/v1/namespaces/proof-builds/jobs"
	s5ManagerWrongSpec   = "matrix-unexpected-spec"
	s5ManagerPending     = "initializer-readback"
	s5ManagerMismatch    = "job-spec-mismatch"
)

var s5ManagerScanError = errors.New("matrix receipt listing unavailable")

type s5ManagerSetup struct {
	bound, mismatch, retired, pending, historical, expired, intent bool
	invalidAudit                                                   bool
}

type s5ManagerState struct {
	request                       codegraphsched.JobRequest
	result                        *codegraphsched.Result
	created, intent, finished     *time.Time
	next                          time.Time
	outcome, runState, runOutcome string
	attempts, retirements         int
	terminal                      bool
}

type s5ManagerRig struct {
	t       *testing.T
	db      codegraphsched.DB
	now     time.Time
	storage *receiptStorage
	ports   *s5ManagerPorts
	request codegraphsched.JobRequest
	sealed  *batchv1.Job
	before  s5ManagerState
}

type s5ManagerPorts struct {
	*codegraphBackend
	rig                             *s5ManagerRig
	observations                    []s5ManagerObservation
	scans, readbacks                int
	allowUnprovedScan, proveAbsence bool
	allowUnboundScan                bool
}

type s5ManagerObservation struct {
	call    string
	job     codegraphsched.Job
	recheck codegraphsched.MismatchRecheck
	err     error
}

func (p *s5ManagerPorts) CreateJob(ctx context.Context, req codegraphsched.JobRequest, permit func() error) (codegraphsched.Job, error) {
	job, err := p.codegraphBackend.CreateJob(ctx, req, permit)
	p.observations = append(p.observations, s5ManagerObservation{call: "create", job: job, err: err})
	return job, err
}

func (p *s5ManagerPorts) AdoptJob(ctx context.Context, req codegraphsched.JobRequest, ownsLease func() error) (codegraphsched.Job, error) {
	job, err := p.codegraphBackend.AdoptJob(ctx, req, ownsLease)
	p.observations = append(p.observations, s5ManagerObservation{call: "adopt", job: job, err: err})
	return job, err
}

func (p *s5ManagerPorts) DeleteMismatchedJob(ctx context.Context, req codegraphsched.JobRequest, ownsLease func() error) (codegraphsched.MismatchRecheck, error) {
	recheck, err := p.codegraphBackend.DeleteMismatchedJob(ctx, req, ownsLease)
	p.observations = append(p.observations, s5ManagerObservation{call: "recheck", recheck: recheck, err: err})
	return recheck, err
}

func (p *s5ManagerPorts) RunResult(ctx context.Context, req codegraphsched.JobRequest) (*codegraphsched.Result, error) {
	p.scans++
	f := p.rig
	state := f.state()
	wantUID := s5ManagerOriginalUID
	if p.allowUnboundScan {
		wantUID = ""
	}
	wantTerminal := !p.allowUnprovedScan && !p.allowUnboundScan
	if req.Name != f.request.Name || req.RunID != f.request.RunID || req.ChainID != f.request.ChainID ||
		req.Source != f.request.Source || req.Engine.Hash != f.request.Engine.Hash ||
		req.JobUID != wantUID || state.request.JobUID != wantUID ||
		len(req.JobManifest) == 0 || !reflect.DeepEqual(req.JobManifest, state.request.JobManifest) ||
		(state.created != nil) != (wantUID != "") || state.finished != nil || state.terminal != wantTerminal {
		f.t.Fatalf("receipt scan ran without the required durable evidence: request=%s uid=%q storedUID=%q terminal=%t created=%v finished=%v",
			req.Name, req.JobUID, state.request.JobUID, state.terminal, state.created, state.finished)
	}
	if p.proveAbsence {
		before := f.storage.observationReads.Load()
		result, err := p.codegraphBackend.RunResult(ctx, req)
		if err != nil || result != nil || f.storage.observationReads.Load()-before < 2 {
			f.t.Fatalf("expected completed receipt scans with no result for %s, got %+v, %v", req.Name, result, err)
		}
		return result, err
	}
	return nil, s5ManagerScanError
}

func (p *s5ManagerPorts) ReadState(ctx context.Context, chain codegraphsched.Chain) ([2]codegraphsched.BucketState, error) {
	p.readbacks++
	f := p.rig
	state := f.state()
	if chain.ID != f.request.ChainID || chain.Source != f.request.Source || chain.Engine.Hash != f.request.Engine.Hash ||
		state.request.JobUID != s5ManagerOriginalUID || !state.terminal || !reflect.DeepEqual(state.result, f.before.result) {
		f.t.Fatalf("saved regional result read before durable terminal evidence or at wrong storage: chain=%+v uid=%q terminal=%t result=%+v",
			chain, state.request.JobUID, state.terminal, state.result)
	}
	before := f.storage.observationReads.Load()
	regions, err := p.codegraphBackend.ReadState(ctx, chain)
	if err != nil || !regions[0].Readable || regions[0].IndexMissing || !regions[1].Readable || !regions[1].IndexMissing || f.storage.observationReads.Load()-before < 2 {
		f.t.Fatalf("expected strict reads with West present and Central absent, got %+v, %v", regions, err)
	}
	return regions, err
}

func (f *s5ManagerRig) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func newS5ManagerRig(t *testing.T, setup s5ManagerSetup) *s5ManagerRig {
	t.Helper()
	f := &s5ManagerRig{t: t, db: storetest.Open(t).Pool, now: time.Unix(1000000, 0).UTC(), storage: newReceiptStorage(t)}
	b := &f.storage.backend
	b.metrics = &codegraphMetrics{}
	b.config.image, b.config.queue = "example.test/builder:fixture", "example"
	b.config.spotClass, b.config.onDemandClass = "example-spot", "example-full"
	b.config.production = codegraphbases.BucketPair{"us-west1": "fixture-prod-west", "us-central1": "fixture-prod-central"}
	var err error
	b.config.diskProfiles, err = codegraphsched.ParseDiskProfiles(fixtureDiskProfilesJSON(receiptRepoID, receiptEngine,
		b.config.spotClass, b.config.onDemandClass, codegraphsched.KindInitializeIndex, codegraphsched.KindRetire))
	if err != nil {
		t.Fatal(err)
	}
	f.storage.centralIndexMissing = true
	f.storage.westReceipt, f.storage.centralReceipt = nil, nil
	f.ports = &s5ManagerPorts{codegraphBackend: b, rig: f}
	f.request = receiptRequest()
	req := &f.request
	req.Kind, req.Name, req.ChainID = codegraphsched.KindInitializeIndex, "cgb-initialize-index-matrix-original-1", "ab5e7a9a-e97f-4363-86cd-b04a5f480f20"
	req.Target, req.Attempt, req.RunSequence = "", 1, 0
	req.Source.Test, req.Source.DefaultBranch, req.Source.Enabled = true, "main", true
	req.Engine.Test, req.Engine.JSON, req.Engine.ArchiveSHA256, req.Engine.Version = true, json.RawMessage(`{}`), receiptEngine, 1
	req.Engine.State = codegraphsched.Active
	if setup.retired || setup.historical {
		req.Engine.State = codegraphsched.Retired
	}
	req.List = codegraphsched.SourceList{Sources: []codegraphsched.Source{req.Source}}
	req.JobManifest, err = b.RenderJob(*req)
	if err != nil {
		t.Fatal(err)
	}
	req.JobNormalizationVersion = codegraphsched.JobNormalizationVersion
	f.sealed = new(batchv1.Job)
	if err := json.Unmarshal(req.JobManifest, f.sealed); err != nil {
		t.Fatal(err)
	}
	f.storage.prefix, _, err = codegraphReceiptLocation(*req)
	if err != nil {
		t.Fatal(err)
	}
	created := f.now.Add(-time.Second)
	if setup.expired {
		created = f.now.Add(-24 * time.Hour)
	}
	var admitted, intent, finished *time.Time
	if setup.bound {
		req.JobUID, admitted, intent = s5ManagerOriginalUID, &created, &created
	}
	if setup.intent {
		intent = &created
	}
	if setup.mismatch {
		req.JobMismatch = &codegraphsched.JobSpecMismatch{UID: s5ManagerOriginalUID,
			ExpectedHash: strings.Repeat("1", 64), ObservedHash: strings.Repeat("2", 64), ObservedAnnotation: "saved manager audit"}
		if setup.invalidAudit {
			req.JobMismatch.UID = ""
		}
	}
	runState, outcome := "open", ""
	if setup.historical {
		runState, outcome, finished = "failed", "inherited manager refusal", &created
	}
	var pending *codegraphsched.Result
	if setup.pending {
		outcome = s5ManagerPending
		pending = &codegraphsched.Result{Buckets: map[string]codegraphsched.BucketResult{
			"us-west1":    {Result: "ok", Receipt: "saved-west"},
			"us-central1": {Result: "unresolved", Receipt: "saved-central", Reason: "missing index"},
		}, Receipts: map[string]int64{"saved-west": 17, "saved-central": 23}}
	}
	f.exec(`insert into codegraph_sources (test, repository_id, repo, default_branch) values (true, $1, $2, $3)`, req.Source.RepositoryID, req.Source.Repo, req.Source.DefaultBranch)
	f.exec(`insert into codegraph_engines (test, hash, release, archive_sha256, engine_json, settings, state)
		values (true, $1, $2, $1, '{}', '{}'::jsonb, $3)`, req.Engine.Hash, req.Engine.Release, req.Engine.State)
	f.exec(`insert into codegraph_chains (test, chain_id, repository_id, engine_hash, covered_version, next_gc_at)
		values (true, $1, $2, $3, 1, $4)`, req.ChainID, req.Source.RepositoryID, req.Engine.Hash, f.now.Add(time.Hour))
	runRequest := *req
	runRequest.JobManifest, runRequest.JobMismatch, runRequest.JobUID = nil, nil, ""
	f.exec(`insert into codegraph_runs (test, chain_id, run_id, work_key, kind, request, created_at, next_attempt_at, state, finished_at)
		values (true, $1, $2, $3, 'initialize-index', $4, $5, $5, $6, $7)`,
		req.ChainID, req.RunID, "initialize-index:"+req.ChainID, runRequest, created, runState, finished)
	f.exec(`insert into codegraph_attempts (run_id, attempt_number, job_name, request, created_at, job_created_at, job_create_started_at, finished_at, outcome, result)
		values ($1, 1, $2, $3, $4, $5, $6, $7, $8, $9)`, req.RunID, req.Name, req, created, admitted, intent, finished, outcome, pending)
	f.before = f.state()
	return f
}

func (f *s5ManagerRig) state() s5ManagerState {
	f.t.Helper()
	var state s5ManagerState
	err := f.db.QueryRow(f.t.Context(), `select a.request, a.result, a.job_created_at, a.job_create_started_at, a.finished_at,
		r.next_attempt_at, a.outcome, r.state, r.outcome,
		(select count(*) from codegraph_attempts where run_id = a.run_id),
		(select count(*) from codegraph_runs where test and kind = 'retire'),
		coalesce((a.request->>'InitializerTerminalVerified')::boolean, false)
		from codegraph_attempts a join codegraph_runs r using (run_id) where a.job_name = $1`, f.request.Name).
		Scan(&state.request, &state.result, &state.created, &state.intent, &state.finished, &state.next, &state.outcome,
			&state.runState, &state.runOutcome, &state.attempts, &state.retirements, &state.terminal)
	if err != nil {
		f.t.Fatal(err)
	}
	return state
}

type s5ManagerStep struct {
	verb    string
	job     *batchv1.Job
	status  int
	kind    codegraphsched.JobKind
	attempt int
}

func (f *s5ManagerRig) manager(steps []s5ManagerStep, drive func() error) error {
	f.t.Helper()
	var lock sync.Mutex
	next := 0
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if next == len(steps) {
			f.t.Errorf("unexpected manager request %s %s after all %d requests", r.Method, r.URL, next)
			http.NotFound(w, r)
			return
		}
		step := steps[next]
		next++
		path, method := s5ManagerJobsPath, step.verb
		switch step.verb {
		case "LIST":
			method = http.MethodGet
			if want := jobspec.ChainLabel + "," + jobspec.AttemptLabel; r.URL.Query().Get("labelSelector") != want || r.URL.Query().Get("limit") != "500" {
				f.t.Errorf("manager LIST query = %v, want selector %q and limit 500", r.URL.Query(), want)
			}
		case http.MethodGet, http.MethodDelete:
			path += "/" + f.request.Name
		}
		if r.Method != method || r.URL.Path != path {
			f.t.Errorf("manager request %d = %s %s, want %s %s", next, r.Method, r.URL, method, path)
			http.NotFound(w, r)
			return
		}
		response := any(step.job)
		switch step.verb {
		case "LIST":
			list := &batchv1.JobList{TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "JobList"}, Items: []batchv1.Job{}}
			if step.job != nil {
				list.Items = append(list.Items, *step.job)
			}
			response = list
		case http.MethodPost:
			var posted batchv1.Job
			if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
				f.t.Errorf("decode submitted Job: %v", err)
				http.Error(w, "invalid Job body", http.StatusBadRequest)
				return
			}
			f.checkPost(r.Context(), step, &posted)
			if step.kind != "" {
				posted.UID, posted.ResourceVersion = s5ManagerNextUID, "202"
				response = &posted
			}
		case http.MethodDelete:
			var opts metav1.DeleteOptions
			if err := json.NewDecoder(r.Body).Decode(&opts); err != nil || opts.Preconditions == nil || opts.Preconditions.UID == nil ||
				*opts.Preconditions.UID != s5ManagerOriginalUID || opts.Preconditions.ResourceVersion == nil || *opts.Preconditions.ResourceVersion != "102" ||
				opts.PropagationPolicy == nil || *opts.PropagationPolicy != metav1.DeletePropagationBackground {
				f.t.Errorf("DELETE options = %s, decode error = %v, want original UID and latest resource version 102 with background propagation",
					mustS5ManagerJSON(opts), err)
			}
			var uid string
			if err := f.db.QueryRow(r.Context(), `select request->'JobMismatch'->>'UID' from codegraph_attempts where job_name = $1`, f.request.Name).Scan(&uid); err != nil || uid != s5ManagerOriginalUID {
				f.t.Errorf("DELETE preceded durable mismatch audit: UID=%q error=%v", uid, err)
			}
			response = metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusSuccess}
		}
		if step.status >= 400 {
			reason := metav1.StatusReasonForbidden
			switch step.status {
			case http.StatusNotFound:
				reason = metav1.StatusReasonNotFound
			case http.StatusConflict:
				reason = metav1.StatusReasonConflict
				if step.verb == http.MethodPost {
					reason = metav1.StatusReasonAlreadyExists
				}
			}
			response = metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusFailure,
				Reason: reason, Message: string(reason), Code: int32(step.status), Details: &metav1.StatusDetails{Name: f.request.Name, Group: "batch", Kind: "jobs"}}
		}
		if step.status != 0 {
			w.WriteHeader(step.status)
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			f.t.Error(err)
		}
	}))
	defer manager.Close()
	cfg := &rest.Config{Host: manager.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	httpClient, err := codegraphManagerHTTPClient(cfg)
	if err != nil {
		f.t.Fatal(err)
	}
	client, err := batchclient.NewForConfigAndClient(cfg, httpClient)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ports.jobs = client.Jobs("proof-builds")
	result := drive()
	lock.Lock()
	defer lock.Unlock()
	if next != len(steps) {
		f.t.Errorf("manager received %d of %d requests, next expected = %s", next, len(steps), steps[next].verb)
	}
	return result
}

func mustS5ManagerJSON(value any) string {
	body, _ := json.Marshal(value)
	return string(body)
}

func (f *s5ManagerRig) checkPost(ctx context.Context, step s5ManagerStep, posted *batchv1.Job) {
	kind, attempt := step.kind, step.attempt
	if kind == "" {
		kind, attempt = codegraphsched.KindInitializeIndex, 1
		if posted.Name != f.request.Name || !reflect.DeepEqual(posted.Spec, f.sealed.Spec) ||
			!reflect.DeepEqual(posted.Labels, f.sealed.Labels) || !reflect.DeepEqual(posted.Annotations, f.sealed.Annotations) {
			f.t.Errorf("POST did not replay the exact original sealed Job: %s", posted.Name)
		}
	}
	var req codegraphsched.JobRequest
	var intent bool
	var originalTerminal bool
	err := f.db.QueryRow(ctx, `select request, job_create_started_at is not null,
		(select coalesce((request->>'InitializerTerminalVerified')::boolean, false) from codegraph_attempts where job_name = $2)
		from codegraph_attempts where job_name = $1`, posted.Name, f.request.Name).Scan(&req, &intent, &originalTerminal)
	if err != nil || !intent || req.Kind != kind || req.Attempt != attempt || req.ChainID != f.request.ChainID || req.Source != f.request.Source {
		f.t.Errorf("POST has no matching durably permitted attempt: name=%q kind=%s attempt=%d intent=%t source=%+v error=%v",
			posted.Name, req.Kind, req.Attempt, intent, req.Source, err)
	}
	if (kind == codegraphsched.KindRetire && (!originalTerminal || req.RunID == f.request.RunID)) ||
		(kind == codegraphsched.KindInitializeIndex && req.RunID != f.request.RunID) {
		f.t.Errorf("POST %s used wrong run %q or lacked historical proof: terminal=%t", kind, req.RunID, originalTerminal)
	}
	if posted.Namespace != "proof-builds" || posted.Labels[jobspec.ChainLabel] != f.request.ChainID ||
		posted.Labels[jobspec.AttemptLabel] != fmt.Sprint(attempt) || len(posted.Spec.Template.Spec.Containers) != 1 {
		f.t.Errorf("POST sent wrong Job identity or shape: %s", mustS5ManagerJSON(posted))
		return
	}
	args := posted.Spec.Template.Spec.Containers[0].Args
	var input builder.Request
	if len(args) < 4 || args[0] != "build" || args[1] != string(kind) || args[2] != "--request" || json.Unmarshal([]byte(args[3]), &input) != nil ||
		input.Repo != f.request.Source.Repo || input.RepositoryID != f.request.Source.RepositoryID || input.Engine.Hash != receiptEngine ||
		!input.Test || input.Attempt != attempt || input.Run != req.RunID || !reflect.DeepEqual(input.Buckets, f.ports.config.test) {
		f.t.Errorf("POST sent wrong sealed storage or attempt: %v", args)
	}
}

func (f *s5ManagerRig) tick(steps ...s5ManagerStep) error {
	f.t.Helper()
	f.ports.observations, f.ports.scans, f.ports.readbacks = nil, 0, 0
	scheduler := codegraphsched.NewTestOnly(f.db, f.ports, func() time.Time { return f.now })
	return f.manager(steps, func() error { return scheduler.Tick(f.t.Context()) })
}

func (f *s5ManagerRig) job(uid string, terminal bool, revision string) *batchv1.Job {
	job := f.sealed.DeepCopy()
	job.UID, job.ResourceVersion = types.UID(uid), revision
	if terminal {
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	} else {
		job.Status.Active = 1
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionFalse}}
	}
	return job
}

func (f *s5ManagerRig) wrongSpec(revision string) *batchv1.Job {
	job := f.job(s5ManagerOriginalUID, false, revision)
	job.Spec.Template.Spec.Containers[0].Image = "example.test/builder:wrong-spec"
	job.Annotations[codegraphJobSpecAnnotation] = s5ManagerWrongSpec
	return job
}

func (f *s5ManagerRig) checkObservations(want ...string) {
	f.t.Helper()
	var got []string
	for _, observation := range f.ports.observations {
		got = append(got, observation.call+"/"+s5ManagerClassify(f.t, observation))
	}
	if !reflect.DeepEqual(got, want) {
		f.t.Fatalf("manager observations = %v, want %v (%+v)", got, want, f.ports.observations)
	}
}

func s5ManagerClassify(t *testing.T, observation s5ManagerObservation) string {
	t.Helper()
	if observation.err == nil {
		job := observation.job
		if observation.recheck.Deleted {
			if observation.recheck.Restored != nil || job != (codegraphsched.Job{}) {
				t.Fatalf("accepted DELETE also returned a Job: %+v", observation)
			}
			return "deleted"
		}
		if observation.recheck.Restored != nil {
			job = *observation.recheck.Restored
		}
		switch job.UID {
		case s5ManagerOriginalUID:
			if job.Finished {
				return "terminal"
			}
			return "running"
		case s5ManagerNextUID:
			if !job.Finished {
				return "next-running"
			}
		}
		t.Fatalf("manager accepted without the exact verified Job: %+v", observation)
	}
	if observation.job != (codegraphsched.Job{}) || observation.recheck.Restored != nil || observation.recheck.Deleted {
		t.Fatalf("manager returned evidence on failure: %+v", observation)
	}
	var mismatch *codegraphsched.JobSpecMismatch
	switch {
	case errors.Is(observation.err, codegraphsched.ErrJobMissing):
		return "missing"
	case errors.As(observation.err, &mismatch):
		expected, expectedErr := hex.DecodeString(mismatch.ExpectedHash)
		observed, observedErr := hex.DecodeString(mismatch.ObservedHash)
		if mismatch.UID != s5ManagerOriginalUID || mismatch.ObservedAnnotation != s5ManagerWrongSpec ||
			expectedErr != nil || observedErr != nil || len(expected) != 32 || len(observed) != 32 || mismatch.ExpectedHash == mismatch.ObservedHash {
			t.Fatalf("malformed typed mismatch audit: %+v", mismatch)
		}
		return "mismatch"
	case errors.Is(observation.err, codegraphsched.ErrJobRefused):
		return "refused"
	case apierrors.IsConflict(observation.err):
		return "conflict"
	case apierrors.IsForbidden(observation.err):
		return "forbidden"
	case apierrors.IsNotFound(observation.err):
		return "http-not-found"
	case strings.Contains(observation.err.Error(), "without a UID"):
		return "empty-uid"
	default:
		t.Fatalf("unexpected manager result: %v", observation.err)
	}
	return ""
}

func (f *s5ManagerRig) expectState(want s5ManagerState) {
	f.t.Helper()
	got := f.state()
	if !reflect.DeepEqual(got.request, want.request) ||
		!reflect.DeepEqual(got.result, want.result) ||
		!s5ManagerSameTime(got.created, want.created) ||
		!s5ManagerSameTime(got.intent, want.intent) ||
		!s5ManagerSameTime(got.finished, want.finished) ||
		!got.next.Equal(want.next) ||
		got.outcome != want.outcome || got.runState != want.runState || got.runOutcome != want.runOutcome ||
		got.attempts != want.attempts || got.retirements != want.retirements || got.terminal != want.terminal {
		f.t.Fatalf("original attempt or admission changed incorrectly\n got: %s\nwant: %s",
			s5ManagerStateSummary(got), s5ManagerStateSummary(want))
	}
}

func s5ManagerSameTime(a, b *time.Time) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && a.Equal(*b))
}

func s5ManagerStateSummary(state s5ManagerState) string {
	return fmt.Sprintf("uid=%q audit=%+v issued=%v created=%v finished=%v terminal=%t outcome=%q result=%s run=%s/%s next=%v attempts=%d retirements=%d",
		state.request.JobUID, state.request.JobMismatch, state.intent, state.created, state.finished, state.terminal,
		state.outcome, mustS5ManagerJSON(state.result), state.runState, state.runOutcome, state.next, state.attempts, state.retirements)
}

func (f *s5ManagerRig) expectReads(scans, readbacks int) {
	f.t.Helper()
	if f.ports.scans != scans || f.ports.readbacks != readbacks {
		f.t.Fatalf("receipt scans/index readbacks = %d/%d, want %d/%d", f.ports.scans, f.ports.readbacks, scans, readbacks)
	}
}

func (f *s5ManagerRig) expectRetry(want s5ManagerState) {
	f.t.Helper()
	finished := f.now
	want.finished, want.next, want.runOutcome = &finished, finished.Add(time.Minute), s5ManagerMismatch
	if want.result == nil {
		want.outcome = s5ManagerMismatch
		want.result = &codegraphsched.Result{Reason: want.request.JobMismatch.Error()}
	}
	f.expectState(want)
	f.now = want.next
	err := f.tick(s5ManagerStep{verb: "LIST"}, s5ManagerStep{verb: http.MethodPost, status: http.StatusCreated, kind: codegraphsched.KindInitializeIndex, attempt: 2})
	if err != nil {
		f.t.Fatal(err)
	}
	f.checkObservations("create/next-running")
	f.expectReads(0, 0)
	want.attempts = 2
	f.expectState(want)
	var nextUID string
	var terminal bool
	err = f.db.QueryRow(f.t.Context(), `select request->>'JobUID', coalesce((request->>'InitializerTerminalVerified')::boolean, false)
		from codegraph_attempts where run_id = $1 and attempt_number = 2 and job_created_at is not null and finished_at is null`,
		f.request.RunID).Scan(&nextUID, &terminal)
	if err != nil || nextUID != s5ManagerNextUID || terminal {
		f.t.Fatalf("retry did not admit exactly one new running Job: uid=%q terminal=%t error=%v", nextUID, terminal, err)
	}
}

func (f *s5ManagerRig) expectRetainedError(err error, explanation string) {
	f.t.Helper()
	if err == nil || !strings.Contains(err.Error(), explanation) {
		f.t.Fatalf("scheduler error = %v, want %q", err, explanation)
	}
}

type s5ManagerReply string

const (
	s5ManagerUnboundRunning  s5ManagerReply = "unbound-running"
	s5ManagerUnboundTerminal s5ManagerReply = "unbound-terminal"
	s5ManagerBoundRunning    s5ManagerReply = "bound-matching-running"
	s5ManagerBoundTerminal   s5ManagerReply = "bound-matching-terminal"
	s5ManagerEmptyUID        s5ManagerReply = "empty-uid"
	s5ManagerDifferentUID    s5ManagerReply = "different-uid"
	s5ManagerSpecMismatch    s5ManagerReply = "matching-owner-with-wrong-spec"
	s5ManagerMissing         s5ManagerReply = "confirmed-missing"
	s5ManagerRefused         s5ManagerReply = "refused-or-failed-read"
)

func (f *s5ManagerRig) reply(verb string, reply s5ManagerReply) s5ManagerStep {
	step := s5ManagerStep{verb: verb}
	switch reply {
	case s5ManagerUnboundRunning, s5ManagerBoundRunning:
		step.job = f.job(s5ManagerOriginalUID, false, "101")
	case s5ManagerUnboundTerminal, s5ManagerBoundTerminal:
		step.job = f.job(s5ManagerOriginalUID, true, "101")
	case s5ManagerEmptyUID:
		step.job = f.job("", true, "101")
	case s5ManagerDifferentUID:
		step.job = f.job(s5ManagerForeignUID, true, "101")
	case s5ManagerSpecMismatch:
		step.job = f.wrongSpec("101")
	case s5ManagerMissing:
		step.status = http.StatusNotFound
	case s5ManagerRefused:
		step.status = http.StatusForbidden
	default:
		f.t.Fatalf("unknown manager reply %q", reply)
	}
	if verb == http.MethodPost && step.status == 0 {
		step.status = http.StatusCreated
	}
	return step
}

func TestCodegraphRetirementLifecycleManager(t *testing.T) {
	for _, origin := range []string{
		"create-success", "alreadyexists-adoption", "direct-reconciliation-adoption", "recorded-mismatch-recheck", "historical-closure-recheck",
	} {
		for _, reply := range []s5ManagerReply{
			s5ManagerUnboundRunning, s5ManagerUnboundTerminal, s5ManagerBoundRunning, s5ManagerBoundTerminal, s5ManagerEmptyUID,
			s5ManagerDifferentUID, s5ManagerSpecMismatch, s5ManagerMissing, s5ManagerRefused,
		} {
			t.Run(origin+"/"+string(reply), func(t *testing.T) {
				switch origin {
				case "create-success", "alreadyexists-adoption":
					s5ManagerCreationCase(t, origin == "alreadyexists-adoption", reply)
				case "direct-reconciliation-adoption":
					s5ManagerOpenCase(t, reply)
				case "recorded-mismatch-recheck":
					s5ManagerRecordedCase(t, reply)
				case "historical-closure-recheck":
					s5ManagerHistoricalCase(t, reply)
				default:
					t.Fatalf("unknown manager origin %q", origin)
				}
			})
		}
	}
}

func s5ManagerCreationCase(t *testing.T, replay bool, reply s5ManagerReply) {
	bound := reply == s5ManagerBoundRunning || reply == s5ManagerBoundTerminal || reply == s5ManagerDifferentUID
	f := newS5ManagerRig(t, s5ManagerSetup{bound: bound, intent: replay})
	response := f.reply(http.MethodPost, reply)
	post := []s5ManagerStep{response}
	if replay {
		post = []s5ManagerStep{{verb: http.MethodPost, status: http.StatusConflict}, f.reply(http.MethodGet, reply)}
	}
	if bound {
		f.ports.allowUnprovedScan = true
		err := f.tick(s5ManagerStep{verb: "LIST"}, f.reply(http.MethodGet, s5ManagerMissing))
		if !errors.Is(err, s5ManagerScanError) {
			t.Fatalf("admitted attempt did not take receipt recovery at the missing-Job create guard: %v", err)
		}
		f.checkObservations("adopt/missing")
		f.expectReads(1, 0)
		f.expectState(f.before)
		f.ports.observations = nil
		err = f.manager(post, func() error {
			_, err := f.ports.CreateJob(t.Context(), f.request, func() error { return nil })
			return err
		})
		switch reply {
		case s5ManagerBoundRunning:
			f.checkObservations("create/running")
		case s5ManagerBoundTerminal:
			f.checkObservations("create/terminal")
		case s5ManagerDifferentUID:
			f.checkObservations("create/refused")
			if !errors.Is(err, codegraphsched.ErrJobRefused) {
				t.Fatalf("Create accepted replacement UID: %v", err)
			}
		}
		f.expectState(f.before)
		return
	}
	steps := append([]s5ManagerStep{{verb: "LIST"}, f.reply(http.MethodGet, s5ManagerMissing)}, post...)
	if reply == s5ManagerSpecMismatch {
		steps = append(steps, f.reply(http.MethodGet, s5ManagerRefused))
	}
	err := f.tick(steps...)
	want := f.before
	want.intent = &f.now
	s5ManagerCheckOpenReply(f, "create", reply, want, err, replay)
}

func s5ManagerOpenCase(t *testing.T, reply s5ManagerReply) {
	bound := reply == s5ManagerBoundRunning || reply == s5ManagerBoundTerminal || reply == s5ManagerDifferentUID
	f := newS5ManagerRig(t, s5ManagerSetup{bound: bound, expired: reply == s5ManagerMissing})
	if reply == s5ManagerMissing {
		f.ports.allowUnboundScan = true
		f.ports.proveAbsence = true
	}
	steps := []s5ManagerStep{{verb: "LIST"}, f.reply(http.MethodGet, reply)}
	if reply == s5ManagerSpecMismatch {
		steps = append(steps, f.reply(http.MethodGet, s5ManagerRefused))
	}
	err := f.tick(steps...)
	s5ManagerCheckOpenReply(f, "adopt", reply, f.before, err, false)
	if reply == s5ManagerUnboundTerminal {
		f.ports.proveAbsence = true
		err = f.tick(s5ManagerStep{verb: "LIST"})
		if err != nil {
			t.Fatal(err)
		}
		f.checkObservations()
		f.expectReads(1, 0)
		want := f.before
		want.request.JobUID, want.created, want.terminal = s5ManagerOriginalUID, &f.now, true
		want.finished, want.next, want.outcome, want.runOutcome = &f.now, f.now.Add(time.Minute), "no result", "no result"
		f.expectState(want)
	}
}

func s5ManagerCheckOpenReply(f *s5ManagerRig, origin string, reply s5ManagerReply, want s5ManagerState, tickErr error, replay bool) {
	f.t.Helper()
	var observations []string
	if origin == "create" {
		observations = append(observations, "adopt/missing")
	}
	scans := 0
	switch reply {
	case s5ManagerUnboundRunning, s5ManagerBoundRunning:
		observations = append(observations, origin+"/running")
		want.request.JobUID = s5ManagerOriginalUID
		if want.created == nil {
			want.created = &f.now
		}
		if tickErr != nil {
			f.t.Fatal(tickErr)
		}
	case s5ManagerUnboundTerminal, s5ManagerBoundTerminal:
		observations = append(observations, origin+"/terminal")
		want.request.JobUID, want.terminal, scans = s5ManagerOriginalUID, true, 1
		if want.created == nil {
			want.created = &f.now
		}
		if !errors.Is(tickErr, s5ManagerScanError) {
			f.t.Fatalf("terminal observation did not reach the failing receipt scan: %v", tickErr)
		}
	case s5ManagerEmptyUID:
		observations = append(observations, origin+"/empty-uid")
		f.expectRetainedError(tickErr, "without a UID")
	case s5ManagerDifferentUID:
		observations = append(observations, origin+"/refused")
		if !errors.Is(tickErr, codegraphsched.ErrJobRefused) {
			f.t.Fatalf("scheduler accepted a different UID: %v", tickErr)
		}
	case s5ManagerSpecMismatch:
		observations = append(observations, origin+"/mismatch", "adopt/forbidden")
		var audit *codegraphsched.JobSpecMismatch
		if !errors.As(tickErr, &audit) || !apierrors.IsForbidden(tickErr) {
			f.t.Fatalf("scheduler did not return the original mismatch and refused recheck: %v", tickErr)
		}
		want.request.JobUID, want.request.JobMismatch = s5ManagerOriginalUID, audit
	case s5ManagerMissing:
		switch {
		case origin == "adopt":
			observations = append(observations, "adopt/missing")
			scans = 1
			f.expectRetainedError(tickErr, "no confirmed terminal evidence")
		case replay:
			observations = append(observations, "create/missing")
			if !errors.Is(tickErr, codegraphsched.ErrJobMissing) {
				f.t.Fatalf("AlreadyExists followed by GET 404 was not confirmed missing: %v", tickErr)
			}
		default:
			observations = append(observations, "create/http-not-found")
			if !apierrors.IsNotFound(tickErr) || errors.Is(tickErr, codegraphsched.ErrJobMissing) {
				f.t.Fatalf("failed POST was classified as confirmed Job absence: %v", tickErr)
			}
		}
	case s5ManagerRefused:
		observations = append(observations, origin+"/forbidden")
		if !apierrors.IsForbidden(tickErr) {
			f.t.Fatalf("scheduler did not return the manager refusal: %v", tickErr)
		}
	default:
		f.t.Fatalf("unknown open reply %q", reply)
	}
	f.checkObservations(observations...)
	f.expectReads(scans, 0)
	f.expectState(want)
}

func s5ManagerRecordedCase(t *testing.T, reply s5ManagerReply) {
	unbound := reply == s5ManagerUnboundRunning || reply == s5ManagerUnboundTerminal
	f := newS5ManagerRig(t, s5ManagerSetup{bound: !unbound, mismatch: true, invalidAudit: unbound})
	get := f.reply(http.MethodGet, reply)
	if unbound {
		err := f.tick(s5ManagerStep{verb: "LIST", job: get.job})
		f.expectRetainedError(err, "without a UID")
		f.checkObservations()
		f.expectReads(0, 0)
		f.expectState(f.before)
		return
	}
	steps := []s5ManagerStep{{verb: "LIST"}, get}
	if reply == s5ManagerSpecMismatch {
		steps = append(steps, s5ManagerStep{verb: http.MethodGet, job: f.wrongSpec("102")}, s5ManagerStep{verb: http.MethodDelete, status: http.StatusAccepted})
	}
	err := f.tick(steps...)
	want := f.before
	scans := 0
	switch reply {
	case s5ManagerBoundRunning:
		f.checkObservations("adopt/running")
		if err != nil {
			t.Fatal(err)
		}
	case s5ManagerBoundTerminal:
		f.checkObservations("adopt/terminal")
		want.terminal, scans = true, 1
		if !errors.Is(err, s5ManagerScanError) {
			t.Fatalf("restored original terminal Job did not reach receipt scan: %v", err)
		}
	case s5ManagerEmptyUID, s5ManagerDifferentUID:
		f.checkObservations("adopt/refused")
		if !errors.Is(err, codegraphsched.ErrJobRefused) {
			t.Fatalf("recorded mismatch accepted an invalid UID: %v", err)
		}
	case s5ManagerRefused:
		f.checkObservations("adopt/forbidden")
		if !apierrors.IsForbidden(err) {
			t.Fatalf("recorded mismatch lost manager refusal: %v", err)
		}
	case s5ManagerSpecMismatch, s5ManagerMissing:
		if reply == s5ManagerSpecMismatch {
			f.checkObservations("adopt/mismatch", "recheck/deleted")
		} else {
			f.checkObservations("adopt/missing")
		}
		if err != nil {
			t.Fatal(err)
		}
		f.expectReads(0, 0)
		f.expectRetry(want)
		return
	default:
		t.Fatalf("unknown recorded mismatch reply %q", reply)
	}
	f.expectReads(scans, 0)
	f.expectState(want)
}

func s5ManagerHistoricalCase(t *testing.T, reply s5ManagerReply) {
	unbound := reply == s5ManagerUnboundRunning || reply == s5ManagerUnboundTerminal
	f := newS5ManagerRig(t, s5ManagerSetup{bound: !unbound, historical: true})
	get := f.reply(http.MethodGet, reply)
	steps := []s5ManagerStep{{verb: "LIST", job: get.job}}
	if !unbound {
		steps = append(steps, get)
	}
	if reply == s5ManagerBoundTerminal {
		steps = append(steps, s5ManagerStep{verb: http.MethodPost, status: http.StatusCreated, kind: codegraphsched.KindRetire, attempt: 1})
	}
	err := f.tick(steps...)
	want := f.before
	switch reply {
	case s5ManagerUnboundRunning, s5ManagerUnboundTerminal:
		f.checkObservations()
		f.expectRetainedError(err, "has no recorded UID or seal")
	case s5ManagerBoundRunning:
		f.checkObservations("adopt/running")
		f.expectRetainedError(err, "no confirmed terminal evidence")
	case s5ManagerBoundTerminal:
		f.checkObservations("adopt/terminal", "create/next-running")
		if err != nil {
			t.Fatal(err)
		}
		want.terminal, want.retirements = true, 1
	case s5ManagerEmptyUID, s5ManagerDifferentUID:
		f.checkObservations("adopt/refused")
		if !errors.Is(err, codegraphsched.ErrJobRefused) {
			t.Fatalf("historical recheck accepted an invalid UID: %v", err)
		}
	case s5ManagerSpecMismatch:
		f.checkObservations("adopt/mismatch")
		var mismatch *codegraphsched.JobSpecMismatch
		if !errors.As(err, &mismatch) {
			t.Fatalf("historical recheck did not refuse mismatched spec: %v", err)
		}
	case s5ManagerMissing:
		f.checkObservations("adopt/missing")
		if !errors.Is(err, codegraphsched.ErrJobMissing) {
			t.Fatalf("historical recheck lost confirmed absence: %v", err)
		}
	case s5ManagerRefused:
		f.checkObservations("adopt/forbidden")
		if !apierrors.IsForbidden(err) {
			t.Fatalf("historical recheck lost manager refusal: %v", err)
		}
	default:
		t.Fatalf("unknown historical reply %q", reply)
	}
	f.expectReads(0, 0)
	f.expectState(want)
}

func TestCodegraphRetirementLifecycleMismatch(t *testing.T) {
	for _, row := range []struct {
		name             string
		retired, pending bool
	}{
		{"active-no-pending-result", false, false},
		{"active-pending-result-saved", false, true},
		{"retired-no-pending-result", true, false},
		{"retired-pending-result-saved", true, true},
	} {
		for _, outcome := range []string{
			"restored-exact-running-job", "restored-exact-terminal-job", "different-uid", "empty-uid", "ownership-or-verification-refused",
			"exact-guarded-delete-accepted", "confirmed-original-absence", "list-present-recheck-absent", "delete-conflict", "delete-refused-or-unknown",
		} {
			t.Run(row.name+"/"+outcome, func(t *testing.T) {
				f := newS5ManagerRig(t, s5ManagerSetup{bound: true, mismatch: true, retired: row.retired, pending: row.pending})
				s5ManagerDeletionCase(f, outcome, row.retired, row.pending)
			})
		}
	}
}

func s5ManagerDeletionCase(f *s5ManagerRig, outcome string, retired, pending bool) {
	f.t.Helper()
	list := s5ManagerStep{verb: "LIST"}
	first := s5ManagerStep{verb: http.MethodGet, job: f.wrongSpec("101")}
	recheck := s5ManagerStep{verb: http.MethodGet, job: f.wrongSpec("102")}
	var deleteStatus int
	switch outcome {
	case "restored-exact-running-job":
		recheck.job = f.job(s5ManagerOriginalUID, false, "102")
	case "restored-exact-terminal-job":
		recheck.job = f.job(s5ManagerOriginalUID, true, "102")
	case "different-uid":
		recheck.job = f.job(s5ManagerForeignUID, true, "102")
	case "empty-uid":
		recheck.job = f.job("", true, "102")
	case "ownership-or-verification-refused":
		recheck.job.Spec.Template.Spec.ServiceAccountName = "some-other-owner"
	case "exact-guarded-delete-accepted":
		deleteStatus = http.StatusAccepted
	case "confirmed-original-absence":
		recheck.job, recheck.status = nil, http.StatusNotFound
	case "list-present-recheck-absent":
		list.job = f.job(s5ManagerOriginalUID, false, "100")
		recheck.job, recheck.status = nil, http.StatusNotFound
	case "delete-conflict":
		deleteStatus = http.StatusConflict
	case "delete-refused-or-unknown":
		deleteStatus = http.StatusForbidden
	default:
		f.t.Fatalf("unknown recorded mismatch deletion outcome %q", outcome)
	}
	steps := []s5ManagerStep{list, first, recheck}
	if deleteStatus != 0 {
		steps = append(steps, s5ManagerStep{verb: http.MethodDelete, status: deleteStatus})
	}
	err := f.tick(steps...)
	want := f.before
	scans, readbacks := 0, 0
	switch outcome {
	case "restored-exact-running-job":
		f.checkObservations("adopt/mismatch", "recheck/running")
		if err != nil {
			f.t.Fatal(err)
		}
	case "restored-exact-terminal-job":
		f.checkObservations("adopt/mismatch", "recheck/terminal")
		want.terminal = true
		if pending {
			f.expectRetainedError(err, "UNKNOWN: awaiting initializer index readback in [us-central1]")
			readbacks = 1
		} else {
			if !errors.Is(err, s5ManagerScanError) {
				f.t.Fatalf("restored original terminal Job did not reach receipt scan: %v", err)
			}
			scans = 1
		}
	case "different-uid", "empty-uid", "ownership-or-verification-refused":
		f.checkObservations("adopt/mismatch", "recheck/refused")
		if !errors.Is(err, codegraphsched.ErrJobRefused) {
			f.t.Fatalf("mismatch recheck did not refuse unverified identity: %v", err)
		}
	case "exact-guarded-delete-accepted", "confirmed-original-absence":
		if outcome == "exact-guarded-delete-accepted" {
			f.checkObservations("adopt/mismatch", "recheck/deleted")
		} else {
			f.checkObservations("adopt/mismatch", "recheck/missing")
		}
		if !retired {
			if err != nil {
				f.t.Fatal(err)
			}
			f.expectReads(0, 0)
			f.expectRetry(want)
			return
		}
		f.expectRetainedError(err, "no confirmed terminal evidence")
	case "list-present-recheck-absent":
		f.checkObservations("adopt/mismatch", "recheck/missing")
		if err != nil {
			f.t.Fatal(err)
		}
	case "delete-conflict":
		f.checkObservations("adopt/mismatch", "recheck/conflict")
		if !apierrors.IsConflict(err) {
			f.t.Fatalf("DELETE conflict became a scheduler decision to retry: %v", err)
		}
	case "delete-refused-or-unknown":
		f.checkObservations("adopt/mismatch", "recheck/forbidden")
		if !apierrors.IsForbidden(err) {
			f.t.Fatalf("DELETE refusal was not propagated: %v", err)
		}
		f.expectReads(0, 0)
		f.expectState(want)
		steps[len(steps)-1].status = http.StatusNotFound
		err = f.tick(steps...)
		f.checkObservations("adopt/mismatch", "recheck/http-not-found")
		if !apierrors.IsNotFound(err) || errors.Is(err, codegraphsched.ErrJobMissing) {
			f.t.Fatalf("DELETE returning 404 was treated as a confirmed absent GET: %v", err)
		}
	}
	f.expectReads(scans, readbacks)
	f.expectState(want)
}
