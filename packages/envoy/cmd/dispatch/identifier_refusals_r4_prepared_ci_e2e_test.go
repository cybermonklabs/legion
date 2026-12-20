//go:build e2e

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	for _, entry := range []string{"leased", "webhook"} {
		for _, kind := range []string{"artifact-404", "data-refusal", "renderer-cut", "existing-key", "historical-row"} {
			registerR4Case(r4Case{
				Name: "ci-refusal/" + entry + "/" + kind, PRow: "P14", DRows: []string{"D23", "D38"},
				Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedCIRefusal(t, h, entry, kind) },
			})
		}
	}
}

const (
	r4PreparedCIProject = "R4CI"
	r4PreparedCIOwner   = "acme"
	r4PreparedCIRepo    = "widgets"
	r4PreparedCIFull    = r4PreparedCIOwner + "/" + r4PreparedCIRepo
	r4PreparedCIHead    = "1111111111111111111111111111111111111111"
	r4PreparedCIDigest  = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

const r4PreparedCISpecFile = `---
type: requirement
id: the-widgets-hold
kind: behavior
text:
  - The widgets hold on each commit.
---
type: check
id: widget-passes
serves: the-widgets-hold
subject: code
procedure: program
test:
  runner: go
  selector: example.com/widgets TestWidget
  job: go-checks
claim: The widget test passes.
procedure_text:
  - The program runs the widget test one time.
failing_example:
  - A widget test that fails.
`

type r4PreparedCIRunSpec struct {
	runID      int64
	artifactID int64
	jobHeadSHA string
	zipStatus  int
	zipBody    string
	wantCode   string
	prepared   bool
}

type r4PreparedCIGitHub struct {
	server *httptest.Server
	mu     sync.Mutex
	runs   map[int64]*r4PreparedCIRunSpec
	order  []int64
	// downloads counts GET /actions/artifacts/{id}/zip per run id.
	downloads  map[int64]*atomic.Int64
	runFetches map[int64]*atomic.Int64
	// pass is the one CI reconcile pass a leased drive lets run (r4OnePass), which takes the lease
	// back for the stack as that pass lists the runs; nil outside such a drive.
	pass *r4OnePass
}

func r4PreparedNewCIGitHub(t *testing.T) *r4PreparedCIGitHub {
	t.Helper()
	g := &r4PreparedCIGitHub{
		runs:       map[int64]*r4PreparedCIRunSpec{},
		downloads:  map[int64]*atomic.Int64{},
		runFetches: map[int64]*atomic.Int64{},
	}
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: g.serve})
	return g
}

// holdPass makes each listing of the runs a pass makes from now on take the lease back for pass's
// stack (r4OnePass.inPass); nil makes none take it.
func (g *r4PreparedCIGitHub) holdPass(pass *r4OnePass) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pass = pass
}

func (g *r4PreparedCIGitHub) addRun(spec r4PreparedCIRunSpec) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if spec.jobHeadSHA == "" {
		spec.jobHeadSHA = r4PreparedCIHead
	}
	if spec.artifactID == 0 {
		spec.artifactID = spec.runID + 2000
	}
	if spec.zipStatus == 0 {
		spec.zipStatus = http.StatusNotFound
	}
	copySpec := spec
	g.runs[spec.runID] = &copySpec
	g.order = append(g.order, spec.runID)
	g.downloads[spec.runID] = new(atomic.Int64)
	g.runFetches[spec.runID] = new(atomic.Int64)
}

func (g *r4PreparedCIGitHub) downloadCount(runID int64) int64 {
	g.mu.Lock()
	c := g.downloads[runID]
	g.mu.Unlock()
	if c == nil {
		return 0
	}
	return c.Load()
}

func (g *r4PreparedCIGitHub) runFetchCount(runID int64) int64 {
	g.mu.Lock()
	c := g.runFetches[runID]
	g.mu.Unlock()
	if c == nil {
		return 0
	}
	return c.Load()
}

func (g *r4PreparedCIGitHub) runPayload(runID int64) map[string]any {
	created := time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	updated := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339)
	return map[string]any{
		"id": runID, "run_attempt": 1, "path": contracts.CIResultsPath, "event": "schedule",
		"status": "completed", "conclusion": "failure", "head_branch": "main", "head_sha": r4PreparedCIHead,
		"created_at": created, "updated_at": updated, "run_started_at": created,
		"repository":           map[string]any{"full_name": r4PreparedCIFull},
		"referenced_workflows": []any{},
	}
}

