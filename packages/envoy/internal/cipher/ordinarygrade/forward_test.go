package ordinarygrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	fixtureRoot           = "/repos/example/grades"
	fixtureRef            = "refs/heads/runs/sample/progress"
	fixtureActivity       = fixtureRoot + "/activity?ref=" + fixtureRef + "&per_page=100"
	fixtureExactRef       = fixtureRoot + "/git/ref/heads/runs/sample/progress"
	fixtureRun            = fixtureRoot + "/actions/runs/90"
	fixtureJobs           = fixtureRun + "/attempts/2/jobs?per_page=100&page=1"
	fixtureOrigin         = fixtureRun + "/attempts/1"
	fixtureOriginJobs     = fixtureOrigin + "/jobs?per_page=100&page=1"
	fixtureInventory      = fixtureRun + "/artifacts?per_page=100&page=1"
	fixtureRetryOriginLog = fixtureRoot + "/actions/jobs/201/steps/9/logs"
	fixtureFailedGradeLog = fixtureRoot + "/actions/jobs/207/steps/9/logs"
	fixtureThirdAttempt   = fixtureRun + "/attempts/3"
	fixtureThirdJobs      = fixtureThirdAttempt + "/jobs?per_page=100&page=1"
	fixtureSecondAttempt  = fixtureRun + "/attempts/2"
	fixtureThirdPublisher = fixtureRoot + "/actions/jobs/73/steps/5/logs"
	fixtureProducer       = fixtureRoot + "/actions/jobs/71/steps/9/logs"
	fixturePublisher      = fixtureRoot + "/actions/jobs/72/steps/5/logs"
	fixtureZIP            = fixtureRoot + "/actions/artifacts/81/zip"
	fixtureCaller         = ".github/workflows/example.yml"
	fixtureProtected      = "example/protected/.github/workflows/grade.yml"
	fixtureProtectedPath  = ".github/workflows/grade.yml"
	fixtureProtectedRef   = "refs/tags/reviewed"
)

var (
	fixtureBefore        = strings.Repeat("1", 40)
	fixtureHead          = strings.Repeat("2", 40)
	fixtureWorkflow      = strings.Repeat("a", 40)
	fixtureMovedWorkflow = strings.Repeat("e", 40)
	fixtureBlob          = strings.Repeat("b", 40)
	fixtureImageDigest   = "sha256:" + strings.Repeat("c", 64)
	fixtureImage         = "example.invalid/grader@" + fixtureImageDigest
	fixtureZIPBody       = []byte("synthetic archive body")
	fixtureZIPDigest     = fmt.Sprintf("%x", sha256.Sum256(fixtureZIPBody))
	fixtureBoundary      = time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	fixtureCreated       = fixtureBoundary.Add(2 * time.Second)
	fixtureCutoff        = fixtureBoundary.Add(9 * time.Second)
	fixtureStarted       = fixtureCutoff.Add(time.Second)
)

type forwardRig struct {
	t        *testing.T
	forward  *Forward
	envelope []byte
}

func newForwardRig(t *testing.T, change func(*ForwardScope)) *forwardRig {
	t.Helper()
	scope := ForwardScope{
		AdmissionID: "admit-synthetic", ObservationID: "observe-synthetic", ExperimentID: "sample",
		Repository: "example/grades", RepositoryID: 42, Ref: fixtureRef,
		WorkflowID: 11, CallerPath: fixtureCaller, CallerBlob: fixtureBlob,
		ProtectedWorkflow: fixtureProtected, ProtectedWorkflowRef: fixtureProtectedRef, WorkflowSHA: fixtureWorkflow,
		Cutoff: fixtureCutoff, Boundary: ForwardPush{ID: "100", Before: strings.Repeat("0", 40), After: fixtureBefore,
			Type: "branch_creation", At: fixtureBoundary}, BoundaryPosition: 1,
		VerifiedCallerRevisions: map[string]string{fixtureHead: fixtureBlob},
		GradingImages:           []string{fixtureImage}, CopyLayout: "shared-v1", CopyBucket: "example-copies",
	}
	if change != nil {
		change(&scope)
	}
	f, err := NewForward(scope)
	if err != nil {
		t.Fatal(err)
	}
	return &forwardRig{t: t, forward: f, envelope: f.InitialEnvelope()}
}

func fixtureRequest(target string) ForwardRequest {
	return ForwardRequest{AdmissionID: "admit-synthetic", ObservationID: "observe-synthetic", Method: "GET", Target: target, StartedAt: fixtureStarted}
}

func (r *forwardRig) request(target string) ForwardRequest {
	req := fixtureRequest(target)
	req.StartedAt = r.forward.scope.Cutoff.Add(time.Second)
	return req
}

func (r *forwardRig) permit(target string) ForwardPermit {
	r.t.Helper()
	p, err := r.forward.Authorize(r.envelope, r.request(target))
	if err != nil {
		r.t.Fatalf("authorize %s: %v", target, err)
	}
	return p
}

func (r *forwardRig) deny(target string) {
	r.t.Helper()
	if _, err := r.forward.Authorize(r.envelope, r.request(target)); !errors.Is(err, ErrForwardDenied) {
		r.t.Fatalf("authorize %s = %v, want refusal", target, err)
	}
}

func forwardJSON(value any) ForwardResponse {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return ForwardResponse{Status: 200, Body: data}
}

func (r *forwardRig) record(target string, response ForwardResponse) ForwardResponse {
	r.t.Helper()
	next, safe, err := r.forward.Observe(r.envelope, r.permit(target), response)
	if err != nil {
		r.t.Fatalf("observe %s: %v", target, err)
	}
	r.envelope = next
	return safe
}

func fixtureActivityRow(id int, before, after, kind string, at time.Time) map[string]any {
	return map[string]any{"id": id, "ref": fixtureRef, "before": before, "after": after, "activity_type": kind, "timestamp": at}
}

func fixtureTipRow() map[string]any {
	return fixtureActivityRow(101, fixtureBefore, fixtureHead, "push", fixtureBoundary.Add(time.Second))
}

func fixtureBoundaryRow() map[string]any {
	return fixtureActivityRow(100, strings.Repeat("0", 40), fixtureBefore, "branch_creation", fixtureBoundary)
}

func fixtureHint() ForwardRunHint {
	return ForwardRunHint{RunID: 90, Attempt: 2, RepositoryID: 42, Ref: fixtureRef, Revision: fixtureHead,
		WorkflowID: 11, Path: fixtureCaller, CreatedAt: fixtureCreated}
}

func (r *forwardRig) initialActivity() {
	r.t.Helper()
	r.record(fixtureActivity, forwardJSON([]any{fixtureTipRow(), fixtureBoundaryRow()}))
}

// recordFeed records the broker's runs feed as its runs read does: the target activity that
// RunHintLookup names, whose runs exact GitHub discovery then finds. After the activity closes, it
// closes the feed.
func (r *forwardRig) recordFeed() {
	r.t.Helper()
	target, err := r.forward.RunHintLookup(r.envelope, r.forward.scope.Boundary.At, r.forward.scope.Cutoff)
	if err != nil {
		r.t.Fatalf("run lookup: %v", err)
	}
	next, err := r.forward.RecordMissingRun(r.envelope, target)
	if err != nil {
		r.t.Fatalf("record the runs feed for activity %q: %v", target, err)
	}
	r.envelope = next
}

// discoveryTarget records the runs feed and returns GitHub's discovery query for its activity.
func (r *forwardRig) discoveryTarget() string {
	r.t.Helper()
	r.recordFeed()
	target, err := r.forward.DiscoveryTarget(r.envelope)
	if err != nil {
		r.t.Fatalf("discovery target: %v", err)
	}
	return target
}

// discover answers the discovery query with GitHub's list of runs.
func (r *forwardRig) discover(runs ...any) {
	r.t.Helper()
	r.record(r.discoveryTarget(), fixtureList("workflow_runs", runs...))
}

// refuseDiscovery answers the discovery query with a list that is not the activity's runs alone.
func (r *forwardRig) refuseDiscovery(runs ...any) {
	r.t.Helper()
	r.rejectResponse(r.discoveryTarget(), fixtureList("workflow_runs", runs...))
}

// fixtureOtherRun is the second attempt of run id, numbered number, for revision head created at created.
func fixtureOtherRun(id, number int, head string, created time.Time) map[string]any {
	run := fixtureRunBody(2)
	run["id"], run["run_number"], run["head_sha"], run["created_at"] = id, number, head, created
	return run
}

func fixtureAttemptStart(attempt int) time.Time {
	return fixtureCreated.Add(time.Duration(attempt-1) * 3 * time.Second)
}

func fixtureRunBody(attempt int) map[string]any {
	repo := map[string]any{"id": 42, "full_name": "example/grades"}
	return map[string]any{"id": 90, "run_number": 23, "run_attempt": attempt, "workflow_id": 11,
		"path": fixtureCaller, "head_branch": "runs/sample/progress", "head_sha": fixtureHead, "event": "push",
		"created_at": fixtureCreated, "repository": repo, "head_repository": repo, "status": "completed",
		"run_started_at": fixtureAttemptStart(attempt),
		"conclusion":     "success", "referenced_workflows": []any{map[string]any{
			"path": fixtureProtected + "@reviewed", "ref": fixtureProtectedRef, "sha": fixtureWorkflow,
		}}}
}

func fixtureRunWithWorkflowSHA(attempt int, sha string) map[string]any {
	run := fixtureRunBody(attempt)
	run["referenced_workflows"].([]any)[0].(map[string]any)["sha"] = sha
	return run
}

func fixtureStep(number int, name string) map[string]any {
	return map[string]any{"number": number, "name": name, "status": "completed", "conclusion": "success"}
}

func fixtureJob(id, attempt int, name string, steps ...map[string]any) map[string]any {
	start := fixtureAttemptStart(attempt)
	return map[string]any{"id": id, "run_id": 90, "run_attempt": attempt, "head_sha": fixtureHead,
		"name": name, "status": "completed", "conclusion": "success", "steps": steps,
		"started_at": start, "completed_at": start.Add(time.Second),
		"check_run_url": fmt.Sprintf("https://api.github.com/repositories/42/check-runs/%d", id+100)}
}

func fixtureMerge(attempt int) map[string]any {
	return fixtureMergeFor(71, attempt)
}

func fixtureMergeFor(id, attempt int) map[string]any {
	return fixtureJob(id, attempt, "grade / merge", fixtureStep(8, "Upload the grading result"),
		fixtureStep(9, "Bind the uploaded grading result 81 sha256:"+fixtureZIPDigest))
}

