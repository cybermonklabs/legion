//go:build e2e

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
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
	switch {
	case r.Method == http.MethodGet && r.URL.Path == repoPrefix+"/installation":
		writeJSON(http.StatusOK, map[string]any{
			"id": 1, "app_slug": "r4p-ci",
			"permissions": map[string]string{"contents": "read", "actions": "read", "checks": "read", "pull_requests": "read"},
		})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		writeJSON(http.StatusCreated, map[string]any{
			"token": "ghs_r4p_ci", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.EscapedPath(), repoPrefix+"/actions/workflows/") && strings.HasSuffix(r.URL.Path, "/runs"):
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

func r4PreparedPublishCIWebhook(t *testing.T, js natsgo.JetStreamContext, runID int64, seq int) {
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
	id := fmt.Sprintf("r4p-ci-wh-%d-%d", runID, seq)
	topic := contracts.GithubWorkflowSubject(r4PreparedCIOwner, r4PreparedCIRepo, "ci-results_yaml", "completed")
	env := contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, Topic: topic,
		DedupeKey: id, IssuedAt: time.Now().Unix(), Payload: string(payload), TraceID: id,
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

type r4PreparedCIReadShot struct {
	outcome    string
	reasonCode string
	reason     string
	readAt     time.Time
	apiReason  string
}

func r4PreparedAwaitCIRead(t *testing.T, s *r4PreparedStack, runID int64) r4PreparedCIReadShot {
	t.Helper()
	ctx := context.Background()
	var shot r4PreparedCIReadShot
	r4PreparedPoll(t, fmt.Sprintf("%s spec_check_run_reads row for run %d", s.Role, runID), r4PreparedWait, func() (string, bool) {
		err := s.Pool.QueryRow(ctx, `
			select outcome, coalesce(reason_code, ''), coalesce(reason, ''), read_at
			from spec_check_run_reads where repository = $1 and run_id = $2 and attempt = 1`,
			r4PreparedCIFull, runID).Scan(&shot.outcome, &shot.reasonCode, &shot.reason, &shot.readAt)
		if err != nil {
			return fmt.Sprintf("db err=%v", err), false
		}
		return "", true
	})
	ans := s.call(t, credPersonalPerson, http.MethodGet,
		"/api/v1/projects/"+r4PreparedCIProject+"/results?commit="+r4PreparedCIHead, "", nil)
	if ans.status != http.StatusOK {
		t.Fatalf("%s GET project results status=%d", s.Role, ans.status)
	}
	var resp struct {
		RunReads []struct {
			RunID      string `json:"run_id"`
			ReasonCode string `json:"reason_code"`
			Reason     string `json:"reason"`
		} `json:"run_reads"`
	}
	if err := json.Unmarshal(ans.body, &resp); err != nil {
		t.Fatalf("%s decode project results: %v", s.Role, err)
	}
	for _, rr := range resp.RunReads {
		if rr.RunID == strconv.FormatInt(runID, 10) {
			shot.apiReason = rr.Reason
			if rr.ReasonCode != shot.reasonCode {
				t.Errorf("%s API run_reads reason_code=%q != DB %q", s.Role, rr.ReasonCode, shot.reasonCode)
			}
		}
	}
	if shot.apiReason != shot.reason {
		t.Errorf("%s API run_reads reason differs from DB spec_check_run_reads.reason (%s vs %s)",
			s.Role, r4PreparedShape(shot.apiReason), r4PreparedShape(shot.reason))
	}
	return shot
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

func r4PreparedCIRefusal(t *testing.T, h *identifierRefusalsHarness, entry, kind string) {
	roles := r4PreparedRolesOf(h)
	specs := r4PreparedCIRefusalSpecs(kind)

	if kind == "historical-row" {
		if roles.Base == nil {
			t.Fatal("historical CI refusal row requires B producer (complete mode)")
		}
		gh := r4PreparedNewCIGitHub(t)
		gh.addRun(specs[0])
		env := r4PreparedCIEnv(t, entry)
		base := r4PreparedStart(t, h, *roles.Base, r4PreparedStackOptions{GitHubURL: gh.server.URL, Env: env, Label: "ci-hist-b"})
		r4PreparedSeedCIProject(t, base, entry)
		js, err := base.Probes.NATSConn.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		if entry == "leased" {
			base.restart(t, nil)
		} else {
			r4PreparedAwaitIntakeBound(t, js)
			r4PreparedPublishCIWebhook(t, js, specs[0].runID, 1)
		}
		storedB := r4PreparedAwaitCIRead(t, base, specs[0].runID)
		if !r4PreparedHoldsLoneCR(storedB.reason) {
			t.Fatalf("B historical CI refusal row holds no lone CR (%s)", r4PreparedShape(storedB.reason))
		}
		fetchesBefore := gh.runFetchCount(specs[0].runID)
		downloadsBefore := gh.downloadCount(specs[0].runID)
		base.Process.Terminate(t)
		base.Process.WaitExit(t, "stop B for historical CI row")

		head := r4PreparedStart(t, h, roles.Head, r4PreparedStackOptions{Peer: base, Env: env, Label: "ci-hist-h"})
		defer head.stop(t)
		if entry == "leased" {
			r4PreparedAwaitCIRecPass(t, head, 1)
		} else {
			r4PreparedAwaitIntakeBound(t, js)
			r4PreparedPublishCIWebhook(t, js, specs[0].runID, 2)
			r4PreparedPoll(t, "webhook ack of historical CI row", r4PreparedWait, func() (string, bool) {
				info, err := js.ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
				if err != nil {
					return err.Error(), false
				}
				return fmt.Sprintf("pending=%d ack_pending=%d", info.NumPending, info.NumAckPending), info.NumPending == 0 && info.NumAckPending == 0
			})
		}
		afterH := r4PreparedAwaitCIRead(t, head, specs[0].runID)
		if afterH.reason != storedB.reason || !afterH.readAt.Equal(storedB.readAt) {
			t.Errorf("ci-refusal/%s/historical-row: H rewrote historical row (%s vs %s)", entry, r4PreparedShape(afterH.reason), r4PreparedShape(storedB.reason))
		}
		if gh.runFetchCount(specs[0].runID) != fetchesBefore || gh.downloadCount(specs[0].runID) != downloadsBefore {
			t.Errorf("ci-refusal/%s/historical-row: H newly fetched already-recorded historical run (fetches %d->%d downloads %d->%d)",
				entry, fetchesBefore, gh.runFetchCount(specs[0].runID), downloadsBefore, gh.downloadCount(specs[0].runID))
		}
		return
	}

	run := func(role r4PreparedRole) map[int64]r4PreparedCIReadShot {
		gh := r4PreparedNewCIGitHub(t)
		for _, spec := range specs {
			gh.addRun(spec)
		}
		s := r4PreparedStart(t, h, role, r4PreparedStackOptions{
			GitHubURL: gh.server.URL,
			Env:       r4PreparedCIEnv(t, entry),
			Label:     "ci-" + entry + "-" + kind,
		})
		defer s.stop(t)
		r4PreparedSeedCIProject(t, s, entry)
		js, err := s.Probes.NATSConn.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		if entry == "leased" {
			s.restart(t, nil)
		} else {
			r4PreparedAwaitIntakeBound(t, js)
			for i, spec := range specs {
				r4PreparedPublishCIWebhook(t, js, spec.runID, i+1)
			}
		}

		out := map[int64]r4PreparedCIReadShot{}
		for _, spec := range specs {
			shot := r4PreparedAwaitCIRead(t, s, spec.runID)
			if shot.outcome != specresults.ReadRefused || shot.reasonCode != spec.wantCode {
				t.Fatalf("%s ci-refusal/%s/%s run %d: outcome=%q code=%q, want refused %q",
					role.Name, entry, kind, spec.runID, shot.outcome, shot.reasonCode, spec.wantCode)
			}
			out[spec.runID] = shot
			r4PreparedEvidence(t, []string{"D23"}, fmt.Sprintf("role=%s entry=%s kind=%s run=%d code=%s", role.Name, entry, kind, spec.runID, shot.reasonCode), r4PreparedShape(shot.reason))
		}

		if entry == "leased" && (kind == "artifact-404" || kind == "renderer-cut") {
			var succeeded bool
			var cause string
			if err := s.Pool.QueryRow(context.Background(),
				`select succeeded, coalesce(cause, '') from github_read_attempts where read = $1`,
				string(githubreads.CIReconcile)).Scan(&succeeded, &cause); err == nil && !succeeded {
				t.Errorf("%s ci-refusal/leased/%s: consumed 404 recorded ci_reconcile as failed (%s)", role.Name, kind, r4PreparedShape(cause))
			}
		}

		if kind == "existing-key" {
			first := out[specs[0].runID]
			dlBefore := gh.downloadCount(specs[0].runID)
			fetchesBefore := gh.runFetchCount(specs[0].runID)
			if entry == "leased" {
				passes := len(ciReconcilePasses(s.Process.Output.String()))
				r4PreparedAwaitCIRecPass(t, s, passes+1)
			} else {
				r4PreparedPublishCIWebhook(t, js, specs[0].runID, 99)
				r4PreparedPoll(t, "repeat webhook ack", r4PreparedWait, func() (string, bool) {
					info, err := js.ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
					if err != nil {
						return err.Error(), false
					}
					return fmt.Sprintf("pending=%d ack_pending=%d", info.NumPending, info.NumAckPending), info.NumPending == 0 && info.NumAckPending == 0
				})
			}
			again := r4PreparedAwaitCIRead(t, s, specs[0].runID)
			if again.reason != first.reason || !again.readAt.Equal(first.readAt) {
				t.Errorf("%s ci-refusal/%s/existing-key: repeat overwrote recorded refusal row", role.Name, entry)
			}
			if gh.downloadCount(specs[0].runID) != dlBefore || gh.runFetchCount(specs[0].runID) != fetchesBefore {
				t.Errorf("%s ci-refusal/%s/existing-key: repeat re-fetched GitHub (fetches %d->%d downloads %d->%d)",
					role.Name, entry, fetchesBefore, gh.runFetchCount(specs[0].runID), dlBefore, gh.downloadCount(specs[0].runID))
			}
		}
		return out
	}

	if roles.Warning != nil && kind == "artifact-404" {
		run(*roles.Warning)
	}
	var base map[int64]r4PreparedCIReadShot
	if roles.Base != nil {
		base = run(*roles.Base)
	}
	head := run(roles.Head)

	for _, spec := range specs {
		label := fmt.Sprintf("ci-refusal/%s/%s/run-%d", entry, kind, spec.runID)
		got := head[spec.runID].reason
		if base == nil {
			if spec.prepared && r4PreparedHoldsLoneCR(got) {
				t.Errorf("%s: new CI refusal words hold a raw lone CR (%s)", label, r4PreparedShape(got))
			}
			continue
		}
		want := base[spec.runID].reason
		if spec.prepared {
			r4PreparedRequirePrepared(t, label, want, got)
		} else {
			r4PreparedRequireSame(t, label, want, got)
		}
		if marker := fmt.Sprintf("… (%d bytes)", len(spec.zipBody)); kind == "renderer-cut" && !strings.Contains(got, marker) {
			t.Errorf("%s: renderer-cut lost ShownBody's existing marker (%s)", label, r4PreparedShape(got))
		}
	}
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
	if entry == "leased" {
		makeCIStateBucket(t, s.NATSURL)
	}
}

func r4PreparedAwaitCIRecPass(t *testing.T, s *r4PreparedStack, want int) {
	t.Helper()
	r4PreparedPoll(t, fmt.Sprintf("%s >=%d ci reconcile pass(es)", s.Role, want), r4PreparedWait, func() (string, bool) {
		got := len(ciReconcilePasses(s.Process.Output.String()))
		return fmt.Sprintf("passes=%d want=%d", got, want), got >= want
	})
}