func (g *r4PreparedCIGitHub) serve(w http.ResponseWriter, r *http.Request) {
	writeJSON := func(status int, payload any) {
		body, _ := json.Marshal(payload)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
	repoPrefix := "/repos/" + r4PreparedCIFull
	permissions := map[string]string{"contents": "read", "actions": "read", "checks": "read", "pull_requests": "read"}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == repoPrefix+"/installation":
		writeJSON(http.StatusOK, map[string]any{"id": 1, "app_slug": "r4p-ci", "permissions": permissions})
	// The CI reconcile's check of the App's installations (cireconcile's checkApp) finds the
	// installation on the project's default repository, so it logs nothing, and it does not read
	// them again for an hour; a check that cannot read them logs at every pass.
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		installations := []any{}
		if r.URL.Query().Get("page") == "1" {
			installations = append(installations, map[string]any{"id": 1, "app_slug": "r4p-ci", "permissions": permissions, "account": map[string]any{"login": r4PreparedCIOwner}})
		}
		writeJSON(http.StatusOK, installations)
	case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
		writeJSON(http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{map[string]any{"full_name": r4PreparedCIFull}}})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		writeJSON(http.StatusCreated, map[string]any{
			"token": "ghs_r4p_ci", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.EscapedPath(), repoPrefix+"/actions/workflows/") && strings.HasSuffix(r.URL.Path, "/runs"):
		g.mu.Lock()
		pass := g.pass
		g.mu.Unlock()
		if pass != nil {
			pass.inPass()
		}
		if strings.Contains(r.URL.EscapedPath(), "ci-results-push") {
			writeJSON(http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}})
			return
		}
		g.mu.Lock()
		listed := make([]map[string]any, 0, len(g.order))
		for _, id := range g.order {
			listed = append(listed, g.runPayload(id))
		}
		g.mu.Unlock()
		writeJSON(http.StatusOK, map[string]any{"total_count": len(listed), "workflow_runs": listed})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, repoPrefix+"/actions/runs/"):
		tail := strings.TrimPrefix(r.URL.Path, repoPrefix+"/actions/runs/")
		parts := strings.Split(tail, "/")
		runID, err := strconv.ParseInt(parts[0], 10, 64)
		g.mu.Lock()
		spec := g.runs[runID]
		fetchCounter := g.runFetches[runID]
		g.mu.Unlock()
		if err != nil || spec == nil {
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		switch {
		case len(parts) == 1:
			fetchCounter.Add(1)
			writeJSON(http.StatusOK, g.runPayload(runID))
		case len(parts) == 4 && parts[1] == "attempts" && parts[3] == "jobs":
			checkRun := runID + 500
			writeJSON(http.StatusOK, map[string]any{
				"total_count": 1,
				"jobs": []map[string]any{{
					"id": checkRun, "name": "go-checks", "status": "completed", "conclusion": "success",
					"run_attempt": 1, "head_sha": spec.jobHeadSHA,
					"check_run_url": fmt.Sprintf("https://api.github.com%s/check-runs/%d", repoPrefix, checkRun),
				}},
			})
		case len(parts) == 2 && parts[1] == "artifacts":
			name := "spec-report--go-checks--1"
			if q := r.URL.Query().Get("name"); q != "" && q != name {
				writeJSON(http.StatusOK, map[string]any{"total_count": 0, "artifacts": []any{}})
				return
			}
			writeJSON(http.StatusOK, map[string]any{
				"total_count": 1,
				"artifacts": []map[string]any{{
					"id": spec.artifactID, "name": name, "size_in_bytes": 128, "digest": r4PreparedCIDigest,
					"expired":              false,
					"archive_download_url": fmt.Sprintf("https://api.github.com%s/actions/artifacts/%d/zip", repoPrefix, spec.artifactID),
					"workflow_run":         map[string]any{"id": runID, "head_sha": r4PreparedCIHead},
				}},
			})
		default:
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
		}
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, repoPrefix+"/actions/artifacts/") && strings.HasSuffix(r.URL.Path, "/zip"):
		idStr := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, repoPrefix+"/actions/artifacts/"), "/zip")
		artID, _ := strconv.ParseInt(idStr, 10, 64)
		g.mu.Lock()
		var spec *r4PreparedCIRunSpec
		var dl *atomic.Int64
		for id, candidate := range g.runs {
			if candidate.artifactID == artID {
				spec = candidate
				dl = g.downloads[id]
				break
			}
		}
		g.mu.Unlock()
		if spec == nil {
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		dl.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(spec.zipStatus)
		_, _ = w.Write([]byte(spec.zipBody))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, repoPrefix+"/git/trees/"):
		ref := strings.TrimPrefix(r.URL.Path, repoPrefix+"/git/trees/")
		commit, dir, _ := strings.Cut(ref, ":")
		if commit != r4PreparedCIHead || dir != specresults.Dir {
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		writeJSON(http.StatusOK, map[string]any{
			"sha": "tree-" + commit, "truncated": false,
			"tree": []map[string]any{{
				"path": "widgets.yaml", "mode": "100644", "type": "blob",
				"sha": "blob-widgets", "size": len(r4PreparedCISpecFile),
			}},
		})
	case r.Method == http.MethodGet && r.URL.Path == repoPrefix+"/git/blobs/blob-widgets":
		writeJSON(http.StatusOK, map[string]any{
			"encoding": "base64",
			"content":  base64.StdEncoding.EncodeToString([]byte(r4PreparedCISpecFile)),
		})
	case r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
		writeJSON(http.StatusOK, []any{})
	default:
		writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

// r4PreparedCIWebhookID is the envelope id of the webhook a drive publishes for its index-th run:
// sixteen bytes in lowercase hex, as the listener's GitHub webhook route draws them
// (internal/webhook/github.go:203 at W 6cece6d2, :251 at B e8e1d26b and H), so a window's stream
// order takes the stand-in's publish as the listener's (identifierPublishSource).
func r4PreparedCIWebhookID(runID int64, drive, index int) string {
	return fmt.Sprintf("%016x%016x", runID, drive*100+index)
}

func r4PreparedPublishCIWebhook(t *testing.T, js natsgo.JetStreamContext, runID int64, id string) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"kind": "workflow", "action": "completed", "repo": r4PreparedCIFull,
		"path": contracts.CIResultsPath, "event": "schedule", "branch": "main", "head_branch": "main",
		"status": "completed", "conclusion": "failure", "head_sha": r4PreparedCIHead,
		"run_id": strconv.FormatInt(runID, 10), "run_attempt": "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	topic := contracts.GithubWorkflowSubject(r4PreparedCIOwner, r4PreparedCIRepo, "ci-results_yaml", "completed")
	env := contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, Topic: topic,
		DedupeKey: id, IssuedAt: time.Now().UnixMilli(), Payload: string(payload), TraceID: id,
	}
	data, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(topic, data, natsgo.MsgId(id)); err != nil {
		t.Fatalf("publish CI webhook envelope %s: %v", topic, err)
	}
}