func fixtureBinding(attempt int) map[string]any {
	return map[string]any{"repository_id": 42, "ref": fixtureRef, "revision": fixtureHead, "run_id": 90,
		"workflow_path": fixtureProtectedPath, "workflow_sha": fixtureWorkflow, "producer_attempt": attempt,
		"check_run_id": 171, "artifact_id": 81, "artifact_zip_sha256": fixtureZIPDigest, "grading_image": fixtureImage,
		"grading_image_digest": fixtureImageDigest, "result_tar_sha256": strings.Repeat("d", 64)}
}

func fixtureLog(marker string, payload map[string]any) ForwardResponse {
	data := forwardJSON(payload).Body
	return ForwardResponse{Status: 200, Body: []byte("2026-01-01T00:00:08.1234567Z " + marker + "=" + string(data) + "\n")}
}

func fixtureList(field string, rows ...any) ForwardResponse {
	return forwardJSON(map[string]any{"total_count": len(rows), field: rows})
}

func (r *forwardRig) currentRun() {
	r.t.Helper()
	r.initialActivity()
	r.discover(fixtureRunBody(2))
	r.record(fixtureRun, forwardJSON(fixtureRunBody(2)))
}

func TestForwardActiveGradingOnlyAdmitsExactAttemptJobs(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"queued", "in_progress"} {
		t.Run(status, func(t *testing.T) {
			r := newForwardRig(t, nil)
			r.initialActivity()
			run := fixtureRunBody(2)
			run["status"], run["conclusion"] = status, nil
			r.discover(run)
			r.record(fixtureRun, forwardJSON(run))
			r.deny(fixtureOriginJobs)
			r.deny(fixtureInventory)
			active := fixtureJob(71, 2, "grade / merge")
			active["status"], active["conclusion"], active["steps"] = status, nil, []any{}
			active["completed_at"] = nil
			r.record(fixtureJobs, fixtureList("jobs", active))
			r.deny(fixtureProducer)
			r.deny(fixtureZIP)
		})
	}
	t.Run("completed merge still has no artifact scope while the run is active", func(t *testing.T) {
		r := newForwardRig(t, nil)
		r.initialActivity()
		run := fixtureRunBody(2)
		run["status"], run["conclusion"] = "in_progress", nil
		r.discover(run)
		r.record(fixtureRun, forwardJSON(run))
		r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
		r.deny(fixtureProducer)
		r.deny(fixtureInventory)
	})
	t.Run("unproved reusable workflow", func(t *testing.T) {
		r := newForwardRig(t, nil)
		r.initialActivity()
		run := fixtureRunBody(2)
		run["status"], run["conclusion"] = "queued", nil
		delete(run, "referenced_workflows")
		r.discover(run)
		r.record(fixtureRun, forwardJSON(run))
		r.deny(fixtureJobs)
	})
}

func TestForwardCrossedScopeAndUnobservedCursors(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	for _, target := range []string{
		"/repos/example/sibling/activity?ref=" + fixtureRef + "&per_page=100",
		fixtureRoot + "/git/ref/heads/runs/sibling/progress",
		fixtureActivity + "&after=invented", fixtureActivity + "&activity_type=push",
		fixtureActivity + "&ref=" + fixtureRef, fixtureActivity + "&app=any",
		fixtureRoot + "/actions/artifacts/81", fixtureRoot + "/actions/../activity",
		fixtureRoot + "/%61ctivity?ref=" + fixtureRef + "&per_page=100", fixtureRun + "?",
		"https://api.github.com" + fixtureActivity, "//api.github.com" + fixtureActivity,
	} {
		r.deny(target)
	}
	for _, change := range []func(*ForwardRequest){
		func(q *ForwardRequest) { q.ObservationID = "another" },
		func(q *ForwardRequest) { q.AdmissionID = "another" },
		func(q *ForwardRequest) { q.StartedAt = fixtureCutoff.Add(-time.Second) },
		func(q *ForwardRequest) { q.Method = "HEAD" },
	} {
		q := fixtureRequest(fixtureActivity)
		change(&q)
		if _, err := r.forward.Authorize(r.envelope, q); !errors.Is(err, ErrForwardDenied) {
			t.Fatalf("crossed request %+v: %v", q, err)
		}
	}
	first := forwardJSON([]any{fixtureTipRow()})
	first.Header = http.Header{"Link": {`<https://api.github.com/repositories/42/activity?ref=refs%2Fheads%2Fruns%2Fsample%2Fprogress&per_page=100&after=seen%2Bcursor>; rel="next"`}}
	r.record(fixtureActivity, first)
	if got := r.permit(fixtureActivity + "&after=seen%2Bcursor").Target(); !strings.HasSuffix(got, "&after=seen%2Bcursor") {
		t.Fatalf("canonical next target = %q", got)
	}
	r.deny(fixtureActivity + "&after=seen+cursor")
	other := newForwardRig(t, func(s *ForwardScope) { s.ObservationID = "another" })
	q := fixtureRequest(fixtureActivity + "&after=seen%2Bcursor")
	q.ObservationID = "another"
	if _, err := other.forward.Authorize(r.envelope, q); !errors.Is(err, ErrForwardDenied) {
		t.Fatalf("crossed stored cursor: %v", err)
	}
	r.record(fixtureActivity+"&after=seen%2Bcursor", forwardJSON([]any{fixtureBoundaryRow()}))
	r.deny(fixtureActivity + "&after=seen%2Bcursor")
}

// A forwarded target names the admitted repository, and the broker sends every permitted read to
// that repository alone. A request target with no repository in its path is refused only by the
// prefix check in Authorize. A target under another repository, or under the numeric repository
// route, fails that check too, and without it would still match no route the broker forwards.
// Whatever the request names, Authorize builds the permit's upstream target under the admitted
// repository, which the literal targets below pin.
func TestForwardRefusesATargetOutsideTheAdmittedRepository(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	outside := func(target string) []string {
		route := strings.TrimPrefix(target, fixtureRoot)
		return []string{route, "/repos/example/sibling" + route, "/repositories/42" + route}
	}
	for _, target := range outside(fixtureActivity) {
		r.deny(target)
	}
	const activity = "/repos/example/grades/activity?ref=refs/heads/runs/sample/progress&per_page=100"
	if got := r.permit(fixtureActivity).Target(); got != activity {
		t.Fatalf("activity permit target = %q, want %q", got, activity)
	}
	r.currentRun()
	for _, target := range outside(fixtureJobs) {
		r.deny(target)
	}
	const jobs = "/repos/example/grades/actions/runs/90/attempts/2/jobs?per_page=100&page=1"
	if got := r.permit(fixtureJobs).Target(); got != jobs {
		t.Fatalf("jobs permit target = %q, want %q", got, jobs)
	}
	r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
	for _, target := range outside(fixtureProducer) {
		r.deny(target)
	}
	const producer = "/repos/example/grades/actions/jobs/71/steps/9/logs"
	if got := r.permit(fixtureProducer).Target(); got != producer {
		t.Fatalf("producer log permit target = %q, want %q", got, producer)
	}
}

func TestForwardActivityReturnsOnlyRowsInTheObservationWindow(t *testing.T) {
	t.Parallel()
	at := fixtureBoundary.Add(time.Second)
	link := forwardNextLink(fixtureActivity + "&after=older")
	for _, tc := range []struct {
		name      string
		paginated bool
	}{
		{"boundary and older row on the same page", false},
		{"older row on the next page", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newForwardRig(t, func(scope *ForwardScope) {
				scope.Boundary = ForwardPush{ID: "101", Before: fixtureBefore, After: fixtureHead, Type: "push", At: at}
				scope.BoundaryPosition = 2
			})
			first := forwardJSON([]any{fixtureTipRow(), fixtureBoundaryRow()})
			if tc.paginated {
				first = forwardJSON([]any{fixtureTipRow()})
			}
			first.Header = http.Header{"Link": {link}}
			assertPage := func(target string, upstream ForwardResponse, wantIDs []int, wantLink bool) {
				t.Helper()
				safe := r.record(target, upstream)
				var rows []struct{ ID int }
				if err := json.Unmarshal(safe.Body, &rows); err != nil {
					t.Fatalf("activity response = %s: %v", safe.Body, err)
				}
				gotIDs := make([]int, 0, len(rows))
				for _, row := range rows {
					gotIDs = append(gotIDs, row.ID)
				}
				if !slices.Equal(gotIDs, wantIDs) || (safe.Header.Get("Link") != "") != wantLink {
					t.Fatalf("activity response = %s, Link %q; want IDs %v, next %t", safe.Body, safe.Header.Get("Link"), wantIDs, wantLink)
				}
			}
			assertPage(fixtureActivity, first, []int{101}, tc.paginated)
			if tc.paginated {
				older := forwardJSON([]any{fixtureBoundaryRow()})
				older.Header = http.Header{"Link": {forwardNextLink(fixtureActivity + "&after=even-older")}}
				assertPage(fixtureActivity+"&after=older", older, nil, false)
			}
			r.record(fixtureExactRef, fixtureRefResponse(fixtureRef, fixtureHead))
			assertPage(fixtureActivity, first, []int{101}, tc.paginated)
			if _, err := r.forward.Continuation(r.envelope); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestForwardRejectsInvalidActivityEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body any
		link string
	}{
		{"empty", []any{}, ""},
		{"crossed ref link", []any{fixtureTipRow()}, `<https://api.github.com/repositories/42/activity?ref=refs/heads/other&per_page=100&after=x>; rel="next"`},
		{"crossed numeric repository", []any{fixtureTipRow()}, `<https://api.github.com/repositories/743/activity?ref=` + fixtureRef + `&per_page=100&after=x>; rel="next"`},
		{"duplicate cursor", []any{fixtureTipRow()}, `<https://api.github.com/repositories/42/activity?ref=` + fixtureRef + `&per_page=100&after=x&after=y>; rel="next"`},
		{"no boundary", []any{fixtureTipRow()}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newForwardRig(t, nil)
			response := forwardJSON(tc.body)
			if tc.link != "" {
				response.Header = http.Header{"Link": {tc.link}}
			}
			if _, _, err := r.forward.Observe(r.envelope, r.permit(fixtureActivity), response); !errors.Is(err, ErrForwardUnknown) {
				t.Fatalf("invalid enumeration: %v", err)
			}
			r.deny(fixtureActivity + "&after=x")
		})
	}
}

