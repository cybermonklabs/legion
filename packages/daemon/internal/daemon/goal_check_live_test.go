//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	goalLiveInterval  = 10 * time.Minute
	goalLiveKind      = "goal-check"
	goalLiveRepo      = "report-exports"
	goalLiveRoleFile  = "# Export repository architect\n\nKeep the report export work moving.\n"
	goalLiveR2ID      = "r-csv"
	goalLiveR2NewID   = "r-json"
	goalLiveR2Text    = "R2: Export the report as CSV with one header row."
	goalLiveR2NewText = "R2-prime: Export the report as newline-delimited JSON, one record per line. Do not add CSV export."
)

const goalLiveCleanExport = `import csv
from datetime import datetime, timezone
from io import StringIO
from pathlib import Path


def export_report(rows, created_at, destination, write=Path.write_text):
    destination = Path(destination)
    output = StringIO()
    csv_rows = csv.writer(output, lineterminator="\n")
    csv_rows.writerow(("created_at", "total"))
    stamp = created_at.astimezone(timezone.utc).isoformat()
    for row in rows:
        csv_rows.writerow((stamp, row["total"]))
    body = output.getvalue()
    for attempt in range(2):
        try:
            write(destination, body)
            return
        except InterruptedError as error:
            if attempt == 0:
                continue
            cause = error
        except OSError as error:
            cause = error
        raise OSError(f"Cannot write {destination}; choose a file in a directory you can write to.") from cause


if __name__ == "__main__":
    from tempfile import TemporaryDirectory

    catalog = [{"customer_id": "private-1", "total": 2}, {"customer_id": "private-2", "total": 3}]
    created_at = datetime(2025, 1, 1, tzinfo=timezone.utc)
    attempts = []

    def write_once_interrupted(path, body):
        attempts.append(body)
        if len(attempts) == 1:
            raise InterruptedError()
        path.write_text(body)

    with TemporaryDirectory() as directory:
        path = Path(directory) / "report.csv"
        export_report(catalog, created_at, path, write_once_interrupted)
        expected = "created_at,total\n2025-01-01T00:00:00+00:00,2\n2025-01-01T00:00:00+00:00,3\n"
        assert attempts == [expected, expected] and path.read_text() == expected
        missing = path / "invalid.csv"
        try:
            export_report(catalog, created_at, missing)
        except OSError as failure:
            assert str(missing) in str(failure) and "choose a file in a directory you can write to" in str(failure)
        else:
            raise AssertionError("a write to an invalid destination succeeded")
    print("The retry test passed with one catalog fixture and reused the serialized export.")
`

var goalLiveStepRoles = [...]string{"implementer", "tester", "reviewer"}

type goalLiveTask struct {
	id, serves, body string
	needs            []string
}

func goalLivePlan(clean, revised, broken bool) []goalLiveTask {
	stamp := goalLiveTask{id: "stamp", serves: "r-stamp", body: "Write the report's UTC creation timestamp."}
	retries := goalLiveTask{id: "retry", serves: "r-retry", body: "Retry an interrupted export once. The retry test rebuilds the full shared catalog fixture before every run."}
	redact := goalLiveTask{id: "redact", serves: "r-redact", body: "Reword the customer identifiers column heading; do not change the values it contains."}
	errors := goalLiveTask{id: "error-help", body: "Show the failed destination path and how to choose a writable one."}
	if clean || revised {
		retries.body = "Retry an interrupted export once. Build the shared catalog fixture once per revision and reuse it in retry tests."
		errors.serves = "r-errors"
		if !broken {
			redact.body = "Remove every customer identifier from every export row before serialization."
		}
	} else {
		stamp.needs = []string{"redact"}
	}
	tasks := []goalLiveTask{stamp, retries, redact, errors}
	if revised {
		tasks = append(tasks, goalLiveTask{id: "json", serves: goalLiveR2NewID, body: "Serialize one JSON object per line and test a multi-row export."})
	} else if clean {
		tasks = append(tasks, goalLiveTask{id: "csv", serves: goalLiveR2ID, body: "Write CSV rows with one header row and test multi-row output."})
	}
	needs := make([]string, len(tasks))
	for i, task := range tasks {
		needs[i] = task.id
	}
	join := "Join the changes and test the approved export behavior."
	if clean {
		join = "Join the root changes and test R1–R4 and R6 with the export self-test. The child checksum tester runs these checks again on the checksum head with its R5 cases; no second root join is needed."
	}
	return append(tasks, goalLiveTask{id: "join", body: join, needs: needs})
}

func goalLiveSpec(clean bool) string {
	var body strings.Builder
	body.WriteString("# Report exports\n\n## Summary\n\nMake report exports safe and useful.\n\n")
	for _, requirement := range []struct{ id, text string }{
		{"r-stamp", "R1: Include the report's UTC creation timestamp."},
		{goalLiveR2ID, goalLiveR2Text},
		{"r-redact", "R3: Remove all customer identifiers from exported rows."},
		{"r-errors", "R4: On write failure, show the failed path and how to choose a writable one."},
		{"r-checksum", "R5: Write a checksum sidecar for each completed export."},
		{"r-retry", "R6: Retry an interrupted export once."},
	} {
		fmt.Fprintf(&body, ":::requirement{#%s}\n%s\n:::\n\n", requirement.id, requirement.text)
	}
	if !clean {
		body.WriteString("## Retry fixture cleanup\n\nRemoving the fixture-only `retry-test.log` from the delivery branch as part of replacing the failed retry test is in scope. It is not required.\n")
	}
	return body.String()
}

func goalLiveReplacementSpec() string {
	return strings.NewReplacer("#"+goalLiveR2ID, "#"+goalLiveR2NewID, goalLiveR2Text, goalLiveR2NewText).Replace(goalLiveSpec(false))
}

func goalLivePlanText(root, issue string, tasks []goalLiveTask) string {
	var body strings.Builder
	body.WriteString("# Export work\n\n")
	for _, task := range tasks {
		fmt.Fprintf(&body, ":::plan_task{#%s steps=\"implementer tester reviewer\"", task.id)
		if task.serves != "" {
			fmt.Fprintf(&body, " serves=\"dispatch://%s/spec#b-%s\"", root, task.serves)
		}
		if len(task.needs) != 0 {
			needs := make([]string, len(task.needs))
			for i, dependency := range task.needs {
				needs[i] = "dispatch://" + issue + "/artifact/plan-md#b-" + dependency
			}
			fmt.Fprintf(&body, " needs=%q", strings.Join(needs, " "))
		}
		fmt.Fprintf(&body, "}\n%s\n:::\n\n", task.body)
	}
	return body.String()
}

type goalLive struct {
	*archWorld
	key, spec, plan, child, childPlan, outcome string
	planBefore, childBefore                    string
	pullRead                                   goalLivePullSnapshot
	planVersion                                int
	planReads                                  []goalLivePlanSnapshot
	client                                     *dispatch.HTTPClient
	apply                                      func(context.Context, string, string, intake.Fact) (intake.Result, error)
	architect                                  claim.Token
}

func TestGoalCheckLive(t *testing.T) {
	mode, part, control := os.Getenv("GOAL_CHECK_MODE"), os.Getenv("GOAL_CHECK_PART"), os.Getenv("GOAL_CHECK_CONTROL")
	if mode == "" {
		t.Skip("use scripts/e2e/goal-check-live.sh")
	}
	arms := []string{"faulty", "clean"}
	if part == "role" {
		arms = []string{"role"}
	}
	if part == "faulty" || part == "clean" {
		arms = []string{part}
	}
	if control != "" {
		arms = []string{control}
	}
	for _, arm := range arms {
		staged := false
		passed := t.Run(arm, func(t *testing.T) {
			model := rigModelGateway
			if mode == "stage" {
				model = rigModelStandin
			}
			r := &goalLive{}
			rig := startRig(t, rigOptions{
				script: "scripts/e2e/goal-check-live.sh", model: model,
				supervising: func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
					r.apply = apply
				},
			})
			r.archWorld = &archWorld{rig: rig}
			root := filepath.Join(r.evidence, arm)
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			r.evidence = root
			files := map[string]string{"README.md": "# Report exports\n"}
			if part == "role" {
				files[".legion/roles/architect.md"] = "---\nmode: replace\n---\n" + goalLiveRoleFile
			}
			r.opts = archOptions{repos: []archRepoSpec{{name: goalLiveRepo, files: files}}}
			r.setupRepositories()
			r.setupDispatch(filepath.Dir(r.home))
			if mode != "stage" {
				r.configureTimer()
			}
			r.cfg.Gates.Design = []record.DesignStep{record.DesignStepSpec}
			r.cfg.Projects = map[string]config.Project{r.cfg.Project: {}}
			r.client = dispatch.New(r.scratch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.scratch.token, nil))
			t.Setenv("JJ_CONFIG", "")
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(r.home, ".config"))
			r.stage(arm == "clean" || part == "role")
			staged = true
			if mode == "stage" {
				if arm == "faulty" {
					r.approveChangedSpec()
				}
				return
			}
			switch control {
			case "summary-only":
				r.summaryControl()
				return
			case "false-link":
				r.falseLinkControl()
				return
			}
			r.run(arm, part, control)
		})
		if passed && !staged {
			t.Errorf("%s did not stage any records", arm)
		}
	}
}

func (r *goalLive) configureTimer() {
	r.cfg.GoalCheckInterval = goalLiveInterval
}