func r4PreparedAwaitIntakeBound(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	r4PreparedPoll(t, "delivery-events durable bound", r4PreparedWait, func() (string, bool) {
		info, err := js.ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return fmt.Sprintf("consumer err=%v", err), false
		}
		return fmt.Sprintf("push_bound=%t", info.PushBound), info.PushBound
	})
}

// r4PreparedAwaitIntakeSettled waits until the delivery intake has taken and acknowledged every
// envelope published to it, and answers how many deliveries the consumer made and how many of
// them were deliveries again: one for each envelope, and none again, unless the intake asked for
// one again.
func r4PreparedAwaitIntakeSettled(t *testing.T, js natsgo.JetStreamContext) (delivered, redelivered int64) {
	t.Helper()
	r4PreparedPoll(t, "delivery intake acknowledged every envelope", r4PreparedWait, func() (string, bool) {
		info, err := js.ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		delivered, redelivered = int64(info.Delivered.Consumer), int64(info.NumRedelivered)
		return fmt.Sprintf("pending=%d ack_pending=%d", info.NumPending, info.NumAckPending), info.NumPending == 0 && info.NumAckPending == 0
	})
	return delivered, redelivered
}

func r4PreparedAwaitCIRow(t *testing.T, s *r4PreparedStack, runID int64) {
	t.Helper()
	r4PreparedPoll(t, fmt.Sprintf("%s spec_check_run_reads row for run %d", s.Role, runID), r4PreparedWait, func() (string, bool) {
		var outcome string
		err := s.Pool.QueryRow(context.Background(),
			`select outcome from spec_check_run_reads where repository = $1 and run_id = $2 and attempt = 1`, r4PreparedCIFull, runID).Scan(&outcome)
		return fmt.Sprintf("db err=%v", err), err == nil
	})
}

// r4PreparedObserveCI adds to obs, under prefix, every spec_check_run_reads row of the repository,
// the project's results read, every recorded GitHub read attempt, every read /healthz reports and
// the CI-results read's lines of s's process past its first skip, and answers each run's stored
// reason by run id and how many such lines the process has written.
func r4PreparedObserveCI(t *testing.T, obs *r4Observation, prefix string, s *r4PreparedStack, skip int) (map[int64]map[string]any, int) {
	t.Helper()
	rows := r4PreparedObserveRows(t, obs, prefix+"spec_check_run_reads", []string{"repository", "run_id", "attempt"}, s, `
		select row_to_json(r)::text from (
			select * from spec_check_run_reads where repository = $1 order by run_id, attempt
		) r`, r4PreparedCIFull)
	byRun := map[int64]map[string]any{}
	for _, row := range rows {
		id, _ := row["run_id"].(json.Number).Int64()
		byRun[id] = row
	}
	r4PreparedObserveCall(t, obs, prefix+"results", s, http.MethodGet, "/api/v1/projects/"+r4PreparedCIProject+"/results?commit="+r4PreparedCIHead, "/api/v1/projects/{key}/results")
	attempts, err := s.Pool.Query(context.Background(), `select read, at, succeeded, coalesce(cause, '') from github_read_attempts order by read`)
	if err != nil {
		t.Fatalf("%s read github_read_attempts: %v", s.Role, err)
	}
	for attempts.Next() {
		var read, cause string
		var at time.Time
		var succeeded bool
		if err := attempts.Scan(&read, &at, &succeeded, &cause); err != nil {
			t.Fatal(err)
		}
		r4PreparedObserveRow(obs, prefix+"github_read_attempts", "read="+read, map[string]any{
			"at": at.UTC().Format(time.RFC3339Nano), "succeeded": succeeded, "cause": cause,
		})
		// The leased reconcile's next pass rewrites the attempt row before the source catalog is
		// read, so the stored at is recorded as it was read here.
		attempt := map[string]any{"read": read, "at": at.UTC().Format(time.RFC3339Nano)}
		r4PreparedRememberSource(obs, "table:"+prefix+"github_read_attempts[read="+read+"].at", r4PreparedSource{
			Value:  attempt["at"],
			Source: r4PreparedSourceCatalog{"github_read_attempts": {attempt}}.identity("github_read_attempts", attempt) + ".at",
			Clock:  true,
		})
	}
	attempts.Close()
	health := s.Process.readHealthz(t, context.Background())
	for _, read := range slices.Sorted(maps.Keys(health.reads)) {
		entry := health.reads[read]
		cause := ""
		if entry.Cause != nil {
			cause = *entry.Cause
		}
		r4PreparedObserveRow(obs, prefix+"healthz_reads", "read="+read, map[string]any{"state": entry.State, "cause": cause})
	}
	lines := r4PreparedProducerLines(s.Process.Output.String(), r4PreparedCILogged)
	r4PreparedObserveLog(obs, prefix+"ci-log", lines[skip:])
	return byRun, len(lines)
}