func TestForwardAuthorizesOnlyTheBoundProducerZIP(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	for _, target := range []string{fixtureRun, fixtureJobs, fixtureProducer, fixtureInventory, fixtureZIP} {
		r.deny(target)
	}
	r.currentRun()
	r.deny(fixtureRun + "/attempts/3/jobs?per_page=100&page=1")
	r.deny(fixtureRun + "/attempts/2/jobs?per_page=100&page=2")
	r.deny(fixtureOrigin)
	r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
	r.deny(fixtureRoot + "/actions/jobs/71/steps/8/logs")
	r.deny(fixtureRoot + "/actions/jobs/171/steps/9/logs")
	r.deny(fixtureInventory)
	if limit := r.permit(fixtureProducer).ResponseLimit(); limit != 256<<10 {
		t.Fatalf("protected log response limit = %d bytes, want 256 KiB", limit)
	}
	r.record(fixtureProducer, fixtureLog("ordinary_grade.producer", fixtureBinding(2)))
	r.deny(fixtureZIP)
	artifact := map[string]any{"id": 81, "expired": false, "digest": "sha256:" + fixtureZIPDigest}
	nonproducer := map[string]any{"id": 82, "expired": false, "digest": "sha256:" + fixtureZIPDigest}
	r.record(fixtureInventory, fixtureList("artifacts", nonproducer, artifact))
	r.deny(fixtureRoot + "/actions/artifacts/82/zip")
	r.deny(fixtureRoot + "/actions/artifacts/83/zip")
	if limit := r.permit(fixtureZIP).ResponseLimit(); limit != 32<<20 {
		t.Fatalf("live archive response limit = %d bytes, want 32 MiB", limit)
	}
	r.record(fixtureZIP, ForwardResponse{Status: 200, Body: fixtureZIPBody})
	r.deny(fixtureZIP)
}

func TestForwardAcceptsProtectedTagAfterMove(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.initialActivity()
	run := fixtureRunWithWorkflowSHA(2, fixtureMovedWorkflow)
	run["referenced_workflows"].([]any)[0].(map[string]any)["path"] = fixtureProtected + "@" + fixtureProtectedRef
	r.discover(run)
	r.record(fixtureRun, forwardJSON(run))
	r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
	binding := fixtureBinding(2)
	binding["workflow_sha"] = fixtureMovedWorkflow
	r.record(fixtureProducer, fixtureLog("ordinary_grade.producer", binding))
	r.record(fixtureInventory, fixtureList("artifacts", map[string]any{
		"id": 81, "expired": false, "digest": "sha256:" + fixtureZIPDigest,
	}))
	r.record(fixtureZIP, ForwardResponse{Status: 200, Body: fixtureZIPBody})
}

func TestForwardProducerRejectsInstallSHAAfterTagMove(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.initialActivity()
	run := fixtureRunWithWorkflowSHA(2, fixtureMovedWorkflow)
	r.discover(run)
	r.record(fixtureRun, forwardJSON(run))
	r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
	r.rejectResponse(fixtureProducer, fixtureLog("ordinary_grade.producer", fixtureBinding(2)))
	r.deny(fixtureInventory)
}

func TestForwardRequiresCallerProofForJobsAndPinnedWorkflowForLogs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		configure func(*ForwardScope)
		patch     func(map[string]any)
	}{
		{name: "unverified caller blob", configure: func(s *ForwardScope) { delete(s.VerifiedCallerRevisions, fixtureHead) }},
		{name: "invalid workflow SHA", patch: func(run map[string]any) {
			run["referenced_workflows"].([]any)[0].(map[string]any)["sha"] = strings.Repeat("0", 40)
		}},
		{name: "wrong workflow path", patch: func(run map[string]any) {
			run["referenced_workflows"].([]any)[0].(map[string]any)["path"] = "example/protected/.github/workflows/other.yml@reviewed"
		}},
		{name: "wrong workflow repository", patch: func(run map[string]any) {
			run["referenced_workflows"].([]any)[0].(map[string]any)["path"] = "example/sibling/.github/workflows/grade.yml@reviewed"
		}},
		{name: "branch ref with matching tag suffix", patch: func(run map[string]any) {
			run["referenced_workflows"].([]any)[0].(map[string]any)["ref"] = "refs/heads/reviewed"
		}},
		{name: "direct commit reference", patch: func(run map[string]any) {
			run["referenced_workflows"].([]any)[0].(map[string]any)["path"] = fixtureProtected + "@" + fixtureWorkflow
		}},
		{name: "missing workflow evidence", patch: func(run map[string]any) {
			delete(run, "referenced_workflows")
		}},
		{name: "ambiguous workflow evidence", patch: func(run map[string]any) {
			workflows := run["referenced_workflows"].([]any)
			run["referenced_workflows"] = append(workflows, workflows[0])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newForwardRig(t, tc.configure)
			r.initialActivity()
			run := fixtureRunBody(2)
			if tc.patch != nil {
				tc.patch(run)
			}
			r.discover(run)
			r.record(fixtureRun, forwardJSON(run))
			if tc.configure != nil {
				r.deny(fixtureJobs)
				return
			}
			r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
			r.deny(fixtureProducer)
		})
	}
}

func TestForwardColdOriginChecksExplicitPublicationRecoveryWhenAvailable(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.currentRun()
	r.record(fixtureJobs, fixtureList("jobs", fixtureJob(72, 2, "grade / publish", fixtureStep(5, "Record retained grade publication"))))
	r.permit(fixtureOrigin)
	r.deny(fixtureOriginJobs)
	r.deny(fixtureProducer)
	binding := fixtureBinding(1)
	binding["workflow_sha"] = fixtureMovedWorkflow
	r.record(fixturePublisher, fixtureRecoveryLog(binding))
	r.deny(fixtureOriginJobs)
	r.record(fixtureOrigin, forwardJSON(fixtureRunWithWorkflowSHA(1, fixtureMovedWorkflow)))
	r.record(fixtureOriginJobs, fixtureList("jobs", fixtureMerge(1)))
	r.record(fixtureProducer, fixtureLog("ordinary_grade.producer", binding))
	r.permit(fixtureInventory)
}

func TestForwardColdOriginRejectsDifferentResolvedWorkflowSHA(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.currentRun()
	r.record(fixtureJobs, fixtureList("jobs", fixtureJob(72, 2, "grade / publish", fixtureStep(5, "Record retained grade publication"))))
	r.record(fixturePublisher, fixtureRecoveryLog(fixtureBinding(1)))
	r.rejectResponse(fixtureOrigin, forwardJSON(fixtureRunWithWorkflowSHA(1, fixtureMovedWorkflow)))
	r.deny(fixtureOriginJobs)
}

func newForwardRetryRig(t *testing.T, attempt int, status string) *forwardRig {
	t.Helper()
	r := newForwardRig(t, nil)
	r.initialActivity()
	run := fixtureRunBody(attempt)
	if status != "completed" {
		run["status"], run["conclusion"] = status, nil
	}
	r.discover(run)
	r.record(fixtureRun, forwardJSON(run))
	return r
}

func fixtureRetryOriginBinding() map[string]any {
	binding := fixtureBinding(1)
	binding["check_run_id"] = 301
	return binding
}

func (r *forwardRig) bindRetryOrigin() {
	r.t.Helper()
	r.deny(fixtureOriginJobs)
	r.record(fixtureOrigin, forwardJSON(fixtureRunBody(1)))
	r.record(fixtureOriginJobs, fixtureList("jobs", fixtureMergeFor(201, 1)))
	r.record(fixtureRetryOriginLog, fixtureLog("ordinary_grade.producer", fixtureRetryOriginBinding()))
}

func (r *forwardRig) readRetryOriginArchive() {
	r.t.Helper()
	r.deny(fixtureZIP)
	r.record(fixtureInventory, fixtureList("artifacts", map[string]any{
		"id": 81, "expired": false, "digest": "sha256:" + fixtureZIPDigest,
	}))
	r.record(fixtureZIP, ForwardResponse{Status: 200, Body: fixtureZIPBody})
}

func TestForwardRetryCannotHideInterveningFailedGrade(t *testing.T) {
	t.Parallel()
	for _, checkHistory := range []bool{false, true} {
		name := "cannot skip attempt two"
		if checkHistory {
			name = "returns the fresh failed job"
		}
		t.Run(name, func(t *testing.T) {
			r := newForwardRetryRig(t, 3, "completed")
			publish := fixtureJob(73, 3, "grade / publish", fixtureStep(5, "Record retained grade publication"))
			r.record(fixtureThirdJobs, fixtureList("jobs", publish))
			r.record(fixtureThirdPublisher, fixtureRecoveryLogFor(3, fixtureRetryOriginBinding()))
			if !checkHistory {
				r.deny(fixtureOrigin)
				r.deny(fixtureOriginJobs)
				r.deny(fixtureRetryOriginLog)
				r.deny(fixtureInventory)
				r.deny(fixtureZIP)
				return
			}

			r.deny(fixtureJobs)
			r.deny(fixtureRun + "/attempts/4")
			r.deny(fixtureRoot + "/actions/runs/91/attempts/2")
			attempt := fixtureRunBody(2)
			attempt["conclusion"] = "failure"
			r.record(fixtureSecondAttempt, forwardJSON(attempt))
			step := fixtureStep(4, "Merge results")
			step["conclusion"] = "failure"
			job := fixtureJob(207, 2, "grade / merge", step)
			job["conclusion"] = "failure"
			safe := r.record(fixtureJobs, fixtureList("jobs", job))
			var page struct {
				Jobs []struct {
					ID         int    `json:"id"`
					Attempt    int    `json:"run_attempt"`
					Conclusion string `json:"conclusion"`
				} `json:"jobs"`
			}
			if err := json.Unmarshal(safe.Body, &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Jobs) != 1 || page.Jobs[0].ID != 207 || page.Jobs[0].Attempt != 2 || page.Jobs[0].Conclusion != "failure" {
				t.Fatalf("failed grade evidence = %+v, want job 207 from attempt 2 with conclusion failure", page.Jobs)
			}
			r.deny(fixtureOrigin)
			r.deny(fixtureOriginJobs)
			r.deny(fixtureRetryOriginLog)
			r.deny(fixtureFailedGradeLog)
			r.deny(fixtureInventory)
			r.deny(fixtureZIP)
		})
	}
}

func TestForwardRetryCopiedMergeUsesOriginalGrade(t *testing.T) {
	t.Parallel()
	r := newForwardRetryRig(t, 2, "completed")
	copied := fixtureMergeFor(201, 1)
	copied["id"], copied["run_attempt"] = 205, 2
	publish := fixtureJob(72, 2, "grade / publish", fixtureStep(5, "Record retained grade publication"))
	r.record(fixtureJobs, fixtureList("jobs", copied, publish))
	r.record(fixturePublisher, fixtureRecoveryLog(fixtureRetryOriginBinding()))
	r.deny(fixtureRoot + "/actions/jobs/205/steps/9/logs")
	r.bindRetryOrigin()
	r.readRetryOriginArchive()
}