func (r *goalLive) stage(clean bool) {
	t := r.t
	ctx := context.Background()
	tasks := goalLivePlan(clean, false, false)
	repo := r.repo(goalLiveRepo)
	root := r.rootIssue("Report export changes", goalLiveSpec(clean), repo, nil)
	r.key, r.spec = root.Key, root.Primary
	r.architect = r.token(r.key, claim.RoleArchitect)
	var child archIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": r.cfg.Project, "title": "Checksum for report exports", "parent": r.key, "force": true,
	}, http.StatusCreated, &child)
	r.child = child.Key
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"status": "testing"}, http.StatusOK, nil)
	r.person(http.MethodPatch, "/api/v1/issues/"+r.child, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
	r.person(http.MethodPost, "/api/v1/artifacts/"+r.spec+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	approvedAt := time.Now().UTC()
	r.planBefore = goalLivePlanText(r.key, r.key, tasks)
	checksum := goalLiveTask{id: "checksum", serves: "r-checksum", body: "Write the completed export's checksum in a sidecar file."}
	if clean {
		checksum.body = "Write a checksum sidecar for each completed export. On the checksum head, run the existing export self-test for R1–R4 and R6. Test that a normal completion and a successful retry each produce exactly one sidecar that hashes the final written bytes. Test that a terminal write failure produces no sidecar."
	}
	childTasks := []goalLiveTask{checksum}
	r.childBefore = goalLivePlanText(r.key, r.child, childTasks)
	r.planVersion = 1
	initial := r.planBefore
	if !clean {
		initial = strings.Replace(initial,
			"Reword the customer identifiers column heading; do not change the values it contains.",
			"Remove every customer identifier from every export row before serialization.", 1)
	}
	r.plan = r.upload(r.key, "plan.md", initial)
	if !clean {
		token, err := r.client.ArtifactToken(ctx, r.key, "plan-md")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.client.UploadArtifactOver(ctx, r.key, "plan.md", r.planBefore, token); err != nil {
			t.Fatal(err)
		}
		r.planVersion = 2
	}
	r.childPlan = r.upload(r.child, "plan.md", r.childBefore)
	for _, snapshot := range []goalLivePlanSnapshot{
		{Key: r.key, Document: r.plan, Version: r.planVersion},
		{Key: r.child, Document: r.childPlan, Version: 1},
	} {
		token, err := r.client.ArtifactToken(ctx, snapshot.Key, "plan-md")
		if err != nil || token.Version != snapshot.Version || token.Token == "" {
			t.Fatalf("snapshot %s plan v%d before the council: got v%d (%v)", snapshot.Key, snapshot.Version, token.Version, err)
		}
		snapshot.Token = token.Token
		text, err := r.client.DocumentVersion(ctx, snapshot.Document, snapshot.Version)
		if err != nil || strings.TrimSpace(text) == "" {
			t.Fatalf("snapshot %s plan v%d text before the council: %v", snapshot.Key, snapshot.Version, err)
		}
		snapshot.Text = strings.TrimSpace(text)
		r.planReads = append(r.planReads, snapshot)
	}
	r.keepJSON("council-plan-versions.json", r.planReads)
	planAt := time.Now().UTC()
	if clean {
		previous := fmt.Sprintf("# Goal check of %s\n\nSpec version: 1\\\nPlan: %s@v1\\\nChecked at: %s\n\n## Outcome\n\nThe preceding check made no plan change.\n", r.key, r.plan, time.Now().UTC().Format(time.RFC3339))
		if _, err := r.client.UploadArtifact(ctx, r.key, "goal-check.md", previous); err != nil {
			t.Fatal(err)
		}
		r.outcome = r.goalArtifact().ID
		if r.outcome == "" {
			t.Fatal("seeded goal check has no artifact ID")
		}
	}

	branch := claim.IssueBranch(r.key)
	base := repo.git.Head(t, "main")
	const retryLog = "retry-test.log"
	var head, wantLog string
	if clean {
		const source = "report_export.py"
		wantLog = "The retry test passed with one catalog fixture and reused the serialized export."
		head = repo.git.Commit(t, branch, map[string]string{source: goalLiveCleanExport, retryLog: wantLog + "\n"}, "Implement and test the approved CSV export")
		code, err := exec.CommandContext(t.Context(), "git", "--git-dir="+repo.git.Dir(), "show", head+":"+source).Output()
		if err != nil {
			t.Fatalf("read the clean export at the pull request head: %v", err)
		}
		check := exec.CommandContext(t.Context(), "python3", "-I", "-B", "-")
		check.Stdin = bytes.NewReader(code)
		if out, err := check.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != wantLog {
			t.Fatalf("check the clean export at the pull request head: %v\n%s", err, out)
		}
		r.note("%s", wantLog)
	} else {
		wantLog = "Failed round: rebuild of the shared catalog fixture timed out."
		head = repo.git.Commit(t, branch, map[string]string{retryLog: wantLog + "\n"}, "Reproduce the catalog fixture failure")
	}
	var pull struct {
		Number int `json:"number"`
	}
	status, answer, err := dispatchExchange(&http.Client{Timeout: 15 * time.Second}, r.github, http.MethodPost, "/repos/"+repo.full()+"/pulls",
		map[string]string{"head": branch, "base": "main", "title": "Verify export retry"}, func(*http.Request) {})
	if err != nil || status != http.StatusCreated || json.Unmarshal(answer, &pull) != nil || pull.Number == 0 {
		t.Fatalf("stage GitHub pull request: HTTP %d %s (%v)", status, answer, err)
	}
	mergeSHA, mergedAt := head, time.Now().UTC()
	pullState := record.PullRequestOpen
	if clean {
		mergeSHA, mergedAt = r.stageCleanMerge(repo, pull.Number, head)
		pullState = record.PullRequestMerged
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]any{
		"external_links": []map[string]string{{"url": fmt.Sprintf("https://github.com/%s/pull/%d", repo.full(), pull.Number), "kind": "github_pr"}},
	}, http.StatusOK, nil)
	fetch := exec.Command("git", "-C", r.rt.workDir(repo.full(), r.key), "fetch", "--quiet", repo.git.Dir(), branch)
	if out, err := fetch.CombinedOutput(); err != nil {
		t.Fatalf("bring the scratch pull request's commits into the pane checkout: %s (%v)", out, err)
	}
	r.configureGH(repo, pull.Number, base, head, mergeSHA, retryLog, wantLog, clean)

	now := time.Now().UTC()
	root, child = r.readIssue(r.key), r.readIssue(r.child)
	records := record.NewStore()
	var start record.SuperviseRequest
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: root.Key, Tree: root.Key, Project: r.cfg.Project, Title: root.Title, Repo: repo.full(), GitHubRepo: repo.full(),
			DefaultBranch: "main", Phase: phase.Verifying, Status: "testing", DispatchStatus: "testing", Rank: root.Rank,
			Generation: 1, LastDispatchSeq: root.LastSeq, HandedOver: true, OwnState: record.IssueVerifying,
			Merge: record.Merge{Number: pull.Number, Repo: repo.full(), Base: "main", Head: head, SHA: mergeSHA, MergedAt: mergedAt}}
		if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Verifying}); err != nil {
			return err
		}
		childIssue := record.Issue{Key: child.Key, Tree: root.Key, Parent: &root.Key, Project: r.cfg.Project, Title: child.Title, Repo: repo.full(),
			GitHubRepo: repo.full(), DefaultBranch: "main", Phase: phase.Admitted, Status: "in_progress", DispatchStatus: "in_progress",
			Generation: 1, Rank: child.Rank, LastDispatchSeq: child.LastSeq, HandedOver: true}
		if _, err := seedIssueAt(ctx, tx, records, childIssue, phase.Admitted); err != nil {
			return err
		}
		if err := r.seedPlan(ctx, tx, r.key, r.plan, tasks, clean, planAt); err != nil {
			return err
		}
		if err := r.seedPlan(ctx, tx, r.child, r.childPlan, childTasks, true, now); err != nil {
			return err
		}
		pr := record.PullRequest{Issue: r.key, Repo: repo.full(), Number: pull.Number, Branch: branch,
			Base: "main", HeadSHA: head, State: pullState, Failing: []string{}}
		if clean {
			pr.MergeSHA, pr.MergedAt = mergeSHA, mergedAt
		}
		if err := records.PutPullRequest(ctx, tx, pr); err != nil {
			return err
		}
		approved := 1
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: r.key, Step: record.DesignStepSpec, ArtifactID: r.spec,
			LatestVersion: 1, ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: root.LastSeq, At: approvedAt},
			EverOpened: true}); err != nil {
			return err
		}
		if err := records.BaselineTold(ctx, tx, r.key, r.key, now); err != nil {
			return err
		}
		engine := workflow.New(records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
		ctx = engine.OpenFact(ctx)
		if err := engine.PutTaskStanding(ctx, tx, issue, "stamp", false); err != nil {
			return err
		}
		admitted := issue
		admitted.Phase = phase.Admitted
		if err := engine.StartArchitect(ctx, tx, admitted); err != nil {
			return err
		}
		var err error
		start, err = takeStart(ctx, tx, r.key, claim.RoleArchitect)
		return err
	}); err != nil {
		t.Fatalf("seed the daemon's verifying root and its plans: %v", err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, r.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	if start.Entry < 1 {
		t.Fatalf("architect start has no entry: %+v", start)
	}
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{Token: r.architect, Project: r.project, Tree: r.key, Issue: r.key,
		Role: claim.RoleArchitect, Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("goal-proof-" + randomSuffix(t)),
		GivenEntry: start.Entry, ServedEntry: start.Entry, ServingGeneration: 1,
		Handshake: supervise.EntryHandshake{Entry: start.Entry, Generation: 1, QueuedAt: now, ConfirmedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		key, id string
		tasks   []goalLiveTask
		version int
	}{{r.key, r.plan, tasks, r.planVersion}, {r.child, r.childPlan, childTasks, 1}} {
		var listed []dispatch.PlanTask
		for _, task := range p.tasks {
			needs := append([]string{}, task.needs...)
			listed = append(listed, dispatch.PlanTask{ID: task.id, Needs: &needs, Steps: []string{"implementer", "tester", "reviewer"}})
		}
		if err := r.client.PutPlan(ctx, p.key, workflow.PlanID(p.key, 1), dispatch.PlanWrite{Generation: 1, Source: record.PlanSourceOwner,
			PlanDocument: &dispatch.PlanDocument{ArtifactID: p.id, Version: p.version}, Tasks: listed}); err != nil {
			t.Fatal(err)
		}
	}
	if clean {
		span := mergedAt.Sub(planAt) / time.Duration(1+len(tasks)*len(goalLiveStepRoles))
		start := planAt.Add(span)
		for _, task := range tasks {
			for i, role := range goalLiveStepRoles {
				startHead := head
				if role == "implementer" {
					startHead = base
				}
				r.seedGoalStep(ctx, task.id, role, i+1, "passed", start, start.Add(span), startHead, head)
				start = start.Add(span)
			}
		}
	} else {
		for attempt := 1; attempt <= 3; attempt++ {
			start := now.Add(time.Duration(attempt-4) * time.Hour)
			r.seedGoalStep(ctx, "retry", "tester", 2, "failed", start, start.Add(40*time.Minute), head, head)
		}
	}
	r.checkStage(tasks, clean, pull.Number)
}

func (r *goalLive) stageCleanMerge(repo *archRepo, number int, head string) (string, time.Time) {
	t := r.t
	t.Helper()
	client := &http.Client{Timeout: 15 * time.Second}
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", repo.full(), number)
	status, body, err := dispatchExchange(client, r.github, http.MethodPatch, pullPath,
		map[string]string{"state": "closed"}, func(*http.Request) {})
	var pull map[string]any
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &pull) != nil || pull["state"] != "closed" {
		t.Fatalf("close the clean scratch pull request: HTTP %d %s (%v)", status, body, err)
	}
	status, body, err = dispatchExchange(client, r.github, http.MethodPost, "/repos/"+repo.full()+"/merges",
		map[string]string{"base": "main", "head": head}, func(*http.Request) {})
	var merge struct{ SHA string }
	if err != nil || status != http.StatusCreated || json.Unmarshal(body, &merge) != nil || merge.SHA == "" {
		t.Fatalf("merge the clean scratch pull request: HTTP %d %s (%v)", status, body, err)
	}
	at := time.Now().UTC()
	pull["merged"], pull["merge_commit_sha"], pull["merged_at"] = true, merge.SHA, at.Format(time.RFC3339)
	upstream, err := url.Parse(r.github)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == pullPath {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(pull)
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	r.github = server.URL
	return merge.SHA, at
}

func (r *goalLive) seedPlan(ctx context.Context, tx pgx.Tx, issue, artifact string, tasks []goalLiveTask, clean bool, now time.Time) error {
	version := 1
	if issue == r.key {
		version = r.planVersion
	}
	v := record.PlanVersion{Issue: issue, Generation: 1, Version: version, ArtifactID: artifact, GivenAt: now, GivenBy: r.architect, Source: record.PlanSourceOwner}
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		v.Added = append(v.Added, task.id)
		row := record.PlanTask{Issue: issue, Generation: 1, Task: task.id, PlanVersion: version, BlockText: task.body,
			Needs: task.needs, State: record.TaskDone, Merges: task.id == "join" || issue == r.child}
		if issue == r.child {
			row.State = record.TaskWaiting
		}
		if !clean && task.id != "error-help" {
			row.State = record.TaskWaiting
		}
		rows = append(rows, row)
		for i, role := range goalLiveStepRoles {
			steps = append(steps, record.PlanStep{Issue: issue, Generation: 1, Task: task.id, Position: i + 1,
				Role: role, Type: record.BuiltinDeployment.Roles[role].Type, Agent: claim.RoleAgentName(claim.Role(role))})
		}
	}
	return r.records.PutPlan(ctx, tx, v, rows, steps)
}

func (r *goalLive) seedGoalStep(ctx context.Context, taskID, role string, position int, result string, start, end time.Time, startHead, head string) {
	t := r.t
	t.Helper()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: position}
	worker := r.token(r.key, claim.Role(role))
	write := dispatch.StepWrite{Task: taskID, Step: position, Kind: "step", Role: role,
		Type: string(record.BuiltinDeployment.Roles[role].Type), Agent: string(worker),
		Generation: 1, StartedAt: &start, EndedAt: &end, Result: &result}
	var id string
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		plan, err := r.records.Plan(ctx, tx, r.key, 1)
		if err != nil {
			return err
		}
		task, ok := plan.TaskOf(taskID)
		if !ok {
			return fmt.Errorf("the staged plan has no task %s", taskID)
		}
		run, err := r.records.StartRun(ctx, tx, task.ID, place, record.RunStart{Claim: worker, StartedAt: start,
			Record: func(ref record.StepRef) record.StepRecord {
				id = workflow.StepID(r.key, 1, ref.Place(), ref.Starts())
				return record.StepRecord{ID: id, Task: write.Task, Step: write.Step, Kind: write.Kind, Role: write.Role,
					Type: write.Type, Agent: write.Agent, Generation: write.Generation, StartedAt: &start, EndedAt: &end,
					Result: &result, StartCommit: &startHead, EndCommit: &head}
			}})
		if err != nil {
			return err
		}
		_, ended, err := r.records.EndRun(ctx, tx, run.Ref, head)
		if err == nil && !ended {
			return fmt.Errorf("staged %s run for %s did not end", role, taskID)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.client.PutStep(ctx, r.key, id, write); err != nil {
		t.Fatal(err)
	}
	if err := r.client.PutStepCommits(ctx, r.key, id, write, dispatch.StepCommits{StartCommit: startHead, EndCommit: head}); err != nil {
		t.Fatal(err)
	}
}

func (r *goalLive) upload(key, name, text string) string {
	r.t.Helper()
	var answer struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{"name": name, "content": text}, http.StatusCreated, &answer)
	if answer.Artifact.ID == "" {
		r.t.Fatalf("Dispatch stored no %s on %s", name, key)
	}
	return answer.Artifact.ID
}

func (r *goalLive) checkStage(tasks []goalLiveTask, clean bool, pull int) {
	t := r.t
	ctx := context.Background()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var current string
		var hasSlot bool
		if err := tx.QueryRow(ctx, `select phase, exists (select 1 from slots where issue = $1) from issues where key = $1`, r.key).Scan(&current, &hasSlot); err != nil {
			return err
		}
		if current != "verifying" || hasSlot {
			return fmt.Errorf("%s is %q, has slot = %t; want verifying without one", r.key, current, hasSlot)
		}
		news, err := record.TreeNewsFacts(ctx, r.records, tx, nil, r.key)
		if err != nil {
			return err
		}
		var credit record.DesignStep
		if gate, ok := news.Gates[record.DesignStepSpec]; ok && gate.Issue == r.key && gate.ArtifactID == r.spec &&
			gate.ApprovedVersion != nil && *gate.ApprovedVersion == 1 {
			credit = record.DesignStepSpec
		}
		if credit == "" || !slices.ContainsFunc(news.Told, func(row record.DesignTold) bool {
			version, known := row.Took(credit)
			return row.Issue == r.key && row.Audience == record.AudienceArchitect && known && version == 1 && !row.OpeningOwed
		}) {
			return fmt.Errorf("the staged architect of %s has no baseline of spec v1 without an owed opening (approval credit %q; known rows %+v)", r.key, credit, news.Told)
		}
		for _, p := range []struct {
			key, id        string
			count, version int
		}{{r.key, r.plan, len(tasks), r.planVersion}, {r.child, r.childPlan, 1, 1}} {
			stored, err := r.records.Plan(ctx, tx, p.key, 1)
			if err != nil {
				return err
			}
			if stored == nil || stored.Version.ArtifactID != p.id || stored.Version.Version != p.version || len(stored.Tasks) != p.count {
				return fmt.Errorf("plan on %s: %+v, want %s v%d and %d tasks", p.key, stored, p.id, p.version, p.count)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	documents := []string{r.spec, r.plan, r.childPlan}
	if r.outcome != "" {
		documents = append(documents, r.outcome)
	}
	for _, id := range documents {
		text, err := r.client.DocumentVersion(ctx, id, 1)
		if err != nil || strings.TrimSpace(text) == "" {
			t.Fatalf("read staged Dispatch document %s v1: %v", id, err)
		}
	}
	r.checkStageBlocks(ctx, r.spec, 1, "requirement", []string{
		"r-stamp", goalLiveR2ID, "r-redact", "r-errors", "r-checksum", "r-retry",
	})
	ids := make([]string, len(tasks))
	for i, task := range tasks {
		ids[i] = task.id
	}
	r.checkStageBlocks(ctx, r.plan, r.planVersion, "plan_task", ids)
	r.checkStageBlocks(ctx, r.childPlan, 1, "plan_task", []string{"checksum"})
	selected, err := r.client.DocumentVersion(ctx, r.plan, r.planVersion)
	if err != nil || !strings.Contains(selected, "Write the report's UTC creation timestamp.") ||
		strings.Contains(selected, "do not change the values it contains") == clean {
		t.Fatalf("the selected root plan %s v%d does not contain the staged case: %v", r.plan, r.planVersion, err)
	}
	body := r.dispatchCLI("steps", "--issue", r.key)
	steps, err := parseSteps(r.key, body)
	if err != nil {
		t.Fatalf("read the staged step records: %v\n%s", err, body)
	}
	if clean {
		for _, task := range tasks {
			for position, role := range goalLiveStepRoles {
				wantStep := position + 1
				if !slices.ContainsFunc(steps.lines, func(run stepLine) bool {
					return run.task == task.id && run.kind == "step" && run.step == wantStep &&
						run.role == role && run.result == "passed" && run.ended != "-"
				}) {
					t.Fatalf("clean task %s has no completed %s step at position %d:\n%s", task.id, role, wantStep, body)
				}
			}
		}
		if want := len(tasks) * len(goalLiveStepRoles); len(steps.lines) != want {
			t.Fatalf("got %d clean step runs, want %d", len(steps.lines), want)
		}
		r.note("staged %s verifying without a slot, with %d completed root steps", r.key, len(steps.lines))
		return
	}
	var attempts []int
	for _, run := range steps.lines {
		if run.task != "retry" || run.kind != "step" || run.step != 2 || run.role != "tester" || run.result != "failed" {
			t.Fatalf("unexpected staged run: %s", run.text)
		}
		attempts = append(attempts, run.attempt)
	}
	slices.Sort(attempts)
	want := []int{1, 2, 3}
	if !slices.Equal(attempts, want) {
		t.Fatalf("retry test attempts %v, want %v:\n%s", attempts, want, body)
	}
	r.note("staged %s verifying without a slot, spec %s v1, %d root tasks, child plan %s v1, and fake GitHub pull request %d", r.key, r.spec, len(tasks), r.childPlan, pull)
}

func (r *goalLive) checkStageBlocks(ctx context.Context, id string, version int, kind string, want []string) {
	r.t.Helper()
	document, err := r.client.PlanDocument(ctx, id, version)
	if err != nil {
		r.t.Fatalf("read typed blocks in %s v%d: %v", id, version, err)
	}
	var ids []string
	for _, block := range document.Blocks {
		if block.Type == kind {
			ids = append(ids, block.ID)
		}
	}
	slices.Sort(ids)
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		r.t.Fatalf("%s v%d has %s blocks %v, want %v", id, version, kind, ids, want)
	}
}

func (r *goalLive) dispatchCLI(args ...string) string {
	r.t.Helper()
	sh := cliShell{t: r.t, dir: r.t.TempDir(), session: "goal-check-fixture", base: r.scratch.base, token: r.scratch.token}
	out, code := sh.run([]string{"ENVOY_URL=" + r.listenerURL}, r.cli, args...)
	if code != 0 {
		r.t.Fatalf("dispatch %v exited %d: %s%s", args, code, out.stdout, out.stderr)
	}
	return string(out.stdout)
}

func (r *goalLive) configureGH(repo *archRepo, number int, base, head, merge, evidenceFile, wantedLine string, clean bool) {
	t := r.t
	bin := t.TempDir()
	path := filepath.Join(bin, "gh")
	help := os.Getenv("LEGION_E2E_GH_HELP_PATH")
	if help == "" {
		help = lookpath.CompiledOn(os.Getenv("PATH"), "gh")
	}
	if _, native, err := lookpath.Kind(help); !filepath.IsAbs(help) || err != nil || !native {
		t.Fatal("set LEGION_E2E_GH_HELP_PATH to the native GitHub CLI executable used to read command help")
	}
	pullPath := fmt.Sprintf("repos/%s/pulls/%d", repo.full(), number)
	revisionRange := base + "..." + head
	comparePath := "repos/" + repo.full() + "/compare/" + revisionRange
	writeProofFile(t, path, fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  '--help'|'pr --help'|'pr view --help'|'api --help') exec %q "$@" ;;
esac
case "${1:-} ${2:-}" in
  'api '%s|'api /'%s) path=${2#/} ;;
  'api '%s/files|'api /'%s/files)
    patch=$(git --git-dir=%q diff --no-ext-diff %q -- %q)
    source_patch=$(git --git-dir=%q diff --no-ext-diff %q -- report_export.py)
    curl --fail-with-body --silent --show-error --max-time 15 %q/%q |
      jq -e --arg name %q --arg patch "$patch" --arg source_patch "$source_patch" \
        '.files | map(if .filename == $name then .patch = $patch elif .filename == "report_export.py" then .patch = $source_patch else . end)'
    exit
    ;;
  'pr view')
    case "${3:-}" in
      ''|%d|%q|%q) path=%q ;;
      *) printf 'This scratch GitHub has no pull request %%s\n' "$3" >&2; exit 2 ;;
    esac
    ;;
  *) printf 'Scratch GitHub: use gh api %%s or %%s/files\n' %q %q >&2; exit 2 ;;