// r4PreparedCILogged reports whether a line is one a CI-results read writes: the intake's line for
// each run it records or refuses (delivery's readCIResultsRun), the failure lines of the intake and
// of the CI reconcile (its check of the App's installations, its listings and reads of CI-results
// runs: cireconcile's apps.go and ciresults.go), and a GitHub read's own failure lines. A refused
// read the CI reconcile makes logs nothing but its pass's counts.
func r4PreparedCILogged(level, msg string) bool {
	return msg == "dispatch delivery: read a CI-results run" ||
		r4PreparedFailureLevel(level) && (strings.HasPrefix(msg, "ci reconcile ") || strings.HasPrefix(msg, "dispatch delivery: ")) ||
		r4PreparedGitHubReadLogged(level, msg)
}

// r4PreparedObserveCIReads adds the stand-in's run fetches and artifact downloads per run since
// before.
func r4PreparedObserveCIReads(obs *r4Observation, prefix string, gh *r4PreparedCIGitHub, specs []r4PreparedCIRunSpec, before map[string]int64) {
	for _, spec := range specs {
		run := strconv.FormatInt(spec.runID, 10)
		obs.Probes[prefix+"run fetches "+run] = gh.runFetchCount(spec.runID) - before["run fetches "+run]
		obs.Probes[prefix+"artifact downloads "+run] = gh.downloadCount(spec.runID) - before["artifact downloads "+run]
	}
}

func r4PreparedCIReadCounts(gh *r4PreparedCIGitHub, specs []r4PreparedCIRunSpec) map[string]int64 {
	out := map[string]int64{}
	for _, spec := range specs {
		run := strconv.FormatInt(spec.runID, 10)
		out["run fetches "+run] = gh.runFetchCount(spec.runID)
		out["artifact downloads "+run] = gh.downloadCount(spec.runID)
	}
	return out
}

func r4PreparedCIRefusalSpecs(kind string) []r4PreparedCIRunSpec {
	switch kind {
	case "artifact-404":
		return []r4PreparedCIRunSpec{
			{runID: 7101, zipBody: "R4P14A404A\rR4P14A404B", wantCode: "ARTIFACT_EXPIRED", prepared: true},
			{runID: 7102, zipBody: "R4P14PLAIN-clean", wantCode: "ARTIFACT_EXPIRED"},
			{runID: 7103, zipBody: "R4P14LF\nTAIL", wantCode: "ARTIFACT_EXPIRED"},
			{runID: 7104, zipBody: "R4P14CRLF\r\nTAIL", wantCode: "ARTIFACT_EXPIRED"},
			{runID: 7105, zipBody: "R4P14MIX\r\r\nTAIL", wantCode: "ARTIFACT_EXPIRED", prepared: true},
			{runID: 7106, zipBody: `R4P14LIT\rTAIL`, wantCode: "ARTIFACT_EXPIRED"},
		}
	case "data-refusal":
		return []r4PreparedCIRunSpec{
			{runID: 7201, jobHeadSHA: "R4P14DATAA\rR4P14DATAB", wantCode: "CHECK_RUN_NOT_THE_RUNS", prepared: true},
			{runID: 7202, jobHeadSHA: "2222222222222222222222222222222222222222", wantCode: "CHECK_RUN_NOT_THE_RUNS"},
			{runID: 7203, jobHeadSHA: "R4P14DCRLF\r\nTAIL", wantCode: "CHECK_RUN_NOT_THE_RUNS"},
			{runID: 7204, jobHeadSHA: "R4P14DMIX\r\r\nTAIL", wantCode: "CHECK_RUN_NOT_THE_RUNS", prepared: true},
			{runID: 7205, jobHeadSHA: "R4P14DLF\nTAIL", wantCode: "CHECK_RUN_NOT_THE_RUNS"},
			{runID: 7206, jobHeadSHA: `R4P14DLIT\rTAIL`, wantCode: "CHECK_RUN_NOT_THE_RUNS"},
		}
	case "renderer-cut":
		// 511 ASCII bytes + "\r\n" + tail puts '\r' at ShownBody's 512th rune and drops '\n'.
		return []r4PreparedCIRunSpec{
			{runID: 7301, zipBody: strings.Repeat("x", 511) + "\r\n" + strings.Repeat("y", 40), wantCode: "ARTIFACT_EXPIRED", prepared: true},
			{runID: 7302, zipBody: strings.Repeat("x", 510) + "\r\n" + strings.Repeat("y", 40), wantCode: "ARTIFACT_EXPIRED"},
		}
	case "existing-key", "historical-row":
		return []r4PreparedCIRunSpec{
			{runID: 7401, zipBody: "R4P14KEEP\rVALUE", wantCode: "ARTIFACT_EXPIRED", prepared: true},
		}
	}
	return nil
}