func TestForwardRetryClassifiesRecordedJobTimes(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/retry-job-lists.json")
	if err != nil {
		t.Fatal(err)
	}
	type recordedAttempt struct {
		RunID   int64     `json:"run_id"`
		Attempt int       `json:"run_attempt"`
		Start   time.Time `json:"run_started_at"`
		Jobs    []struct {
			ID         int64     `json:"id"`
			Attempt    int       `json:"run_attempt"`
			Status     string    `json:"status"`
			Conclusion string    `json:"conclusion"`
			Started    time.Time `json:"started_at"`
			Completed  time.Time `json:"completed_at"`
		} `json:"jobs"`
	}
	var attempts []recordedAttempt
	if err := json.Unmarshal(data, &attempts); err != nil {
		t.Fatal(err)
	}
	for _, captured := range []struct {
		runID   int64
		attempt int
		count   int
		fresh   []int64
	}{
		{52165493539, 2, 2, []int64{161325586446}},
		{52165493539, 3, 2, []int64{161343274897}},
		{52214556326, 2, 48, []int64{161483919536}},
		{52668776981, 2, 5, []int64{163023750290, 163029347278}},
	} {
		t.Run(fmt.Sprintf("%d/attempt_%d", captured.runID, captured.attempt), func(t *testing.T) {
			i := slices.IndexFunc(attempts, func(attempt recordedAttempt) bool {
				return attempt.RunID == captured.runID && attempt.Attempt == captured.attempt
			})
			if i < 0 || len(attempts[i].Jobs) != captured.count {
				t.Fatalf("fixture is missing the captured roster of %d jobs", captured.count)
			}
			attempt := attempts[i]
			for _, job := range attempt.Jobs {
				t.Run(fmt.Sprint(job.ID), func(t *testing.T) {
					r := newForwardRig(t, func(scope *ForwardScope) {
						scope.Boundary.At = attempt.Start.Add(-2 * time.Minute)
						scope.Cutoff = attempt.Start.Add(24 * time.Hour)
					})
					boundary := r.forward.scope.Boundary.At
					pushed := boundary.Add(time.Second)
					r.record(fixtureActivity, forwardJSON([]any{
						fixtureActivityRow(101, fixtureBefore, fixtureHead, "push", pushed),
						fixtureActivityRow(100, strings.Repeat("0", 40), fixtureBefore, "branch_creation", boundary),
					}))
					run := fixtureRunBody(attempt.Attempt)
					run["created_at"], run["run_started_at"] = pushed, attempt.Start
					r.discover(run)
					r.record(fixtureRun, forwardJSON(run))
					merge := fixtureMergeFor(71, job.Attempt)
					merge["id"], merge["status"], merge["conclusion"] = job.ID, job.Status, job.Conclusion
					merge["started_at"], merge["completed_at"] = job.Started, job.Completed
					merge["check_run_url"] = fmt.Sprintf("https://api.github.com/repositories/42/check-runs/%d", job.ID)
					publish := fixtureJob(72, attempt.Attempt, "grade / publish", fixtureStep(5, "Record retained grade publication"))
					publish["started_at"], publish["completed_at"] = attempt.Start.Add(time.Second), attempt.Start.Add(2*time.Second)
					target := fmt.Sprintf("%s/attempts/%d/jobs?per_page=100&page=1", fixtureRun, attempt.Attempt)
					r.record(target, fixtureList("jobs", merge, publish))
					mergeLog := fmt.Sprintf("%s/actions/jobs/%d/steps/9/logs", fixtureRoot, job.ID)
					if !slices.Contains(captured.fresh, job.ID) {
						r.deny(mergeLog)
						r.permit(fixturePublisher)
						return
					}
					r.deny(fixturePublisher)
					if job.Conclusion == "success" {
						r.permit(mergeLog)
					} else {
						r.deny(mergeLog)
					}
				})
			}
		})
	}
}

func TestForwardRetryUnreadableJobTimesCannotAuthorizeGrade(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"tied completion", "missing completion", "missing attempt start"} {
		t.Run(name, func(t *testing.T) {
			r := newForwardRig(t, nil)
			r.initialActivity()
			r.discover(fixtureRunBody(2))
			run := fixtureRunBody(2)
			merge := fixtureMergeFor(205, 2)
			switch name {
			case "tied completion":
				merge["completed_at"] = fixtureAttemptStart(2)
			case "missing completion":
				delete(merge, "completed_at")
			case "missing attempt start":
				delete(run, "run_started_at")
			}
			next, _, err := r.forward.Observe(r.envelope, r.permit(fixtureRun), forwardJSON(run))
			if len(next) == 0 || (err != nil && !errors.Is(err, ErrForwardUnknown)) {
				t.Fatalf("observe exact retry = %v", err)
			}
			r.envelope = next
			if permit, err := r.forward.Authorize(r.envelope, fixtureRequest(fixtureJobs)); err == nil {
				publish := fixtureJob(72, 2, "grade / publish", fixtureStep(5, "Record retained grade publication"))
				next, _, err := r.forward.Observe(r.envelope, permit, fixtureList("jobs", merge, publish))
				if len(next) == 0 || (err != nil && !errors.Is(err, ErrForwardUnknown)) {
					t.Fatalf("observe jobs with unreadable times = %v", err)
				}
				r.envelope = next
			} else if !errors.Is(err, ErrForwardDenied) {
				t.Fatalf("authorize jobs with unreadable times = %v", err)
			}
			r.deny(fixtureRoot + "/actions/jobs/205/steps/9/logs")
			r.deny(fixturePublisher)
			r.deny(fixtureOrigin)
			r.deny(fixtureInventory)
			r.deny(fixtureZIP)
		})
	}
}

func newTerminalPublicationRetry(t *testing.T, conclusion string) *forwardRig {
	t.Helper()
	r := newForwardRig(t, nil)
	r.initialActivity()
	run := fixtureRunBody(3)
	run["conclusion"] = conclusion
	r.discover(run)
	r.record(fixtureRun, forwardJSON(run))

	copied := fixtureMergeFor(205, 1)
	copied["run_attempt"] = 3
	step := fixtureStep(4, "Publish grading result")
	step["conclusion"] = conclusion
	publish := fixtureJob(73, 3, "grade / publish", step)
	publish["conclusion"] = conclusion
	r.record(fixtureThirdJobs, fixtureList("jobs", copied, publish))
	r.deny(fixtureThirdPublisher)
	r.deny(fixtureRoot + "/actions/jobs/205/steps/9/logs")
	return r
}

func (r *forwardRig) recordPreviousPublisherAttempt() {
	r.t.Helper()
	r.deny(fixtureOrigin)
	r.deny(fixtureOriginJobs)
	r.deny(fixtureJobs)
	r.record(fixtureSecondAttempt, forwardJSON(fixtureRunBody(2)))
	publish := fixtureJob(72, 2, "grade / publish", fixtureStep(5, "Record retained grade publication"))
	r.record(fixtureJobs, fixtureList("jobs", publish))
	r.deny(fixturePublisher)
}

func TestForwardRetryTerminalPublicationUsesOriginalLiveZIP(t *testing.T) {
	t.Parallel()
	for _, conclusion := range []string{"failure", "cancelled"} {
		t.Run(conclusion, func(t *testing.T) {
			r := newTerminalPublicationRetry(t, conclusion)
			r.deny(fixtureRetryOriginLog)
			r.deny(fixtureInventory)
			r.deny(fixtureZIP)
			r.recordPreviousPublisherAttempt()
			r.bindRetryOrigin()
			r.readRetryOriginArchive()
			r.deny(fixtureZIP)
		})
	}
}

func TestForwardRetryTerminalPublicationStopsAtFailedGrade(t *testing.T) {
	t.Parallel()
	r := newTerminalPublicationRetry(t, "failure")
	r.deny(fixtureOrigin)
	attempt := fixtureRunBody(2)
	attempt["conclusion"] = "failure"
	r.record(fixtureSecondAttempt, forwardJSON(attempt))
	step := fixtureStep(4, "Merge results")
	step["conclusion"] = "failure"
	job := fixtureJob(207, 2, "grade / merge", step)
	job["conclusion"] = "failure"
	r.record(fixtureJobs, fixtureList("jobs", job))

	r.deny(fixtureOrigin)
	r.deny(fixtureOriginJobs)
	r.deny(fixtureRetryOriginLog)
	r.deny(fixtureFailedGradeLog)
	r.deny(fixtureInventory)
	r.deny(fixtureZIP)
}

func TestForwardRetryTerminalPublicationRejectsUnverifiedFallback(t *testing.T) {
	t.Parallel()
	const otherZIP = fixtureRoot + "/actions/artifacts/82/zip"
	for _, scenario := range []string{"wrong producer binding", "expired original"} {
		t.Run(scenario, func(t *testing.T) {
			r := newTerminalPublicationRetry(t, "failure")
			r.recordPreviousPublisherAttempt()
			r.record(fixtureOrigin, forwardJSON(fixtureRunBody(1)))
			r.record(fixtureOriginJobs, fixtureList("jobs", fixtureMergeFor(201, 1)))
			binding := fixtureRetryOriginBinding()
			if scenario == "wrong producer binding" {
				binding["check_run_id"] = 305
				r.rejectResponse(fixtureRetryOriginLog, fixtureLog("ordinary_grade.producer", binding))
				r.deny(fixtureInventory)
			} else {
				r.record(fixtureRetryOriginLog, fixtureLog("ordinary_grade.producer", binding))
				r.record(fixtureInventory, fixtureList("artifacts",
					map[string]any{"id": 81, "expired": true, "digest": "sha256:" + fixtureZIPDigest},
					map[string]any{"id": 82, "expired": false, "digest": "sha256:" + fixtureZIPDigest},
				))
			}
			r.deny(fixtureZIP)
			r.deny(otherZIP)
		})
	}
}

func newActivePublicationRetry(t *testing.T) (*forwardRig, map[string]any) {
	t.Helper()
	r := newForwardRetryRig(t, 3, "in_progress")
	publish := fixtureJob(73, 3, "grade / publish")
	publish["status"], publish["conclusion"], publish["completed_at"] = "in_progress", nil, nil
	r.deny(fixtureSecondAttempt)
	r.record(fixtureThirdJobs, fixtureList("jobs", publish))
	r.deny(fixtureThirdPublisher)
	r.deny(fixtureOrigin)
	r.deny(fixtureRetryOriginLog)
	r.deny(fixtureInventory)
	r.record(fixtureSecondAttempt, forwardJSON(fixtureRunBody(2)))
	r.record(fixtureJobs, fixtureList("jobs", fixtureJob(72, 2, "grade / publish", fixtureStep(5, "Record retained grade publication"))))
	r.deny(fixturePublisher)
	r.bindRetryOrigin()
	return r, publish
}