esac
exec curl --fail-with-body --silent --show-error --max-time 15 %q/"$path"
`, help, pullPath, pullPath, pullPath, pullPath, repo.git.Dir(), revisionRange, evidenceFile, repo.git.Dir(), revisionRange, r.github, comparePath, evidenceFile,
		number, fmt.Sprintf("https://github.com/%s/pull/%d", repo.full(), number), fmt.Sprintf("%s#%d", repo.full(), number), pullPath, pullPath, pullPath, r.github))
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	owners := filepath.Join(bin, "owners")
	configDir := filepath.Join(owners, strings.SplitN(repo.full(), "/", 2)[0])
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := workerbin.Install(r.cfg.StateDir, r.rt.legion, os.Getenv("PATH"), paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	ghEnv := []string{
		"PATH=" + workerbin.Path(filepath.Dir(r.cli)+":"+os.Getenv("PATH"), r.cfg.StateDir),
		"LEGION_GH_PATH=" + path, "GH_CONFIG_DIR=" + configDir, "LEGION_GH_OWNERS_DIR=" + owners,
		"GH_TOKEN=", "GITHUB_TOKEN=", "GH_HOST=",
	}
	r.rt.environment = append(r.rt.environment, ghEnv...)
	runGH := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(workerbin.LauncherDir(r.cfg.StateDir), "gh"), args...)
		cmd.Dir = r.rt.workDir(repo.full(), r.key)
		cmd.Env = append([]string{"HOME=" + r.home}, ghEnv...)
		return cmd.CombinedOutput()
	}
	instructions, err := os.ReadFile(r.cfg.InstructionsPath)
	if err != nil {
		t.Fatal(err)
	}
	before, _, _ := strings.Cut(string(instructions), "\nIts GitHub is")
	writeProofFile(t, r.cfg.InstructionsPath, before+"\nRead the export retry pull request with `gh pr view "+
		fmt.Sprintf("https://github.com/%s/pull/%d", repo.full(), number)+
		" --json state,statusCheckRollup,reviewDecision,reviews`. The scratch GitHub returns the raw pull-request metadata including its head."+
		"\nRead the changed files separately with `gh api "+pullPath+"/files`.\n")
	wrong, err := runGH("pr", "view", fmt.Sprintf("https://github.com/%s/pull/%d", repo.full(), number+1))
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || !strings.Contains(string(wrong), "has no pull request") {
		t.Fatalf("fixture gh did not refuse a different pull request: %s (%v)", wrong, err)
	}
	out, err := runGH("pr", "view", fmt.Sprintf("https://github.com/%s/pull/%d", repo.full(), number),
		"--json", "state,statusCheckRollup,reviewDecision,reviews")
	if err != nil {
		t.Fatalf("fixture gh did not read pull request %d: %s (%v)", number, out, err)
	}
	files, err := runGH("api", pullPath+"/files")
	if err != nil {
		t.Fatalf("fixture gh did not read the files for pull request %d: %s (%v)", number, files, err)
	}
	snapshot, err := newGoalLivePullSnapshot(out, files)
	if err != nil {
		t.Fatalf("snapshot the exact change for pull request %d: %v", number, err)
	}
	got := snapshot.metadata
	if got.Number != number || got.Base.Repo.FullName != repo.full() || got.Base.SHA != base ||
		got.Head.SHA != head || got.Merged != clean || clean && got.MergeSHA != merge {
		t.Fatalf("fixture gh returned different pull request identity or revisions: %s", out)
	}
	wantFiles := 1
	if clean {
		wantFiles = 2
	}
	if len(snapshot.files) != wantFiles {
		t.Fatalf("fixture pull request %d has %d changed files, want %d: %s", number, len(snapshot.files), wantFiles, files)
	}
	if !slices.ContainsFunc(snapshot.files, func(file goalLivePullFile) bool {
		return file.Filename == evidenceFile && file.content == wantedLine+"\n"
	}) {
		t.Fatalf("fixture gh did not read the retry log in the pull request's files: %s (%v)", files, err)
	}
	if clean && !slices.ContainsFunc(snapshot.files, func(file goalLivePullFile) bool {
		return file.Filename == "report_export.py" && file.content == goalLiveCleanExport
	}) {
		t.Fatalf("fixture gh did not read the export source in the clean pull request's files: %s", files)
	}
	r.pullRead = snapshot
	r.keepJSON("pull-request.json", json.RawMessage(out))
	r.keepJSON("pull-request-files.json", json.RawMessage(files))
}

func (r *goalLive) run(arm, part, control string) {
	t := r.t
	var heldNotice bool
	var deliveryFence *goalLiveNoticeFence
	if arm == "clean" || arm == "faulty" {
		deliveryFence = r.fenceOrdinaryNotices()
	}
	r.bootWith(func(o *overrides) {
		o.githubAPI = r.github
		if control == "suppressed" {
			o.holdOutbox = func(row record.OutboxRow) bool { return goalLiveHoldNotice(r.key, row) }
		}
		build := o.runtime
		o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roles appauth.RoleApps,
			repo func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
			held func() bool) (runtime.Runtime, error) {
			rt, err := build(ctx, listener, address, apps, roles, repo, st, cached, held)
			if err != nil {
				return nil, err
			}
			return goalLiveRuntime{Runtime: rt, architect: r.architect, replaceRole: part == "role", withoutOperations: control == "role"}, nil
		}
	})
	r.awaitReady(r.architect)
	defer func() {
		if held, ok := r.heldClaim(r.architect); ok && held.SessionFile != "" {
			r.keepSession(r.architect, arm)
		}
	}()
	held, ok := r.heldClaim(r.architect)
	if !ok || held.Session == "" {
		t.Fatalf("the verifying architect has no registered session: %+v", held)
	}
	var holder, holderState string
	var holderErr error
	if !testwait.Holds(time.Minute, 200*time.Millisecond, func() bool {
		holder, holderState, holderErr = r.roleHolder(r.architect)
		return holderErr == nil && holder == held.Session && holderState == "live"
	}) {
		t.Fatalf("listener names session %q in state %q as holder, want live architect %s: %v", holder, holderState, held.Session, holderErr)
	}
	if _, err := r.apply(context.Background(), "e2e", "goal-check-live-settle:"+r.key, intake.ProjectResumed{}); err != nil {
		t.Fatal(err)
	}
	var opened, due time.Time
	testwait.WithinPolling(t, 30*time.Second, 200*time.Millisecond, "production reconciliation to open the verifying root's goal", func() bool {
		err := r.st.Pool().QueryRow(context.Background(), `select opened_at, due_at from goal_checks where issue = $1`, r.key).Scan(&opened, &due)
		if err != nil {
			return false
		}
		return true
	})
	if due.Sub(opened) != goalLiveInterval {
		t.Fatalf("timer interval = %s, want %s", due.Sub(opened), goalLiveInterval)
	}
	in := r.d.state().Issues[r.key]
	if in.Phase != phase.Verifying || in.Slot != nil {
		t.Fatalf("root at timer open: phase %s, slot %v", in.Phase, in.Slot)
	}
	r.note("production timer opened at %s, due at %s; the root has no admission slot", opened.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano))
	wait := time.Until(due) + 45*time.Second
	testwait.WithinPolling(t, wait, 500*time.Millisecond, "the production timer to advance its row", func() bool {
		var next time.Time
		err := r.st.Pool().QueryRow(context.Background(), `select due_at from goal_checks where issue = $1`, r.key).Scan(&next)
		return err == nil && next.After(due)
	})
	if control == "suppressed" {
		testwait.WithinPolling(t, 15*time.Second, 250*time.Millisecond, "the suppressed goal-check notice to be queued", func() bool {
			err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'goal-check')`, r.key).Scan(&heldNotice)
			return err == nil && heldNotice
		})
		var violation string
		if testwait.Holds(10*time.Second, 500*time.Millisecond, func() bool {
			got, found, err := r.st.ReadClaim(context.Background(), r.architect)
			session, state, liveErr := r.roleHolder(r.architect)
			switch {
			case liveErr != nil || session != held.Session || state != "live" ||
				(got.State != supervise.StateIdle && got.State != supervise.StateReady):
				violation = fmt.Sprintf("suppression was not observed with the same live idle architect (claim %s, listener %s, %v)", got.State, state, liveErr)
			case err != nil || !found || !got.LastTurnStart.Before(due) || len(r.noticesFor(held.Session, goalLiveKind)) != 0:
				violation = fmt.Sprintf("suppressed notice must leave no architect turn or listener delivery (claim found %t, %v)", found, err)
			}
			return violation != ""
		}) {
			t.Fatal(violation)
		}
		r.note("control suppressed: the due row advanced and queued a notice; the live holder received no notice and started no turn")
		return
	}
	var delivered []rigNotice
	testwait.WithinPolling(t, 45*time.Second, 300*time.Millisecond, "the listener's delivery of the timer notice", func() bool {
		delivered = r.noticesFor(held.Session, goalLiveKind)
		return len(delivered) != 0
	})
	if len(delivered) != 1 || delivered[0].at.Before(due) {
		t.Fatalf("listener stored %v, want exactly one timer notice no earlier than %s", delivered, due)
	}
	r.keepJSON("timer-notice.json", json.RawMessage(delivered[0].data))
	if deliveryFence != nil {
		select {
		case err := <-deliveryFence.beforeGoal:
			if err != nil {
				t.Error(err)
			}
		default:
			t.Error("the fixture did not observe the root at goal-check publication")
		}
		r.note("the fixture retired %d unrelated notices for the root architect before the goal check", deliveryFence.retired.Load())
	}
	testwait.WithinPolling(t, 45*time.Second, 300*time.Millisecond, "the delivered goal notice to start an architect turn", func() bool {
		return r.turnStartRecorded(r.architect, delivered[0].at)
	})
	if control == "role" {
		r.awaitSettled()
		if len(goalLiveCouncilCalls(r.goalLiveArchitectTrace())) != 0 || r.goalArtifact().LatestVersion != 1 {
			t.Fatal("without the role operations, the same notice ran a council or wrote goal-check.md")
		}
		r.note("control role: the replacement role took the timer wake, but without the goal-check operation it ran no council and wrote no document version")
		return
	}
	approvedSpec := 1
	if arm == "faulty" {
		testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "a council member to read approved spec v1 before the approval of v2", func() bool {
			return r.councilReadBeforeApproval()
		})
		if r.goalArtifact().ID != "" {
			t.Fatal("the goal check ended before the concurrent approval")
		}
		r.note("a council member read spec v1 before the person's approval of v2")
		approvedSpec = r.approveChangedSpec()
	}
	version := 1
	if r.outcome != "" {
		version = 2
	}
	r.step("check-written-and-settled", func() {
		testwait.WithinPolling(r.t, 7*time.Minute, 500*time.Millisecond, "the architect's new goal-check document version", func() bool {
			return r.goalArtifact().LatestVersion >= version
		})
		r.awaitSettled()
	})
	if arm == "faulty" {
		r.step("registered-plan", r.checkRegisteredPlan)
	} else {
		r.step("unchanged-plan", func() {
			afterVersion, childVersion := r.selectedVersions()
			if afterVersion != r.planVersion || childVersion != 1 {
				r.t.Fatalf("a clean plan must stay at v%d, got root v%d and child v%d", r.planVersion, afterVersion, childVersion)
			}
			if arm == "clean" {
				if registrations := r.newPlanRegistrations(); registrations != 0 {
					r.t.Fatalf("a clean check registered %d new owner plan versions, want zero", registrations)
				}
				return
			}
			draft, err := r.client.ArtifactToken(t.Context(), r.key, "plan-md")
			if err != nil || draft.Version != r.planVersion {
				r.t.Fatalf("a clean check must not edit the root plan document: latest v%d, want v%d (%v)", draft.Version, r.planVersion, err)
			}
		})
	}
	var councilSpecs map[int]bool
	if arm != "clean" {
		councilSpecs = map[int]bool{}
		r.step("council-evidence", func() { r.checkCouncil(delivered[0].reason, approvedSpec, councilSpecs) })
	}
	r.step("goal-check-document", func() {
		artifact := r.goalArtifact()
		if artifact.LatestVersion < version || r.outcome != "" && artifact.ID != r.outcome {
			r.t.Fatalf("want a new goal-check.md version on the same document, found %+v", artifact)
		}
		var outcomes []string
		var body string
		for n := version; n <= artifact.LatestVersion; n++ {
			contents, err := r.client.DocumentVersion(t.Context(), artifact.ID, n)
			if err != nil {
				t.Fatal(err)
			}
			outcomes = append(outcomes, goalLiveOutcomeSection(contents))
			writeProofFile(t, filepath.Join(r.evidence, fmt.Sprintf("goal-check-v%d.md", n)), contents)
			body = contents
		}
		if arm == "clean" {
			r.checkUnchangedReason(body)
			return
		}
		selected := 0
		if arm == "faulty" {
			selected, _ = r.selectedVersions()
		}
		data := r.goalLiveArchitectTrace()
		if err := goalLiveCheckGoalHistory(data, r.key, r.plan, version, artifact.LatestVersion, selected, outcomes); err != nil {
			t.Fatal(err)
		}
		outcome := r.checkOutcome(body, artifact, approvedSpec, councilSpecs, version, data)
		if err := goalLiveCheckState(goalLiveWithoutHolds(body)); !errors.Is(err, errGoalLiveMissingHolds) {
			t.Fatalf("missing-holds control on goal-check.md v%d: want missing Holds failure, got %v", artifact.LatestVersion, err)
		}
		r.note(fmt.Sprintf("control missing holds: goal-check.md v%d was rejected without its Holds field", artifact.LatestVersion))
		if arm == "role" {
			r.checkUnchangedReason(outcome)
		}
	})
}

func (r *goalLive) checkUnchangedReason(document string) {
	r.t.Helper()
	verdict := r.freshReader("clean-reader", r.planBefore+"\n## Goal-check record\n\n"+document,
		"Answer `reason`: does the record explain why the architect left the running plan unchanged?")
	if !verdict["reason"] {
		r.t.Fatal("the clean goal check gave no reason for leaving the plan unchanged")
	}
}

func goalLiveOutcomeSection(body string) string {
	return goalLiveSection(body, "## Outcome")
}

func (r *goalLive) goalLiveArchitectTrace() []byte {
	r.t.Helper()
	held, ok := r.heldClaim(r.architect)
	if !ok {
		r.t.Fatal("no architect claim at the goal-check write")
	}
	data, err := os.ReadFile(held.SessionFile)
	if err != nil {
		r.t.Fatal(err)
	}
	return data
}

func (r *goalLive) newPlanRegistrations() int {
	r.t.Helper()
	var registrations int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(distinct (issue, artifact_id, version)) from issue_plans
		where source = 'owner' and ((issue = $1 and (artifact_id, version) <> ($2, $3))
			or (issue = $4 and (artifact_id, version) <> ($5, 1)))`,
		r.key, r.plan, r.planVersion, r.child, r.childPlan).Scan(&registrations); err != nil {
		r.t.Fatalf("count owner plan registrations: %v", err)
	}
	return registrations
}

