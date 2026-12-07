package collect

//ci:reads packages/daemon/internal/sim/raw/testdata/captured/** TestACollectionReadsTheCancellingActsEvidence serves the captured actor job log lines and check-run annotations

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// capturedGitHub is a file of raw's captured GitHub samples, which raw's
// testdata/captured/CAPTURED.md says how each was captured.
func capturedGitHub(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "raw", "testdata", "captured", "github", name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// actorLog is a log GitHub could serve of the actor job whose captured extract is name: the
// extract's lines at their own lines of the log and an unrelated line at every other; and the
// extract's lines, the ones the collector keeps.
func actorLog(t *testing.T, name string) (string, []string) {
	t.Helper()
	var extract struct {
		LineCount int `json:"original_line_count"`
		Lines     []struct {
			Number int    `json:"line_number"`
			Text   string `json:"text"`
		} `json:"lines"`
	}
	if err := json.Unmarshal(capturedGitHub(t, name), &extract); err != nil {
		t.Fatal(err)
	}
	lines := make([]string, extract.LineCount)
	for n := range lines {
		lines[n] = fmt.Sprintf("2026-12-06T22:16:00.%07dZ unrelated job output", n+1)
	}
	var kept []string
	for _, line := range extract.Lines {
		lines[line.Number-1] = line.Text
		kept = append(kept, line.Text)
	}
	return strings.Join(lines, "\n") + "\n", kept
}

func TestACollectionReadsTheCancellingActsEvidence(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	// The capacity reads are a census collection's.
	f.cfg.CensusRepository = "acme/repo-1"
	const ci, removed = ".github/workflows/ci.yaml", ".github/workflows/merge-group-removed.yaml"
	started, removal := raw.StartedAct, raw.RemovalAct
	run := func(id int64, path, event, branch, conclusion string) string {
		return fmt.Sprintf(`{"id":%d,"name":"CI","event":%q,"path":%q,"head_branch":%q,"head_sha":%q,"status":"completed",`+
			`"conclusion":%q,"run_attempt":1,"created_at":"2001-03-05T10:00:00Z","run_started_at":"2001-03-05T10:00:00Z",`+
			`"updated_at":"2001-03-05T10:30:00Z"}`, id, event, path, branch, strings.Repeat(strconv.FormatInt(id%10, 10), 40), conclusion)
	}
	queue := func(c string) string { return "gh-readonly-queue/main/pr-7500-" + strings.Repeat(c, 40) }
	// A job that ran holds a runner and a step; one cancelled while queued holds neither.
	job := func(id, run int64, name, conclusion string, ran bool) string {
		held := `"runner_id":0,"runner_name":"","steps":[]`
		if ran {
			held = fmt.Sprintf(`"runner_id":1,"runner_name":"GitHub Actions 1","steps":[{"number":1,"name":"work","status":"completed",`+
				`"conclusion":%q,"started_at":"2001-03-05T10:01:00Z","completed_at":"2001-03-05T10:05:00Z"}]`, conclusion)
		}
		return fmt.Sprintf(`{"id":%d,"name":%q,"run_id":%d,"run_attempt":1,"created_at":"2001-03-05T10:00:00Z",`+
			`"started_at":"2001-03-05T10:01:00Z","completed_at":"2001-03-05T10:05:00Z","status":"completed","conclusion":%q,`+
			`"labels":["ubuntu-24.04-arm"],"check_run_url":"https://api.github.com/repos/acme/repo-1/check-runs/%d",%s}`,
			id, name, run, conclusion, id, held)
	}
	type planned struct {
		run  string
		jobs []string
	}
	plan := map[int64]planned{
		// The started act's run: its actor job ran, and its one cancelled job was cancelled while
		// queued, so no check run of it is read.
		47708988246: {run(47708988246, ci, "merge_group", queue("a"), "cancelled"), []string{
			job(146269995458, 47708988246, "cancel-started", "success", true),
			job(146269995460, 47708988246, "ci-ok", "cancelled", false)}},
		// The run the started act cancelled: of its jobs that ran and were cancelled, the lowest
		// id's check run is read, and the lower job cancelled while queued is passed over.
		47707008048: {run(47707008048, ci, "merge_group", queue("b"), "cancelled"), []string{
			job(146265029000, 47707008048, "ci-ok", "cancelled", false),
			job(146265029866, 47707008048, "envoy-go-race / envoy-go-race (leg 6)", "cancelled", true),
			job(146266436398, 47707008048, "dispatch-browser / shard (2)", "cancelled", true)}},
		// A removal act whose call GitHub accepted, and one whose call it refused with 409.
		47726720661: {run(47726720661, removed, "delete", "main", "success"), []string{
			job(146326592723, 47726720661, "cancel-removed-group", "success", true)}},
		47708986669: {run(47708986669, removed, "delete", "main", "success"), []string{
			job(146269988295, 47708986669, "cancel-removed-group", "success", true)}},
		// A pull request's run that a newer run of its concurrency group cancelled: its first job
		// that ran is read for its checkout lines, and its check run for the cancel's annotation.
		47726702534: {run(47726702534, ci, "pull_request", "legion/ACME-1", "cancelled"), []string{
			job(146327568936, 47726702534, "dispatch-ui / dispatch-ui-harness", "cancelled", true),
			job(146327568980, 47726702534, "envoy-session-stall / envoy-session-stall", "cancelled", true)}},
		// No recorded workflow runs an actor job in a pull request event's run. This one does, so
		// one job's log is the run's checkout evidence and the act's cancellation evidence both.
		9200: {run(9200, ci, "pull_request", "legion/ACME-1", "success"), []string{
			job(9201, 9200, "cancel-started", "success", true)}},
		// A removal act whose log GitHub no longer has.
		9300: {run(9300, removed, "delete", "main", "success"), []string{
			job(9301, 9300, "cancel-removed-group", "success", true)}},
	}
	var listing struct {
		Total int               `json:"total_count"`
		Runs  []json.RawMessage `json:"workflow_runs"`
	}
	if err := json.Unmarshal([]byte(f.allRuns()), &listing); err != nil {
		t.Fatal(err)
	}
	for _, id := range slices.Sorted(maps.Keys(plan)) {
		listing.Runs = append(listing.Runs, json.RawMessage(plan[id].run))
	}
	listing.Total = len(listing.Runs)
	runs, err := json.Marshal(listing)
	if err != nil {
		t.Fatal(err)
	}

	startedLog, startedKept := actorLog(t, "cancel-log-146269995458.json")
	acceptedLog, acceptedKept := actorLog(t, "cancel-log-146326592723.json")
	refusedLog, refusedKept := actorLog(t, "cancel-log-146269988295.json")
	checkout, err := raw.ParseCheckoutLog(capturedGitHub(t, "checkout-139139044228.json"))
	if err != nil {
		t.Fatal(err)
	}
	both := strings.Join([]string{
		"2026-12-06T22:15:00.0000000Z unrelated job output",
		checkout.Lines[0],
		checkout.Lines[1],
		startedKept[0],
		"2026-12-06T22:16:20.0000000Z unrelated job output",
	}, "\n") + "\n"
	logs := map[int64]string{146269995458: startedLog, 146326592723: acceptedLog, 146269988295: refusedLog,
		146327568936: "2026-12-07T01:14:30.0000000Z unrelated job output\n", 9201: both}
	// Each captured listing less its last newline is GitHub's answer byte for byte.
	annotations := map[int64][]byte{
		146265029866: bytes.TrimSuffix(capturedGitHub(t, "annotations-146265029866.json"), []byte("\n")),
		146327568936: bytes.TrimSuffix(capturedGitHub(t, "annotations-146327568936.json"), []byte("\n")),
	}
	idOf := func(p, prefix, suffix string) (int64, bool) {
		rest, prefixed := strings.CutPrefix(p, prefix)
		rest, suffixed := strings.CutSuffix(rest, suffix)
		id, err := strconv.ParseInt(rest, 10, 64)
		return id, prefixed && suffixed && err == nil
	}
	f.capacityHandler = func(w http.ResponseWriter, r *http.Request) bool {
		p := r.URL.Path
		if p == "/repos/acme/repo-1/actions/runs" && r.URL.Query().Get("event") == "" {
			_, _ = w.Write(runs)
			return true
		}
		if id, held := idOf(p, "/repos/acme/repo-1/actions/runs/", "/jobs"); held && plan[id].run != "" {
			fmt.Fprintf(w, `{"total_count":%d,"jobs":[%s]}`, len(plan[id].jobs), strings.Join(plan[id].jobs, ","))
			return true
		}
		// A job whose log this map does not hold is answered the shared fake's 404.
		if id, held := idOf(p, "/repos/acme/repo-1/actions/jobs/", "/logs"); held && logs[id] != "" {
			fmt.Fprint(w, logs[id])
			return true
		}
		if id, held := idOf(p, "/repos/acme/repo-1/check-runs/", "/annotations"); held {
			if annotations[id] == nil {
				t.Errorf("the collection read the annotations of check run %d, no job of a cancelled run's that it reads", id)
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return true
			}
			_, _ = w.Write(annotations[id])
			return true
		}
		return false
	}

	first, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := raw.ReadCapacity(f.cfg.Out)
	if err != nil {
		t.Fatal(err)
	}
	r := facts.Repositories["acme/repo-1"]
	digest := func(body string) string {
		sum := sha256.Sum256([]byte(body))
		return hex.EncodeToString(sum[:])
	}
	// Each row hand-worked from its captured extract (raw's CAPTURED.md).
	for _, row := range []struct {
		job, run int64
		act      raw.CancelAct
		body     string
		want     []raw.CancelLine
	}{
		{146269995458, 47708988246, started, startedLog, []raw.CancelLine{
			{Number: 280, Kind: raw.CancelDecision, Run: 47707008048, Text: startedKept[0]},
			{Number: 280, Kind: raw.CancelCall, Run: 47707008048, Text: startedKept[0], Inferred: true}}},
		{146326592723, 47726720661, removal, acceptedLog, []raw.CancelLine{
			{Number: 262, Kind: raw.CancelDecision, Run: 47725733999, Text: acceptedKept[0]},
			{Number: 263, Kind: raw.CancelCall, Run: 47725733999, Text: acceptedKept[1]},
			{Number: 264, Kind: raw.CancelAccepted, Run: 47725733999, Text: acceptedKept[2]}}},
		{146269988295, 47708986669, removal, refusedLog, []raw.CancelLine{
			{Number: 262, Kind: raw.CancelDecision, Run: 47707008048, Text: refusedKept[0]},
			{Number: 263, Kind: raw.CancelCall, Run: 47707008048, Text: refusedKept[1]},
			{Number: 264, Kind: raw.CancelRefused, Status: 409, Text: refusedKept[2]},
			{Number: 265, Kind: raw.CancelRefused, Run: 47707008048, Status: 409, Text: refusedKept[3]}}},
		{9201, 9200, started, both, []raw.CancelLine{
			{Number: 4, Kind: raw.CancelDecision, Run: 47707008048, Text: startedKept[0]},
			{Number: 4, Kind: raw.CancelCall, Run: 47707008048, Text: startedKept[0], Inferred: true}}},
	} {
		got, held := r.CancelLogs[row.job]
		if !held || got.RunID != row.run || got.Attempt != 1 || got.Act != row.act || got.Digest != digest(row.body) ||
			got.Unavailable != "" || got.ReadAt.IsZero() || !reflect.DeepEqual(got.Lines, row.want) {
			t.Errorf("job %d's cancellation log is %+v (held %t), want run %d's %s lines %+v with the log's digest %s",
				row.job, got, held, row.run, row.act.Job, row.want, digest(row.body))
		}
	}
	if gone := r.CancelLogs[9301]; gone.Unavailable != "http-404" || gone.Digest != "" || len(gone.Lines) != 0 || gone.Act != removal || gone.RunID != 9300 {
		t.Errorf("the log GitHub answered 404 for is kept as %+v, want it unavailable with http-404", gone)
	}
	if len(r.CancelLogs) != 5 {
		t.Errorf("the collection kept the cancellation logs of %v, want the five actor jobs that ran", slices.Sorted(maps.Keys(r.CancelLogs)))
	}
	if kept := r.CheckoutLogs[9200]; kept.JobID != 9201 || kept.Digest != digest(both) || !slices.Equal(kept.Lines, checkout.Lines[:2]) {
		t.Errorf("run 9200's checkout lines are %+v, want job 9201's two checkout lines of the log read once", kept)
	}
	wantDiagnostics := map[int64]raw.CancelDiagnostics{
		47707008048: {RunID: 47707008048, Attempt: 1, JobID: 146265029866, CheckRunID: 146265029866,
			Digest:      "bbbf9578d3137bdf04f5a689aa98c42c65ceb089a3ff706468c649c637073264",
			Annotations: []raw.CancelAnnotation{{Kind: raw.CancelForced, Actor: "github-actions[bot]", Message: "The run was canceled forcefully by @github-actions[bot]."}}},
		47726702534: {RunID: 47726702534, Attempt: 1, JobID: 146327568936, CheckRunID: 146327568936,
			Digest:      "69b0ec185d51709fe261c5f3a57697e9a0057a22830cf34c4a5b01986de48cf6",
			Annotations: []raw.CancelAnnotation{{Kind: raw.CancelConcurrency, Group: "ci-5781", Message: "Canceling since a higher priority waiting request for ci-5781 exists"}}},
	}
	gotDiagnostics := map[int64]raw.CancelDiagnostics{}
	for id, d := range r.CancelDiagnostics {
		if d.ReadAt.IsZero() {
			t.Errorf("run %d's diagnostic has no read time", id)
		}
		d.ReadAt = time.Time{}
		gotDiagnostics[id] = d
	}
	if !reflect.DeepEqual(gotDiagnostics, wantDiagnostics) {
		t.Errorf("the cancelled runs' diagnostics are\n  %+v\nwant\n  %+v", gotDiagnostics, wantDiagnostics)
	}

	// One request a log, the log of job 9201 among them, and one a cancelled run whose job ran.
	logReads, annotationReads := map[string]int{}, map[string]int{}
	for _, sent := range f.github.all() {
		switch {
		case strings.Contains(sent.path, "/actions/jobs/") && strings.HasSuffix(sent.path, "/logs"):
			logReads[sent.path]++
		case strings.HasSuffix(sent.path, "/annotations"):
			annotationReads[sent.path]++
			if query, err := url.ParseQuery(sent.query); err != nil || query.Get("per_page") != "100" {
				t.Errorf("the annotations of %s were read with %q, not 100 a page", sent.path, sent.query)
			}
		}
	}
	wantLogs := map[string]int{}
	for _, id := range []int64{146269995458, 146326592723, 146269988295, 146327568936, 9201, 9301} {
		wantLogs[fmt.Sprintf("/repos/acme/repo-1/actions/jobs/%d/logs", id)] = 1
	}
	if !maps.Equal(logReads, wantLogs) {
		t.Errorf("the collection read the logs %v, want each of %v once", logReads, wantLogs)
	}
	wantAnnotations := map[string]int{
		"/repos/acme/repo-1/check-runs/146265029866/annotations": 1,
		"/repos/acme/repo-1/check-runs/146327568936/annotations": 1,
	}
	if !maps.Equal(annotationReads, wantAnnotations) {
		t.Errorf("the collection read the annotations %v, want %v", annotationReads, wantAnnotations)
	}

	// A resume takes every evidence file whole and reads none of them again.
	f.cfg.Resume = true
	mark := f.github.count()
	second, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, sent := range f.github.since(mark) {
		if strings.HasSuffix(sent.path, "/logs") || strings.HasSuffix(sent.path, "/annotations") {
			t.Errorf("the resume read %s again", sent.path)
		}
	}
	evidence := 0
	for name, sum := range first.Files {
		for _, dir := range []string{raw.CancelLogsDir, raw.CancelDiagnosticsDir, "checkout"} {
			if strings.HasPrefix(name, capacityPath("acme/repo-1", dir)+"/") {
				evidence++
				if second.Files[name] != sum {
					t.Errorf("the resume changed or dropped %s", name)
				}
			}
		}
	}
	if evidence != 9 {
		t.Errorf("the collection wrote %d evidence files, want five cancellation logs, two diagnostics and two checkout records", evidence)
	}
}