func TestForwardRetryActivePublicationPreservesOriginalGrade(t *testing.T) {
	t.Parallel()
	r, publish := newActivePublicationRetry(t)
	r.readRetryOriginArchive()
	r.record(fixtureThirdJobs, fixtureList("jobs", publish))
	r.deny(fixtureThirdJobs)
	r.deny(fixtureOrigin)
	r.closeForwardActivity([]any{fixtureTipRow(), fixtureBoundaryRow()}, fixtureHead)
	r.closeActivePublicationRetry()
}

func (r *forwardRig) closeActivePublicationRetry() {
	r.t.Helper()
	r.recordFeed()
	run := fixtureRunBody(3)
	run["status"], run["conclusion"] = "in_progress", nil
	r.record(fixtureRun, forwardJSON(run))
}

func TestForwardRetryActivePublicationRequiresUnchangedRosterToClose(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"omitted replay", "different publisher", "new queued merge"} {
		t.Run(change, func(t *testing.T) {
			r, publish := newActivePublicationRetry(t)
			r.readRetryOriginArchive()
			rows := []any{fixtureTipRow(), fixtureBoundaryRow()}
			if change == "omitted replay" {
				r.closeForwardActivity(rows, fixtureHead)
				r.recordFeed()
			} else {
				jobs := []any{publish}
				if change == "different publisher" {
					publish["id"] = 74
				} else {
					merge := fixtureJob(207, 3, "grade / merge")
					merge["status"], merge["conclusion"], merge["completed_at"] = "queued", nil, nil
					jobs = append(jobs, merge)
				}
				r.rejectResponse(fixtureThirdJobs, fixtureList("jobs", jobs...))
				r.closeForwardActivity(rows, fixtureHead)
			}
			r.deny(fixtureRun)
		})
	}
}

func TestForwardRetryActivePublicationCanCloseAfterArchiveRefusal(t *testing.T) {
	t.Parallel()
	r, publish := newActivePublicationRetry(t)
	r.rejectResponse(fixtureInventory, ForwardResponse{Status: http.StatusNotFound})
	r.deny(fixtureZIP)
	r.record(fixtureThirdJobs, fixtureList("jobs", publish))
	r.closeForwardActivity([]any{fixtureTipRow(), fixtureBoundaryRow()}, fixtureHead)
	r.closeActivePublicationRetry()
}

func fixtureRecoveryLog(binding map[string]any) ForwardResponse {
	return fixtureRecoveryLogFor(2, binding)
}

func fixtureRecoveryLogFor(attempt int, binding map[string]any) ForwardResponse {
	return fixtureLog("ordinary_grade.publication", map[string]any{
		"mode": "recover", "publication_attempt": attempt, "experiment_id": "sample", "producer": binding,
		"bucket": "example-copies", "object": "results/example/grades/shared-v1/42/sample/" + fixtureHead + "/run-90-1.json",
		"generation": 4, "result_sha256": strings.Repeat("e", 64),
	})
}

func TestForwardDiscoveryReconstructsExactMissingPushQuery(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.initialActivity()
	const route = fixtureRoot + "/actions/workflows/11/runs?branch=runs%2Fsample%2Fprogress&event=push&created=2026-01-01T00%3A00%3A02Z..2026-01-01T00%3A00%3A10Z&per_page=100&page=1&head_sha="
	r.deny(route + fixtureHead)
	if next, err := r.forward.RecordMissingRun(r.envelope, "100"); len(next) == 0 || !errors.Is(err, ErrForwardUnknown) {
		t.Fatalf("a runs feed for the boundary instead of the target activity = %v, want evidence unknown", err)
	}
	r.recordFeed()
	discovery, err := r.forward.DiscoveryTarget(r.envelope)
	const expectedQuery = fixtureRoot + "/actions/workflows/11/runs?branch=runs%2Fsample%2Fprogress&created=2026-01-01T00%3A00%3A02Z..2026-01-01T00%3A00%3A10Z&event=push&head_sha="
	if err != nil || discovery != expectedQuery+fixtureHead+"&page=1&per_page=100" {
		t.Fatalf("discovery target = %q, %v", discovery, err)
	}
	r.deny(route + fixtureBefore)
	r.deny(route + fixtureHead + "&exclude_pull_requests=true")
	r.deny(strings.Replace(route+fixtureHead, "00%3A00%3A10Z", "00%3A00%3A11Z", 1))
	r.record(route+fixtureHead, fixtureList("workflow_runs", fixtureRunBody(2)))
	r.permit(fixtureRun)
	r.deny(fixtureJobs)
	hints, err := r.forward.RunHints(r.envelope)
	if err != nil || len(hints) != 1 || hints[0] != fixtureHint() {
		t.Fatalf("verified discovery hints = %+v, %v", hints, err)
	}
	changed := fixtureRunBody(2)
	changed["run_number"] = 24
	r.rejectResponse(fixtureRun, forwardJSON(changed))
}