// r4PreparedCIDrive has s read each spec's run once through entry and answers, on the leased entry,
// the registry instance of the process whose pass read them. Where it has obs, the read is one R4
// window, whose rows go on obs as prefix+"drive" with the settings s's process runs with.
//
// The leased entry reads through exactly one pass of the product's own CI reconcile loop
// (r4PreparedCIPass). The stack holds the loop's lease, so each tick, one as the loop starts and
// then one each second (r4PreparedCIEnv), is skipped until the pass's window gives the lease back.
// At the first drive the process starts again before the window, the CI-results read's lines of
// the process it replaces going on obs under prefix; the restart only sets the pass up, so no
// window holds it. The process's first tick is seen skipped before the window opens.
//
// The webhook entry publishes one envelope each through the shared intake. The intake reads
// envelopes concurrently, so each is published once the one before it is recorded, and every
// program records the runs, and lists them in its results, in one order; the intake's deliveries
// and redeliveries go on obs under prefix.
func r4PreparedCIDrive(t *testing.T, s *r4PreparedStack, js natsgo.JetStreamContext, gh *r4PreparedCIGitHub, entry string, specs []r4PreparedCIRunSpec, seq int, obs *r4Observation, prefix string) string {
	t.Helper()
	leased := entry == "leased"
	instance := ""
	if leased {
		if seq == 1 {
			if obs != nil {
				r4PreparedObserveLog(obs, prefix+"boot|ci-log", r4PreparedProducerLines(s.Process.Output.String(), r4PreparedCILogged))
			}
			s.restart(t, nil)
		}
		instance = r4PreparedAwaitCIStart(t, s)
	}
	mark := len(s.Process.Output.String())
	var window *identifierR4Window
	if obs != nil {
		window = beginR4Window(t, s.Pool, s.Role+" CI drive")
	}
	if leased {
		r4PreparedCIPass(t, s, gh, specs, mark)
	} else {
		r4PreparedCIIntake(t, s, js, specs, seq, obs, prefix)
	}
	if obs != nil {
		r4ObserveWindow(obs, prefix+"drive", r4PreparedWindowSettings(window.end(t), s))
	}
	return instance
}

func r4PreparedCIIntake(t *testing.T, s *r4PreparedStack, js natsgo.JetStreamContext, specs []r4PreparedCIRunSpec, seq int, obs *r4Observation, prefix string) {
	t.Helper()
	r4PreparedAwaitIntakeBound(t, js)
	infoBefore, err := js.ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("%s read delivery intake before publish: %v", s.Role, err)
	}
	var delivered, redelivered int64
	for index, spec := range specs {
		r4PreparedPublishCIWebhook(t, js, spec.runID, r4PreparedCIWebhookID(spec.runID, seq, index))
		delivered, redelivered = r4PreparedAwaitIntakeSettled(t, js)
		r4PreparedAwaitCIRow(t, s, spec.runID)
	}
	if obs != nil {
		obs.Probes[prefix+"intake deliveries"] = delivered - int64(infoBefore.Delivered.Consumer)
		obs.Probes[prefix+"intake redeliveries"] = redelivered - int64(infoBefore.NumRedelivered)
	}
}

// r4PreparedCILease is the CI reconcile's lease (cireconcile.Lease, cireconcile/cireconcile.go:133 at
// W 6cece6d2, :142 at B 9021eea7 and H).
const r4PreparedCILease = "ci-reconcile"