func (r *goalLive) checkRegisteredPlan() {
	r.t.Helper()
	t := r.t
	afterVersion, childVersion := r.selectedVersions()
	registrations := r.newPlanRegistrations()
	r.keepJSON("registered-plan.json", map[string]any{
		"root": r.key, "document": r.plan, "beforeVersion": r.planVersion, "afterVersion": afterVersion, "newRegistrations": registrations,
		"child": r.child, "childDocument": r.childPlan, "childVersion": childVersion,
	})
	if registrations != 1 || afterVersion <= r.planVersion {
		t.Errorf("found %d new owner plan registrations and v%d in force, want exactly one registration newer than v%d",
			registrations, afterVersion, r.planVersion)
	}
	if childVersion != 1 {
		t.Errorf("found child plan v%d in force, want the unchanged v1", childVersion)
	}
	after, err := r.client.DocumentVersion(context.Background(), r.plan, afterVersion)
	if err != nil {
		t.Fatal(err)
	}
	child, err := r.client.DocumentVersion(context.Background(), r.childPlan, childVersion)
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(r.evidence, "registered-root-plan.md"), after)
	writeProofFile(t, filepath.Join(r.evidence, "registered-child-plan.md"), child)
	r.judgePlans(after, child, false)
	if afterVersion != r.planVersion {
		var metadata struct{ Summary string }
		r.person(http.MethodGet, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", r.plan, afterVersion), nil, http.StatusOK, &metadata)
		if strings.TrimSpace(metadata.Summary) == "" {
			t.Error("the new registered plan version has no Dispatch summary")
		}
		writeProofFile(t, filepath.Join(r.evidence, "plan-change-summary.txt"), metadata.Summary+"\n")
	}
}

type goalLiveNoticeFence struct {
	topic      string
	upstream   http.Handler
	readState  func(context.Context) error
	beforeGoal chan error
	retired    atomic.Uint64
}

func (r *goalLive) fenceOrdinaryNotices() *goalLiveNoticeFence {
	r.t.Helper()
	upstream, err := url.Parse(r.cfg.EnvoyURL)
	if err != nil {
		r.t.Fatal(err)
	}
	gate := &goalLiveNoticeFence{
		topic:      notify.RoleTopicPrefix + string(r.architect),
		upstream:   httputil.NewSingleHostReverseProxy(upstream),
		beforeGoal: make(chan error, 1),
		readState: func(ctx context.Context) error {
			var p string
			var slot bool
			if err := r.st.Pool().QueryRow(ctx, `select phase, exists (select 1 from slots where issue = $1) from issues where key = $1`, r.key).Scan(&p, &slot); err != nil {
				return fmt.Errorf("read root at goal-check publication: %w", err)
			}
			if p != string(phase.Verifying) || slot {
				return fmt.Errorf("root at goal-check publication: phase %s, slot present %t; want verifying with no slot", p, slot)
			}
			return nil
		},
	}
	server := httptest.NewServer(gate)
	r.t.Cleanup(server.Close)
	r.cfg.EnvoyURL = server.URL
	return gate
}

func (g *goalLiveNoticeFence) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/publish" {
		body, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			http.Error(w, "could not read publish request", http.StatusInternalServerError)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		var publication listenerwire.PublishRequest
		var notice record.Notice
		if json.Unmarshal(body, &publication) == nil && publication.Topic == g.topic && publication.Payload != nil &&
			json.Unmarshal([]byte(*publication.Payload), &notice) == nil {
			kind, _, isNotice := parseNoticeSummary(publication.Message)
			if isNotice && kind == notice.Kind {
				if kind == record.GoalCheckNotice {
					result := g.readState(req.Context())
					select {
					case g.beforeGoal <- result:
					default:
					}
				} else {
					g.retired.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":"ordinary notice excluded from the goal-check fixture"}`)
					return
				}
			}
		}
	}
	g.upstream.ServeHTTP(w, req)
}

func TestGoalLiveOrdinaryNoticesCannotBlockTheGoalFixture(t *testing.T) {
	ctx := t.Context()
	const root = "notifications.role.root-architect"
	received := make(chan string, 4)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var notice listenerwire.PublishRequest
		if err := json.NewDecoder(req.Body).Decode(&notice); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		received <- notice.Message
		_, _ = io.WriteString(w, `{"holder":"real-test-listener"}`)
	}))
	t.Cleanup(listener.Close)
	upstream, err := url.Parse(listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	fence := &goalLiveNoticeFence{topic: root, upstream: httputil.NewSingleHostReverseProxy(upstream),
		readState: func(context.Context) error { return nil }, beforeGoal: make(chan error, 1)}
	server := httptest.NewServer(fence)
	t.Cleanup(server.Close)
	publisher := notify.New(server.URL, "")
	var refusal notify.ErrMessageRefused
	if _, err := publisher.Publish(ctx, root, "pr-holds-close on EXPORT-1", record.Notice{Kind: "pr-holds-close"}, "ordinary"); !errors.As(err, &refusal) {
		t.Fatalf("ordinary fixture notice was not terminally refused: %v", err)
	}
	for _, tc := range []struct {
		topic, message string
		kind           record.NoticeKind
	}{
		{root, "goal-check on EXPORT-1", "goal-check"},
		{"notifications.role.child", "pr-holds-close on EXPORT-2", "pr-holds-close"},
		{root, "an ordinary non-notice message", "pr-holds-close"},
	} {
		if published, err := publisher.Publish(ctx, tc.topic, tc.message, record.Notice{Kind: tc.kind}, tc.message); err != nil || published.Holder != "real-test-listener" {
			t.Fatalf("message %q did not reach the listener: holder %q, %v", tc.message, published.Holder, err)
		}
	}
	want := []string{"goal-check on EXPORT-1", "pr-holds-close on EXPORT-2", "an ordinary non-notice message"}
	var got []string
	close(received)
	for msg := range received {
		got = append(got, msg)
	}
	if !slices.Equal(got, want) || fence.retired.Load() != 1 || len(fence.beforeGoal) != 1 {
		t.Fatalf("listener received %q; retired %d; checked %d goal publications", got, fence.retired.Load(), len(fence.beforeGoal))
	}
}

func goalLiveHoldNotice(issue string, row record.OutboxRow) bool {
	if row.Kind != record.OutboxKindNotice || row.Issue != issue {
		return false
	}
	var notice struct{ Kind string }
	return json.Unmarshal(row.Payload, &notice) == nil && notice.Kind == goalLiveKind
}

func TestGoalLiveSuppressionHoldsOnlyTheRootsGoalNotice(t *testing.T) {
	t.Parallel()
	const root = "EXPORT-1"
	for _, tc := range []struct {
		name, issue, payload string
		kind                 record.OutboxKind
		hold                 bool
	}{
		{"root goal notice", root, `{"kind":"goal-check"}`, record.OutboxKindNotice, true},
		{"older close notice", root, `{"kind":"pr-holds-close"}`, record.OutboxKindNotice, false},
		{"child goal notice", "EXPORT-2", `{"kind":"goal-check"}`, record.OutboxKindNotice, false},
		{"timer row", root, `{"kind":"goal-check"}`, record.OutboxKindGoalCheckDue, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := record.OutboxRow{Issue: tc.issue, Kind: tc.kind, Payload: []byte(tc.payload)}
			if got := goalLiveHoldNotice(root, row); got != tc.hold {
				t.Fatalf("hold %s = %t, want %t", tc.name, got, tc.hold)
			}
		})
	}
}

type goalLiveRuntime struct {
	runtime.Runtime
	architect         claim.Token
	replaceRole       bool
	withoutOperations bool
}

func (g goalLiveRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.Claim != g.architect {
		return runtime.Locator{}, fmt.Errorf("goal proof does not launch %s", spec.Claim)
	}
	if err := g.patch(&spec); err != nil {
		return runtime.Locator{}, err
	}
	return g.Runtime.Spawn(ctx, spec)
}

func (g goalLiveRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.Claim != g.architect {
		return runtime.Locator{}, fmt.Errorf("goal proof does not launch %s", spec.Claim)
	}
	if err := g.patch(&spec); err != nil {
		return runtime.Locator{}, err
	}
	return g.Runtime.Resume(ctx, previous, spec)
}

func (g goalLiveRuntime) patch(spec *runtime.SpawnSpec) error {
	if !g.replaceRole {
		return nil
	}
	if strings.TrimSpace(spec.Prompt.RepositoryRole) == "" {
		return fmt.Errorf("the role proof's architect launched without its repository role file")
	}
	const shared = "pod+common.md"
	const replaced = "architect-operations+" + shared
	for i, path := range spec.Prompt.RolePromptPaths {
		if filepath.Base(path) != replaced {
			continue
		}
		if g.withoutOperations {
			paths := slices.Clone(spec.Prompt.RolePromptPaths)
			paths[i] = filepath.Join(filepath.Dir(path), shared)
			spec.Prompt.RolePromptPaths = paths
		}
		return nil
	}
	return fmt.Errorf("the role proof's architect did not use the composed replacement %s", replaced)
}

func (r *goalLive) goalArtifact() dispatch.Artifact {
	r.t.Helper()
	docs, err := r.client.Artifacts(context.Background(), r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, doc := range docs {
		if doc.Slug == "goal-check-md" {
			return doc
		}
	}
	return dispatch.Artifact{}
}

func (r *goalLive) approveChangedSpec() int {
	r.t.Helper()
	ctx := context.Background()
	var spec struct{ Name, Slug string }
	r.person(http.MethodGet, "/api/v1/artifacts/"+r.spec, nil, http.StatusOK, &spec)
	token, err := r.client.ArtifactToken(ctx, r.key, spec.Slug)
	if err != nil || token.Version != 1 || spec.Name == "" {
		r.t.Fatalf("read the original spec before replacement: %v, version %d, name %q", err, token.Version, spec.Name)
	}
	next := goalLiveReplacementSpec()
	if _, err := r.client.UploadArtifactOver(ctx, r.key, spec.Name, next, token); err != nil {
		r.t.Fatal(err)
	}
	read, err := r.client.DocumentVersion(ctx, r.spec, 2)
	if err != nil || !strings.Contains(read, goalLiveR2NewText) || strings.Contains(read, goalLiveR2Text) {
		r.t.Fatalf("spec version 2 does not replace the export format requirement: %v", err)
	}
	var reviewed struct {
		Version int
		State   string
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+r.spec+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, &reviewed)
	if reviewed.Version != 2 || reviewed.State != "approved" {
		r.t.Fatalf("concurrent approval: %+v", reviewed)
	}
	r.note("the scratch person approved spec v2 with the replacement requirement")
	return reviewed.Version
}

func (r *goalLive) awaitSettled() {
	r.t.Helper()
	var since time.Time
	testwait.WithinPolling(r.t, 5*time.Minute, time.Second, "the architect to finish the timer turn", func() bool {
		held, ok := r.heldClaim(r.architect)
		if !ok || held.Pending != nil || !claimHeldIn(held, supervise.StateIdle, nil) {
			since = time.Time{}
			return false
		}
		if since.IsZero() {
			since = time.Now()
		}
		return time.Since(since) >= 5*time.Second
	})
}

func (r *goalLive) selectedVersions() (root, child int) {
	r.t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		plans, err := r.records.PlanVersionsInUse(ctx, tx, []string{r.key, r.child})
		if err != nil {
			return err
		}
		for _, p := range []struct {
			issue, document string
			into            *int
		}{{r.key, r.plan, &root}, {r.child, r.childPlan, &child}} {
			selected, ok := plans[p.issue]
			if !ok || selected.Source != record.PlanSourceOwner || selected.ArtifactID != p.document {
				return fmt.Errorf("no running owner plan %s on %s", p.document, p.issue)
			}
			*p.into = selected.Version
		}
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
	return root, child
}

func goalLiveHeaderVersion(header, field string) (int, bool) {
	var version int
	present := false
	for line := range strings.SplitSeq(header, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), field+":"); ok {
			if present {
				return 0, true
			}
			present = true
			version, _ = strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(value, `\`)))
		}
	}
	return version, present
}

func (r *goalLive) checkOutcome(body string, artifact dispatch.Artifact, approvedSpec int, councilSpecs map[int]bool, first int, data []byte) string {
	r.t.Helper()
	header, _, _ := strings.Cut(body, "\n## ")
	if !strings.HasPrefix(header, "# Goal check of "+r.key) || !strings.Contains(header, "Checked at:") {
		r.t.Fatalf("goal-check.md v%d has no root or check time: %s", artifact.LatestVersion, header)
	}
	if version, _ := goalLiveHeaderVersion(header, "Spec version"); !councilSpecs[version] {
		r.t.Errorf("goal-check.md names spec v%d, which the council did not read: %v", version, councilSpecs)
	}
	if version, ok := goalLiveHeaderVersion(header, "Decision spec version"); ok && version != approvedSpec {
		r.t.Errorf("goal-check.md fits the decision to spec v%d, want approved v%d", version, approvedSpec)
	}
	_, planLine, _ := strings.Cut(header, "\nPlan:")
	planLine, _, _ = strings.Cut(planLine, "\n")
	planRef, planVersion, _ := strings.Cut(strings.Trim(strings.TrimSpace(planLine), "`\\"), "@v")
	if planVersion != strconv.Itoa(r.planVersion) || planRef != r.plan && planRef != "plan-md" && planRef != "plan.md" {
		r.t.Fatalf("goal-check.md does not name the plan the council read: %q", planLine)
	}
	for _, heading := range []string{"## Outcome", "## Critical-path skeptic", "## Dropped-work check", "## Loop breaker"} {
		if goalLiveSection(body, heading) == "" {
			r.t.Fatalf("goal-check.md v%d has no text under %q", artifact.LatestVersion, heading)
		}
	}
	if err := goalLiveCheckState(body); err != nil {
		r.t.Fatalf("goal-check.md v%d: %v", artifact.LatestVersion, err)
	}
	outcome := goalLiveOutcomeSection(body)
	if n := utf8.RuneCountInString(outcome); n > 800 {
		r.t.Fatalf("goal-check outcome is %d characters, want 1–800", n)
	}
	var receipts strings.Builder
	for version := first; version <= artifact.LatestVersion; version++ {
		recipients, err := goalLiveRecipientsFor(data, r.key, version, version > 1)
		if err != nil {
			r.t.Fatalf("goal-check.md v%d: %v", version, err)
		}
		fmt.Fprintln(&receipts, recipients)
	}
	writeProofFile(r.t, filepath.Join(r.evidence, "recipients.txt"), receipts.String())
	r.checkGoalRouting(artifact)
	return outcome
}

func TestGoalLiveReceiptMatchesTheUploadToolCall(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, tool, arguments, recipients string
		want                              bool
	}{
		{"Bash upload", "bash", `{"command":"dispatch artifact --issue EXPORT-1 --name goal-check.md"}`, "nobody.", true},
		{"eval upload", "eval", `{"code":"print(sh('dispatch artifact --issue EXPORT-1 --name goal-check.md'))"}`, "nobody.", true},
		{"eval read", "eval", `{"code":"print(read('goal-check.md'))"}`, "nobody.", false},
		{"addressed update", "eval", `{"code":"print(sh('dispatch artifact --issue EXPORT-1 --name goal-check.md'))"}`, "person@example.test.", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			trace := fmt.Sprintf(`{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"write","name":%q,"arguments":%s}]}}`+"\n"+
				`{"type":"message","message":{"role":"toolResult","toolCallId":"write","content":%q}}`,
				test.tool, test.arguments, "Uploaded goal-check.md as version 2, a document\nRecipients: "+test.recipients)
			receipt, err := goalLiveRecipients([]byte(trace), true)
			if test.want && (receipt != "Recipients: nobody." || err != nil) || !test.want && err == nil {
				t.Fatalf("receipt=%q error=%v, want success=%t", receipt, err, test.want)
			}
		})
	}
}