func TestForwardDiscoveryDistinguishesEmptyResultsFromMissingEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		complete   bool
	}{
		{"complete", `{"total_count":0,"workflow_runs":[]}`, true},
		{"missing count", `{"workflow_runs":[]}`, false},
		{"missing results", `{"total_count":0}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newForwardRig(t, nil)
			r.initialActivity()
			r.recordFeed()
			target, err := r.forward.DiscoveryTarget(r.envelope)
			if err != nil {
				t.Fatal(err)
			}
			response := ForwardResponse{Status: http.StatusOK, Body: []byte(tc.body)}
			if !tc.complete {
				r.rejectResponse(target, response)
				return
			}
			r.record(target, response)
			r.deny(target)
			hints, err := r.forward.RunHints(r.envelope)
			if err != nil || hints == nil || len(hints) != 0 {
				t.Fatalf("verified empty discovery returned %#v, %v", hints, err)
			}
		})
	}
}

type forwardRoundTripFunc func(*http.Request) (*http.Response, error)

func (f forwardRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestForwardDownloadStripsCredentialsAndRedactsSignedURL(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.currentRun()
	r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
	p := r.permit(fixtureProducer)
	const secret = "synthetic-signed-value"
	upstream, err := http.NewRequest(http.MethodGet, "https://api.github.com"+fixtureProducer, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstream.Header.Set("Authorization", "Bearer synthetic")
	upstream.Header.Set("Proof", "synthetic")
	upstream.AddCookie(&http.Cookie{Name: "fixture", Value: "synthetic"})
	redirect := &http.Response{Request: upstream, StatusCode: 302, Header: http.Header{
		"Location":   {"https://productionresultssa4.blob.core.windows.net/actions-results/log?sig=" + secret},
		"Set-Cookie": {"unexpected=credential"}, "Proof": {"private"}, "Authorization": {"Bearer private"},
	}}
	called := 0
	transport := forwardRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		called++
		if request.Method != http.MethodGet || len(request.Header) != 0 || request.URL.Query().Get("sig") != secret {
			t.Fatal("storage request changed or acquired upstream headers")
		}
		return &http.Response{StatusCode: 200, Header: redirect.Header.Clone(), Body: io.NopCloser(strings.NewReader("binding log")), Request: request}, nil
	})
	got, err := r.forward.FollowDownload(context.Background(), p, redirect, transport)
	if err != nil || got.Status != 200 || string(got.Body) != "binding log" || called != 1 || got.Header.Get("Location") != "" || got.Header.Get("Set-Cookie") != "" {
		t.Fatalf("sanitized response = %+v, %v, storage calls %d", got, err, called)
	}
	for _, location := range []string{"http://productionresultssa4.blob.core.windows.net/actions-results/log?sig=" + secret,
		"https://productionresultssa4.blob.core.windows.net.evil.invalid/actions-results/log?sig=" + secret,
		"https://another.blob.core.windows.net/actions-results/log?sig=" + secret,
		"https://user@productionresultssa4.blob.core.windows.net/actions-results/log?sig=" + secret} {
		redirect.Header.Set("Location", location)
		_, err := r.forward.FollowDownload(context.Background(), p, redirect, transport)
		if err == nil || strings.Contains(err.Error(), secret) || called != 1 {
			t.Fatalf("unsafe redirect result: %v, storage calls %d", err, called)
		}
	}
	redirect.Header.Set("Location", "https://productionresultssa4.blob.core.windows.net/actions-results/log?sig="+secret)
	_, err = r.forward.FollowDownload(context.Background(), p, redirect, forwardRoundTripFunc(func(q *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("transport error for %s", q.URL)
	}))
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("transport error leaked the signed URL: %v", err)
	}
}

// GitHub sends artifact, job-log and step-log downloads to the Actions results storage accounts
// that its meta API lists in domains.actions: productionresultssa0 to 19, 30 to 49 and 100 to 199
// (https://api.github.com/meta, read 2026-12-31; GitHub added 30 to 49 and 100 to 199 in
// https://github.blog/changelog/2026-10-22-meta-api-endpoints-updated-for-actions-blob-storage/).
// A listed account is followed under the actions-results container. Every other location, also an
// unlisted account number or a listed one written with a leading zero, is refused before the
// storage request.
func TestForwardDownloadFollowsOnlyListedResultsAccounts(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.currentRun()
	r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
	p := r.permit(fixtureProducer)
	upstream, err := http.NewRequest(http.MethodGet, "https://api.github.com"+fixtureProducer, nil)
	if err != nil {
		t.Fatal(err)
	}
	called := 0
	transport := forwardRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		called++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("binding log")), Request: request}, nil
	})
	follow := func(location string) error {
		redirect := &http.Response{Request: upstream, StatusCode: 302, Header: http.Header{"Location": {location}}}
		_, err := r.forward.FollowDownload(context.Background(), p, redirect, transport)
		return err
	}
	const tail = "/actions-results/7d1c/workflow-job-run-2f9a/logs/steps/step-logs-31b0.txt?rsct=text%2Fplain&sig=synthetic"
	for _, number := range []string{"0", "4", "19", "30", "49", "100", "150", "199"} {
		account := "productionresultssa" + number
		before := called
		if err := follow("https://" + account + ".blob.core.windows.net" + tail); err != nil || called != before+1 {
			t.Errorf("a redirect to %s = %v, storage calls %d; want followed once", account, err, called-before)
		}
	}
	account := func(number string) string {
		return "https://productionresultssa" + number + ".blob.core.windows.net" + tail
	}
	for name, location := range map[string]string{
		"the first unlisted account after 19":  account("20"),
		"the last unlisted account before 30":  account("29"),
		"the first unlisted account after 49":  account("50"),
		"the last unlisted account before 100": account("99"),
		"the first account after 199":          account("200"),
		"the largest three-digit account":      account("999"),
		"a leading zero":                       account("04"),
		"a doubled zero":                       account("00"),
		"a leading zero on account 199":        account("0199"),
		"an account past three digits":         account("1500"),
		"another blob account":                 "https://examplestorage.blob.core.windows.net" + tail,
		"an account with a suffix":             "https://productionresultssa150x.blob.core.windows.net" + tail,
		"an uppercase account":                 "https://ProductionResultsSA150.blob.core.windows.net" + tail,
		"an http URL":                          "http://productionresultssa150.blob.core.windows.net" + tail,
		"the https port":                       "https://productionresultssa150.blob.core.windows.net:443" + tail,
		"another port":                         "https://productionresultssa150.blob.core.windows.net:8443" + tail,
		"userinfo":                             "https://user@productionresultssa150.blob.core.windows.net" + tail,
		"a lookalike domain":                   "https://productionresultssa150.blob.core.windows.net.example.invalid" + tail,
		"another container":                    "https://productionresultssa150.blob.core.windows.net/other-results/x.txt?sig=synthetic",
		"the bare container":                   "https://productionresultssa150.blob.core.windows.net/actions-results/?sig=synthetic",
		"a dot segment":                        "https://productionresultssa150.blob.core.windows.net/actions-results/../other/x.txt?sig=synthetic",
		"no signature query":                   "https://productionresultssa150.blob.core.windows.net/actions-results/x.txt",
		"GitHub's pipelines host":              "https://pipelines.actions.githubusercontent.com" + tail,
	} {
		before := called
		if err := follow(location); !errors.Is(err, ErrForwardUnknown) || called != before {
			t.Errorf("a redirect to %s = %v, storage calls %d; want ErrForwardUnknown before any storage call", name, err, called-before)
		}
	}
}

func TestForwardRejectsSignedRedirectFromDifferentRequest(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.currentRun()
	r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
	upstream, err := http.NewRequest(http.MethodGet, "https://api.github.com"+fixtureRoot+"/actions/jobs/71/steps/8/logs", nil)
	if err != nil {
		t.Fatal(err)
	}
	redirect := &http.Response{Request: upstream, StatusCode: 302, Header: http.Header{
		"Location": {"https://productionresultssa4.blob.core.windows.net/actions-results/log?sig=synthetic"},
	}}
	transport := forwardRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("storage contacted for crossed redirect")
		return nil, nil
	})
	if _, err := r.forward.FollowDownload(context.Background(), r.permit(fixtureProducer), redirect, transport); !errors.Is(err, ErrForwardDenied) {
		t.Fatalf("crossed redirect: %v", err)
	}
}

func (r *forwardRig) rejectResponse(target string, response ForwardResponse) {
	r.t.Helper()
	next, safe, err := r.forward.Observe(r.envelope, r.permit(target), response)
	if len(next) == 0 || safe.Status != 0 || len(safe.Body) != 0 || !errors.Is(err, ErrForwardUnknown) {
		r.t.Fatalf("invalid response for %s: successor size %d, status %d, error %v", target, len(next), safe.Status, err)
	}
	r.envelope = next
	r.deny(target)
}

func TestForwardPermitCannotCommitAcrossEnvelopeRevisions(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	p := r.permit(fixtureActivity)
	r.initialActivity()
	if next, _, err := r.forward.Observe(r.envelope, p, forwardJSON([]any{fixtureTipRow(), fixtureBoundaryRow()})); len(next) != 0 || !errors.Is(err, ErrForwardDenied) {
		t.Fatalf("stale permit accepted: %v", err)
	}
}

func TestForwardDeniesJobsUntilAllCandidateOrdinalsAreVerified(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.initialActivity()
	later := fixtureRunBody(1)
	later["id"], later["run_number"] = 91, 24
	r.discover(fixtureRunBody(2), later)
	r.record(fixtureRun, forwardJSON(fixtureRunBody(2)))
	r.deny(fixtureJobs)
	const laterRun = fixtureRoot + "/actions/runs/91"
	r.record(laterRun, forwardJSON(later))
	r.deny(fixtureJobs)
	r.permit(laterRun + "/attempts/1/jobs?per_page=100&page=1")
}

func TestForwardRunMustBeInsideTheCutoff(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.initialActivity()
	r.discover(fixtureRunBody(2))
	row := fixtureRunBody(2)
	row["created_at"] = fixtureCutoff.Add(time.Second)
	r.rejectResponse(fixtureRun, forwardJSON(row))
}

// An attempt that ended after the ticket's cutoff is not the run's state at the cutoff, and the
// ticket reads none of it. An attempt that started after the cutoff refuses its run. A completed
// attempt whose jobs page lists a job that completed after the cutoff, its grading job or any
// other, refuses that page, so no grading log or archive of it is read. A job that completed at
// the cutoff itself is read, and so is a later job of a run that is still active, which has not
// ended.
func TestForwardRefusesAnAttemptThatEndedAfterTheCutoff(t *testing.T) {
	t.Parallel()
	late := fixtureCutoff.Add(time.Second)
	t.Run("an attempt that started after the cutoff", func(t *testing.T) {
		r := newForwardRig(t, nil)
		r.initialActivity()
		run := fixtureRunBody(2)
		run["run_started_at"] = late
		r.discover(run)
		r.rejectResponse(fixtureRun, forwardJSON(run))
		r.deny(fixtureJobs)
	})
	for _, name := range []string{"grade / merge", "check-inputs"} {
		t.Run(name+" completed after the cutoff", func(t *testing.T) {
			r := newForwardRig(t, nil)
			r.currentRun()
			merge := fixtureMerge(2)
			jobs := []any{merge}
			if name == "grade / merge" {
				merge["completed_at"] = late
			} else {
				check := fixtureJob(76, 2, name, fixtureStep(3, "Diagnose fixed grading inputs"))
				check["completed_at"] = late
				jobs = append(jobs, check)
			}
			r.rejectResponse(fixtureJobs, fixtureList("jobs", jobs...))
			r.deny(fixtureProducer)
			r.deny(fixtureInventory)
			if grade, ok := r.forward.Producer(r.envelope); ok {
				t.Fatalf("producer of an attempt that ended after the cutoff = %+v; want none", grade)
			}
		})
	}
	t.Run("a merge job completed at the cutoff", func(t *testing.T) {
		r := newForwardRig(t, nil)
		r.currentRun()
		merge := fixtureMerge(2)
		merge["completed_at"] = fixtureCutoff
		r.record(fixtureJobs, fixtureList("jobs", merge))
		r.permit(fixtureProducer)
	})
	t.Run("a job of an active run completed after the cutoff", func(t *testing.T) {
		r := newForwardRig(t, nil)
		r.initialActivity()
		run := fixtureRunBody(2)
		run["status"], run["conclusion"] = "in_progress", nil
		r.discover(run)
		r.record(fixtureRun, forwardJSON(run))
		active := fixtureMerge(2)
		active["status"], active["conclusion"], active["steps"], active["completed_at"] = "in_progress", nil, []any{}, nil
		check := fixtureJob(76, 2, "check-inputs", fixtureStep(3, "Diagnose fixed grading inputs"))
		check["completed_at"] = late
		r.record(fixtureJobs, fixtureList("jobs", active, check))
	})
}

func TestForwardRejectsNonadjacentBindingStep(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.currentRun()
	r.record(fixtureJobs, fixtureList("jobs", fixtureJob(71, 2, "grade / merge",
		fixtureStep(7, "Upload the grading result"), fixtureStep(9, "Bind the uploaded grading result 81 sha256:"+fixtureZIPDigest))))
	r.deny(fixtureProducer)
}

func TestForwardRefusesInventoryDigestDifferentFromBinding(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.currentRun()
	r.record(fixtureJobs, fixtureList("jobs", fixtureMerge(2)))
	r.record(fixtureProducer, fixtureLog("ordinary_grade.producer", fixtureBinding(2)))
	r.rejectResponse(fixtureInventory, fixtureList("artifacts", map[string]any{
		"id": 81, "expired": false, "digest": "sha256:" + strings.Repeat("f", 64),
	}))
	r.deny(fixtureZIP)
}

func TestForwardJobsPageRequiresObservedSequentialLink(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.currentRun()
	steps := fixtureStep(1, "synthetic")
	jobs := make([]any, 0, 100)
	jobs = append(jobs, fixtureMerge(2))
	for i := range 99 {
		jobs = append(jobs, fixtureJob(1000+i, 2, "other job", steps))
	}
	page := forwardJSON(map[string]any{"total_count": 101, "jobs": jobs})
	page.Header = http.Header{"Link": {`<https://api.github.com/repositories/42/actions/runs/90/attempts/2/jobs?page=2&per_page=100>; rel="next"`}}
	r.record(fixtureJobs, page)
	r.deny(fixtureProducer)
	r.deny(fixtureRun + "/attempts/2/jobs?per_page=100&page=3")
	r.record(fixtureRun+"/attempts/2/jobs?per_page=100&page=2", forwardJSON(map[string]any{
		"total_count": 101, "jobs": []any{fixtureJob(1099, 2, "other job", steps)},
	}))
	r.permit(fixtureProducer)
}

// The jobs answer holds each grading job whole and no other job's data. The merge job, the
// publisher and the caller's input check, whose steps say that the graded inputs changed, are the
// jobs the writer reads for a grade. Every other job keeps its row, so that the answer's count and
// pages still match GitHub's and the writer still sees which other jobs ran, but only its identity
// and state: its ID, run, attempt, revision, name, status, conclusion and completion time, with no
// steps.
func TestForwardJobsAnswerHoldsOnlyTheGradingJobs(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.currentRun()
	merge := fixtureMerge(2)
	merge["runner_name"] = "grading runner"
	publish := fixtureJob(72, 2, "grade / publish", fixtureStep(5, "Record retained grade publication"))
	check := fixtureJob(76, 2, "check-inputs", fixtureStep(3, "Diagnose fixed grading inputs"),
		fixtureStep(4, "Refuse grade — graded inputs changed"))
	other := fixtureJob(77, 2, "unrelated", fixtureStep(1, "Print the unrelated job's notes"))
	other["runner_name"], other["labels"] = "unrelated runner", []any{"unrelated-label"}
	safe := r.record(fixtureJobs, fixtureList("jobs", merge, publish, check, other))
	canonical := func(value any) string {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var decoded any
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		data, err = json.Marshal(decoded)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	reduced := map[string]any{"steps": []any{}}
	for _, key := range []string{"id", "run_id", "run_attempt", "head_sha", "name", "status", "conclusion", "completed_at"} {
		reduced[key] = other[key]
	}
	want := []any{merge, publish, check, reduced}
	var page struct {
		Count int   `json:"total_count"`
		Jobs  []any `json:"jobs"`
	}
	if err := json.Unmarshal(safe.Body, &page); err != nil || page.Count != len(want) || len(page.Jobs) != len(want) {
		t.Fatalf("jobs answer = %s, %v; want %d jobs", safe.Body, err, len(want))
	}
	for i := range want {
		if got, wanted := canonical(page.Jobs[i]), canonical(want[i]); got != wanted {
			t.Errorf("job %d of the answer = %s, want %s", i, got, wanted)
		}
	}
	r.permit(fixtureProducer)
}

func TestForwardClosesOnlyAfterRefActivityAndFeedChecks(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.currentRun()
	r.deny(fixtureRun)
	const exactRef = fixtureRoot + "/git/ref/heads/runs/sample/progress"
	r.record(exactRef, forwardJSON(map[string]any{
		"ref": fixtureRef, "object": map[string]any{"type": "commit", "sha": fixtureHead},
	}))
	r.deny(exactRef)
	r.deny(fixtureJobs)
	r.record(fixtureActivity, forwardJSON([]any{fixtureTipRow(), fixtureBoundaryRow()}))
	r.deny(fixtureRun)
	r.recordFeed()
	r.record(fixtureRun, forwardJSON(fixtureRunBody(2)))
	r.deny(fixtureRun)
}

func TestForwardClosingRunRejectsResolvedWorkflowChange(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.initialActivity()
	run := fixtureRunWithWorkflowSHA(2, fixtureMovedWorkflow)
	r.discover(run)
	r.record(fixtureRun, forwardJSON(run))
	r.record(fixtureRoot+"/git/ref/heads/runs/sample/progress", forwardJSON(map[string]any{
		"ref": fixtureRef, "object": map[string]any{"type": "commit", "sha": fixtureHead},
	}))
	r.record(fixtureActivity, forwardJSON([]any{fixtureTipRow(), fixtureBoundaryRow()}))
	r.recordFeed()
	r.rejectResponse(fixtureRun, forwardJSON(fixtureRunWithWorkflowSHA(2, strings.Repeat("f", 40))))
}

func TestForwardContinuationUsesOldestPushAtNewestTimestamp(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, func(s *ForwardScope) { s.BoundaryPosition = 12 })
	tip := strings.Repeat("3", 40)
	at := fixtureBoundary.Add(time.Second)
	rows := []any{fixtureActivityRow(102, fixtureHead, tip, "push", at), fixtureTipRow(), fixtureBoundaryRow()}
	r.record(fixtureActivity, forwardJSON(rows))
	r.closeForwardActivity(rows, tip)
	original := bytes.Clone(r.envelope)
	got, err := r.forward.Continuation(r.envelope)
	want := ForwardContinuation{
		RepositoryID: 42, Ref: fixtureRef, Position: 13, Tip: tip, Cutoff: fixtureCutoff,
		From: r.forward.scope.Boundary, FromPosition: 12,
		Push: ForwardPush{ID: "101", Before: fixtureBefore, After: fixtureHead, Type: "push", At: at},
	}
	if err != nil || got != want {
		t.Fatalf("continuation = %+v, %v, want %+v", got, err, want)
	}
	if !bytes.Equal(r.envelope, original) {
		t.Fatal("reading a continuation changed the evidence")
	}
}

func TestForwardContinuationDoesNotAdvanceAcrossSameSecondBoundary(t *testing.T) {
	t.Parallel()
	at := fixtureBoundary.Add(time.Second)
	r := newForwardRig(t, func(s *ForwardScope) { s.Boundary.At, s.BoundaryPosition = at, 8 })
	boundary := fixtureActivityRow(100, strings.Repeat("0", 40), fixtureBefore, "branch_creation", at)
	rows := []any{fixtureTipRow(), boundary}
	r.record(fixtureActivity, forwardJSON(rows))
	r.closeForwardActivity(rows, fixtureHead)
	got, err := r.forward.Continuation(r.envelope)
	if err != nil || got.Position != 8 || got.Push.ID != "100" || got.Tip != fixtureHead {
		t.Fatalf("same-second boundary advanced: %+v, %v", got, err)
	}
}

func TestForwardContinuationRejectsUnclosedOrCrossedEvidence(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	for _, stage := range []string{"empty", "activity", "ref"} {
		switch stage {
		case "activity":
			r.initialActivity()
		case "ref":
			r.record(fixtureExactRef, fixtureRefResponse(fixtureRef, fixtureHead))
		}
		if _, err := r.forward.Continuation(r.envelope); !errors.Is(err, ErrForwardUnknown) {
			t.Fatalf("continuation after %s = %v, want unknown", stage, err)
		}
	}
	r.record(fixtureActivity, forwardJSON([]any{fixtureTipRow(), fixtureBoundaryRow()}))
	for _, cross := range []func(*ForwardScope){
		func(s *ForwardScope) { s.ObservationID = "crossed-observation" },
		func(s *ForwardScope) { s.Ref = "refs/heads/other" },
		func(s *ForwardScope) { s.RepositoryID = 43 },
		func(s *ForwardScope) { s.BoundaryPosition = 2 },
	} {
		other := newForwardRig(t, cross)
		if _, err := other.forward.Continuation(r.envelope); !errors.Is(err, ErrForwardDenied) {
			t.Fatalf("crossed continuation = %v, want denial", err)
		}
	}
}

func TestForwardContinuationRejectsChangedOrOutOfOrderActivity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		breakEvidence func(*forwardRig)
	}{
		{name: "crossed live ref", breakEvidence: func(r *forwardRig) {
			r.initialActivity()
			r.rejectResponse(fixtureExactRef, fixtureRefResponse("refs/heads/other", fixtureHead))
		}},
		{name: "changed live tip", breakEvidence: func(r *forwardRig) {
			r.initialActivity()
			r.rejectResponse(fixtureExactRef, fixtureRefResponse(fixtureRef, fixtureBefore))
		}},
		{name: "changed closing activity", breakEvidence: func(r *forwardRig) {
			r.initialActivity()
			r.record(fixtureExactRef, fixtureRefResponse(fixtureRef, fixtureHead))
			r.rejectResponse(fixtureActivity, forwardJSON([]any{fixtureBoundaryRow()}))
		}},
		{name: "out of order opening activity", breakEvidence: func(r *forwardRig) {
			r.rejectResponse(fixtureActivity, forwardJSON([]any{fixtureBoundaryRow(), fixtureTipRow()}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newForwardRig(t, nil)
			tc.breakEvidence(r)
			if got, err := r.forward.Continuation(r.envelope); err == nil || got.Position != 0 {
				t.Fatalf("invalid continuation = %+v, %v", got, err)
			}
		})
	}
}

func TestForwardContinuationRejectsMissingOrOverflowedPosition(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, func(s *ForwardScope) { s.BoundaryPosition = math.MaxInt64 - 1 })
	missing := r.forward.scope
	missing.BoundaryPosition = 0
	if _, err := NewForward(missing); !errors.Is(err, ErrForwardDenied) {
		t.Fatalf("missing boundary position = %v", err)
	}
	tip := strings.Repeat("3", 40)
	rows := []any{fixtureActivityRow(102, fixtureHead, tip, "push", fixtureBoundary.Add(time.Second)), fixtureTipRow(), fixtureBoundaryRow()}
	r.record(fixtureActivity, forwardJSON(rows))
	r.closeForwardActivity(rows, tip)
	if got, err := r.forward.Continuation(r.envelope); !errors.Is(err, ErrForwardUnknown) || got.Position != 0 {
		t.Fatalf("overflowed continuation = %+v, %v", got, err)
	}
}