// r4PreparedAwaitCIStart waits until s's process has registered and logged its CI reconcile loop's
// first tick, which comes as the loop starts (DISPATCH_TEST_CI_RECONCILE_AT_START) and, the stack
// holding the loop's lease, is a skip (duty/exclusive.go:336 at W 6cece6d2, B 9021eea7 and H), and
// answers the instance the process registered under (identifierStackProcessOf), under which
// each of its passes records its counts (ci_reconcile_passes.instance).
func r4PreparedAwaitCIStart(t *testing.T, s *r4PreparedStack) string {
	t.Helper()
	var instance string
	r4PreparedPoll(t, s.Role+" CI reconcile loop's first tick, skipped", r4PreparedWait, func() (string, bool) {
		output := s.Process.Output.String()
		instance = identifierStackProcessOf(output).Instance
		skipped := false
		for line := range strings.SplitSeq(output, "\n") {
			fields := parseSlogTextLine(strings.TrimSpace(line))
			if fields["lease"] == r4PreparedCILease && fields["msg"] == "dispatch duty: leased pass skipped" {
				skipped = true
				break
			}
		}
		return fmt.Sprintf("registered=%t skipped=%t", instance != "", skipped), instance != "" && skipped
	})
	return instance
}

// r4PreparedCIPass gives the CI reconcile's lease back for one pass of s's process (r4OnePass), which
// takes the lease back for the stack from the stand-in's listing of the runs, waits for each spec's
// row and the pass's own line, and fails unless the process's lines past mark record exactly that
// one pass (r4OnePassIn).
func r4PreparedCIPass(t *testing.T, s *r4PreparedStack, gh *r4PreparedCIGitHub, specs []r4PreparedCIRunSpec, mark int) {
	t.Helper()
	pass := newR4OnePass(s.identifierRoleStack, r4PreparedCILease)
	gh.holdPass(pass)
	pass.drive(t, s.Role+" CI drive")
	gh.holdPass(nil)
	for _, spec := range specs {
		r4PreparedAwaitCIRow(t, s, spec.runID)
	}
	since := func() string { return s.Process.Output.String()[mark:] }
	r4PreparedPoll(t, s.Role+" CI drive's pass line", r4PreparedWait, func() (string, bool) {
		passes := r4LeasedPassesIn(since(), r4PreparedCILease)
		return fmt.Sprintf("passes=%d", passes), passes > 0
	})
	if err := r4OnePassIn(since(), r4PreparedCILease); err != nil {
		t.Errorf("%s CI drive: %v", s.Role, err)
	}
}

// r4PreparedCIBindInstances binds, in cfg, the instance of the process each of left's leased drives
// read its runs through to right's of the same drive, each read from that process's own
// registration line (r4PreparedAwaitCIStart): the instance each side's window pass records in
// ci_reconcile_passes, whose registration the restart outside the window leaves out of it.
func r4PreparedCIBindInstances(t *testing.T, cfg *r4ComparisonConfig, left, right []string) {
	t.Helper()
	if left == nil || right == nil {
		return
	}
	if len(left) != len(right) {
		t.Errorf("ci-refusal: %d leased drives on the left and %d on the right", len(left), len(right))
		return
	}
	if cfg.IDBinder == nil {
		cfg.IDBinder = newIdentifierIDBinder()
	}
	for i := range left {
		if err := cfg.IDBinder.BindPair(left[i], right[i], "server_processes.instance"); err != nil {
			t.Errorf("ci-refusal: leased drive %d's process instances: %v", i, err)
		}
	}
}