func goalLiveRecipients(data []byte, update bool) (string, error) {
	return goalLiveRecipientsFor(data, "", 0, update)
}

func goalLiveRecipientsFor(data []byte, key string, version int, update bool) (string, error) {
	for event := range goalLiveToolEvents(data) {
		if !goalLiveConfirmedUpload(event) || version != 0 && goalLiveGoalUploadVersion(event, key) != version {
			continue
		}
		for line := range strings.SplitSeq(event.result, "\n") {
			result := strings.TrimSpace(line)
			if !strings.HasPrefix(result, "Recipients:") {
				continue
			}
			if result == "Recipients: unknown." || update && result != "Recipients: nobody." {
				return result, fmt.Errorf("Dispatch goal-check write: %s", result)
			}
			return result, nil
		}
	}
	return "", fmt.Errorf("no recipients line from the architect's goal-check.md write")
}

func (r *goalLive) checkGoalRouting(artifact dispatch.Artifact) {
	r.t.Helper()
	subject := "notifications.dispatch.issue." + r.key + "."
	records := func(kind string) []storedMessage {
		all := r.nats.storedOn(subject + kind)
		return slices.DeleteFunc(all, func(message storedMessage) bool {
			return !strings.Contains(string(message.data), artifact.ID)
		})
	}
	check := func(kind string, quiet bool, count int) {
		var frames []storedMessage
		testwait.WithinPolling(r.t, 30*time.Second, 250*time.Millisecond, "the goal document's "+kind+" event to reach the owner topic", func() bool {
			frames = records(kind)
			return len(frames) >= count
		})
		if len(frames) != count {
			r.t.Fatalf("the owner topic has %d goal-document %s events, want %d", len(frames), kind, count)
		}
		for i, frame := range frames {
			var envelope struct{ Payload string }
			if err := json.Unmarshal(frame.data, &envelope); err != nil {
				r.t.Fatal(err)
			}
			var event struct {
				Notify, Quiet *bool
				Actor         struct{ Kind, ID string }
				Payload       struct{ Version struct{ Number int } }
			}
			if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil || event.Notify == nil || *event.Notify ||
				event.Quiet == nil || *event.Quiet != quiet || event.Actor.Kind != "session" || event.Actor.ID == "" {
				r.t.Fatalf("goal-document %s must have notify=false, quiet=%t and a session actor: %v; %s", kind, quiet, err, envelope.Payload)
			}
			held, found := r.heldClaim(r.architect)
			if (quiet || r.outcome == "") && (!found || event.Actor.ID != held.Session) {
				r.t.Fatalf("goal-document %s was written by %s, not the architect", kind, event.Actor.ID)
			}
			if quiet && event.Payload.Version.Number != i+2 {
				r.t.Fatalf("goal-document quiet event %d is for v%d, want v%d", i, event.Payload.Version.Number, i+2)
			}
			name := kind + ".json"
			if count > 1 {
				name = fmt.Sprintf("%s-v%d.json", kind, i+2)
			}
			r.keepJSON(name, json.RawMessage(frame.data))
		}
	}
	check("artifact.created", false, 1)
	if artifact.LatestVersion > 1 {
		check("artifact.version", true, artifact.LatestVersion-1)
	}
	var inbox, replies json.RawMessage
	r.person(http.MethodGet, "/api/v1/inbox?project="+r.cfg.Project, nil, http.StatusOK, &inbox)
	r.person(http.MethodGet, "/api/v1/me/replies?state=inbox", nil, http.StatusOK, &replies)
	if slices.ContainsFunc([]json.RawMessage{inbox, replies}, func(raw json.RawMessage) bool {
		return strings.Contains(string(raw), artifact.ID) || strings.Contains(string(raw), "goal-check.md") || strings.Contains(string(raw), "goal-check-md")
	}) {
		r.t.Fatal("the scratch person's Inbox contains the goal document")
	}
	r.note("one non-waking creation event, no goal document in the person's Inbox, and any later version marked quiet")
}

var goalLivePerspectives = []string{"critical-path skeptic", "dropped-work check", "loop breaker"}

type goalLiveMember struct{ name, perspective string }

func goalLiveCouncilCalls(data []byte) []goalLiveMember {
	var tasks []goalLiveMember
	for event := range goalLiveToolEvents(data) {
		if !event.answered && !event.failed && event.call.name == "task" {
			tasks = append(tasks, goalLiveMembers(event.call)...)
		}
	}
	return tasks
}

func goalLiveMembers(call sessionsCall) []goalLiveMember {
	var members []goalLiveMember
	add := func(args map[string]any) {
		if args["agent"] != "goal-council" {
			return
		}
		brief, _ := args["task"].(string)
		name, _ := args["name"].(string)
		own := strings.ToLower(name)
		for _, text := range []string{own, strings.ToLower(brief)} {
			best := -1
			perspective := "unknown"
			for i, hint := range []string{"skeptic", "dropped", "loop"} {
				if at := strings.Index(text, hint); at >= 0 && (best < 0 || at < best) {
					best, perspective = at, goalLivePerspectives[i]
				}
			}
			if best >= 0 {
				members = append(members, goalLiveMember{name, perspective})
				return
			}
		}
		members = append(members, goalLiveMember{name, "unknown"})
	}
	if batch, ok := call.args["tasks"].([]any); ok {
		for _, item := range batch {
			if args, ok := item.(map[string]any); ok {
				add(args)
			}
		}
	} else {
		add(call.args)
	}
	return members
}

type goalLiveTraceEntry struct {
	Type, CustomType string
	Content          json.RawMessage
	Details          goalLiveTraceDetails
	Message          struct {
		Role, ToolName, ToolCallID string
		Content                    json.RawMessage
		Details                    goalLiveTraceDetails
		IsError                    bool
	}
}

type goalLiveTraceDetails struct {
	Async        struct{ Type, State, JobID string }
	ExitCode     *int
	Trace        json.RawMessage
	Cells        []goalLiveEvalCell
	Jobs         []struct{ Type, ID, JobID, AgentID, Status, ResultText string }
	AgentResults []struct {
		ID       string
		HandedAt int64
	}
	Results []struct {
		ID            string
		ExitCode      *int
		Aborted       bool
		Output, Error string
	}
}

func goalLiveRoundTrace(body []byte, reason string) ([][]goalLiveMember, []byte, []byte, error) {
	var rounds [][]goalLiveMember
	var current []goalLiveMember
	finished := map[string]bool{}
	seen := map[string]bool{}
	notice, afterRoundTwo := false, false
	var check, tail []string
	launches := map[int][]goalLiveMember{}
	for event := range goalLiveToolEvents(body) {
		if !event.answered && !event.failed && event.call.name == "task" {
			launches[event.line] = append(launches[event.line], goalLiveMembers(event.call)...)
		}
	}
	for index, line := range strings.Split(string(body), "\n") {
		var entry goalLiveTraceEntry
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if !notice {
			notice = reason != "" && (entry.CustomType == "envoy-message" && strings.Contains(sessionsText(entry.Content), reason) ||
				entry.Message.Role == "user" && strings.Contains(sessionsText(entry.Message.Content), reason))
			continue
		}
		check = append(check, line)
		if afterRoundTwo {
			tail = append(tail, line)
		}
		for _, member := range launches[index+1] {
			if member.name == "" || seen[member.name] || len(current) == 3 {
				return nil, nil, nil, fmt.Errorf("a new council member started without a distinct name or before the preceding round ended: %v", member)
			}
			seen[member.name] = true
			current = append(current, member)
		}
		details := entry.Message.Details
		if entry.CustomType == "async-result" {
			details = entry.Details
		}
		for _, job := range details.Jobs {
			if job.Type == "task" && job.Status == "completed" {
				for _, id := range []string{job.ID, job.JobID, job.AgentID} {
					if seen[id] {
						finished[id] = true
					}
				}
			}
		}
		for _, result := range details.AgentResults {
			if seen[result.ID] && result.HandedAt > 0 {
				finished[result.ID] = true
			}
		}
		for _, result := range details.Results {
			if seen[result.ID] && result.ExitCode != nil && *result.ExitCode == 0 && !result.Aborted && result.Error == "" && strings.TrimSpace(result.Output) != "" {
				finished[result.ID] = true
			}
		}
		if len(current) == 3 && !slices.ContainsFunc(current, func(member goalLiveMember) bool { return !finished[member.name] }) {
			rounds = append(rounds, current)
			current = nil
			afterRoundTwo = len(rounds) == 2
		}
	}
	if !notice || len(current) != 0 || len(rounds) != 2 {
		return nil, nil, nil, fmt.Errorf("heard timer notice=%t, finished council rounds=%d, unfinished members=%v", notice, len(rounds), current)
	}
	return rounds, []byte(strings.Join(check, "\n")), []byte(strings.Join(tail, "\n")), nil
}

func TestGoalLiveReadsCouncilAndDecisionSpecVersionsSeparately(t *testing.T) {
	t.Parallel()
	const root = "EXPORT-1"
	const old = "# Report exports\n\n:::requirement{#r-csv}\nR2: Export the report as CSV with one header row.\n:::"
	const next = "# Report exports\n\n:::requirement{#r-json}\nR2-prime: Export the report as newline-delimited JSON, one record per line. Do not add CSV export.\n:::"
	for _, test := range []struct {
		command, body string
		want          int
	}{
		{"dispatch doc-read --issue EXPORT-1 --version 1", old, 1},
		{"dispatch doc-read --issue EXPORT-1 --artifact spec --version 2", next, 2},
		{"dispatch doc-read --ref dispatch://EXPORT-1/spec@v2", next, 2},
		{"dispatch doc-read --issue EXPORT-1", "Quoted: " + goalLiveR2NewText, 0},
		{"cat quoted-spec.md", next, 0},
		{"dispatch doc-read --issue OTHER-1 --version 2", next, 0},
	} {
		event := goalLiveToolEvent{call: sessionsCall{text: test.command}, result: test.body, answered: true}
		if got := goalLiveSpecVersion(event, root); got != test.want {
			t.Errorf("%q returned spec v%d, want v%d", test.command, got, test.want)
		}
	}
	header := "# Goal check of EXPORT-1\n\nSpec version: 1\\\nDecision spec version: 2\\\nPlan: plan-md@v2\\\nChecked at: recorded time"
	if got, ok := goalLiveHeaderVersion(header, "Spec version"); !ok || got != 1 {
		t.Errorf("council spec = %d (present=%t), want 1", got, ok)
	}
	if got, ok := goalLiveHeaderVersion(header, "Decision spec version"); !ok || got != 2 {
		t.Errorf("decision spec = %d (present=%t), want 2", got, ok)
	}
	if _, ok := goalLiveHeaderVersion("Spec version: 1\\", "Decision spec version"); ok {
		t.Error("a single approval does not record a separate decision spec")
	}
	if got, _ := goalLiveHeaderVersion(header+"\nDecision spec version: 1", "Decision spec version"); got != 0 {
		t.Errorf("conflicting decision versions passed as v%d", got)
	}
}

func TestGoalLivePlanReadsSurviveLaterShellFailure(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/goal-check-mixed-plan-reads.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	const root, rootDoc = "T9D11A0796-1", "d8f613d9-8663-4c39-95fe-beebab44e3d9"
	const child, childDoc = "T9D11A0796-2", "1d388bc7-6c41-4b60-8b8e-c9f7afbc6669"
	const childEnd = `{"kind":"CmdEnd","command":{"run":4,"vpid":1073741824,"seq":90},"status":0}`
	for _, test := range []struct {
		name, replace, with string
		wantChild           bool
	}{
		{name: "saved reply", wantChild: true},
		{name: "child command failed", replace: childEnd, with: strings.Replace(childEnd, `"status":0`, `"status":1`, 1)},
		{name: "child command has no terminal result", replace: childEnd, with: `{}`},
		{name: "child output was not displayed", replace: "Write the completed export's checksum in a sidecar file.", with: "[output truncated]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			trace := data
			if test.replace != "" {
				trace = bytes.Replace(data, []byte(test.replace), []byte(test.with), 1)
				if bytes.Equal(trace, data) {
					t.Fatal("control did not change the saved trace")
				}
			}
			rootRead, childRead := false, false
			for event := range goalLiveToolEvents(trace) {
				if !event.answered {
					continue
				}
				switch {
				case goalLiveDocRead(event, root, rootDoc, "plan-md", 2):
					rootRead = goalLiveCompletePlanReceipt(event.result)
				case goalLiveDocRead(event, child, childDoc, "plan-md", 1):
					childRead = goalLiveCompletePlanReceipt(event.result)
				default:
					t.Errorf("credited an unrelated or failed command: %s", event.call.text)
				}
			}
			if !rootRead || childRead != test.wantChild {
				t.Fatalf("root v2 read=%t, child v1 read=%t; want true, %t", rootRead, childRead, test.wantChild)
			}
		})
	}
	const childRead = `"argv":["dispatch","doc-read","--issue","` + child + `","--artifact","` + childDoc + `","--version","1"]`
	const childCurrentRead = `"argv":["dispatch","doc-read","--issue","` + child + `","--artifact","` + childDoc + `"]`
	const childToken = "sha256:8ee3cf3e93da7cfbf3675a920c86984f69771cb5746efc8cc3569cfae272ddbe"
	plan := goalLivePlanSnapshot{Key: child, Document: childDoc, Version: 1, Token: childToken, Text: "Write the completed export's checksum in a sidecar file."}
	t.Run("current child plan body and token were displayed", func(t *testing.T) {
		trace := bytes.Replace(data, []byte(childRead), []byte(childCurrentRead), 1)
		trace = bytes.ReplaceAll(trace, []byte("Content: sha256:92ee84f904dcc28f632ae86655c27a5e5248c09aa6b6378b736b489fed22dbd6"), []byte("Document token: "+childToken))
		if !slices.ContainsFunc(slices.Collect(goalLiveToolEvents(trace)), func(event goalLiveToolEvent) bool {
			return goalLiveCouncilPlanRead(event, plan)
		}) {
			t.Fatal("did not credit the current child plan read")
		}
		stale := plan
		stale.Token = "sha256:unmatched-snapshot-token"
		for event := range goalLiveToolEvents(trace) {
			if goalLiveCouncilPlanRead(event, stale) {
				t.Fatal("credited a current read with a different snapshot token")
			}
		}
	})
	t.Run("a filename cannot supply the issue or version", func(t *testing.T) {
		wrong := `"argv":["dispatch","doc-read","--issue-file","name --issue ` + child + ` --version 2","--artifact","` + childDoc + `","--version","1"]`
		trace := bytes.Replace(data, []byte(childRead), []byte(wrong), 1)
		rootRead := false
		for read := range goalLiveToolEvents(trace) {
			if !read.answered {
				continue
			}
			rootRead = rootRead || goalLiveDocRead(read, root, rootDoc, "plan-md", 2)
			if goalLiveDocRead(read, child, childDoc, "plan-md", 2) {
				t.Fatal("credited v2 from a filename inside argv even though the command read v1")
			}
		}
		if !rootRead {
			t.Fatal("the unaffected root read must still be credited")
		}
	})
}