// GitHub's discovery answer may list at most 32 runs for one activity. A longer answer seals
// scoring, and the activity still closes into a continuation.
func TestForwardContinuationSurvivesDiscoveryOverflow(t *testing.T) {
	t.Parallel()
	for _, count := range []int{32, 33} {
		t.Run(fmt.Sprintf("%d runs", count), func(t *testing.T) {
			r := newForwardRig(t, nil)
			r.initialActivity()
			runs := make([]any, count)
			for i := range runs {
				runs[i] = fixtureOtherRun(1000+i, 100+i, fixtureHead, fixtureCreated)
			}
			if count == 32 {
				r.discover(runs...)
				if hints, err := r.forward.RunHints(r.envelope); err != nil || len(hints) != count {
					t.Fatalf("discovered %d runs: %d hints, %v", count, len(hints), err)
				}
				r.permit(fixtureRoot + "/actions/runs/1000")
				return
			}
			r.refuseDiscovery(runs...)
			r.deny(fixtureRoot + "/actions/runs/1000")
			assertForwardActivityOnly(t, r)
		})
	}
}

func TestForwardContinuationSurvivesUnprovedExactRun(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	r.initialActivity()
	other := fixtureRunBody(2)
	other["id"], other["run_number"] = 91, 24
	r.discover(fixtureRunBody(2), other)
	row := fixtureRunBody(2)
	row["created_at"] = fixtureBoundary
	r.rejectResponse(fixtureRun, forwardJSON(row))
	r.deny(fixtureRoot + "/actions/runs/91")
	assertForwardActivityOnly(t, r)
}

func assertForwardActivityOnly(t *testing.T, r *forwardRig) {
	t.Helper()
	r.deny(fixtureJobs)
	r.deny(fixtureOrigin)
	r.deny(fixtureInventory)
	r.deny(fixtureProducer)
	r.deny(fixturePublisher)
	r.deny(fixtureZIP)
	r.permit(fixtureExactRef)
	if _, err := r.forward.RunHints(r.envelope); !errors.Is(err, ErrForwardUnknown) {
		t.Fatalf("sealed run hints = %v, want unknown", err)
	}
	if _, err := r.forward.RecordMissingRun(r.envelope, "101"); !errors.Is(err, ErrForwardDenied) {
		t.Fatalf("sealed activity accepted a replacement feed: %v", err)
	}
	if _, err := r.forward.Continuation(r.envelope); !errors.Is(err, ErrForwardUnknown) {
		t.Fatalf("unclosed activity = %v, want unknown", err)
	}
	r.closeForwardActivity([]any{fixtureTipRow(), fixtureBoundaryRow()}, fixtureHead)
	got, err := r.forward.Continuation(r.envelope)
	if err != nil || got.Position != 2 || got.Push.ID != "101" || got.Tip != fixtureHead {
		t.Fatalf("activity-only continuation = %+v, %v", got, err)
	}
	r.deny(fixtureRun)
}