func r4PreparedCIRefusal(t *testing.T, h *identifierRefusalsHarness, entry, kind string) {
	roles := r4PreparedRolesOf(h)
	specs := r4PreparedCIRefusalSpecs(kind)
	if kind == "historical-row" {
		r4PreparedCIHistorical(t, h, entry, specs)
		return
	}

	run := func(role r4PreparedRole) (*r4Observation, map[int64]map[string]any, []string) {
		obs := r4PreparedNewObservation(role.Name)
		gh := r4PreparedNewCIGitHub(t)
		for _, spec := range specs {
			gh.addRun(spec)
		}
		s := r4PreparedStart(t, h, role, r4PreparedStackOptions{GitHubURL: gh.server.URL, Env: r4PreparedCIEnv(t, entry), Label: "ci-" + entry + "-" + kind})
		defer s.stop(t)
		r4PreparedSeedCIProject(t, s, entry)
		js, err := s.Probes.NATSConn.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		before := r4PreparedCIReadCounts(gh, specs)
		instances := []string{r4PreparedCIDrive(t, s, js, gh, entry, specs, 1, obs, "")}
		rows, logged := r4PreparedObserveCI(t, obs, "", s, 0)
		r4PreparedObserveCIReads(obs, "", gh, specs, before)
		for _, spec := range specs {
			row := rows[spec.runID]
			if row["outcome"] != specresults.ReadRefused || row["reason_code"] != spec.wantCode {
				t.Errorf("%s ci-refusal/%s/%s run %d: outcome=%v code=%v, want refused %s", role.Name, entry, kind, spec.runID, row["outcome"], row["reason_code"], spec.wantCode)
			}
			r4PreparedEvidence(t, []string{"D23", "D38"}, fmt.Sprintf("role=%s entry=%s kind=%s run=%d", role.Name, entry, kind, spec.runID), r4PreparedShape(fmt.Sprint(row["reason"])))
		}
		if kind == "existing-key" {
			// The key is read again: the recorded refusal is neither overwritten nor fetched anew.
			again := r4PreparedCIReadCounts(gh, specs)
			instances = append(instances, r4PreparedCIDrive(t, s, js, gh, entry, specs, 2, obs, "repeat|"))
			repeated, _ := r4PreparedObserveCI(t, obs, "repeat|", s, logged)
			if !reflect.DeepEqual(rows, repeated) {
				t.Errorf("%s ci-refusal/%s/%s: repeating the run changed its stored row", role.Name, entry, kind)
			}
			r4PreparedObserveCIReads(obs, "repeat|", gh, specs, again)
			r4PreparedRequireNoCIReads(t, role.Name, gh, specs, again)
		}
		r4PreparedObserveSources(t, obs, s)
		return obs, rows, instances
	}

	var wObs, bObs *r4Observation
	var wRows, bRows map[int64]map[string]any
	var wInstances, bInstances []string
	if roles.Warning != nil {
		wObs, wRows, wInstances = run(*roles.Warning)
	}
	if roles.Base != nil {
		bObs, bRows, bInstances = run(*roles.Base)
	}
	hObs, hRows, hInstances := run(roles.Head)

	for _, spec := range specs {
		label := fmt.Sprintf("ci-refusal/%s/%s/run-%d", entry, kind, spec.runID)
		got, _ := hRows[spec.runID]["reason"].(string)
		if kind == "renderer-cut" && !strings.Contains(got, fmt.Sprintf("… (%d bytes)", len(spec.zipBody))) {
			t.Errorf("%s: the refusal lost ShownBody's existing marker (%s)", label, r4PreparedShape(got))
		}
		if bObs == nil && spec.prepared && r4PreparedHoldsLoneCR(got) {
			t.Errorf("%s: P refusal words hold a raw lone CR (%s)", label, r4PreparedShape(got))
		}
	}
	// The head is compared with B, or in production mode, which runs no B, with W.
	left, leftRows, leftInstances := bObs, bRows, bInstances
	if left == nil {
		left, leftRows, leftInstances = wObs, wRows, wInstances
	}
	var permitted []r4PermittedTransform
	for _, spec := range specs {
		if spec.prepared {
			reason, _ := leftRows[spec.runID]["reason"].(string)
			permitted = append(permitted, r4PreparedPermitCopies("P14-ci-words", left, reason)...)
		}
	}
	wToB, bToH := r4ComparisonConfig{}, r4ComparisonConfig{Permitted: permitted}
	if entry == "leased" {
		r4PreparedCIBindInstances(t, &wToB, wInstances, bInstances)
		r4PreparedCIBindInstances(t, &bToH, leftInstances, hInstances)
	}
	r4PreparedCompareFor(t, h, fmt.Sprintf("ci-refusal/%s/%s", entry, kind), wObs, nil, bObs, hObs, wToB, bToH)
}