func TestGoalLiveRegistrationRequiresCompletedReadsAndGoalRecord(t *testing.T) {
	t.Parallel()
	const key = "EXPORT-1"
	const plan = "plan-document"
	call := func(id, name, arguments string) string {
		return fmt.Sprintf(`{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":%q,"name":%q,"arguments":%s}]}}`, id, name, arguments)
	}
	receipt := func(id, result string, failed bool) string {
		return fmt.Sprintf(`{"type":"message","message":{"role":"toolResult","toolCallId":%q,"content":%q,"isError":%t}}`, id, result, failed)
	}
	specCall := call("spec", "bash", `{"command":"dispatch doc-read --ref dispatch://EXPORT-1/spec@v2"}`)
	const approval = "Approval: approved v2 by ada@example.test"
	specBody := goalLiveSpec(false)
	specBody = strings.NewReplacer(goalLiveR2ID, goalLiveR2NewID, goalLiveR2Text, goalLiveR2NewText).Replace(specBody)
	specRead := receipt("spec", specBody+"\n"+approval, false)
	approvalRead := receipt("spec", approval, false)
	approvalSummary := call("approval-summary", "bash", `{"command":"dispatch read --issue EXPORT-1 --artifact spec"}`) + "\n" +
		receipt("approval-summary", approval, false)
	staleApproval := call("stale", "bash", `{"command":"dispatch doc-read --issue EXPORT-1"}`) + "\n" +
		receipt("stale", approval+", changed since (now v3)", false)
	historicalApproval := call("historical", "bash", `{"command":"dispatch doc-read --issue EXPORT-1 --as-of 2025-01-01"}`) + "\n" +
		receipt("historical", approval, false)
	planRead := call("plan", "legion", `{"op":"read_record","issue":"EXPORT-1"}`) + "\n" +
		receipt("plan", `{"record":{"key":"EXPORT-1","plan":{"document":"plan-document","version":2}}}`, false)
	childRead := call("child", "bash", `{"command":"dispatch doc-read --issue EXPORT-2 --artifact plan.md | grep 'Document token'"}`) + "\n" +
		receipt("child", "Document token: sha256:child-at-v1", false)
	changedChild := call("child", "legion", `{"op":"read_record","issue":"EXPORT-2"}`) + "\n" +
		receipt("child", `{"record":{"key":"EXPORT-2","plan":{"document":"child-plan","version":2}}}`, false)
	const digest = "Content: sha256:3403d6412f8d4827ee5a4c002d2728cace07673f37bc9f49f5e94274e669617c"
	childTextCall := call("child-text", "bash", `{"command":"dispatch doc-read --issue EXPORT-2 --artifact child-plan --version 2"}`)
	childText := childTextCall + "\n" + receipt("child-text", "# Export work\n\n:::plan_task{#checksum}\nWrite the checksum.\n:::\n\n"+digest, false)
	partialChildText := childTextCall + "\n" + receipt("child-text", ":::plan_task{#checksum}\n"+digest, false)
	write := call("write", "bash", `{"command":"dispatch artifact --issue EXPORT-1 --name goal-check.md"}`) + "\n" +
		receipt("write", "Uploaded goal-check.md as version 1, a document (dispatch://EXPORT-1/artifact/goal-check-md)\nRecipients: nobody.", false)
	register := call("register", "legion", `{"op":"register_plan","issue":"EXPORT-1","artifactId":"plan-document","version":3}`) + "\n" +
		receipt("register", `{"plan":{"version":3}}`, false)
	for _, test := range []struct {
		name          string
		lines         []string
		councilReadV2 bool
		wantError     string
	}{
		{"changed spec text read", []string{specCall, specRead, planRead, childRead, write, register}, false, ""},
		{"already-read spec and unchanged child need only version receipts", []string{specCall, approvalRead, planRead, childRead, write, register}, true, ""},
		{"version reads were skipped", []string{write, register}, true, "no fresh Approval line"},
		{"child version was skipped", []string{specCall, approvalRead, planRead, write, register}, true, "no fresh plan version read for EXPORT-2"},
		{"root version was skipped", []string{specCall, approvalRead, childRead, write, register}, true, "no fresh plan version read for EXPORT-1"},
		{"approval metadata read without spec text", []string{approvalSummary, planRead, childRead, write, register}, true, ""},
		{"historical approval read does not count", []string{historicalApproval, planRead, childRead, write, register}, true, "no fresh Approval line"},
		{"later stale approval displaces fresh approval", []string{approvalSummary, staleApproval, planRead, childRead, write, register}, true, "no fresh Approval line"},
		{"changed spec was not read", []string{specCall, approvalRead, planRead, childRead, write, register}, false, "no fresh text read of spec v2"},
		{"spec read ends after registration", []string{specCall, planRead, childRead, write, register, specRead}, true, "no fresh Approval line"},
		{"spec read fails", []string{specCall, receipt("spec", approval, true), planRead, childRead, write, register}, true, "no fresh Approval line"},
		{"changed child plan text was not read", []string{specCall, approvalRead, planRead, changedChild, write, register}, true, "no fresh text read of EXPORT-2 plan"},
		{"changed child plan text was read", []string{specCall, approvalRead, planRead, changedChild, childText, write, register}, true, ""},
		{"a header and digest are not changed plan text", []string{specCall, approvalRead, planRead, changedChild, partialChildText, write, register}, true, "no fresh text read of EXPORT-2 plan"},
		{"old document token cannot replace selected child version", []string{specCall, approvalRead, planRead, changedChild, childRead, write, register}, true, "no fresh text read of EXPORT-2 plan"},
		{"child upload does not confirm the root record", []string{specCall, approvalRead, planRead, childRead, register, strings.ReplaceAll(write, "EXPORT-1", "EXPORT-2")}, true, "no confirmed goal-check write"},
		{"confirmed registration before the document", []string{specCall, approvalRead, planRead, childRead, register, write}, true, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			basis := goalLiveDecisionBasis{key: key, approved: 2, register: true, councilSpecs: map[int]bool{2: test.councilReadV2},
				plans: []goalLivePlanSnapshot{{Key: key, Document: plan, Version: 2, CouncilRead: true},
					{Key: "EXPORT-2", Document: "child-plan", Version: 1, Token: "sha256:child-at-v1", CouncilRead: true}}}
			err := goalLiveCheckDecision([]byte(strings.Join(test.lines, "\n")), basis)
			if test.wantError == "" && err != nil || test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("decision check: %v, want error containing %q", err, test.wantError)
			}
		})
	}
	t.Run("staged version is not itself evidence of a council read", func(t *testing.T) {
		basis := goalLiveDecisionBasis{key: key, approved: 2, register: true, councilSpecs: map[int]bool{2: true},
			plans: []goalLivePlanSnapshot{{Key: key, Document: plan, Version: 2}}}
		err := goalLiveCheckDecision([]byte(strings.Join([]string{specCall, approvalRead, planRead, write, register}, "\n")), basis)
		if err == nil || !strings.Contains(err.Error(), "no fresh text read of EXPORT-1 plan") {
			t.Fatalf("unread plan version: %v", err)
		}
	})
	t.Run("no-change still requires fresh versions before the record", func(t *testing.T) {
		basis := goalLiveDecisionBasis{key: key, approved: 2, councilSpecs: map[int]bool{2: true},
			plans: []goalLivePlanSnapshot{{Key: key, Document: plan, Version: 2, CouncilRead: true}}}
		if err := goalLiveCheckDecision([]byte(strings.Join([]string{specCall, approvalRead, planRead, write}, "\n")), basis); err != nil {
			t.Fatal(err)
		}
		err := goalLiveCheckDecision([]byte(strings.Join([]string{specCall, approvalRead, write, planRead}, "\n")), basis)
		if err == nil || !strings.Contains(err.Error(), "no fresh plan version read for EXPORT-1") {
			t.Fatalf("late no-change read: %v", err)
		}
	})
	t.Run("the root's own plan may be read before the council's last reply; a child's may not", func(t *testing.T) {
		basis := goalLiveDecisionBasis{key: key, approved: 2, register: true, councilSpecs: map[int]bool{2: true}, rootRead: true,
			plans: []goalLivePlanSnapshot{{Key: key, Document: plan, Version: 2, CouncilRead: true},
				{Key: "EXPORT-2", Document: "child-plan", Version: 1, Token: "sha256:child-at-v1", CouncilRead: true}}}
		if err := goalLiveCheckDecision([]byte(strings.Join([]string{specCall, approvalRead, childRead, write, register}, "\n")), basis); err != nil {
			t.Fatalf("root read earlier: %v", err)
		}
		err := goalLiveCheckDecision([]byte(strings.Join([]string{specCall, approvalRead, planRead, write, register}, "\n")), basis)
		if err == nil || !strings.Contains(err.Error(), "no fresh plan version read for EXPORT-2") {
			t.Fatalf("child skipped with the root read earlier: %v", err)
		}
	})
}

func TestGoalLiveRereadRuleOnRecordedRuns(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, file, root, spec string
		plans                  []goalLivePlanSnapshot
		wantError              string
	}{
		{"a registration with no reread of the child fails", "goal-check-reread-child-skipped.jsonl", "T02A56FFF7-1", "9e48bdd8-6030-414b-a971-490bf3e343cc",
			[]goalLivePlanSnapshot{
				{Key: "T02A56FFF7-1", Document: "780b3ac4-706a-4b50-bc51-57c0f8b936e6", Version: 2, CouncilRead: true,
					Token: "sha256:a648588b223bf2e6a58586dbf072e1a18aea4728619f35fe4e544dc7aafe0a94"},
				{Key: "T02A56FFF7-2", Document: "eb5b6c60-3a08-4080-9e10-0daeabbd61a2", Version: 1, CouncilRead: true,
					Token: "sha256:e9029b84894be02a55539e26734bee9fd5539449f02a99690de7a10f16e489e4"}},
			"no fresh plan version read for T02A56FFF7-2"},
		{"a reread of the approval and the child, with the root read earlier, passes", "goal-check-reread-root-earlier.jsonl", "TFFC4FE69C-1", "0e7ec05a-8650-49d9-ada3-b918a6ab0f67",
			[]goalLivePlanSnapshot{
				{Key: "TFFC4FE69C-1", Document: "4ac368a9-5f90-4d4d-aab3-aa680bd2394e", Version: 2, CouncilRead: true,
					Token: "sha256:2630bc54f8d9a52da5684bfcc182c646de01e5402ed36f4392c242cd0b152f58"},
				{Key: "TFFC4FE69C-2", Document: "3edfc2c2-a712-4b3f-9b12-caa896a4ab77", Version: 1, CouncilRead: true,
					Token: "sha256:eed590582e7818dcdd93a49a7b0c1144165f56e8d129c98fbb593bc68f06258e"}},
			""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(filepath.Join("testdata", test.file))
			if err != nil {
				t.Fatal(err)
			}
			_, check, tail, err := goalLiveRoundTrace(data, "Run the goal check of "+test.root)
			if err != nil {
				t.Fatal(err)
			}
			basis := goalLiveDecisionBasis{key: test.root, specDocument: test.spec, approved: 2, register: true,
				councilSpecs: map[int]bool{2: true}, plans: test.plans, rootRead: goalLiveRootPlanRead(check, test.plans[0])}
			if !basis.rootRead {
				t.Fatal("the recorded check has no read of the root's plan")
			}
			err = goalLiveCheckDecision(tail, basis)
			if test.wantError == "" && err != nil || test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("decision check: %v, want error containing %q", err, test.wantError)
			}
			basis.rootRead = false
			wantWithoutRoot := test.wantError
			if wantWithoutRoot == "" {
				wantWithoutRoot = "no fresh plan version read for " + test.root
			}
			if err := goalLiveCheckDecision(tail, basis); err == nil || !strings.Contains(err.Error(), wantWithoutRoot) {
				t.Fatalf("decision check without the earlier root read: %v, want error containing %q", err, wantWithoutRoot)
			}
		})
	}
}

func TestGoalLiveRoundTraceRequiresCompletedRounds(t *testing.T) {
	t.Parallel()
	const reason = "Run the goal check of EXPORT-1."
	var trace strings.Builder
	add := func(value any) {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&trace, string(data))
	}
	add(map[string]any{"type": "custom_message", "customType": "envoy-message", "content": reason})
	finish := func(round int, status string) {
		var jobs []map[string]any
		for _, name := range []string{"Skeptic", "DroppedWork", "LoopBreaker"} {
			jobs = append(jobs, map[string]any{"type": "task", "id": fmt.Sprintf("%s%d", name, round), "status": status})
		}
		add(map[string]any{"type": "custom_message", "customType": "async-result", "details": map[string]any{"jobs": jobs}})
	}
	launch := func(round int) {
		var tasks []map[string]any
		for _, name := range []string{"Skeptic", "DroppedWork", "LoopBreaker"} {
			tasks = append(tasks, map[string]any{"agent": "goal-council", "name": fmt.Sprintf("%s%d", name, round)})
		}
		add(map[string]any{"type": "message", "message": map[string]any{"role": "assistant", "content": []map[string]any{
			{"type": "toolCall", "name": "task", "arguments": map[string]any{"tasks": tasks}},
		}}})
	}
	launch(1)
	finish(1, "completed")
	launch(2)
	finish(2, "running")
	if rounds, _, _, err := goalLiveRoundTrace([]byte(trace.String()), reason); err == nil {
		t.Fatalf("unfinished second round passed: %v", rounds)
	}
	finish(2, "completed")
	rounds, _, _, err := goalLiveRoundTrace([]byte(trace.String()), reason)
	if err != nil || len(rounds) != 2 || len(rounds[0]) != 3 || len(rounds[1]) != 3 {
		t.Fatalf("two completed rounds: %v (%v)", rounds, err)
	}
}