// The discovery query for a resumed boundary names the boundary push's revision, so GitHub lists
// only that push's runs. A run of the prior push, on the boundary's before revision at the
// boundary's own second, could belong to either push: an answer that lists it seals scoring.
func TestForwardDiscoveryRefusesThePriorPushRun(t *testing.T) {
	t.Parallel()
	prior := fixtureOtherRun(89, 22, fixtureBefore, fixtureBoundary.Add(time.Second))
	for _, priorListed := range []bool{false, true} {
		name := "the boundary push's run"
		if priorListed {
			name = "with the prior push's run"
		}
		t.Run(name, func(t *testing.T) {
			r := newForwardRig(t, func(scope *ForwardScope) {
				scope.Boundary = ForwardPush{ID: "101", Before: fixtureBefore, After: fixtureHead,
					Type: "push", At: fixtureBoundary.Add(time.Second)}
				scope.BoundaryPosition = 2
			})
			r.initialActivity()
			if priorListed {
				r.refuseDiscovery(prior, fixtureRunBody(2))
				r.deny(fixtureRun)
			} else {
				r.discover(fixtureRunBody(2))
				hints, err := r.forward.RunHints(r.envelope)
				if err != nil || len(hints) != 1 || hints[0] != fixtureHint() {
					t.Fatalf("resumed run hints = %+v, %v", hints, err)
				}
				r.permit(fixtureRun)
			}
			r.deny(fixtureRoot + "/actions/runs/89")
		})
	}
}

// The discovery query names the target activity's revision, so GitHub lists no late run of a head
// that a later push superseded. An answer that lists one seals scoring: the late run is not the
// target activity's, whether the boundary is the installation or a resumed push.
func TestForwardRunHintsExcludeLateSupersededHead(t *testing.T) {
	t.Parallel()
	oldHead := strings.Repeat("3", 40)
	first := fixtureActivityRow(101, fixtureBefore, oldHead, "push", fixtureBoundary.Add(time.Second))
	tipAt := fixtureBoundary.Add(2 * time.Second)
	second := fixtureActivityRow(102, oldHead, fixtureHead, "push", tipAt)
	rows := []any{second, first, fixtureBoundaryRow()}

	current := fixtureHint()
	current.CreatedAt = tipAt.Add(time.Second)
	run := fixtureRunBody(2)
	run["created_at"] = current.CreatedAt
	late := fixtureOtherRun(91, 24, oldHead, tipAt.Add(2*time.Second))
	for _, boundary := range []string{"install", "resumed"} {
		for _, lateListed := range []bool{false, true} {
			name := boundary + "/only the current head's run"
			if lateListed {
				name = boundary + "/with a late run of the superseded head"
			}
			t.Run(name, func(t *testing.T) {
				r := newForwardRig(t, func(scope *ForwardScope) {
					if boundary == "resumed" {
						scope.Boundary = ForwardPush{ID: "102", Before: oldHead, After: fixtureHead, Type: "push", At: tipAt}
						scope.BoundaryPosition = 3
					}
				})
				visible := rows
				if boundary == "resumed" {
					visible = []any{second}
				}
				r.record(fixtureActivity, forwardJSON(visible))
				if lateListed {
					r.refuseDiscovery(late, run)
					r.deny(fixtureRun)
					r.deny(fixtureRoot + "/actions/runs/91")
					return
				}
				r.discover(run)
				hints, err := r.forward.RunHints(r.envelope)
				if err != nil || len(hints) != 1 || hints[0] != current {
					t.Fatalf("run hints = %+v, %v, want only the run for the current head", hints, err)
				}
				r.deny(fixtureRoot + "/actions/runs/91")
				r.record(fixtureRun, forwardJSON(run))
				r.permit(fixtureJobs)
				r.closeForwardActivity(visible, fixtureHead)
				r.recordFeed()
				r.record(fixtureRun, forwardJSON(run))
			})
		}
	}
}

func TestForwardContinuationExcludesLateHeadTwoTransitionsBeforeBoundary(t *testing.T) {
	t.Parallel()
	oldHead := strings.Repeat("3", 40)
	predecessor := strings.Repeat("4", 40)
	beforeOldHead := strings.Repeat("5", 40)
	oldAt := fixtureBoundary.Add(-2 * time.Second)
	old := fixtureActivityRow(138, beforeOldHead, oldHead, "push", oldAt)
	prior := fixtureActivityRow(139, oldHead, predecessor, "push", fixtureBoundary.Add(-time.Second))
	boundary := fixtureActivityRow(140, predecessor, fixtureBefore, "push", fixtureBoundary)
	previousRows := []any{boundary, prior, old}
	previous := newForwardRig(t, func(scope *ForwardScope) {
		scope.Cutoff = fixtureBoundary
		scope.BoundaryPosition = 38
		scope.Boundary = ForwardPush{ID: "138", Before: beforeOldHead, After: oldHead, Type: "push", At: oldAt}
	})
	previous.record(fixtureActivity, forwardJSON(previousRows))
	previous.closeForwardActivity(previousRows, fixtureBefore)
	saved, err := previous.forward.Continuation(previous.envelope)
	if err != nil || saved.Position != 40 || saved.Push.ID != "140" || saved.Tip != fixtureBefore {
		t.Fatalf("saved boundary = %+v, %v, want position 40 at push 140", saved, err)
	}

	tip := fixtureActivityRow(141, fixtureBefore, fixtureHead, "push", fixtureBoundary.Add(time.Second))
	resumedRows := []any{tip, boundary, prior, old}
	// The resumed boundary is push 140 at position 40. The discovery query names the tip's revision,
	// so a late run of an older head is never the tip activity's run: an answer that lists it seals
	// scoring. Either way the activity closes into the continuation at push 141, position 41.
	for _, tc := range []struct {
		name, revision string
		rows           []any
	}{
		{name: "unrecorded head", revision: strings.Repeat("6", 40), rows: resumedRows},
		{name: "recorded superseded head", revision: oldHead, rows: resumedRows},
		{name: "recorded only as the prior transition's before", revision: oldHead, rows: resumedRows[:3]},
		{name: "disconnected older head", revision: oldHead, rows: []any{tip, boundary,
			fixtureActivityRow(139, oldHead, beforeOldHead, "push", fixtureBoundary.Add(-time.Second)), old}},
	} {
		for _, lateListed := range []bool{false, true} {
			name := tc.name + "/only the current head's run"
			if lateListed {
				name = tc.name + "/with the late run"
			}
			t.Run(name, func(t *testing.T) {
				r := newForwardRig(t, func(scope *ForwardScope) {
					scope.Boundary, scope.BoundaryPosition = saved.Push, saved.Position
				})
				r.record(fixtureActivity, forwardJSON(tc.rows))
				if lateListed {
					r.refuseDiscovery(fixtureOtherRun(91, 24, tc.revision, fixtureCreated.Add(time.Second)), fixtureRunBody(2))
					r.deny(fixtureRun)
				} else {
					r.discover(fixtureRunBody(2))
					hints, err := r.forward.RunHints(r.envelope)
					if err != nil || len(hints) != 1 || hints[0] != fixtureHint() {
						t.Fatalf("resumed hints = %+v, %v, want only the current run", hints, err)
					}
					r.record(fixtureRun, forwardJSON(fixtureRunBody(2)))
					r.permit(fixtureJobs)
				}
				r.deny(fixtureRoot + "/actions/runs/91")
				r.closeForwardActivity(tc.rows, fixtureHead)
				if !lateListed {
					r.recordFeed()
					r.record(fixtureRun, forwardJSON(fixtureRunBody(2)))
				}
				continued, err := r.forward.Continuation(r.envelope)
				if err != nil || continued.Position != 41 || continued.Push.ID != "141" || continued.Tip != fixtureHead {
					t.Fatalf("resumed boundary = %+v, %v, want position 41 at push 141", continued, err)
				}
			})
		}
	}
}

// A discovery answer whose run the activity cannot place in the target activity alone seals
// scoring: a run on a revision that two pushes produced in the same second, or a run on a
// revision that no push produced.
func TestForwardRunHintsRefuseAmbiguousAndUnexplainedHeads(t *testing.T) {
	t.Parallel()
	oldHead := strings.Repeat("3", 40)
	first := fixtureActivityRow(101, fixtureBefore, oldHead, "push", fixtureBoundary.Add(time.Second))
	second := fixtureActivityRow(102, oldHead, fixtureHead, "push", fixtureCreated)
	for _, name := range []string{"ambiguous same-second return", "unexplained head"} {
		t.Run(name, func(t *testing.T) {
			r := newForwardRig(t, nil)
			rows := []any{second, first, fixtureBoundaryRow()}
			listed := []any{fixtureRunBody(2)}
			switch name {
			case "ambiguous same-second return":
				// The tip returns to oldHead in the second that fixtureHead was pushed, so discovery
				// asks for oldHead's runs. A run on oldHead from that second fits push 101 and 103.
				returned := fixtureActivityRow(103, fixtureHead, oldHead, "force_push", fixtureCreated)
				rows = append([]any{returned}, rows...)
				listed = []any{fixtureOtherRun(91, 24, oldHead, fixtureCreated)}
			case "unexplained head":
				listed = append(listed, fixtureOtherRun(91, 24, strings.Repeat("4", 40), fixtureCreated.Add(time.Second)))
			}
			r.record(fixtureActivity, forwardJSON(rows))
			r.refuseDiscovery(listed...)
			r.deny(fixtureRun)
			r.deny(fixtureRoot + "/actions/runs/91")
		})
	}
}

func TestForwardContinuationCarriesVerifiedRefDeletion(t *testing.T) {
	t.Parallel()
	r := newForwardRig(t, nil)
	zero := strings.Repeat("0", 40)
	rows := []any{fixtureActivityRow(101, fixtureBefore, zero, "branch_deletion", fixtureBoundary.Add(time.Second)), fixtureBoundaryRow()}
	r.record(fixtureActivity, forwardJSON(rows))
	r.record(fixtureExactRef, ForwardResponse{Status: http.StatusNotFound})
	r.record(fixtureActivity, forwardJSON(rows))
	got, err := r.forward.Continuation(r.envelope)
	if err != nil || got.Position != 2 || got.Push.Type != "branch_deletion" || got.Tip != zero {
		t.Fatalf("deleted ref continuation = %+v, %v", got, err)
	}
}

func fixtureRefResponse(ref, tip string) ForwardResponse {
	return forwardJSON(map[string]any{"ref": ref, "object": map[string]any{"type": "commit", "sha": tip}})
}

func (r *forwardRig) closeForwardActivity(rows []any, tip string) {
	r.t.Helper()
	r.record(fixtureExactRef, fixtureRefResponse(fixtureRef, tip))
	r.record(fixtureActivity, forwardJSON(rows))
}