// r4PreparedCIHistorical has B record the refused run, read the same key once more itself, and
// stop; H then reads it on the same database. B's own repeat is the baseline H's read of B's row
// is compared with: neither rewrites the row nor reads GitHub for it again. W records and reads
// again on a database of its own, the warning build's baseline of B's repeat. Production mode
// runs no B, and there the historical base seed build, which writes the rows P upgrades, records
// the row.
func r4PreparedCIHistorical(t *testing.T, h *identifierRefusalsHarness, entry string, specs []r4PreparedCIRunSpec) {
	roles := r4PreparedRolesOf(h)
	producer, _ := r4PreparedHistoricalSeedRoles(h)
	start := r4PreparedStartHistorical
	if roles.Base != nil {
		producer, start = *roles.Base, r4PreparedStart
	}
	gh := r4PreparedNewCIGitHub(t)
	gh.addRun(specs[0])
	env := r4PreparedCIEnv(t, entry)
	recordAndRepeat := func(role r4PreparedRole) (*r4Observation, *r4PreparedStack, natsgo.JetStreamContext, map[int64]map[string]any, string) {
		// The observation opens before the first record, whose times the repeat reads back.
		obs := r4PreparedNewObservation(role.Name)
		s := start(t, h, role, r4PreparedStackOptions{GitHubURL: gh.server.URL, Env: env, Label: "ci-hist-" + role.Name})
		r4PreparedSeedCIProject(t, s, entry)
		js, err := s.Probes.NATSConn.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		r4PreparedCIDrive(t, s, js, gh, entry, specs, 1, nil, "")
		// The repeat's lines are those past the first record's, which the first observation takes.
		first, logged := r4PreparedObserveCI(t, r4PreparedNewObservation(role.Name+"-first"), "", s, 0)
		before := r4PreparedCIReadCounts(gh, specs)
		if entry == "leased" {
			// The repeat is the baseline of H's read, which a process started on this database
			// makes, so it reads through the first pass of a process started for it too.
			s.restart(t, nil)
			logged = 0
		}
		instance := r4PreparedCIDrive(t, s, js, gh, entry, specs, 2, obs, "")
		rows, _ := r4PreparedObserveCI(t, obs, "", s, logged)
		r4PreparedObserveCIReads(obs, "", gh, specs, before)
		if !reflect.DeepEqual(first, rows) {
			t.Errorf("%s historical CI refusal: repeat changed its stored row", role.Name)
		}
		r4PreparedRequireNoCIReads(t, role.Name, gh, specs, before)
		r4PreparedObserveSources(t, obs, s)
		return obs, s, js, rows, instance
	}
	var wObs *r4Observation
	var wInstance string
	if roles.Warning != nil {
		var warning *r4PreparedStack
		wObs, warning, _, _, wInstance = recordAndRepeat(*roles.Warning)
		warning.stop(t)
	}
	bObs, base, js, rows, bInstance := recordAndRepeat(producer)
	if reason, _ := rows[specs[0].runID]["reason"].(string); !r4PreparedHoldsLoneCR(reason) {
		t.Fatalf("%s historical CI refusal row holds no lone CR (%s)", producer.Name, r4PreparedShape(reason))
	}
	base.Process.Terminate(t)
	base.Process.WaitExit(t, "stop "+producer.Name+" for historical CI row")

	head := r4PreparedStart(t, h, roles.Head, r4PreparedStackOptions{Peer: base, Env: env, Label: "ci-hist-h"})
	defer head.stop(t)
	hObs := r4PreparedNewObservation(roles.Head.Name)
	before := r4PreparedCIReadCounts(gh, specs)
	hInstance := r4PreparedCIDrive(t, head, js, gh, entry, specs, 3, hObs, "")
	headRows, _ := r4PreparedObserveCI(t, hObs, "", head, 0)
	if !reflect.DeepEqual(rows, headRows) {
		t.Errorf("%s historical CI refusal: reading %s's row changed it", roles.Head.Name, producer.Name)
	}
	r4PreparedObserveCIReads(hObs, "", gh, specs, before)
	r4PreparedRequireNoCIReads(t, roles.Head.Name, gh, specs, before)
	r4PreparedObserveSources(t, hObs, head)
	wToB, bToH := r4ComparisonConfig{}, r4ComparisonConfig{}
	if entry == "webhook" {
		// H publishes into B's stream, whose message-id dedupe would drop an envelope that repeats
		// the id of B's repeat, so each side's drive names its envelopes apart.
		bToH.IDBinder = newIdentifierIDBinder()
		for index, spec := range specs {
			if err := bToH.IDBinder.BindPair(r4PreparedCIWebhookID(spec.runID, 2, index), r4PreparedCIWebhookID(spec.runID, 3, index), "harness CI webhook envelope"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if entry == "leased" {
		if wObs != nil {
			r4PreparedCIBindInstances(t, &wToB, []string{wInstance}, []string{bInstance})
		}
		r4PreparedCIBindInstances(t, &bToH, []string{bInstance}, []string{hInstance})
	}
	r4PreparedCompareFor(t, h, "ci-refusal/"+entry+"/historical-row", wObs, nil, bObs, hObs, wToB, bToH)
}

func r4PreparedCIEnv(t *testing.T, entry string) map[string]string {
	t.Helper()
	env := map[string]string{
		"DISPATCH_TEST_HOOKS":               "1",
		"DISPATCH_TEST_REDELIVERY_INTERVAL": "1h",
	}
	if entry == "leased" {
		env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "1s"
		env["DISPATCH_TEST_CI_RECONCILE_AT_START"] = "1"
		env["DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	} else {
		env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "1h"
	}
	return env
}

func r4PreparedSeedCIProject(t *testing.T, s *r4PreparedStack, entry string) {
	t.Helper()
	if _, err := s.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee, default_repo)
		values ($1, 'R4 CI Results', 'ada@example.test', $2)
		on conflict (key) do update set default_repo = excluded.default_repo`,
		r4PreparedCIProject, r4PreparedCIFull); err != nil {
		t.Fatalf("%s seed CI project: %v", s.Role, err)
	}
	// The project's project_rank_orders row is the one every release's create inserts
	// (r4PreparedSeedArchSource).
	if _, err := s.Pool.Exec(context.Background(), `insert into project_rank_orders (project_key) values ($1) on conflict do nothing`, r4PreparedCIProject); err != nil {
		t.Fatalf("%s seed project_rank_orders: %v", s.Role, err)
	}
	r4PreparedAwaitRankCutover(t, s)
	if entry == "leased" {
		makeCIStateBucket(t, s.NATSURL)
	}
}

func r4PreparedRequireNoCIReads(t *testing.T, role string, github *r4PreparedCIGitHub, specs []r4PreparedCIRunSpec, before map[string]int64) {
	t.Helper()
	for key, count := range r4PreparedCIReadCounts(github, specs) {
		if count != before[key] {
			t.Errorf("%s repeated CI read made %d new %s requests, want zero", role, count-before[key], key)
		}
	}
}