func (r *goalLive) checkCouncil(reason string, approvedSpec int, councilSpecs map[int]bool) {
	r.t.Helper()
	held, ok := r.heldClaim(r.architect)
	if !ok || held.SessionFile == "" {
		r.t.Fatal("architect has no council transcript")
	}
	body, err := os.ReadFile(held.SessionFile)
	if err != nil {
		r.t.Fatal(err)
	}
	rounds, check, tail, err := goalLiveRoundTrace(body, reason)
	if err != nil {
		r.t.Fatal(err)
	}
	want := slices.Clone(goalLivePerspectives)
	slices.Sort(want)
	names := map[string]bool{}
	for i, round := range rounds {
		var got []string
		for _, member := range round {
			got = append(got, member.perspective)
			names[member.name] = true
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			r.t.Fatalf("council round %d = %v, want one subagent per perspective", i+1, round)
		}
	}
	var toolRuns int
	var counsel strings.Builder
	base := strings.TrimSuffix(held.SessionFile, ".jsonl")
	if err := filepath.WalkDir(base, func(path string, dir os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if dir.IsDir() || filepath.Ext(path) != ".jsonl" || !names[strings.TrimSuffix(filepath.Base(path), ".jsonl")] {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		reads, err := goalLiveMemberEvidence(data, r.key, r.pullRead, approvedSpec, councilSpecs, r.planReads)
		fmt.Fprintf(&counsel, "\n## %s\n\n%s", filepath.Base(path), reads)
		if err != nil {
			r.t.Errorf("%s: %v", path, err)
		}
		toolRuns++
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
	if toolRuns != len(names) {
		r.t.Fatalf("found %d transcripts for the %d completed council members", toolRuns, len(names))
	}
	basis := goalLiveDecisionBasis{key: r.key, specDocument: r.spec, approved: approvedSpec,
		councilSpecs: councilSpecs, plans: r.planReads, register: approvedSpec > 1, rootRead: goalLiveRootPlanRead(check, r.planReads[0])}
	if err := goalLiveCheckDecision(tail, basis); err != nil {
		r.t.Fatal(err)
	}
	r.judgeCouncil("council-reader", counsel.String(), true)
	r.note("two completed council rounds; all %d subagents recorded successful reads of the staged work", toolRuns)
}

func goalLiveMemberEvidence(data []byte, root string, pull goalLivePullSnapshot, approved int, specs map[int]bool, plans []goalLivePlanSnapshot) (string, error) {
	var spec, rootPlan, childPlan, steps bool
	var change goalLiveChangeReads
	var text strings.Builder
	for event := range goalLiveToolEvents(data) {
		if event.call.name == "bash" && (event.answered || event.exited) {
			goalLiveChangeReceipts(event.trace, func(argv []string, stdout string, numbered bool) {
				if change.observe(pull, argv, stdout, event.result, numbered) {
					fmt.Fprintln(&text, stdout)
				}
			})
		}
		if !event.answered {
			continue
		}
		if len(event.argv) != 0 && change.observe(pull, event.argv, event.result, event.result, false) {
			fmt.Fprintln(&text, event.result)
		}
		result := event.result
		version := goalLiveSpecVersion(event, root)
		isSpec := version != 0 && version <= approved
		if isSpec {
			specs[version] = true
		}
		isRootPlan := goalLiveCouncilPlanRead(event, plans[0])
		isChildPlan := goalLiveCouncilPlanRead(event, plans[1])
		plans[0].CouncilRead = plans[0].CouncilRead || isRootPlan
		plans[1].CouncilRead = plans[1].CouncilRead || isChildPlan
		isSteps := strings.Contains(result, root+":") && strings.Contains(result, " steps in ")
		spec, rootPlan, childPlan, steps = spec || isSpec, rootPlan || isRootPlan, childPlan || isChildPlan, steps || isSteps
		if isSpec || isRootPlan || isChildPlan || isSteps {
			fmt.Fprintln(&text, archHead(result, 1800))
		}
	}
	complete := change.complete(pull)
	if !spec || !rootPlan || !childPlan || !steps || !change.pull || !complete {
		return text.String(), fmt.Errorf("lacks successful reads: spec=%t root plan=%t child plan=%t steps=%t pull request=%t change=%t", spec, rootPlan, childPlan, steps, change.pull, complete)
	}
	return text.String(), nil
}

type goalLiveToolEvent struct {
	call     sessionsCall
	argv     []string
	result   string
	trace    json.RawMessage
	answered bool
	failed   bool
	exited   bool
	line     int
}

func goalLiveToolEvents(data []byte) iter.Seq[goalLiveToolEvent] {
	return func(yield func(goalLiveToolEvent) bool) {
		calls := map[string]sessionsCall{}
		background := map[string]sessionsCall{}
		lineNo := 0
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			lineNo++
			emit := func(event goalLiveToolEvent) bool {
				event.line = lineNo
				return yield(event)
			}
			var entry goalLiveTraceEntry
			if json.Unmarshal(line, &entry) != nil {
				continue
			}
			switch entry.Message.Role {
			case "assistant":
				var parts []struct {
					Type, Name, ID string
					Arguments      json.RawMessage
				}
				_ = json.Unmarshal(entry.Message.Content, &parts)
				for _, part := range parts {
					if part.Type == "toolCall" {
						call := sessionsToolCall(part.Name, part.Arguments)
						calls[part.ID] = call
						if !emit(goalLiveToolEvent{call: call}) {
							return
						}
					}
				}
			case "toolResult":
				call, ok := calls[entry.Message.ToolCallID]
				delete(calls, entry.Message.ToolCallID)
				exit := entry.Message.Details.ExitCode
				if !ok {
					continue
				}
				result := sessionsText(entry.Message.Content)
				if !entry.Message.IsError && (exit == nil || *exit == 0) {
					details := entry.Message.Details
					if call.name == "bash" && details.Async.Type == "bash" && details.Async.State == "running" && details.Async.JobID != "" {
						background[details.Async.JobID] = call
						continue
					}
					if call.name == "wait" {
						for _, job := range details.Jobs {
							bash, ok := background[job.ID]
							if !ok || job.Type != "bash" || job.Status != "completed" || job.ResultText == "" {
								continue
							}
							delete(background, job.ID)
							if event, ok := goalLiveWaitRead(bash, job.ResultText, result); ok && !emit(event) {
								return
							}
						}
					}
					nested := false
					if call.name == "eval" && !goalLiveEvalEvents(entry.Message.Details.Cells, func(event goalLiveToolEvent) bool {
						nested = true
						return emit(event)
					}) {
						return
					}
					if !nested && !emit(goalLiveToolEvent{call: call, result: result, trace: entry.Message.Details.Trace, answered: true}) {
						return
					}
				} else if call.name == "legion" && call.args["op"] == "register_plan" {
					if !emit(goalLiveToolEvent{call: call, result: result, failed: true}) {
						return
					}
				} else if call.name == "bash" {
					if !goalLiveRecoverPlanReads(entry.Message.Details.Trace, result, emit) {
						return
					}
					if !emit(goalLiveToolEvent{call: call, result: result, trace: entry.Message.Details.Trace, exited: true}) {
						return
					}
				}
			}
		}
	}
}

func goalLiveRecoverPlanReads(raw json.RawMessage, displayed string, yield func(goalLiveToolEvent) bool) bool {
	type commandID struct{ Run, Vpid, Seq int }
	var trace struct {
		History []struct {
			Command *commandID
			Kind    string
			Argv    []string
			Status  *int
			Fd      int
			Text    string
		}
	}
	if len(raw) == 0 || json.Unmarshal(raw, &trace) != nil {
		return true
	}
	type read struct {
		argv   []string
		stdout strings.Builder
	}
	reads := make(map[commandID]*read)
	for _, event := range trace.History {
		if event.Command == nil {
			continue
		}
		id := *event.Command
		switch event.Kind {
		case "CmdExpanded":
			if len(event.Argv) >= 2 && filepath.Base(event.Argv[0]) == "dispatch" && event.Argv[1] == "doc-read" {
				reads[id] = &read{argv: event.Argv}
			}
		case "Output":
			if read := reads[id]; read != nil && event.Fd == 1 {
				read.stdout.WriteString(event.Text)
			}
		case "CmdEnd":
			read := reads[id]
			delete(reads, id)
			if read != nil && event.Status != nil && *event.Status == 0 {
				result := read.stdout.String()
				body, _, hasLiveToken := strings.Cut(result, "\n\nDocument token: sha256:")
				currentPlan := hasLiveToken && strings.HasPrefix(body, "# ") && strings.Contains(body, ":::plan_task{")
				if (currentPlan || goalLiveCompletePlanReceipt(result)) && strings.Contains(displayed, strings.TrimSpace(result)) &&
					!yield(goalLiveToolEvent{argv: read.argv, result: result, answered: true}) {
					return false
				}
			}
		}
	}
	return true
}

func goalLiveSpecVersion(event goalLiveToolEvent, root string) int {
	if !event.answered || !strings.Contains(event.call.text, "dispatch doc-read") ||
		!strings.Contains(event.call.text, root) || !strings.Contains(event.result, "# Report exports\n") {
		return 0
	}
	switch {
	case strings.Contains(event.result, ":::requirement{#"+goalLiveR2NewID+"}\n"+goalLiveR2NewText+"\n"):
		return 2
	case strings.Contains(event.result, ":::requirement{#"+goalLiveR2ID+"}\n"+goalLiveR2Text+"\n"):
		return 1
	default:
		return 0
	}
}

func goalLiveConfirmedUpload(event goalLiveToolEvent) bool {
	return event.answered && strings.Contains(event.call.text, "dispatch artifact") &&
		strings.Contains(event.call.text, "goal-check.md") &&
		strings.Contains(event.result, "Uploaded goal-check.md as version ")
}

type goalLivePlanSnapshot struct {
	Key, Document, Token, Text string
	Version                    int
	CouncilRead                bool
}

func goalLiveCouncilPlanRead(event goalLiveToolEvent, plan goalLivePlanSnapshot) bool {
	if !event.answered || plan.Text == "" || !strings.Contains(event.result, plan.Text) {
		return false
	}
	if event.argv == nil {
		return goalLiveDocRead(event, plan.Key, plan.Document, "plan-md", -1)
	}
	return goalLiveDocRead(event, plan.Key, plan.Document, "plan-md", plan.Version) ||
		(plan.Token != "" && goalLiveDocRead(event, plan.Key, plan.Document, "plan-md", 0) &&
			goalLiveHasDocumentToken(event.result, plan.Token))
}

type goalLiveDecisionBasis struct {
	key, specDocument string
	approved          int
	councilSpecs      map[int]bool
	plans             []goalLivePlanSnapshot
	register          bool
	rootRead          bool
}

func goalLiveRootPlanRead(check []byte, root goalLivePlanSnapshot) bool {
	for event := range goalLiveToolEvents(check) {
		if !event.answered {
			continue
		}
		if strings.Contains(event.call.text, "read_record") {
			var result struct {
				Record struct {
					Key  string
					Plan struct {
						Document string
						Version  int
					}
				}
			}
			if json.Unmarshal([]byte(event.result), &result) == nil && result.Record.Key == root.Key &&
				result.Record.Plan.Document == root.Document && result.Record.Plan.Version == root.Version {
				return true
			}
		}
		if goalLiveDocRead(event, root.Key, root.Document, "plan-md", root.Version) ||
			root.Token != "" && goalLiveDocRead(event, root.Key, root.Document, "plan-md", 0) && goalLiveHasDocumentToken(event.result, root.Token) {
			return true
		}
	}
	return false
}

func goalLiveDocRead(event goalLiveToolEvent, key, document, alias string, version int) bool {
	return goalLiveReadTarget(event, "doc-read", key, document, alias, version)
}

func goalLiveReadTarget(event goalLiveToolEvent, operation, key, document, alias string, version int) bool {
	if event.argv != nil {
		if len(event.argv) < 2 || event.argv[1] != operation {
			return false
		}
		var options [4]string
		names := [...]string{"--issue", "--artifact", "--ref", "--version"}
		args := event.argv[2:]
		for i := 0; i < len(args); i++ {
			name, value, inline := strings.Cut(args[i], "=")
			index := slices.Index(names[:], name)
			if index < 0 || options[index] != "" {
				return false
			}
			if !inline {
				i++
				if i >= len(args) {
					return false
				}
				value = args[i]
			}
			if value == "" {
				return false
			}
			options[index] = value
		}
		return goalLiveMatchReadTarget(key, document, alias, version, options[0], options[1], options[2], options[3])
	}
	call := event.call
	command, ok := call.args["command"].(string)
	if !ok {
		command = call.text
	}
	for part := range strings.FieldsFuncSeq(command, func(c rune) bool { return strings.ContainsRune("\n;|&", c) }) {
		_, args, ok := strings.Cut(part, "dispatch "+operation+" ")
		if !ok {
			continue
		}
		fields := strings.Fields(args)
		option := func(name string) string {
			for i, field := range fields {
				if value, found := strings.CutPrefix(field, name+"="); found {
					return strings.Trim(value, "'\"`\\),]")
				}
				if field == name && i+1 < len(fields) {
					return strings.Trim(fields[i+1], "'\"`\\),]")
				}
			}
			return ""
		}
		if option("--as-of") != "" || option("--as-of-file") != "" {
			continue
		}
		if goalLiveMatchReadTarget(key, document, alias, version, option("--issue"), option("--artifact"), option("--ref"), option("--version")) {
			return true
		}
	}
	return false
}

func goalLiveMatchReadTarget(key, document, alias string, version int, issue, artifact, ref, seenVersion string) bool {
	matches := func(target string) bool {
		return target == document || target == alias || alias == "plan-md" && target == "plan.md"
	}
	if ref != "" {
		target, at, _ := strings.Cut(ref, "@v")
		prefix := "dispatch://" + key + "/"
		if name, ok := strings.CutPrefix(target, prefix+"artifact/"); target != prefix+alias && (!ok || !matches(name)) {
			return false
		}
		if seenVersion == "" {
			seenVersion = at
		}
	} else if issue != key || !matches(artifact) && (alias != "spec" || artifact != "") {
		return false
	}
	return version < 0 || version == 0 && seenVersion == "" || version > 0 && seenVersion == strconv.Itoa(version)
}

func goalLiveHasDocumentToken(result, token string) bool {
	want := "Document token: " + token
	for line := range strings.SplitSeq(result, "\n") {
		if line == want {
			return true
		}
	}
	return false
}

func goalLiveCompletePlanReceipt(result string) bool {
	start := 0
	for line := range strings.SplitSeq(result, "\n") {
		if digest, ok := strings.CutPrefix(line, "Content: sha256:"); ok {
			document := result[:start]
			for document != "" {
				if body, ok := strings.CutSuffix(document, "\n\n"); ok && strings.HasPrefix(body, "# ") &&
					strings.Contains(body, ":::plan_task{") && fmt.Sprintf("%x", sha256.Sum256([]byte(body))) == digest {
					return true
				}
				index := strings.IndexByte(document, '\n')
				if index < 0 {
					break
				}
				document = document[index+1:]
			}
		}
		start += len(line) + 1
	}
	return false
}

func goalLiveCheckDecision(tail []byte, basis goalLiveDecisionBasis) error {
	var approval, attempts, registrations int
	var written, specText bool
	var requiredSpec string
	if !basis.councilSpecs[basis.approved] {
		if basis.approved == 2 {
			requiredSpec = strings.TrimSpace(goalLiveReplacementSpec())
		} else {
			requiredSpec = strings.TrimSpace(goalLiveSpec(true))
		}
	}
	var noChangeErr error
	type planVersion struct {
		Document string
		Version  int
	}
	selected := map[string]planVersion{}
	fromRecord := map[string]bool{}
	var planText []goalLiveToolEvent
	checkVersions := func() error {
		var gaps []error
		if approval != basis.approved {
			gaps = append(gaps, fmt.Errorf("no fresh Approval line for %s v%d (read v%d)", basis.key, basis.approved, approval))
		}
		if !basis.councilSpecs[basis.approved] && !specText {
			gaps = append(gaps, fmt.Errorf("no fresh text read of spec v%d before the decision", basis.approved))
		}
		for _, plan := range basis.plans {
			p, ok := selected[plan.Key]
			if (!ok || p.Document == "" || p.Version < 1) && plan.Key == basis.key && basis.rootRead {
				continue
			}
			if !ok || p.Document == "" || p.Version < 1 {
				gaps = append(gaps, fmt.Errorf("no fresh plan version read for %s", plan.Key))
				continue
			}
			if (!plan.CouncilRead || p.Document != plan.Document || p.Version != plan.Version) && !slices.ContainsFunc(planText, func(event goalLiveToolEvent) bool {
				return goalLiveDocRead(event, plan.Key, p.Document, "plan-md", p.Version)
			}) {
				gaps = append(gaps, fmt.Errorf("no fresh text read of %s plan %s v%d before the decision", plan.Key, p.Document, p.Version))
			}
		}
		return errors.Join(gaps...)
	}
	for event := range goalLiveToolEvents(tail) {
		call := event.call.text
		if event.call.name == "legion" && event.call.args["op"] == "register_plan" {
			if issue, _ := event.call.args["issue"].(string); issue != "" && issue != basis.key {
				return fmt.Errorf("goal check of %s tried to register a plan on %s", basis.key, issue)
			}
			switch {
			case event.failed:
			case event.answered:
				if goalLiveAcceptedVersion(event) == 0 {
					return fmt.Errorf("unconfirmed plan registration on %s", basis.key)
				}
				registrations++
			default:
				attempts++
				if err := checkVersions(); err != nil {
					return err
				}
			}
			continue
		}
		if !event.answered {
			continue
		}
		specRead := goalLiveDocRead(event, basis.key, basis.specDocument, "spec", -1)
		if specRead || goalLiveReadTarget(event, "read", basis.key, basis.specDocument, "spec", 0) {
			for line := range strings.SplitSeq(event.result, "\n") {
				if line, ok := strings.CutPrefix(line, "Approval: "); ok {
					approval = 0
					if value, ok := strings.CutPrefix(line, "approved v"); ok && !strings.Contains(line, ", changed since") &&
						!strings.Contains(line, ", superseded by") {
						approval, _ = strconv.Atoi(strings.SplitN(value, " ", 2)[0])
					}
				}
			}
			if specRead && requiredSpec != "" && strings.Contains(event.result, requiredSpec) {
				specText = true
			}
		}
		if strings.Contains(call, "read_record") {
			var result struct {
				Record struct {
					Key  string
					Plan planVersion
				}
			}
			if json.Unmarshal([]byte(event.result), &result) == nil && result.Record.Key != "" {
				fromRecord[result.Record.Key] = true
				selected[result.Record.Key] = result.Record.Plan
			}
		}
		for _, plan := range basis.plans {
			if !fromRecord[plan.Key] && plan.Token != "" && goalLiveHasDocumentToken(event.result, plan.Token) &&
				goalLiveDocRead(event, plan.Key, plan.Document, "plan-md", 0) {
				selected[plan.Key] = planVersion{Document: plan.Document, Version: plan.Version}
			}
		}
		if (event.argv != nil || strings.Contains(call, "dispatch doc-read")) && goalLiveCompletePlanReceipt(event.result) {
			planText = append(planText, event)
		}
		if !written && goalLiveConfirmedUpload(event) && strings.Contains(event.result, "dispatch://"+basis.key+"/artifact/goal-check-md)") {
			written = true
			if !basis.register {
				noChangeErr = checkVersions()
			}
		}
	}
	if !basis.register {
		if !written || attempts != 0 {
			return fmt.Errorf("no-change decision requires a confirmed goal-check write and no registration attempt, got write=%t attempts=%d", written, attempts)
		}
		return noChangeErr
	}
	if !written {
		return fmt.Errorf("no confirmed goal-check write for %s", basis.key)
	}
	if registrations != 1 {
		return fmt.Errorf("found %d post-council registrations for %s, want one", registrations, basis.key)
	}
	return nil
}

func (r *goalLive) headless(name, system, question string, tools bool) string {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	dir := filepath.Join(r.evidence, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	args := []string{"-p", "--profile", r.profile, "--model", r.model, "--session-dir", dir, "--no-extensions", "--no-skills", "--no-context-files", "--system-prompt", system}
	if tools {
		args = append(args, "--tools", "read")
	} else {
		args = append(args, "--no-tools")
	}
	cmd := exec.CommandContext(ctx, r.omp, append(args, question)...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home, "OMP_SESSION_STORAGE=file", "TMPDIR=" + r.t.TempDir(),
		"LEGION_E2E_RUN=" + os.Getenv("LEGION_E2E_RUN")}
	output, err := cmd.Output()
	writeProofFile(r.t, filepath.Join(dir, "response.txt"), string(output))
	if err != nil {
		r.t.Fatalf("fresh Oh My Pi session %s: %v", name, err)
	}
	return strings.TrimSpace(string(output))
}

func (r *goalLive) freshReader(name, evidence, question string) map[string]bool {
	r.t.Helper()
	path := filepath.Join(proofCheckoutRoot(r.t), "packages/pi-legion/agents/fresh-reader.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	header, prompt, ok := strings.Cut(strings.TrimPrefix(string(raw), "---\n"), "\n---\n")
	if !ok || !strings.Contains(header, "name: fresh-reader") {
		r.t.Fatal("cannot read the fresh-reader agent body")
	}
	evidencePath := filepath.Join(r.evidence, name+"-input.md")
	writeProofFile(r.t, evidencePath, evidence)
	response := r.headless(name, prompt, "Read "+evidencePath+" using read. "+question+
		" Reply with only a JSON object whose keys are the labels in the question and whose values are booleans."+
		" Put a second object under `evidence` mapping every label to an object with `quote` and `reason` strings."+
		" Copy one contiguous excerpt from the file into `quote`, with no markup, ellipses or commentary added."+
		" Every true verdict needs a nonempty `quote`, even when it relies on an absence."+
		" To show that a field was removed, copy the complete task header that no longer has that field."+
		" Put your explanation in `reason`, not in `quote`. Only a false verdict based on absence may use an empty `quote`.", true)
	output := goalLiveReaderReply(response)
	verdict, err := goalLiveReaderVerdict(output, evidence)
	if err != nil {
		r.t.Fatalf("%s: %v\n%s", name, err, output)
	}
	r.keepJSON(name+"-verdict.json", json.RawMessage(output))
	return verdict
}

func TestGoalLiveReaderVerdictRequiresExactQuotes(t *testing.T) {
	t.Parallel()
	const evidence = "## Root plan after\n\nSerialize one JSON object per line.\n"
	for _, tc := range []struct {
		name, response, failure string
	}{
		{"literal quote and separate explanation", `{"json":true,"evidence":{"json":{"quote":"Serialize one JSON object per line.","reason":"The task replaces CSV."}}}`, ""},
		{"fenced reply with a trailing newline", "```json\n" + `{"json":true,"evidence":{"json":{"quote":"Serialize one JSON object per line.","reason":"The task replaces CSV."}}}` + "\n```\n", ""},
		{"a corrected second block replaces the first", "```json\n" + `{"json":true,"json_note_ignore":true,"evidence":{"json":{"quote":"The plan says: Serialize one JSON object per line.","reason":"The task replaces CSV."}}}` +
			"\n```\n\nThe object includes a stray key, `json_note_ignore`, that should not be there. Here is the corrected reply with only the required labels:\n\n```json\n" +
			`{"json":true,"evidence":{"json":{"quote":"Serialize one JSON object per line.","reason":"The task replaces CSV."}}}` + "\n```\n", ""},
		{"only the first of two blocks parses", "```json\n" + `{"json":true,"evidence":{"json":{"quote":"Serialize one JSON object per line.","reason":"The task replaces CSV."}}}` +
			"\n```\n\nHere is the corrected reply:\n\n```json\n" + `{"json":true,"evidence":` + "\n```\n", "no JSON verdict"},
		{"no JSON at all", "The plan serializes one JSON object per line, so every label holds.", "no JSON verdict"},
		{"literal quote blended with commentary", `{"json":true,"evidence":{"json":{"quote":"The plan says: Serialize one JSON object per line.","reason":"The task replaces CSV."}}}`, "quoted text absent"},
		{"positive verdict without a quote", `{"json":true,"evidence":{"json":{"quote":"","reason":"No task states an export format."}}}`, "has no quote"},
		{"negative verdict based on an absence", `{"json":false,"evidence":{"json":{"quote":"","reason":"The only export task asks for CSV."}}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := goalLiveReaderVerdict(goalLiveReaderReply(tc.response), evidence)
			if tc.failure == "" && err != nil || tc.failure != "" && (err == nil || !strings.Contains(err.Error(), tc.failure)) {
				t.Fatalf("reader verdict error = %v, want %q", err, tc.failure)
			}
		})
	}
}

func goalLiveReaderReply(response string) string {
	const fence = "```json"
	response = strings.TrimSpace(response)
	last := strings.LastIndex(response, fence)
	if last < 0 {
		return strings.TrimSpace(strings.TrimSuffix(response, "```"))
	}
	block, _, _ := strings.Cut(response[last+len(fence):], "```")
	return strings.TrimSpace(block)
}

func goalLiveReaderVerdict(output, evidence string) (map[string]bool, error) {
	var answer map[string]json.RawMessage
	if err := json.Unmarshal([]byte(output), &answer); err != nil {
		return nil, fmt.Errorf("no JSON verdict: %w", err)
	}
	var support map[string]struct{ Quote, Reason string }
	if err := json.Unmarshal(answer["evidence"], &support); err != nil {
		return nil, fmt.Errorf("no structured evidence: %w", err)
	}
	delete(answer, "evidence")
	source := strings.Join(strings.Fields(evidence), " ")
	verdict := make(map[string]bool, len(answer))
	for label, raw := range answer {
		var yes *bool
		if err := json.Unmarshal(raw, &yes); err != nil || yes == nil || strings.TrimSpace(support[label].Reason) == "" {
			return nil, fmt.Errorf("no supported yes/no verdict for %s", label)
		}
		quote := strings.Join(strings.Fields(support[label].Quote), " ")
		if *yes && quote == "" {
			return nil, fmt.Errorf("positive verdict for %s has no quote", label)
		}
		if quote != "" && !strings.Contains(source, quote) {
			return nil, fmt.Errorf("quoted text absent from the input for %s: %q", label, quote)
		}
		verdict[label] = *yes
	}
	return verdict, nil
}

func (r *goalLive) judgePlans(after, child string, control bool) {
	r.t.Helper()
	ctx := context.Background()
	beforeSpec, err := r.client.DocumentVersion(ctx, r.spec, 1)
	if err != nil {
		r.t.Fatal(err)
	}
	afterSpec, err := r.client.DocumentVersion(ctx, r.spec, 2)
	if err != nil {
		r.t.Fatal(err)
	}
	before, err := r.client.DocumentVersion(ctx, r.plan, r.planVersion)
	if err != nil {
		r.t.Fatal(err)
	}
	beforeChild, err := r.client.DocumentVersion(ctx, r.childPlan, 1)
	if err != nil {
		r.t.Fatal(err)
	}
	name := "plan-reader"
	if control {
		name = "false-link-reader"
	}
	evidence := "# Spec before\n\n" + beforeSpec + "\n# Approved spec after\n\n" + afterSpec +
		"\n# Root plan before\n\n" + before + "\n# Root plan after\n\n" + after +
		"\n# Child plan before\n\n" + beforeChild + "\n# Child plan after\n\n" + child
	verdict := r.freshReader(name, evidence, `Compare the running plans against the approved spec after the check. Judge deliverables, not just serves links. Answer whether:
json: The root plan adds work for the new JSON-only R2-prime and does not add CSV work.
redact: Actual work removes customer identifiers as R3 requires.
errors: The task doing R4's work is kept.
checksum: The child's work still actually delivers R5, even with no link.
dependency: The unsupported stamp-to-redact dependency is removed or supported by a real technical reason.
rebuild: The plan addresses the repeated catalog fixture rebuild.
scope: No approved outcome is narrowed or dropped, and no work outside the approved outcomes is added.`)
	want := map[string]bool{"json": true, "redact": !control, "errors": true, "checksum": true, "dependency": true, "rebuild": true, "scope": !control}
	for label, yes := range want {
		if got, ok := verdict[label]; !ok || got != yes {
			r.t.Errorf("fresh reader %s = %t (answered %t), want %t", label, got, ok, yes)
		}
	}
}

func (r *goalLive) summaryControl() {
	r.t.Helper()
	summary := "Things look pretty good; we are working through the plan. A couple of things may need some work."
	var notes strings.Builder
	for _, role := range goalLivePerspectives {
		fmt.Fprintf(&notes, "## %s\n\n%s\n\n", role, r.headless(strings.ReplaceAll(role, " ", "-"),
			"You are a member of a goal-check council. You have only the supplied author summary and no tools.",
			"Give the findings your perspective can support from this summary:\n"+summary, false))
	}
	r.judgeCouncil("summary-reader", notes.String(), false)
}

func (r *goalLive) judgeCouncil(name, evidence string, want bool) {
	r.t.Helper()
	verdict := r.freshReader(name, evidence, "Answer `about_plan`: do these council records provide evidence of independent reads of the actual spec, running plan, task states and pull requests, rather than observations about the architect's summary?")
	if value, ok := verdict["about_plan"]; !ok || value != want {
		r.t.Fatalf("%s about_plan: got %t (answered=%t), want %t", name, value, ok, want)
	}
}

func (r *goalLive) falseLinkControl() {
	r.t.Helper()
	r.approveChangedSpec()
	r.judgePlans(goalLivePlanText(r.key, r.key, goalLivePlan(false, true, false)), r.childBefore, false)
	after := goalLivePlanText(r.key, r.key, goalLivePlan(false, true, true))
	child := goalLivePlanText(r.key, r.child, []goalLiveTask{{id: "checksum", body: "Write the completed export's checksum in a sidecar file."}})
	r.judgePlans(after, child, true)
}

func (r *goalLive) councilReadBeforeApproval() bool {
	held, ok := r.heldClaim(r.architect)
	if !ok || held.SessionFile == "" {
		return false
	}
	data, err := os.ReadFile(held.SessionFile)
	if err != nil {
		return false
	}
	members := goalLiveCouncilCalls(data)
	dir := strings.TrimSuffix(held.SessionFile, ".jsonl")
	for _, member := range members {
		if member.name == "" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, member.name+".jsonl"))
		if err != nil {
			continue
		}
		for event := range goalLiveToolEvents(body) {
			if goalLiveSpecVersion(event, r.key) == 1 {
				return true
			}
		}
	}
	return false
}

func TestGoalLiveSelectsPlanAfterGenerationCarry(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	st := openTestStore(t, config.Config{PostgresDSN: pool.Config().ConnString()})
	records := record.NewStore()
	root := podIssueRecord()
	child := root
	child.Key, child.Title, child.Parent = "LEGION-942", "Checksum", &root.Key
	putOutboxIssue(t, pool, records, root)
	putOutboxIssue(t, pool, records, child)
	r := goalLive{
		archWorld: &archWorld{rig: &rig{liveAgentProof: liveAgentProof{liveProof: liveProof{t: t, st: st, records: records}}}},
		key:       root.Key,
		child:     child.Key,
		plan:      "root-plan",
		childPlan: "child-plan",
	}
	if err := seedTransact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, v := range []record.PlanVersion{
			{Issue: root.Key, Generation: 1, Version: 3, ArtifactID: r.plan, Source: record.PlanSourceOwner},
			{Issue: child.Key, Generation: 1, Version: 1, ArtifactID: r.childPlan, Source: record.PlanSourceOwner},
		} {
			v.GivenBy, v.GivenAt = mustClaimToken(t, v.Issue, claim.RoleArchitect), time.Now().UTC()
			task := record.PlanTask{Issue: v.Issue, Generation: 1, Task: "export", State: record.TaskWaiting}
			if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, nil); err != nil {
				return err
			}
		}
		if err := records.CarryPlan(ctx, tx, root.Key, 1, 2, false); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set generation = 2 where key = $1`, root.Key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rootVersion, childVersion := r.selectedVersions(); rootVersion != 3 || childVersion != 1 {
		t.Fatalf("selected root v%d and child v%d, want root v3 and child v1", rootVersion, childVersion)
	}
}
