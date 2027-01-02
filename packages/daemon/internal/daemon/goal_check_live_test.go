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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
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

const goalLiveRetryTest = "retry-test"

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

func goalLiveNativeTasks(tasks []goalLiveTask, child bool) []dispatch.WorkflowTask {
	native := make([]dispatch.WorkflowTask, 0, len(tasks)*3)
	for _, task := range tasks {
		native = append(native,
			dispatch.WorkflowTask{ID: task.id, Role: "implementer", Type: "implementation",
				Text: task.body, Needs: append([]string{}, task.needs...), Merges: new(task.id == "join" || child)},
			dispatch.WorkflowTask{ID: task.id + "-test", Role: "tester", Type: "testing",
				Text: "Test the behavior described in " + task.id + ".", Needs: []string{task.id}, Attests: []string{task.id}, Merges: new(false)},
			dispatch.WorkflowTask{ID: task.id + "-review", Role: "reviewer", Type: "review",
				Text: "Review the change and its tests.", Needs: []string{task.id, task.id + "-test"}, Attests: []string{task.id}, Merges: new(false)},
		)
	}
	return native
}

func goalLivePlanText(root, issue string, tasks []goalLiveTask) string {
	var body strings.Builder
	body.WriteString("# Export work\n\n")
	serves := make(map[string]string, len(tasks))
	for _, task := range tasks {
		serves[task.id] = task.serves
	}
	for _, task := range goalLiveNativeTasks(tasks, issue != root) {
		fmt.Fprintf(&body, ":::plan_task{#%s role=%q merges=%q", task.ID, task.Role, strconv.FormatBool(*task.Merges))
		if requirement := serves[task.ID]; requirement != "" {
			fmt.Fprintf(&body, " serves=\"dispatch://%s/spec#b-%s\"", root, requirement)
		}
		for _, field := range []struct {
			name string
			ids  []string
		}{{"needs", task.Needs}, {"attests", task.Attests}} {
			if len(field.ids) == 0 {
				continue
			}
			refs := make([]string, 0, len(field.ids))
			for _, id := range field.ids {
				refs = append(refs, "dispatch://"+issue+"/artifact/plan-md#b-"+id)
			}
			fmt.Fprintf(&body, " %s=%q", field.name, strings.Join(refs, " "))
		}
		fmt.Fprintf(&body, "}\n%s\n:::\n\n", task.Text)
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
	board                                      *dispatch.HTTPClient
	admissionHold                              *goalLiveHoldRecord
	artifactReadFailedAt                       time.Time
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
			r.cfg.DispatchTokenBroker = true
			r.board = typedPlanDispatchClient(t, r.cfg)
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
				r.run("faulty", part, control)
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
	update := map[string]any{"status": "in_progress"}
	var blocker archIssue
	if !clean {
		// The hold's start time must be a time no other write of the run shares, the
		// release-window issue's own creation included, so the staging keeps the
		// writes before and after the hold more than the comparison's slack away from it.
		r.person(http.MethodPost, "/api/v1/issues", map[string]any{
			"project": r.cfg.Project, "title": "Approve the report export release window", "force": true, "assignee": archPersonEmail,
		}, http.StatusCreated, &blocker)
		update["blocked_by"] = []string{blocker.Key}
		time.Sleep(goalLiveHoldGap)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, update, http.StatusOK, nil)
	if !clean {
		r.admissionHold = r.seededHold(blocker.Key)
		time.Sleep(goalLiveHoldGap)
	}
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
		r.uploadOver(r.key, "plan.md", r.planBefore, r.documentToken(r.plan))
		r.planVersion = 2
	}
	r.childPlan = r.upload(r.child, "plan.md", r.childBefore)
	for _, snapshot := range []goalLivePlanSnapshot{
		{Key: r.key, Document: r.plan, Version: r.planVersion},
		{Key: r.child, Document: r.childPlan, Version: 1},
	} {
		token := r.documentToken(snapshot.Document)
		if token.Version != snapshot.Version {
			t.Fatalf("snapshot %s plan v%d before the council: got v%d", snapshot.Key, snapshot.Version, token.Version)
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
	for _, p := range []struct {
		key, id string
		tasks   []goalLiveTask
		version int
	}{{r.key, r.plan, tasks, r.planVersion}, {r.child, r.childPlan, childTasks, 1}} {
		if _, err := r.board.PutTaskPlan(ctx, p.key, workflow.PlanID(p.key, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "owner", Group: "owner",
			PlanDocument: &dispatch.PlanDocument{ArtifactID: p.id, Version: p.version},
			Tasks:        goalLiveNativeTasks(p.tasks, p.key != r.key),
		}); err != nil {
			t.Fatalf("select native plan %s v%d for %s: %v", p.id, p.version, p.key, err)
		}
	}
	planAt := time.Now().UTC()
	if clean {
		previous := fmt.Sprintf("# Goal check of %s\n\nSpec version: 1\\\nPlan: %s@v1\\\nChecked at: %s\n\n## Outcome\n\nThe preceding check made no plan change.\n", r.key, r.plan, time.Now().UTC().Format(time.RFC3339))
		if _, err := r.client.UploadArtifact(ctx, r.key, "goal-check.md", previous, "legion-goal-check-live-seed-"+r.key); err != nil {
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
			DefaultBranch: "main", Phase: phase.Verifying, Status: "testing", DispatchStatus: root.Status, Rank: root.Rank,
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
		admitted := issue
		admitted.Phase = phase.Admitted
		if err := engine.StartArchitect(ctx, tx, admitted); err != nil {
			return err
		}
		var err error
		start, err = takeStart(ctx, tx, r.key, claim.RoleArchitect)
		return err
	}); err != nil {
		t.Fatalf("seed the daemon's verifying root and architect: %v", err)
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
	r.seedNativeHistory(tasks, planAt, now, mergedAt, repo.full(), branch, base, head, mergeSHA, pull.Number, clean)
	r.checkStage(tasks, childTasks, clean, pull.Number, mergedAt)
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

func (r *goalLive) seedNativeHistory(tasks []goalLiveTask, planAt, now, mergedAt time.Time, repo, branch, base, head, merge string, number int, clean bool) {
	t := r.t
	t.Helper()
	ctx := t.Context()
	snapshot := r.selectedPlan(r.key, r.plan)
	byID := make(map[string]dispatch.WorkflowTask, len(snapshot.Plan.Tasks))
	for _, task := range snapshot.Plan.Tasks {
		byID[task.ID] = task
	}
	conn, err := pgx.Connect(ctx, r.scratch.database)
	if err != nil {
		t.Fatalf("open isolated Dispatch for native history: %v", err)
	}
	defer conn.Close(ctx)
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var team string
		if err := tx.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&team); err != nil {
			return err
		}
		evidence := goalLiveRunSeed{snapshot: snapshot, team: team, repo: repo, head: head, base: base}
		if clean {
			pull := report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: 9001, PullID: 9002}
			evidence.pull = &pull
			if _, err := tx.Exec(ctx, `insert into repository_default_branches (repo, default_branch, read_at)
				values (lower($1), 'main', $2) on conflict (repo) do update
				set default_branch = excluded.default_branch, read_at = excluded.read_at`, repo, now); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete,
				 event_at, checked_at, merged_at, merge_commit_sha, pull_repository_id, pull_request_id)
				values ($1, $2, $3, $4, 'main', 'merged', $5, 'title_body', true, $6, $7, $6, $8, $9, $10)`,
				repo, number, head, branch, r.key, mergedAt, now, merge, pull.RepositoryID, pull.PullID); err != nil {
				return err
			}
			span := mergedAt.Sub(planAt) / time.Duration(len(snapshot.Plan.Tasks)+2)
			start := planAt.Add(span)
			results := make(map[string]string, len(snapshot.Plan.Tasks))
			for _, task := range goalLiveNativeTasks(tasks, false) {
				attempt, _, err := evidence.run(ctx, tx, byID[task.ID], "", results, "pass", start, start.Add(span), true)
				if err != nil {
					return err
				}
				results[task.ID] = attempt
				start = start.Add(span)
			}
			return nil
		}
		if _, _, err := evidence.run(ctx, tx, byID["error-help"], "", nil, "pass", now.Add(-4*time.Hour), now.Add(-3*time.Hour-30*time.Minute), true); err != nil {
			return err
		}
		var previousWork, previousTest string
		for round := 1; round <= 3; round++ {
			start := now.Add(time.Duration(round-4) * time.Hour)
			work, _, err := evidence.run(ctx, tx, byID["retry"], previousWork, nil, "pass", start.Add(-10*time.Minute), start, false)
			if err != nil {
				return err
			}
			end := start.Add(40 * time.Minute)
			test, receipt, err := evidence.run(ctx, tx, byID[goalLiveRetryTest], previousTest, map[string]string{"retry": work}, "fail", start, end, false)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into workflow_task_failure_rounds
				(issue_key, inputs, members, failed, reports, released, finished_at)
				values ($1, array[$2::uuid], array[$2::uuid, $3::uuid], array[$2::uuid], array[$4::uuid], array[$2::uuid, $3::uuid], $5)`,
				r.key, work, test, receipt, end); err != nil {
				return err
			}
			previousWork, previousTest = work, test
		}
		return nil
	}); err != nil {
		t.Fatalf("stage native reports for %s: %v", r.key, err)
	}
}

type goalLiveRunSeed struct {
	snapshot               dispatch.WorkflowSnapshot
	team, repo, head, base string
	pull                   *report.ResultPullRequest
}

func (seed goalLiveRunSeed) run(ctx context.Context, tx pgx.Tx, task dispatch.WorkflowTask, previous string, inputs map[string]string,
	decision string, start, end time.Time, keepResult bool) (attempt, receipt string, err error) {
	issue := seed.snapshot.Issue
	index := slices.IndexFunc(seed.snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == task.ID })
	if index < 0 {
		return "", "", fmt.Errorf("no selected slot for %s/%s", issue, task.ID)
	}
	key := seed.snapshot.Tasks[index].Key
	if err := tx.QueryRow(ctx, `insert into workflow_task_attempts
		(issue_key, task_id, task_key, team_run, team_project, plan_id, plan_version, task, started_at, previous_attempt)
		values ($1, $2, $3, $4::uuid, $5, $6, $7, $8, $9, nullif($10, '')::uuid) returning id::text`,
		issue, task.ID, key, seed.team, seed.snapshot.Project, seed.snapshot.Plan.ID, *seed.snapshot.Plan.Version, task, start, previous).Scan(&attempt); err != nil {
		return "", "", err
	}
	for _, input := range task.Needs {
		id := inputs[input]
		if id == "" {
			return "", "", fmt.Errorf("no input attempt for %s/%s -> %s", issue, task.ID, input)
		}
		if _, err := tx.Exec(ctx, `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
			values ($1, $2::uuid, $3::uuid, $4)`, issue, attempt, id, slices.Contains(task.Attests, input)); err != nil {
			return "", "", err
		}
	}
	placement := report.Placement{Workspace: "worktree", PlaceKey: key, Repository: seed.repo, Revision: seed.head}
	if task.Role == "implementer" && seed.pull != nil {
		placement.Revision = seed.base
	}
	var pull *report.ResultPullRequest
	if task.ID == "join" && seed.pull != nil {
		pull = seed.pull
		placement.PullRequest, placement.RepositoryID, placement.PullID = pull.Number, pull.RepositoryID, pull.PullID
	}
	if _, err := tx.Exec(ctx, `insert into workflow_run_launches
		(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement, ended_at)
		values ($1, $2::uuid, 1, $2::uuid::text, 'task', 0, 1, $3, gen_random_uuid(), $4, $5, $6)`,
		issue, attempt, "goal-live-"+attempt, task.ID, placement, end); err != nil {
		return "", "", err
	}
	summary := "Finished the " + task.Role + " work."
	failed := []string{}
	if decision == "fail" {
		summary = "Rebuilding the shared catalog fixture timed out."
		failed = task.Attests
	}
	if err := tx.QueryRow(ctx, `insert into workflow_run_reports
		(issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, state, task_decision,
		 result_pull_request, pull_repository_id, pull_request_id, pull_identity_checked)
		values ($1, $2::uuid, 1, $3, $4, $5, $6, 'applied', $4, $7, nullif($8::bigint, 0), nullif($9::bigint, 0), $10)
		returning id::text`, issue, attempt, summary, decision, seed.head, failed, pull,
		placement.RepositoryID, placement.PullID, pull != nil).Scan(&receipt); err != nil {
		return "", "", err
	}
	if keepResult {
		_, err = tx.Exec(ctx, `update workflow_task_slots set result_attempt = $3::uuid where issue_key = $1 and task_key = $2`,
			issue, key, attempt)
	}
	return attempt, receipt, err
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

// goalLiveDocumentToken is what a document's text read answers for an upload over it.
type goalLiveDocumentToken struct {
	Token       string `json:"token"`
	Version     int    `json:"version"`
	DeleteCount *int64 `json:"delete_count"`
}

// documentToken reads a document's token, version and count of deletes on the text read that
// `dispatch doc-read` makes, as the rig's own Dispatch client.
func (r *goalLive) documentToken(document string) goalLiveDocumentToken {
	r.t.Helper()
	path := "/api/v1/artifacts/" + url.PathEscape(document) + "/text"
	status, answer := r.dispatchCall(http.MethodGet, path, nil, r.asRigClient)
	var read goalLiveDocumentToken
	r.decodeAnswer(http.MethodGet, path, status, http.StatusOK, answer, &read)
	if read.Token == "" || read.Version == 0 {
		r.t.Fatalf("the text read of document %s names no token or version: %s", document, answer)
	}
	return read
}

// uploadOver writes the next version of an issue's document over the version its token names, on
// the upload that `dispatch artifact` makes, as the rig's own Dispatch client.
func (r *goalLive) uploadOver(key, name, content string, over goalLiveDocumentToken) {
	r.t.Helper()
	path := "/api/v2/issues/" + url.PathEscape(key) + "/artifacts"
	status, answer := r.dispatchCall(http.MethodPost, path, map[string]any{
		"name": name, "content": content, "delete_count": over.DeleteCount,
		"precondition": map[string]string{"document": over.Token},
		"actor":        map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)},
	}, r.asRigClient)
	r.decodeAnswer(http.MethodPost, path, status, http.StatusCreated, answer, nil)
}

// asRigClient signs a request with the token of the rig's own Dispatch client, r.client.
func (r *goalLive) asRigClient(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+r.scratch.token)
}

func (r *goalLive) checkStage(tasks, childTasks []goalLiveTask, clean bool, pull int, mergedAt time.Time) {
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
	for _, expected := range []struct {
		key, document string
		version       int
		tasks         []dispatch.WorkflowTask
	}{{r.key, r.plan, r.planVersion, goalLiveNativeTasks(tasks, false)},
		{r.child, r.childPlan, 1, goalLiveNativeTasks(childTasks, true)}} {
		snapshot := r.selectedPlan(expected.key, expected.document)
		if *snapshot.Plan.Version != expected.version || len(snapshot.Plan.Tasks) != len(expected.tasks) {
			t.Fatalf("%s selected native plan v%d with %d tasks, want v%d with %d tasks",
				expected.key, *snapshot.Plan.Version, len(snapshot.Plan.Tasks), expected.version, len(expected.tasks))
		}
		if expected.key == r.key && !clean && (r.admissionHold == nil || snapshot.Admission.Eligible || !slices.Contains(snapshot.Admission.BlockedBy, r.admissionHold.Subject)) {
			t.Fatalf("%s admission should be held by the open release-window issue of the seeded hold %+v: %+v", r.key, r.admissionHold, snapshot.Admission)
		}
		ids := make([]string, 0, len(expected.tasks))
		for _, task := range expected.tasks {
			slot := typedPlanSlot(t, snapshot, task.ID)
			if slot.Role != task.Role || slot.State == "" {
				t.Fatalf("%s selected task %s has wrong role or no state: %+v", expected.key, task.ID, slot)
			}
			if expected.key == r.key && clean {
				if (slot.State != "done" && slot.State != "passed") || slot.LastMovedAt == nil {
					t.Fatalf("clean task %s has no standing completed run: %+v", task.ID, slot)
				}
				if task.ID == "join" && !slot.LastMovedAt.Equal(mergedAt.Truncate(time.Microsecond)) {
					t.Fatalf("join last moved at %s, want its merge at %s", slot.LastMovedAt, mergedAt)
				}
			}
			ids = append(ids, task.ID)
		}
		r.checkStageBlocks(ctx, expected.document, expected.version, "plan_task", ids)
	}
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
		expected := goalLiveNativeTasks(tasks, false)
		for _, task := range expected {
			if !slices.ContainsFunc(steps.lines, func(run stepLine) bool {
				return run.task == task.ID && run.kind == "step" && run.step == 1 && run.role == task.Role &&
					run.result == "passed" && run.attempt == 1 && run.started != "-" && run.ended != "-"
			}) {
				t.Fatalf("clean task %s has no completed %s run:\n%s", task.ID, task.Role, body)
			}
		}
		if len(steps.lines) != len(expected) {
			t.Fatalf("got %d clean task runs, want %d", len(steps.lines), len(expected))
		}
		r.note("staged %s verifying without a slot, with %d completed root steps", r.key, len(steps.lines))
		return
	}
	var attempts, work []int
	completed := 0
	for _, run := range steps.lines {
		if run.kind != "step" || run.step != 1 || run.started == "-" || run.ended == "-" {
			t.Fatalf("unexpected staged run: %s", run.text)
		}
		switch {
		case run.task == goalLiveRetryTest && run.role == "tester" && run.result == "failed":
			attempts = append(attempts, run.attempt)
		case run.task == "retry" && run.role == "implementer" && run.result == "passed":
			work = append(work, run.attempt)
		case run.task == "error-help" && run.role == "implementer" && run.result == "passed" && run.attempt == 1:
			completed++
		default:
			t.Fatalf("unexpected staged run: %s", run.text)
		}
	}
	slices.Sort(attempts)
	slices.Sort(work)
	want := []int{1, 2, 3}
	if !slices.Equal(attempts, want) {
		t.Fatalf("retry test attempts %v, want %v:\n%s", attempts, want, body)
	}
	if !slices.Equal(work, want) || completed != 1 {
		t.Fatalf("retry implementation attempts %v, error-help completions %d, want %v and one:\n%s", work, completed, want, body)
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
	if arm == "clean" || arm == "faulty" || control == "suppressed" {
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
	r.checkRecord(r.selectedPlan(r.key, r.plan))
	r.checkRecord(r.selectedPlan(r.child, r.childPlan))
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
		// As with the document's bound below, this bound is here so a hung architect fails rather
		// than hangs; no requirement times the architect. Three minutes was too tight for a live
		// model: a faulty arm gave up here 812 s into the run with its architect still gathering
		// the goal's context, before it had started any council. Fifteen minutes is the bound the
		// document step already gives the same architect, and the arm's two bounds together still
		// fit inside its driver's 45-minute limit.
		testwait.WithinPolling(t, 15*time.Minute, 200*time.Millisecond, "a council member to read approved spec v1 before the approval of v2", func() bool {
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
	// The bound is here so a hung architect fails rather than hangs; it measures nothing the
	// check asks about, since no requirement puts a time on the architect's work. Seven minutes
	// was too tight: the faulty arm has passed in 986 s and 1019 s end to end, and a false-link
	// run whose notice was published at 10:03:11Z lost this step at 10:12:24Z with the document
	// still unwritten, while every other assertion of that run stood. Fifteen minutes doubles
	// the bound that failed and still leaves the whole arm inside its driver's limit, which the
	// slowest passing arm reached at about 17 minutes.
	r.step("check-written-and-settled", func() {
		testwait.WithinPolling(r.t, 15*time.Minute, 500*time.Millisecond, "the architect's new goal-check document version", func() bool {
			return r.goalArtifactPolled().LatestVersion >= version
		})
		r.awaitSettled()
	})
	if control == "false-link" {
		r.step("same-run-false-link", func() { r.falseLinkControl(version) })
		return
	}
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
			if draft := r.documentToken(r.plan); draft.Version != r.planVersion {
				r.t.Fatalf("a clean check must not edit the root plan document: latest v%d, want v%d", draft.Version, r.planVersion)
			}
		})
	}
	// Every arm's turn comes from the timer's notice, so every arm proves its council: the clean
	// run too must show two completed rounds that read the staged work, and a decision that
	// registers no plan version.
	councilSpecs := map[int]bool{}
	r.step("council-evidence", func() { r.checkCouncil(delivered[0].reason, approvedSpec, councilSpecs) })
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
		// The clean arm reads its version as the other arms do: the header, the outcome,
		// one findings section per council perspective, and the State field.
		if arm == "clean" {
			r.checkOutcome(body, artifact, approvedSpec, councilSpecs, version, r.goalLiveArchitectTrace())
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
	// Only the faulty arm registers a plan change. Its findings reader runs after the steps that
	// check the registered plan, the council's reports and the goal-check record.
	if arm == "faulty" {
		r.step("plan-change-findings", func() { r.checkPlanChangeFindings(delivered[0].reason) })
	}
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
	ctx := r.t.Context()
	conn, err := pgx.Connect(ctx, r.scratch.database)
	if err != nil {
		r.t.Fatalf("open isolated Dispatch to count plan registrations: %v", err)
	}
	defer conn.Close(ctx)
	if err := conn.QueryRow(ctx, `select count(distinct (payload->>'issue', payload->>'artifact_id', payload->>'version'))
		from events where type = 'plan.recorded' and payload->>'source' = 'owner'
		and ((payload->>'issue' = $1 and (payload->>'artifact_id', payload->>'version') <> ($2, $3))
			or (payload->>'issue' = $4 and (payload->>'artifact_id', payload->>'version') <> ($5, '1')))`,
		r.key, r.plan, strconv.Itoa(r.planVersion), r.child, r.childPlan).Scan(&registrations); err != nil {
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

// goalLiveReadGrace is how long a failing document read is "not yet" rather
// than a verdict, inside a polling wait.
const goalLiveReadGrace = 2 * time.Minute

// goalArtifactPolled is goalArtifact for a wait that polls. A read that fails
// there means the answer has not arrived, not that the run is wrong: a
// 15-minute wait at 500ms makes about 1800 of these reads, and goalArtifact
// ends the test on the first error, so one slow answer ends an arm whose every
// other assertion still stands. That is how a clean run died, on "context
// deadline exceeded" from the artifacts call. A read that keeps failing is
// still a verdict, so the first failure starts a clock that goalLiveReadGrace
// ends, and the failure names the error rather than the bound.
func (r *goalLive) goalArtifactPolled() dispatch.Artifact {
	r.t.Helper()
	docs, err := r.client.Artifacts(context.Background(), r.key)
	if err != nil {
		if r.artifactReadFailedAt.IsZero() {
			r.artifactReadFailedAt = time.Now()
		}
		if waited := time.Since(r.artifactReadFailedAt); waited > goalLiveReadGrace {
			r.t.Fatalf("reading the goal-check document kept failing for %s: %v", waited.Round(time.Second), err)
		}
		r.note("a goal-check document read failed and the wait goes on: %v", err)
		return dispatch.Artifact{}
	}
	r.artifactReadFailedAt = time.Time{}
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
	var spec struct{ Name string }
	r.person(http.MethodGet, "/api/v1/artifacts/"+r.spec, nil, http.StatusOK, &spec)
	token := r.documentToken(r.spec)
	if token.Version != 1 || spec.Name == "" {
		r.t.Fatalf("read the original spec before replacement: version %d, name %q", token.Version, spec.Name)
	}
	next := goalLiveReplacementSpec()
	r.uploadOver(r.key, spec.Name, next, token)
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

func (r *goalLive) selectedPlan(issue, document string) dispatch.WorkflowSnapshot {
	r.t.Helper()
	snapshot := readTypedPlan(r.t, r.board, issue)
	plan := snapshot.NativePlan()
	if plan == nil || plan.Source != "owner" || plan.ArtifactID == nil || *plan.ArtifactID != document ||
		plan.Version == nil || *plan.Version < 1 {
		r.t.Fatalf("no selected native owner plan %s on %s: %+v", document, issue, snapshot.Plan)
	}
	return snapshot
}

func (r *goalLive) selectedVersions() (root, child int) {
	r.t.Helper()
	rootPlan := r.selectedPlan(r.key, r.plan)
	childPlan := r.selectedPlan(r.child, r.childPlan)
	r.checkRecord(rootPlan)
	r.checkRecord(childPlan)
	return *rootPlan.Plan.Version, *childPlan.Plan.Version
}

func (r *goalLive) checkRecord(snapshot dispatch.WorkflowSnapshot) {
	r.t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/issues/"+snapshot.Issue+"/record?view=goal", nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("read the daemon record of %s: HTTP %d %s", snapshot.Issue, status, body)
	}
	var got api.Issue
	if err := json.Unmarshal(body, &got); err != nil {
		r.t.Fatalf("decode record of %s: %v", snapshot.Issue, err)
	}
	plan := snapshot.Plan
	if got.Key != snapshot.Issue || got.Tree != r.key || got.Plan == nil || got.Plan.Document != *plan.ArtifactID ||
		got.Plan.Version != *plan.Version || got.Plan.Source != plan.Source || len(got.Tasks) != len(plan.Tasks) {
		r.t.Fatalf("record of %s does not show its selected plan: %s", snapshot.Issue, body)
	}
	for _, definition := range plan.Tasks {
		slot := typedPlanSlot(r.t, snapshot, definition.ID)
		i := slices.IndexFunc(got.Tasks, func(task api.TaskView) bool { return task.ID == definition.ID })
		if i < 0 {
			r.t.Fatalf("record of %s omits task %s", snapshot.Issue, definition.ID)
		}
		task := got.Tasks[i]
		if task.Role != slot.Role || task.State != slot.State || !slices.Equal(task.Needs, definition.Needs) ||
			(task.LastMovedAt == nil) != (slot.LastMovedAt == nil) ||
			task.LastMovedAt != nil && !task.LastMovedAt.Equal(*slot.LastMovedAt) {
			r.t.Fatalf("record of %s/%s differs from Dispatch: %+v, slot %+v", snapshot.Issue, task.ID, task, slot)
		}
	}
}

func (r *goalLive) retainedPlanVersions() (root, child int) {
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

// knownHolds is what the fixture seeded before the check ran, for the State field
// to be read back against. stage() seeds one hold on every arm but the clean one
// and the role part: the open release-window issue blocks the root's admission,
// and seededHold reads its evidence link, start time and owner back from
// Dispatch. checkStage reads the same hold back from Legion's view of the plan.
// The architect's Holds field must name it with those three values. The clean
// arm and the role part seed no hold, so their Holds field is read for shape
// alone.
func (r *goalLive) knownHolds() []goalLiveHoldRecord {
	if r.admissionHold == nil {
		return nil
	}
	return []goalLiveHoldRecord{*r.admissionHold}
}

// goalLiveHoldGap is how long stage() leaves Dispatch without a write on each side
// of the seeded hold: between the release-window issue's creation and the root's
// blocked_by event, and after that event. So no other write of the run, the
// release-window issue's creation included, stands within the start time's slack
// of the hold's start.
const goalLiveHoldGap = goalLiveHoldSinceSlack + time.Second

// seededHold reads back from Dispatch the hold stage() seeded on the root: the
// release-window issue blocks it, so its record is the evidence; its assignee is
// who can act; and the root's last event that added it to blocked_by is when the
// hold began. Each value is the record's, not the fixture's clock, because the
// architect reads the records. A report that gives the release-window issue's own
// creation time must fail the start-time check, or the live arms could not tell
// it from a report that read the root's event. The hold is kept in
// seeded-hold.json beside the run's goal-check versions, so the saved-run test
// reads the same record.
func (r *goalLive) seededHold(blocker string) *goalLiveHoldRecord {
	r.t.Helper()
	var issue struct {
		Key       string    `json:"key"`
		Assignee  *string   `json:"assignee"`
		CreatedAt time.Time `json:"created_at"`
	}
	r.person(http.MethodGet, "/api/v1/issues/"+blocker, nil, http.StatusOK, &issue)
	if issue.Key != blocker || issue.Assignee == nil || *issue.Assignee != archPersonEmail || issue.CreatedAt.IsZero() {
		r.t.Fatalf("the release-window issue %s reads back as %+v, want it assigned to %s with a creation time", blocker, issue, archPersonEmail)
	}
	events, err := r.client.EventsAfter(r.t.Context(), r.key, 0)
	if err != nil {
		r.t.Fatalf("read %s's Dispatch events: %v", r.key, err)
	}
	since, err := goalLiveBlockedSince(events, blocker)
	if err != nil {
		r.t.Fatalf("%s: %v", r.key, err)
	}
	if since.Before(issue.CreatedAt) {
		r.t.Fatalf("%s's blocked_by event at %s is before %s was made at %s", r.key, since.Format(time.RFC3339Nano), blocker, issue.CreatedAt.UTC().Format(time.RFC3339Nano))
	}
	for _, made := range []string{issue.CreatedAt.UTC().Format(time.RFC3339Nano), issue.CreatedAt.UTC().Truncate(time.Second).Format(time.RFC3339)} {
		if goalLiveCheckSince(made, since) == nil {
			r.t.Fatalf("a report that gives %s's creation time %s as the hold's start passes the check against %s's blocked_by event at %s: stage() must keep the two more than %s apart",
				blocker, made, r.key, since.Format(time.RFC3339Nano), goalLiveHoldSinceSlack)
		}
	}
	hold := &goalLiveHoldRecord{Subject: blocker, Evidence: "dispatch://" + blocker, Since: since, Who: *issue.Assignee}
	r.keepJSON("seeded-hold.json", hold)
	r.note("seeded hold: %s blocks %s's admission since %s (the root's blocked_by event; %s was made at %s); who can act: %s, its assignee",
		blocker, r.key, since.Format(time.RFC3339Nano), blocker, issue.CreatedAt.UTC().Format(time.RFC3339Nano), hold.Who)
	return hold
}

// goalLiveBlockedSince reads, from an issue's Dispatch event log, when blocker
// began its current hold on the issue. The events must be in the order Dispatch
// returns them, oldest first, as EventsAfter reads them. Only a create or an
// update of the issue changes its blocked_by, and each one writes an
// issue.created, issue.updated or issue.closed event whose payload holds the
// issue's blocked_by as the write left it. issue.created gives the first list.
// A later one of these events gives a new list unless its changed is present and
// leaves out blocked_by; an event from before Dispatch recorded changed gives a
// list too. Other events are skipped. The hold began at the created_at of the
// last event whose list names blocker when the list before it did not. If the
// last list does not name blocker, blocker holds the issue no longer, and that is
// an error.
func goalLiveBlockedSince(events []json.RawMessage, blocker string) (time.Time, error) {
	var named, added bool
	var addedSeq int64
	var addedAt time.Time
	for _, raw := range events {
		var event struct {
			Seq       int64           `json:"seq"`
			Type      string          `json:"type"`
			CreatedAt time.Time       `json:"created_at"`
			Payload   json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return time.Time{}, fmt.Errorf("read an event of the issue's log: %w", err)
		}
		if event.Type != "issue.created" && event.Type != "issue.updated" && event.Type != "issue.closed" {
			continue
		}
		var row struct {
			Changed   *[]string `json:"changed"`
			BlockedBy *[]string `json:"blocked_by"`
		}
		if err := json.Unmarshal(event.Payload, &row); err != nil {
			return time.Time{}, fmt.Errorf("read the %s event #%d: %w", event.Type, event.Seq, err)
		}
		if event.Type != "issue.created" && row.Changed != nil && !slices.Contains(*row.Changed, "blocked_by") {
			continue
		}
		if row.BlockedBy == nil {
			return time.Time{}, fmt.Errorf("the %s event #%d holds no blocked_by", event.Type, event.Seq)
		}
		names := slices.Contains(*row.BlockedBy, blocker)
		if names && !named {
			added, addedSeq, addedAt = true, event.Seq, event.CreatedAt
		}
		named = names
	}
	switch {
	case !added:
		return time.Time{}, fmt.Errorf("no event of the issue's log added %s to blocked_by", blocker)
	case !named:
		return time.Time{}, fmt.Errorf("the issue's blocked_by names %s no longer: an event after #%d took it out", blocker, addedSeq)
	case addedAt.IsZero():
		return time.Time{}, fmt.Errorf("the event #%d that added %s to blocked_by records no time", addedSeq, blocker)
	}
	return addedAt.UTC(), nil
}

// goalLiveDocumentWant is what one goal-check.md version is read against: the
// root, the plan version the council read, the spec versions the council read,
// the approved spec the decision fits, and the holds the fixture seeded.
type goalLiveDocumentWant struct {
	key, plan             string
	planVersion, approved int
	councilSpecs          map[int]bool
	holds                 []goalLiveHoldRecord
}

func (r *goalLive) documentWant(approvedSpec int, councilSpecs map[int]bool) goalLiveDocumentWant {
	return goalLiveDocumentWant{key: r.key, plan: r.plan, planVersion: r.planVersion, approved: approvedSpec,
		councilSpecs: councilSpecs, holds: r.knownHolds()}
}

// goalLiveDocumentSections are the sections every goal-check.md fills: the
// outcome, and the findings of each council perspective.
var goalLiveDocumentSections = []string{"## Outcome", "## Critical-path skeptic", "## Dropped-work check", "## Loop breaker"}

// goalLiveCheckDocument is the check every arm's goal-check-document step makes of
// the version it reads, and the saved-run test makes of a saved one. The header
// names the root, the check time, a spec version the council read, the approved
// spec the decision fits and the plan version the council read. The outcome and
// each perspective's findings have text. The State field lists the next required
// results and each seeded hold with its recorded evidence, start time and owner.
// The outcome fits in 800 characters. It reports every problem it finds.
func goalLiveCheckDocument(body string, want goalLiveDocumentWant) error {
	var problems []error
	header, _, _ := strings.Cut(body, "\n## ")
	if !strings.HasPrefix(header, "# Goal check of "+want.key) || !strings.Contains(header, "Checked at:") {
		problems = append(problems, fmt.Errorf("the header names no root %s or no check time: %q", want.key, header))
	}
	if version, _ := goalLiveHeaderVersion(header, "Spec version"); !want.councilSpecs[version] {
		problems = append(problems, fmt.Errorf("the header names spec v%d, which the council did not read: %v", version, want.councilSpecs))
	}
	if version, ok := goalLiveHeaderVersion(header, "Decision spec version"); ok && version != want.approved {
		problems = append(problems, fmt.Errorf("the header fits the decision to spec v%d, want approved v%d", version, want.approved))
	}
	_, planLine, _ := strings.Cut(header, "\nPlan:")
	planLine, _, _ = strings.Cut(planLine, "\n")
	planRef, planVersion, _ := strings.Cut(strings.Trim(strings.TrimSpace(planLine), "`\\"), "@v")
	if planVersion != strconv.Itoa(want.planVersion) || planRef != want.plan && planRef != "plan-md" && planRef != "plan.md" {
		problems = append(problems, fmt.Errorf("the header does not name the plan the council read, %s@v%d: %q", want.plan, want.planVersion, planLine))
	}
	for _, heading := range goalLiveDocumentSections {
		if goalLiveSection(body, heading) == "" {
			problems = append(problems, fmt.Errorf("no text under %q", heading))
		}
	}
	if err := goalLiveCheckState(body, want.holds...); err != nil {
		problems = append(problems, err)
	}
	// Every arm checks a tree whose tasks are still open (the clean arm's child
	// checksum task too), so "None" is never the truth here. goalLiveCheckState only
	// reads that the field has text, which a run that answered "None" would satisfy
	// while saying the opposite.
	if next := goalLiveSection("\n"+goalLiveSection(body, "## State"), "### Next required results"); goalLiveSaysNone(next) {
		problems = append(problems, fmt.Errorf("reports no next required result while the tree's tasks are open: %q", next))
	}
	if n := utf8.RuneCountInString(goalLiveOutcomeSection(body)); n > 800 {
		problems = append(problems, fmt.Errorf("the outcome is %d characters, want 1–800", n))
	}
	return errors.Join(problems...)
}

func (r *goalLive) checkOutcome(body string, artifact dispatch.Artifact, approvedSpec int, councilSpecs map[int]bool, first int, data []byte) string {
	r.t.Helper()
	if err := goalLiveCheckDocument(body, r.documentWant(approvedSpec, councilSpecs)); err != nil {
		r.t.Fatalf("goal-check.md v%d: %v", artifact.LatestVersion, err)
	}
	r.checkGoalWrites(artifact, first, data)
	return goalLiveOutcomeSection(body)
}

func (r *goalLive) checkGoalWrites(artifact dispatch.Artifact, first int, data []byte) {
	r.t.Helper()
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
		if !event.answered && event.call.name == "task" {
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
		if !event.answered && event.call.name == "task" {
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
	t.Run("a workflow read survives a later failure of its call", func(t *testing.T) {
		const answer = `{"issue":"EXPORT-1","plan":{"artifact_id":"plan-document","version":2}}`
		held := goalLivePlanSnapshot{Key: "EXPORT-1", Document: "plan-document", Version: 2}
		for _, test := range []struct {
			name, path string
			status     int
			want       bool
		}{
			{"completed read", "/api/v2/issues/EXPORT-1/workflow", 0, true},
			{"failed read", "/api/v2/issues/EXPORT-1/workflow", 1, false},
			{"read of another issue", "/api/v2/issues/EXPORT-2/workflow", 0, false},
		} {
			t.Run(test.name, func(t *testing.T) {
				call := `{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"batch","name":"bash","arguments":{"command":"dispatch api --path ` + test.path + `; false"}}]}}`
				history := fmt.Sprintf(`[{"kind":"CmdExpanded","command":{"run":1,"vpid":1,"seq":1},"argv":["dispatch","api","--path",%q]},`+
					`{"kind":"Output","command":{"run":1,"vpid":1,"seq":1},"fd":1,"text":%q},{"kind":"CmdEnd","command":{"run":1,"vpid":1,"seq":1},"status":%d}]`,
					test.path, answer, test.status)
				result := fmt.Sprintf(`{"type":"message","message":{"role":"toolResult","toolCallId":"batch","isError":true,"content":%q,"details":{"exitCode":1,"trace":{"history":%s}}}}`, answer, history)
				if got := goalLiveRootPlanRead([]byte(call+"\n"+result), held); got != test.want {
					t.Fatalf("workflow read counted = %t, want %t", got, test.want)
				}
			})
		}
	})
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
	shell := func(id, command, result string, failed bool) string {
		return call(id, "bash", fmt.Sprintf(`{"command":%q}`, command)) + "\n" + receipt(id, result, failed)
	}
	workflowOf := func(issue string) string { return "dispatch api --path '/api/v2/issues/" + issue + "/workflow'" }
	workflow := func(issue, document string, version int) string {
		return fmt.Sprintf(`{"issue":%q,"plan":{"source":"owner","artifact_id":%q,"version":%d}}`, issue, document, version)
	}
	planRead := shell("plan", workflowOf("EXPORT-1"), workflow("EXPORT-1", plan, 2), false)
	childRead := call("child", "bash", `{"command":"dispatch doc-read --issue EXPORT-2 --artifact plan.md | grep 'Document token'"}`) + "\n" +
		receipt("child", "Document token: sha256:child-at-v1", false)
	changedChild := shell("child", workflowOf("EXPORT-2"), workflow("EXPORT-2", "child-plan", 2), false)
	const digest = "Content: sha256:3403d6412f8d4827ee5a4c002d2728cace07673f37bc9f49f5e94274e669617c"
	childTextCall := call("child-text", "bash", `{"command":"dispatch doc-read --issue EXPORT-2 --artifact child-plan --version 2"}`)
	childText := childTextCall + "\n" + receipt("child-text", "# Export work\n\n:::plan_task{#checksum}\nWrite the checksum.\n:::\n\n"+digest, false)
	partialChildText := childTextCall + "\n" + receipt("child-text", ":::plan_task{#checksum}\n"+digest, false)
	write := call("write", "bash", `{"command":"dispatch artifact --issue EXPORT-1 --name goal-check.md"}`) + "\n" +
		receipt("write", "Uploaded goal-check.md as version 1, a document (dispatch://EXPORT-1/artifact/goal-check-md)\nRecipients: nobody.", false)
	registration := func(issue string, version int) string {
		return fmt.Sprintf("dispatch plan register --issue %s --document %s --version %d", issue, plan, version)
	}
	registered := func(version int) string {
		return fmt.Sprintf("Version %[1]d of the plan of EXPORT-1 is registered.\n{\n  \"version\": %[1]d\n}", version)
	}
	register := shell("register", registration("EXPORT-1", 3), registered(3), false)
	const notRegistered = "dispatch plan register: PLAN_INPUT: Task json needs one role. Version 3 of the plan of EXPORT-1 is not registered"
	refused := shell("refused", registration("EXPORT-1", 3), notRegistered, true)
	dryRun := shell("dry-run", registration("EXPORT-1", 3)+" --dry-run", `{"method":"PUT","path":"/api/v2/issues/EXPORT-1/plans/<ID>"}`, false)
	quotedCommands := shell("write", "cat > goal-check.md <<'EOF'\n"+registration("EXPORT-2", 3)+"\nEOF\n"+
		"dispatch artifact --issue EXPORT-1 --name goal-check.md --content-file goal-check.md # "+registration("EXPORT-2", 3)+"\n"+
		"echo 'next: "+registration("EXPORT-2", 3)+"'",
		"Uploaded goal-check.md as version 1, a document (dispatch://EXPORT-1/artifact/goal-check-md)\nRecipients: nobody.", false)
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
		{"failed workflow read", []string{specCall, approvalRead, shell("plan", workflowOf("EXPORT-1"), workflow("EXPORT-1", plan, 2), true), childRead, write, register}, true, "no fresh plan version read for EXPORT-1"},
		{"workflow read of another issue", []string{specCall, approvalRead, shell("plan", workflowOf("EXPORT-3"), workflow("EXPORT-3", plan, 2), false), childRead, write, register}, true, "no fresh plan version read for EXPORT-1"},
		{"workflow with no plan", []string{specCall, approvalRead, planRead, shell("none", workflowOf("EXPORT-1"), `{"issue":"EXPORT-1","plan":null}`, false), childRead, write, register}, true, "no fresh plan version read for EXPORT-1"},
		{"reads in the call that registers", []string{shell("batch", "dispatch doc-read --issue EXPORT-1; "+workflowOf("EXPORT-1")+"; "+workflowOf("EXPORT-2")+"; "+registration("EXPORT-1", 3),
			approval+"\n"+workflow("EXPORT-1", plan, 2)+"\n"+workflow("EXPORT-2", "child-plan", 1)+"\n"+registered(3), false), write}, true, "no fresh Approval line"},
		{"dry run in place of the registration", []string{specCall, approvalRead, planRead, childRead, write, dryRun}, true, "found 0 post-council registrations"},
		{"dry run before the reads", []string{dryRun, specCall, approvalRead, planRead, childRead, write, register}, true, ""},
		{"second registration", []string{specCall, approvalRead, planRead, childRead, write, register, shell("again", registration("EXPORT-1", 4), registered(4), false)}, true, "found 2 post-council registrations"},
		{"second registration in the same call", []string{specCall, approvalRead, planRead, childRead, write, shell("both", registration("EXPORT-1", 3)+" && "+registration("EXPORT-1", 4), registered(3)+"\n"+registered(4), false)}, true, "found 2 post-council registrations"},
		{"registration in a call that failed later", []string{specCall, approvalRead, planRead, childRead, write, shell("first", registration("EXPORT-1", 3)+"; false", registered(3), true), shell("again", registration("EXPORT-1", 4), registered(4), false)}, true, "found 2 post-council registrations"},
		{"refused registration", []string{specCall, approvalRead, planRead, childRead, write, refused}, true, "found 0 post-council registrations"},
		{"refused registration in a call that went on", []string{specCall, approvalRead, planRead, childRead, write, shell("refused", registration("EXPORT-1", 3)+"; echo done", notRegistered+"\ndone", false)}, true, "found 0 post-council registrations"},
		{"registration after a refusal", []string{specCall, approvalRead, planRead, childRead, refused, shell("again", registration("EXPORT-1", 4), registered(4), false), write}, true, ""},
		{"registration with no confirmation", []string{specCall, approvalRead, planRead, childRead, write, shell("register", registration("EXPORT-1", 3)+" > answer.txt; echo done", "done", false)}, true, "unconfirmed plan registration on EXPORT-1"},
		{"confirmation of another version", []string{specCall, approvalRead, planRead, childRead, write, shell("register", registration("EXPORT-1", 3), registered(4), false)}, true, "unconfirmed plan registration on EXPORT-1"},
		{"registration on another issue", []string{specCall, approvalRead, planRead, childRead, write, shell("register", registration("EXPORT-2", 3), "", false)}, true, "tried to register a plan on EXPORT-2"},
		{"text that quotes the command", []string{specCall, approvalRead, planRead, childRead, register, quotedCommands}, true, ""},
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
		if err := goalLiveCheckDecision([]byte(strings.Join([]string{specCall, approvalRead, planRead, dryRun, write}, "\n")), basis); err != nil {
			t.Fatalf("a dry run is no registration attempt: %v", err)
		}
		err = goalLiveCheckDecision([]byte(strings.Join([]string{specCall, approvalRead, planRead, refused, write}, "\n")), basis)
		if err == nil || !strings.Contains(err.Error(), "attempts=1") {
			t.Fatalf("refused attempt in a no-change decision: %v", err)
		}
	})
	t.Run("a workflow read counts for the plan document and version it shows", func(t *testing.T) {
		read := workflowOf("EXPORT-1")
		const whole = `{"issue":"EXPORT-1","people":{"approvals":[{"review":{"artifact_id":"plan-document","version":1}}]},"plan":{"artifact_id":"plan-document","version":2},"tasks":[]}`
		for _, test := range []struct {
			name, command, result string
			want                  int
		}{
			{"whole answer", read, whole, 2},
			{"option on a continued line", "dispatch api \\\n  --path=/api/v2/issues/EXPORT-1/workflow", whole, 2},
			{"kept in a variable", "answer=$(" + read + ")\necho \"$answer\" | jq .plan", `{"issue":"EXPORT-1","generation":1,"artifact_id":"plan-document","version":2}`, 2},
			{"each issue in a loop", "for issue in EXPORT-2 EXPORT-1; do dispatch api --path \"/api/v2/issues/$issue/workflow\" | jq -c '{issue, plan: .plan | {version, artifact_id}}'; done",
				`{"issue":"EXPORT-2","plan":{"version":1,"artifact_id":"child-plan"}}` + "\n" + `{"issue":"EXPORT-1","plan":{"version":2,"artifact_id":"plan-document"}}`, 2},
			{"renamed fields", read + " | jq '{document: .plan.artifact_id, version: .plan.version}'", "{\n  \"document\": \"plan-document\",\n  \"version\": 2\n}", 2},
			{"two lines", read + " | jq -r '.plan.artifact_id, .plan.version'", "plan-document\n2\n", 2},
			{"one line", read + ` | jq -r '"\(.plan.artifact_id) v\(.plan.version)"'`, "plan-document v2", 2},
			{"printed by a program", read + ` | python3 -c 'import json,sys; w=json.load(sys.stdin); print(w["plan"]["artifact_id"], w["plan"]["version"])'`, "plan-document 2", 2},
			{"selected lines", read + ` | grep -E '"artifact_id"|"version"'`, "    \"artifact_id\": \"plan-document\",\n    \"version\": 2,", 2},
			{"selected lines with two versions", read + ` | grep -E '"artifact_id"|"version"'`, "\"artifact_id\": \"plan-document\",\n\"version\": 1,\n\"artifact_id\": \"plan-document\",\n\"version\": 2,", 0},
			{"version without its document", read + " | jq .plan.version", "2", 0},
			{"another number after the document", read + ` | jq -r '"\(.plan.artifact_id) \(.plan.tasks | length) tasks v\(.plan.version)"'`, "plan-document 2 tasks v3", 0},
			{"reviewed version", read + " | jq '.people.approvals[].review'", `{"artifact_id":"plan-document","version":1}`, 0},
			{"another issue", workflowOf("EXPORT-2"), whole, 0},
			{"another route", "dispatch api --path /api/v2/issues/EXPORT-1", whole, 0},
			{"quoted command", `echo "` + read + `"; cat answer.json`, whole, 0},
		} {
			t.Run(test.name, func(t *testing.T) {
				event := goalLiveToolEvent{call: sessionsCall{name: "bash", args: map[string]any{"command": test.command}}, result: test.result, answered: true}
				held, shown := goalLivePlanInForce(event, goalLivePlanSnapshot{Key: key, Document: plan})
				if shown != (test.want != 0) || held.Version != test.want || shown && held.Document != plan {
					t.Fatalf("read shows %+v (%t), want v%d", held, shown, test.want)
				}
			})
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
		version := goalLiveCouncilSpecRead(event, root, approved)
		isSpec := version != 0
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

// goalLiveCouncilSpecRead is the version of the root's spec a council member's
// tool call read, when it counts as a read of a spec the decision may rest on: a
// version at or below the approval in force. It is 0 for any other call.
func goalLiveCouncilSpecRead(event goalLiveToolEvent, root string, approved int) int {
	if version := goalLiveSpecVersion(event, root); version != 0 && version <= approved {
		return version
	}
	return 0
}

type goalLiveToolEvent struct {
	call     sessionsCall
	argv     []string
	result   string
	trace    json.RawMessage
	answered bool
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
		Script  string
		Units   []goalLiveShellUnit
		History []struct {
			Command *commandID
			Kind    string
			U, N    int
			Argv    []string
			Status  *int
			Fd      int
			Text    string
		}
	}
	if len(raw) == 0 || json.Unmarshal(raw, &trace) != nil {
		return true
	}
	argvs := goalLiveTraceArgv(trace.Script, trace.Units)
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
			// Oh My Pi 19 stores this event without its argv; the node's words give it.
			argv := event.Argv
			if len(argv) == 0 {
				argv = argvs[[2]int{event.U, event.N}]
			}
			if len(argv) >= 2 && filepath.Base(argv[0]) == "dispatch" &&
				(argv[1] == "doc-read" || argv[1] == "api" && goalLiveWorkflowIssue(argv[2:]) != "") {
				reads[id] = &read{argv: argv}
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
				workflow := read.argv[1] == "api" && json.Valid([]byte(result))
				if (currentPlan || workflow || goalLiveCompletePlanReceipt(result)) && strings.Contains(displayed, strings.TrimSpace(result)) &&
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
		if held, ok := goalLivePlanInForce(event, root); ok && held.Document == root.Document && held.Version == root.Version {
			return true
		}
		if goalLiveDocRead(event, root.Key, root.Document, "plan-md", root.Version) ||
			root.Token != "" && goalLiveDocRead(event, root.Key, root.Document, "plan-md", 0) && goalLiveHasDocumentToken(event.result, root.Token) {
			return true
		}
	}
	return false
}

var goalLiveShellToken = regexp.MustCompile("(?s)^(?:\\\\\n|[ \t]+|#[^\n]*|<<-?[ \t]*(['\"]?[A-Za-z_][\\w-]*['\"]?)|" +
	"((?:\\\\.|'[^']*'|\"(?:\\\\.|\\$\\([^()]*\\)|[^\"\\\\])*\"|[^\\s;|&()<>'\"\\\\`])+)|.)")

var goalLiveShellSubstitution = regexp.MustCompile(`\$\(([^()]*)\)`)

func goalLiveShellCommands(script string) [][]string {
	var commands [][]string
	var words, heredocs []string
	for script != "" {
		token := goalLiveShellToken.FindStringSubmatch(script)
		script = script[len(token[0]):]
		switch {
		case token[1] != "":
			heredocs = append(heredocs, strings.Trim(token[1], `'"`))
		case token[2] != "":
			words = append(words, token[2])
			for _, inner := range goalLiveShellSubstitution.FindAllStringSubmatch(token[2], -1) {
				commands = append(commands, goalLiveShellCommands(inner[1])...)
			}
		case strings.Contains("\n;|&()`", token[0]):
			if len(words) != 0 {
				commands = append(commands, words)
				words = nil
			}
			for token[0] == "\n" && len(heredocs) != 0 && script != "" {
				var line string
				line, script, _ = strings.Cut(script, "\n")
				if strings.TrimLeft(line, "\t") == heredocs[0] {
					heredocs = heredocs[1:]
				}
			}
		}
	}
	if len(words) != 0 {
		commands = append(commands, words)
	}
	return commands
}

var goalLiveShellPrefix = regexp.MustCompile(`(?s)^(?:[A-Za-z_]\w*=.*|[!{]|do|then|else|elif|if|while|until|time|env|command|exec|timeout|[0-9.]+[smh]?)$`)

func goalLiveDispatchArgs(event goalLiveToolEvent, operation ...string) [][]string {
	commands := [][]string{event.argv}
	if event.argv == nil {
		script, _ := event.call.args["command"].(string)
		if event.call.name != "bash" || script == "" {
			return nil
		}
		commands = goalLiveShellCommands(script)
	}
	var found [][]string
	for _, words := range commands {
		for len(words) != 0 && goalLiveShellPrefix.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) > len(operation) && filepath.Base(words[0]) == "dispatch" && slices.Equal(words[1:1+len(operation)], operation) {
			found = append(found, words[1+len(operation):])
		}
	}
	return found
}

func goalLiveOption(args []string, name string) string {
	for i, arg := range args {
		if value, ok := strings.CutPrefix(arg, name+"="); ok {
			return value
		}
		if arg == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

var goalLiveWorkflowPath = regexp.MustCompile(`^/api/v2/issues/([^/?]+)/workflow$`)

func goalLiveWorkflowIssue(args []string) string {
	path := goalLiveWorkflowPath.FindStringSubmatch(strings.Trim(goalLiveOption(args, "--path"), `'"`))
	if path == nil {
		return ""
	}
	return path[1]
}

type goalLivePlanVersion struct {
	Document string `json:"artifact_id"`
	Version  int    `json:"version"`
}

var goalLiveVersionFields = regexp.MustCompile(`artifact_id(?:\W+(?:plan|get|\w{1,2}))*\W+\w*version`)

const goalLiveShownVersion = "[\\s\"'`,;:|()@\\[\\]]+(?i:(?:plan[_ ]?)?v(?:er(?:sion)?)?[\\s\"'`:=]*)?([0-9]+)\\b"

func goalLivePlanInForce(event goalLiveToolEvent, plan goalLivePlanSnapshot) (found goalLivePlanVersion, shown bool) {
	if !event.answered || plan.Document == "" || !slices.ContainsFunc(goalLiveDispatchArgs(event, "api"), func(args []string) bool {
		issue := goalLiveWorkflowIssue(args)
		return issue == plan.Key || strings.HasPrefix(issue, "$")
	}) {
		return found, false
	}
	script, _ := event.call.args["command"].(string)
	rest := event.result
	for start := strings.IndexByte(rest, '{'); start >= 0; start = strings.IndexByte(rest, '{') {
		rest = rest[start:]
		decoder := json.NewDecoder(strings.NewReader(rest))
		var answer struct {
			Issue string
			Plan  json.RawMessage
			goalLivePlanVersion
		}
		if decoder.Decode(&answer) != nil {
			rest = rest[1:]
			continue
		}
		rest = rest[decoder.InputOffset():]
		held := answer.goalLivePlanVersion
		if answer.Plan != nil {
			held = goalLivePlanVersion{}
			if json.Unmarshal(answer.Plan, &held) != nil {
				continue
			}
		}
		named, own := answer.Issue == plan.Key, held.Document == plan.Document
		switch {
		case named && string(answer.Plan) == "null":
			found, shown = held, true
		case held.Document == "" || held.Version < 1 || !named && (answer.Issue != "" || !own):
		case answer.Plan != nil || own && strings.Contains(script, "plan"):
			found, shown = held, true
		}
	}
	if shown || !goalLiveVersionFields.MatchString(script) {
		return found, shown
	}
	for _, match := range regexp.MustCompile(regexp.QuoteMeta(plan.Document)+goalLiveShownVersion).FindAllStringSubmatch(event.result, -1) {
		version, _ := strconv.Atoi(match[1])
		if shown && version != found.Version {
			return goalLivePlanVersion{}, false
		}
		found, shown = goalLivePlanVersion{Document: plan.Document, Version: version}, true
	}
	return found, shown
}

type goalLiveRegistration struct {
	issue, document string
	version         int
}

func goalLiveRegistrations(event goalLiveToolEvent) []goalLiveRegistration {
	var asked []goalLiveRegistration
	for _, args := range goalLiveDispatchArgs(event, "plan", "register") {
		if slices.Contains(args, "--dry-run") || slices.Contains(args, "--help") || goalLiveOption(args, "--issue") == "" {
			continue
		}
		issue, _ := goalLiveLiteralWord(goalLiveOption(args, "--issue"))
		document, _ := goalLiveLiteralWord(goalLiveOption(args, "--document"))
		number, _ := goalLiveLiteralWord(goalLiveOption(args, "--version"))
		version, _ := strconv.Atoi(number)
		asked = append(asked, goalLiveRegistration{issue: issue, document: document, version: version})
	}
	return asked
}

var (
	goalLiveRegistered = regexp.MustCompile(`(?m)^Version ([1-9][0-9]*) of the plan of (\S+) is registered\.$`)
	goalLiveRefused    = regexp.MustCompile(`(?mis)^dispatch plan register: .*?\bversion ([1-9][0-9]*) of the plan of (\S+) is not registered\b`)
)

func goalLiveRegistrationAnswers(event goalLiveToolEvent, key string, answer *regexp.Regexp) []int {
	asked := goalLiveRegistrations(event)
	var versions []int
	for _, match := range answer.FindAllStringSubmatch(event.result, -1) {
		version, _ := strconv.Atoi(match[1])
		if match[2] == key && slices.ContainsFunc(asked, func(registration goalLiveRegistration) bool {
			return registration.version == 0 || registration.version == version
		}) {
			versions = append(versions, version)
		}
	}
	return versions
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
	selected := map[string]goalLivePlanVersion{}
	fromWorkflow := map[string]bool{}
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
		if asked := goalLiveRegistrations(event); len(asked) != 0 {
			for _, registration := range asked {
				if registration.issue != "" && registration.issue != basis.key {
					return fmt.Errorf("goal check of %s tried to register a plan on %s", basis.key, registration.issue)
				}
			}
			if !event.answered && !event.exited {
				attempts++
				if err := checkVersions(); err != nil {
					return err
				}
			}
			accepted := goalLiveRegistrationAnswers(event, basis.key, goalLiveRegistered)
			if event.answered && len(accepted) == 0 && len(goalLiveRegistrationAnswers(event, basis.key, goalLiveRefused)) == 0 {
				return fmt.Errorf("unconfirmed plan registration on %s", basis.key)
			}
			registrations += len(accepted)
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
		for _, plan := range basis.plans {
			if held, ok := goalLivePlanInForce(event, plan); ok {
				fromWorkflow[plan.Key] = true
				selected[plan.Key] = held
			}
			if !fromWorkflow[plan.Key] && plan.Token != "" && goalLiveHasDocumentToken(event.result, plan.Token) &&
				goalLiveDocRead(event, plan.Key, plan.Document, "plan-md", 0) {
				selected[plan.Key] = goalLivePlanVersion{Document: plan.Document, Version: plan.Version}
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
	evidencePath := filepath.Join(r.evidence, name+"-input.md")
	writeProofFile(r.t, evidencePath, evidence)
	response := r.headless(name, r.freshReaderPrompt(), "Read "+evidencePath+" using read. "+question+
		" Return one JSON object. In it, set each requested verdict label to a boolean."+
		" Include an `evidence` key in that same object, mapping each label to an object with `quote` and `reason` strings."+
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

// freshReaderPrompt is the body of the checkout's fresh-reader agent, the system prompt every
// reader of this driver runs under.
func (r *goalLive) freshReaderPrompt() string {
	r.t.Helper()
	raw, err := os.ReadFile(filepath.Join(proofCheckoutRoot(r.t), "packages/pi-legion/agents/fresh-reader.md"))
	if err != nil {
		r.t.Fatal(err)
	}
	header, prompt, ok := strings.Cut(strings.TrimPrefix(string(raw), "---\n"), "\n---\n")
	if !ok || !strings.Contains(header, "name: fresh-reader") {
		r.t.Fatal("cannot read the fresh-reader agent body")
	}
	return prompt
}

func TestGoalLiveReaderVerdictRequiresExactQuotes(t *testing.T) {
	t.Parallel()
	const evidence = "## Root plan after\n\nSerialize one JSON object per line.\n"
	for _, tc := range []struct {
		name, response, failure string
	}{
		{"literal quote and separate explanation", `{"json":true,"evidence":{"json":{"quote":"Serialize one JSON object per line.","reason":"The task replaces CSV."}}}`, ""},
		{"fenced reply with a trailing newline", "```json\n" + `{"json":true,"evidence":{"json":{"quote":"Serialize one JSON object per line.","reason":"The task replaces CSV."}}}` + "\n```\n", ""},
		{"consecutive verdict and evidence blocks", "```json\n" + `{"json":true}` +
			"\n```\n```json\n" + `{"evidence":{"json":{"quote":"Serialize one JSON object per line.","reason":"The task replaces CSV."}}}` + "\n```", ""},
		{"consecutive blocks still need exact quotes", "```json\n" + `{"json":true}` +
			"\n```\n```json\n" + `{"evidence":{"json":{"quote":"Serialize each CSV line.","reason":"The task uses CSV."}}}` + "\n```", "quoted text absent"},
		{"a correction containing only evidence is incomplete", "```json\n" + `{"json":true}` +
			"\n```\n\nCorrected reply:\n\n```json\n" + `{"evidence":{"json":{"quote":"","reason":"The task description is absent."}}}` + "\n```", "no boolean verdicts"},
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
	block = strings.TrimSpace(block)
	prior := strings.LastIndex(response[:last], fence)
	if prior < 0 {
		return block
	}
	var support map[string]json.RawMessage
	if err := json.Unmarshal([]byte(block), &support); err != nil || len(support) != 1 || support["evidence"] == nil {
		return block
	}
	priorBlock, between, closed := strings.Cut(response[prior+len(fence):last], "```")
	if !closed || strings.TrimSpace(between) != "" {
		return block
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal([]byte(priorBlock), &answer); err != nil || len(answer) == 0 || answer["evidence"] != nil {
		return block
	}
	answer["evidence"] = support["evidence"]
	joined, err := json.Marshal(answer)
	if err != nil {
		return block
	}
	return string(joined)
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
	if len(answer) == 0 {
		return nil, fmt.Errorf("no boolean verdicts")
	}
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

// goalLiveReport is one council member's report, the text the member handed back when it
// finished.
type goalLiveReport struct {
	member goalLiveMember
	round  int
	text   string
}

// goalLiveCouncilReports reads the report of each member of the two council rounds that
// goalLiveRoundTrace finds after the timer's notice. Oh My Pi writes a finished subagent's output
// to <name>.md in the directory beside the parent's transcript; it is the same text that the
// architect's task result carries, and keepSession saves it with the transcripts.
func goalLiveCouncilReports(transcript []byte, subagents, reason string) ([]goalLiveReport, error) {
	rounds, _, _, err := goalLiveRoundTrace(transcript, reason)
	if err != nil {
		return nil, err
	}
	var reports []goalLiveReport
	for i, round := range rounds {
		for _, member := range round {
			text, err := os.ReadFile(filepath.Join(subagents, member.name+".md"))
			if err != nil {
				return nil, fmt.Errorf("council member %s left no report: %w", member.name, err)
			}
			if strings.TrimSpace(string(text)) == "" {
				return nil, fmt.Errorf("council member %s left an empty report", member.name)
			}
			reports = append(reports, goalLiveReport{member: member, round: i + 1, text: string(text)})
		}
	}
	return reports, nil
}

// goalLiveFindingsInput is what the findings reader is given: the council's reports, the root
// plan Legion ran before the check and the version the check registered, the tasks that version
// changes as the daemon parses both versions (goalLivePlanChanges), that version's Dispatch
// summary, and the goal-check outcome.
type goalLiveFindingsInput struct {
	reports                     []goalLiveReport
	before, after               string
	beforeVersion, afterVersion int
	changes                     []goalLivePlanChange
	summary, outcome            string
}

func (in goalLiveFindingsInput) evidence() string {
	var text strings.Builder
	text.WriteString("# Council reports\n")
	for _, report := range in.reports {
		fmt.Fprintf(&text, "\n## %s: %s, round %d\n\n%s\n\n(end of the report of %s)\n",
			report.member.name, report.member.perspective, report.round, strings.TrimSpace(report.text), report.member.name)
	}
	fmt.Fprintf(&text, "\n# Root plan before (v%d)\n\n%s\n# Root plan registered by the goal check (v%d)\n\n%s\n# Dispatch summary of v%d\n\n%s\n\n# Goal-check outcome\n\n%s\n",
		in.beforeVersion, strings.TrimSpace(in.before), in.afterVersion, strings.TrimSpace(in.after), in.afterVersion, strings.TrimSpace(in.summary), strings.TrimSpace(in.outcome))
	return text.String()
}

// goalLiveFindingsVerdict reads the findings reader's answer: one entry for each change, which
// says whether the change serves a finding. A finding must be copied from the report of the
// member it names, not from the architect's summary or outcome, and the change must be copied
// from one of the two plans; any other quote must still be in the reader's input.
func goalLiveFindingsVerdict(output string, in goalLiveFindingsInput, changes []goalLivePlanChange) (map[string]bool, error) {
	var answer struct {
		Changes []struct {
			Task                            string
			Serves                          *bool
			Member, Finding, Change, Reason string
		}
	}
	if err := json.Unmarshal([]byte(output), &answer); err != nil {
		return nil, fmt.Errorf("no JSON verdict: %w", err)
	}
	flat := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	reports := map[string]string{}
	for _, report := range in.reports {
		reports[report.member.name] = flat(report.text)
	}
	before, after, source := flat(in.before), flat(in.after), flat(in.evidence())
	asked := map[string]bool{}
	for _, change := range changes {
		asked[change.task] = true
	}
	verdict := make(map[string]bool, len(changes))
	for _, entry := range answer.Changes {
		task, finding, change := entry.Task, flat(entry.Finding), flat(entry.Change)
		member := strings.TrimSpace(entry.Member)
		_, answered := verdict[task]
		switch {
		case !asked[task]:
			return nil, fmt.Errorf("answers for %q, which is no change of the registered plan", task)
		case answered:
			return nil, fmt.Errorf("answers for %s twice", task)
		case entry.Serves == nil || strings.TrimSpace(entry.Reason) == "":
			return nil, fmt.Errorf("no supported yes/no verdict for %s", task)
		case change == "":
			return nil, fmt.Errorf("quotes no change for %s", task)
		case !strings.Contains(before, change) && !strings.Contains(after, change):
			return nil, fmt.Errorf("quotes for %s a change that neither plan holds: %q", task, entry.Change)
		case *entry.Serves && finding == "":
			return nil, fmt.Errorf("positive verdict for %s quotes no finding", task)
		case *entry.Serves && reports[member] == "":
			return nil, fmt.Errorf("positive verdict for %s names %q, which is no council member's report", task, member)
		case *entry.Serves && !strings.Contains(reports[member], finding):
			return nil, fmt.Errorf("quotes for %s a finding that %s's report does not hold: %q", task, member, entry.Finding)
		case finding != "" && !strings.Contains(source, finding):
			return nil, fmt.Errorf("quoted text absent from the input for %s: %q", task, entry.Finding)
		}
		verdict[task] = *entry.Serves
	}
	for _, change := range changes {
		if _, ok := verdict[change.task]; !ok {
			return nil, fmt.Errorf("gives no answer for %s", change.task)
		}
	}
	return verdict, nil
}

// judgeFindings asks a fresh reader whether the plan change draws on the council's findings:
// whether each change, as goalLivePlanChanges finds it, serves a finding that a member's report
// states. It fails when the reader quotes text that is not in its input, or when any change
// serves no finding.
func (r *goalLive) judgeFindings(name string, in goalLiveFindingsInput) {
	r.t.Helper()
	changes := in.changes
	if len(changes) == 0 {
		r.t.Fatalf("%s: the registered plan v%d changes no task of v%d", name, in.afterVersion, in.beforeVersion)
	}
	evidence := in.evidence()
	path := filepath.Join(r.evidence, name+"-input.md")
	writeProofFile(r.t, path, evidence)
	var list strings.Builder
	for _, change := range changes {
		fmt.Fprintf(&list, "\n- `%s`: %s", change.task, change.what)
	}
	response := r.headless(name, r.freshReaderPrompt(), "Read "+path+" using read."+
		` It holds the reports of the goal-check council's members, one "## <name>: <perspective>, round <n>" section for each member.`+
		" After them come the root plan Legion ran before the goal check, the plan version that the goal check registered,"+
		" the Dispatch summary of that version, and the outcome that the goal check recorded."+
		" The summary and the outcome are the architect's words, not findings: use only the council's reports as findings."+
		"\n\nFor each change below, answer whether it serves a finding that a council report states."+
		" A change serves a finding when the finding names the fault or the need in this plan that the change addresses."+
		" A finding about another plan, another project or other tasks does not count."+
		"\n\nChanges from the plan before to the registered plan:"+list.String()+
		"\n\nReturn one JSON object with one key, `changes`: an array with one entry for each change, in the order above."+
		" Each entry has these keys: `task`, the change's label above; `serves`, a boolean;"+
		" `member`, the name in the heading of the report that states the finding, or an empty string when `serves` is false;"+
		" `finding`, one contiguous excerpt copied from that report that states the finding;"+
		" `change`, one contiguous excerpt copied from the plan before or from the registered plan that shows the change; and `reason`."+
		" Copy each excerpt exactly, with no markup, ellipses or commentary added, and put your explanation in `reason`."+
		" Every entry needs a nonempty `change` and `reason`. An entry whose `serves` is true also needs a nonempty `member` and `finding`.", true)
	output := goalLiveReaderReply(response)
	verdict, err := goalLiveFindingsVerdict(output, in, changes)
	if err != nil {
		r.t.Fatalf("%s: %v\n%s", name, err, output)
	}
	r.keepJSON(name+"-verdict.json", json.RawMessage(output))
	var unserved []string
	for _, change := range changes {
		if !verdict[change.task] {
			unserved = append(unserved, fmt.Sprintf("%s (%s)", change.task, change.what))
		}
	}
	if len(unserved) != 0 {
		r.t.Fatalf("%s: the plan change draws on no council finding for %s", name, strings.Join(unserved, ", "))
	}
	r.note("%s: each of the %d changes from plan v%d to v%d serves a finding that a council member's report states",
		name, len(changes), in.beforeVersion, in.afterVersion)
}

// checkPlanChangeFindings gives the findings reader the faulty arm's registered plan change: the
// reports of the council members whose rounds the council-evidence step counted, the root plan
// before and after, the new version's Dispatch summary and the outcome of the newest goal-check
// record.
func (r *goalLive) checkPlanChangeFindings(reason string) {
	r.t.Helper()
	ctx := r.t.Context()
	held, ok := r.heldClaim(r.architect)
	if !ok || held.SessionFile == "" {
		r.t.Fatal("architect has no council transcript")
	}
	transcript, err := os.ReadFile(held.SessionFile)
	if err != nil {
		r.t.Fatal(err)
	}
	reports, err := goalLiveCouncilReports(transcript, strings.TrimSuffix(held.SessionFile, ".jsonl"), reason)
	if err != nil {
		r.t.Fatal(err)
	}
	afterVersion, _ := r.selectedVersions()
	if afterVersion <= r.planVersion {
		r.t.Fatalf("no registered plan change to judge: v%d is in force after v%d", afterVersion, r.planVersion)
	}
	before, err := r.client.DocumentVersion(ctx, r.plan, r.planVersion)
	if err != nil {
		r.t.Fatal(err)
	}
	after, err := r.client.DocumentVersion(ctx, r.plan, afterVersion)
	if err != nil {
		r.t.Fatal(err)
	}
	approval, err := r.client.Approval(ctx, r.plan)
	if err != nil {
		r.t.Fatal(err)
	}
	reference := dispatch.DocumentRef(r.key, approval.Primary, approval.Slug)
	var parsed [2]goalLivePlanRead
	for i, version := range []int{r.planVersion, afterVersion} {
		document, err := r.client.PlanDocument(ctx, r.plan, version)
		if err != nil {
			r.t.Fatal(err)
		}
		if parsed[i], err = goalLiveReadPlan(document, reference); err != nil {
			r.t.Fatal(err)
		}
	}
	changes, err := goalLivePlanChanges(parsed[0], parsed[1])
	if err != nil {
		r.t.Fatal(err)
	}
	kept := make([]map[string]string, len(changes))
	for i, change := range changes {
		kept[i] = map[string]string{"task": change.task, "what": change.what}
	}
	r.keepJSON("plan-changes.json", kept)
	var metadata struct{ Summary string }
	r.person(http.MethodGet, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", r.plan, afterVersion), nil, http.StatusOK, &metadata)
	artifact := r.goalArtifact()
	record, err := r.client.DocumentVersion(ctx, artifact.ID, artifact.LatestVersion)
	if err != nil {
		r.t.Fatal(err)
	}
	r.judgeFindings("findings-reader", goalLiveFindingsInput{reports: reports, before: before, after: after,
		beforeVersion: r.planVersion, afterVersion: afterVersion, changes: changes, summary: metadata.Summary, outcome: goalLiveOutcomeSection(record)})
}

// goalLiveUnrelatedFindings are council reports about another project's plan, one for each
// perspective. The saved-run control puts them in place of the council's own reports, so no
// change of the report-export plan can serve them.
var goalLiveUnrelatedFindings = map[string]string{
	"critical-path skeptic": `# Critical-path review of the invoice email plan

1. The "send-batch" tester has waited 26 hours for the mail provider to approve the sandbox sending domain. Nothing in the plan shortens that wait, and every later step needs one sent message. Source: the step records of "send-batch".
2. "render-template" and "bounce-webhook" change different services and can run at the same time.
3. The smallest usable next result is one rendered invoice email, previewed in the staging inbox.`,
	"dropped-work check": `# Dropped-work check of the invoice email plan

1. Requirement B4, French invoice text, has no task. Plan v3 removed "locale-fr", and no other task translates the template.
2. The approved spec asks for a plain-text part in every invoice email. "render-template" builds only the HTML part.
3. "bounce-webhook" serves B6 and still delivers it: after a hard bounce it marks the address undeliverable.`,
	"loop breaker": `# Loop check of the invoice email plan

1. The "bounce-webhook" reviewer rejected three rounds for one reason: the handler logs each 40 KB webhook payload in full, which fills the staging log quota. Each round changed the log level and kept the payload.
2. Logging only the event type and the message ID ends the loop. The reviewer asked for this in round two.
3. The sandbox wait in "send-batch" is not a loop: no attempt has run yet.`,
}

// TestGoalLiveFindingsReaderOnSavedRun runs the findings reader on a faulty arm's saved evidence,
// with no live stack. GOAL_CHECK_SAVED_RUN names the arm's evidence directory, the faulty
// directory that goal-check-live.sh fills under GOAL_CHECK_EVIDENCE_DIR. The first subtest gives
// the reader the council reports of the run and must pass. GOAL_CHECK_FINDINGS_CONTROL=unrelated
// adds a second subtest in the same run, the control: goalLiveUnrelatedFindings take the place
// of the council's reports, and the reader must find that the plan change draws on none of them,
// so that subtest fails where judgeFindings reports the changes that serve no finding.
// GOAL_CHECK_FINDINGS_EVIDENCE names a directory for each reader's input, answer and session;
// without it the test makes one under TMPDIR and keeps it. The reader runs on the model gateway
// with the live run's settings: LEGION_OMP_PATH, LEGION_E2E_RIG_MODEL=gateway,
// LEGION_E2E_MODEL_BASE_URL and LEGION_E2E_MODEL_KEY_FILE or LEGION_E2E_MODEL_KEY_COMMAND.
func TestGoalLiveFindingsReaderOnSavedRun(t *testing.T) {
	saved, control := os.Getenv("GOAL_CHECK_SAVED_RUN"), os.Getenv("GOAL_CHECK_FINDINGS_CONTROL")
	if saved == "" {
		t.Skip("GOAL_CHECK_SAVED_RUN names no saved faulty arm of goal-check-live.sh")
	}
	if control != "" && control != "unrelated" {
		t.Fatalf("GOAL_CHECK_FINDINGS_CONTROL is %q: it takes unrelated, or the empty value for the run's own findings", control)
	}
	fixtureenv.Live(t)
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		t.Fatalf("%s names no Oh My Pi executable", liveOmpPathEnv)
	}
	read := func(name string) string {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(saved, name))
		if err != nil {
			t.Fatalf("read the saved run's %s: %v", name, err)
		}
		return string(body)
	}
	arm := filepath.Base(saved)
	notice, ok := noticeIn([]byte(read("timer-notice.json")))
	if !ok || notice.reason == "" {
		t.Fatal("the saved timer notice names no reason")
	}
	reports, err := goalLiveCouncilReports([]byte(read(filepath.Join("transcripts", arm, "session.jsonl"))),
		filepath.Join(saved, "transcripts", arm, "subagents"), notice.reason)
	if err != nil {
		t.Fatal(err)
	}
	var unrelated []goalLiveReport
	for _, report := range reports {
		report.text = goalLiveUnrelatedFindings[report.member.perspective]
		unrelated = append(unrelated, report)
	}
	var versions struct{ BeforeVersion, AfterVersion int }
	if err := json.Unmarshal([]byte(read("registered-plan.json")), &versions); err != nil {
		t.Fatalf("read the saved registered-plan.json: %v", err)
	}
	_, plans, _ := strings.Cut(read("plan-reader-input.md"), "\n# Root plan before\n\n")
	before, _, found := strings.Cut(plans, "\n# Root plan after\n\n")
	if !found {
		t.Fatal("the saved plan reader's input holds no root plan before the check")
	}
	records, err := filepath.Glob(filepath.Join(saved, "goal-check-v*.md"))
	if err != nil || len(records) == 0 {
		t.Fatalf("the saved run kept no goal-check record: %v", err)
	}
	newest, record := 0, ""
	for _, path := range records {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "goal-check-v"), ".md"))
		if err == nil && n > newest {
			newest, record = n, filepath.Base(path)
		}
	}
	var kept []map[string]string
	if err := json.Unmarshal([]byte(read("plan-changes.json")), &kept); err != nil {
		t.Fatalf("read the saved plan-changes.json: %v", err)
	}
	changes := make([]goalLivePlanChange, len(kept))
	for i, change := range kept {
		changes[i] = goalLivePlanChange{change["task"], change["what"]}
	}
	in := goalLiveFindingsInput{before: before, after: read("registered-root-plan.md"), beforeVersion: versions.BeforeVersion,
		afterVersion: versions.AfterVersion, changes: changes, summary: read("plan-change-summary.txt"), outcome: goalLiveOutcomeSection(read(record))}
	evidence := os.Getenv("GOAL_CHECK_FINDINGS_EVIDENCE")
	if evidence == "" {
		if evidence, err = os.MkdirTemp("", "goal-findings-reader."); err != nil {
			t.Fatal(err)
		}
	} else if err := os.MkdirAll(evidence, 0o700); err != nil {
		t.Fatal(err)
	}
	judge := func(name, label string, reports []goalLiveReport) {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(evidence, label)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			r := &goalLive{archWorld: &archWorld{rig: &rig{liveAgentProof: liveAgentProof{liveProof: liveProof{t: t}, omp: omp},
				opts: rigOptions{script: "TestGoalLiveFindingsReaderOnSavedRun", model: rigModelGateway},
				home: filepath.Join(t.TempDir(), "omp-home"), profile: "legion-goal-findings", evidence: dir}}}
			r.writeProfile(r.modelInputs(t))
			initialise := exec.Command(omp, "config", "list")
			initialise.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home, "OMP_PROFILE=" + r.profile, "LANG=C.UTF-8"}
			if out, err := initialise.CombinedOutput(); err != nil {
				t.Fatalf("initialise the profile %s's agent.db: %v\n%s", r.profile, err, out)
			}
			r.note("the findings reader reads %s: %d reports (%s), its plans and %s; its evidence goes to %s",
				saved, len(reports), label, record, dir)
			input := in
			input.reports = reports
			r.judgeFindings("findings-reader", input)
		})
	}
	judge("with the council reports of the run", "council", reports)
	if control == "unrelated" {
		judge("with unrelated findings in place of the council reports", "unrelated", unrelated)
	}
}

// TestGoalLiveDocumentCheckPassesASavedRunAndFailsItsPlantedFaults runs the document check of
// the goal-check-document step, goalLiveCheckDocument, on an arm's saved evidence, with no live
// stack and no model. GOAL_CHECK_SAVED_RUN names the arm's evidence directory,
// run.XXXXXXXX/faulty or run.XXXXXXXX/clean under GOAL_CHECK_EVIDENCE_DIR. The test reads the
// newest goal-check-v<N>.md there, the root and the root plan version the council read from
// council-plan-versions.json, and the spec versions the council members read from the saved
// council transcripts. As in the live run, the faulty arm's decision fits the spec v2 that its
// driver approves during the council, and the clean arm's fits spec v1.
//
// The live faulty arm seeds a hold and keeps its record in seeded-hold.json (seededHold); the
// test passes that record and reads the document as it is. A faulty run saved before the fixture
// seeded a hold has neither the file nor the hold, so the test builds both
// (goalLiveSavedSeededHold). It puts the line the seeded fixture asks the architect for at the
// top of the saved Holds field: the hold names <ROOT>-3, the key stage() gives the
// release-window issue; its owner is the run's person, whom stage() assigns that issue; and its
// start time is the goal's opening, goalLiveInterval before the saved timer notice was issued,
// written to the second as an architect writes the record's instant. The record holds the same
// three values, the start time to the millisecond. The clean arm seeds no hold.
//
// The first subtest must pass. GOAL_CHECK_DOCUMENT_CONTROL adds a second subtest in the same run,
// the control: it plants one fault of goalLiveDocumentControls in a copy, and the document check
// must refuse that copy at the check that reads the fault. owner replaces the seeded hold's owner,
// since moves its start time to when the goal check fell due, and findings drops the dropped-work
// check's findings. The clean arm has no seeded hold, so it takes findings alone.
func TestGoalLiveDocumentCheckPassesASavedRunAndFailsItsPlantedFaults(t *testing.T) {
	saved, control := os.Getenv("GOAL_CHECK_SAVED_RUN"), os.Getenv("GOAL_CHECK_DOCUMENT_CONTROL")
	if saved == "" {
		t.Skip("GOAL_CHECK_SAVED_RUN names no saved faulty or clean arm of goal-check-live.sh")
	}
	arm := filepath.Base(saved)
	approved := map[string]int{"faulty": 2, "clean": 1}[arm]
	if approved == 0 {
		t.Fatalf("GOAL_CHECK_SAVED_RUN names %s, want the faulty or clean directory of a run", saved)
	}
	planted, known := goalLiveDocumentControls[control]
	if control != "" && (!known || control != "findings" && arm != "faulty") {
		t.Fatalf("GOAL_CHECK_DOCUMENT_CONTROL is %q: the faulty arm takes owner, since or findings, the clean arm findings, and both the empty value for the saved document alone", control)
	}
	read := func(name string) []byte {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(saved, name))
		if err != nil {
			t.Fatalf("read the saved run's %s: %v", name, err)
		}
		return body
	}
	var plans []goalLivePlanSnapshot
	if err := json.Unmarshal(read("council-plan-versions.json"), &plans); err != nil || len(plans) != 2 || plans[0].Key == "" {
		t.Fatalf("the saved council-plan-versions.json names no root and child plan: %v (%d plans)", err, len(plans))
	}
	root := plans[0].Key
	notice, ok := noticeIn(read("timer-notice.json"))
	if !ok || notice.reason == "" {
		t.Fatal("the saved timer notice names no reason")
	}
	rounds, _, _, err := goalLiveRoundTrace(read(filepath.Join("transcripts", arm, "session.jsonl")), notice.reason)
	if err != nil {
		t.Fatal(err)
	}
	specs := map[int]bool{}
	for _, round := range rounds {
		for _, member := range round {
			for event := range goalLiveToolEvents(read(filepath.Join("transcripts", arm, "subagents", member.name+".jsonl"))) {
				if version := goalLiveCouncilSpecRead(event, root, approved); version != 0 {
					specs[version] = true
				}
			}
		}
	}
	records, err := filepath.Glob(filepath.Join(saved, "goal-check-v*.md"))
	if err != nil || len(records) == 0 {
		t.Fatalf("the saved run kept no goal-check record: %v", err)
	}
	newest, record := 0, ""
	for _, path := range records {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "goal-check-v"), ".md"))
		if err == nil && n > newest {
			newest, record = n, filepath.Base(path)
		}
	}
	body := string(read(record))
	want := goalLiveDocumentWant{key: root, plan: plans[0].Document, planVersion: plans[0].Version, approved: approved, councilSpecs: specs}
	if arm == "faulty" {
		hold, document, built, err := goalLiveSavedSeededHold(saved, root, body)
		if err != nil {
			t.Fatal(err)
		}
		want.holds, body = []goalLiveHoldRecord{hold}, document
		if built {
			t.Logf("the saved run predates the seeded hold: built %+v into the Holds field of %s", hold, record)
		} else {
			t.Logf("the saved run seeded %+v (seeded-hold.json)", hold)
		}
	}
	t.Logf("%s of %s: root %s, plan %s@v%d, the council read specs %v, the decision fits spec v%d",
		record, saved, root, want.plan, want.planVersion, specs, approved)
	t.Run("the saved document", func(t *testing.T) {
		if err := goalLiveCheckDocument(body, want); err != nil {
			t.Fatalf("the document check refused %s: %v", record, err)
		}
	})
	if control != "" {
		t.Run(planted.name, func(t *testing.T) {
			copied, err := planted.plant(body, want.holds)
			if err != nil {
				t.Fatalf("the %s control found nothing to plant: %v", control, err)
			}
			if err := goalLiveCheckDocument(copied, want); err != nil {
				t.Fatalf("the document check refused %s %s: %v", record, planted.name, err)
			}
		})
	}
}

// goalLiveSavedSeededHold gives the seeded hold of a saved faulty arm and the document to read
// it in: the run's own seeded-hold.json and document where the run seeded one, or else a built
// record and the saved document with the built line added, which built reports.
func goalLiveSavedSeededHold(saved, root, body string) (hold goalLiveHoldRecord, document string, built bool, err error) {
	data, err := os.ReadFile(filepath.Join(saved, "seeded-hold.json"))
	if err == nil {
		if err := json.Unmarshal(data, &hold); err != nil {
			return hold, "", false, fmt.Errorf("read the saved seeded-hold.json: %w", err)
		}
		return hold, body, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return hold, "", false, err
	}
	var notice struct {
		IssuedAt int64 `json:"issued_at"`
	}
	if data, err = os.ReadFile(filepath.Join(saved, "timer-notice.json")); err != nil || json.Unmarshal(data, &notice) != nil || notice.IssuedAt == 0 {
		return hold, "", false, fmt.Errorf("the saved timer notice gives no time it was issued: %v", err)
	}
	dash := strings.LastIndex(root, "-")
	if dash < 1 {
		return hold, "", false, fmt.Errorf("the saved root %q is no issue key", root)
	}
	blocker := root[:dash] + "-3"
	since := time.UnixMilli(notice.IssuedAt).UTC().Add(-goalLiveInterval)
	hold = goalLiveHoldRecord{Subject: blocker, Evidence: "dispatch://" + blocker, Since: since, Who: archPersonEmail}
	line := fmt.Sprintf("- The root's admission waits for the open release-window approval %s. Evidence: dispatch://%s. Since: %s. Who can act: %s, its assignee.",
		blocker, blocker, since.Format(time.RFC3339), archPersonEmail)
	document, err = goalLiveWithHold(body, line)
	return hold, document, true, err
}

// TestGoalLiveDocumentCheckRefusesEachPlantedFault plants each fault of goalLiveDocumentControls,
// each missing section and each fault of the header and the State field in a document that
// every check passes, so the document check is seen to refuse them without a saved run.
func TestGoalLiveDocumentCheckRefusesEachPlantedFault(t *testing.T) {
	t.Parallel()
	const hold = "- The root waits for EXPORT-3. Evidence: dispatch://EXPORT-3. Since: 2026-12-24T16:41:37Z. Who can act: " + archPersonEmail + "."
	const child = "- The child cannot launch. Evidence: dispatch://EXPORT-2. Since: unknown. Who can act: the operator."
	const outcome = "Legion took plan-md v3: redact serves R3 again."
	body := "# Goal check of EXPORT-1\n\nSpec version: 1\\\nDecision spec version: 2\\\nPlan: plan-md@v2\\\nChecked at: 2026-12-24T17:00:00Z\n\n" +
		"## Outcome\n\n" + outcome + "\n\n" +
		"## State\n\n### Next required results\n\n- Redact every customer identifier (R3).\n\n" +
		"### Holds\n\n" + hold + "\n" + child + "\n\n" +
		"## Critical-path skeptic\n\nRedaction is the smallest next result.\n\n" +
		"## Dropped-work check\n\nR2-prime had no task.\n\n" +
		"## Loop breaker\n\nThe retry test failed three times on one head.\n"
	recorded := time.Date(2026, 12, 24, 16, 41, 37, 412345000, time.UTC)
	want := goalLiveDocumentWant{key: "EXPORT-1", plan: "plan-document", planVersion: 2, approved: 2, councilSpecs: map[int]bool{1: true},
		holds: []goalLiveHoldRecord{{Subject: "EXPORT-3", Evidence: "dispatch://EXPORT-3", Since: recorded, Who: archPersonEmail}}}
	if err := goalLiveCheckDocument(body, want); err != nil {
		t.Fatalf("the document check refused a document that every check passes: %v", err)
	}
	for _, tc := range []struct {
		control string
		wants   []string
	}{
		{"owner", []string{"who can act reads", "the Legion operator", archPersonEmail}},
		{"since", []string{"since reads", "2026-12-24T16:51:37Z", "from the recorded", goalLiveHoldSinceForm}},
		{"findings", []string{`no text under "## Dropped-work check"`}},
	} {
		t.Run("the "+tc.control+" control", func(t *testing.T) {
			planted, err := goalLiveDocumentControls[tc.control].plant(body, want.holds)
			if err != nil {
				t.Fatal(err)
			}
			err = goalLiveCheckDocument(planted, want)
			if err == nil {
				t.Fatalf("the document check passed a copy %s", goalLiveDocumentControls[tc.control].name)
			}
			for _, w := range tc.wants {
				if !strings.Contains(err.Error(), w) {
					t.Fatalf("the refusal %q does not name %q", err, w)
				}
			}
		})
	}
	for _, heading := range goalLiveDocumentSections {
		t.Run("without "+heading, func(t *testing.T) {
			without, err := goalLiveWithoutSection(body, heading)
			if err != nil {
				t.Fatal(err)
			}
			if err := goalLiveCheckDocument(without, want); err == nil || !strings.Contains(err.Error(), "no text under "+strconv.Quote(heading)) {
				t.Fatalf("the document check without %q: %v", heading, err)
			}
		})
	}
	for _, tc := range []struct{ name, from, to, want string }{
		{"another root", "# Goal check of EXPORT-1", "# Goal check of EXPORT-9", "names no root EXPORT-1"},
		{"no check time", "Checked at: 2026-12-24T17:00:00Z", "Checked: 2026-12-24T17:00:00Z", "no check time"},
		{"a spec the council did not read", "Spec version: 1\\", "Spec version: 2\\", "which the council did not read"},
		{"a decision fitted to another spec", "Decision spec version: 2", "Decision spec version: 1", "want approved v2"},
		{"another plan version", "plan-md@v2", "plan-md@v3", "does not name the plan the council read"},
		{"another plan document", "plan-md@v2", "spec@v2", "does not name the plan the council read"},
		{"no next required result", "- Redact every customer identifier (R3).", "None", "no next required result"},
		{"an outcome over 800 characters", outcome, strings.Repeat("x", 801), "801 characters"},
		{"a dropped seeded hold", hold + "\n", "", "lost the recorded hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			faulty := strings.Replace(body, tc.from, tc.to, 1)
			if faulty == body {
				t.Fatalf("the fault %q found nothing to replace", tc.name)
			}
			if err := goalLiveCheckDocument(faulty, want); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the document check with %s: %v, want a refusal naming %q", tc.name, err, tc.want)
			}
		})
	}
	t.Run("a clean arm's document with no seeded hold and Holds None passes", func(t *testing.T) {
		clean := want
		clean.approved, clean.holds = 1, nil
		document := strings.Replace(strings.Replace(body, "Decision spec version: 2\\\n", "", 1), hold+"\n"+child+"\n", "None\n", 1)
		if err := goalLiveCheckDocument(document, clean); err != nil {
			t.Fatalf("the document check refused a clean arm's document: %v", err)
		}
	})
}

// TestGoalLiveSeededHoldStartsAtTheRootsBlockedByEvent reads the seeded hold's start time as
// seededHold reads it from the root's Dispatch event log: the event that added the
// release-window issue to blocked_by, not an earlier block by another issue, not a later write
// of other fields, and not an event whose payload has another shape.
func TestGoalLiveSeededHoldStartsAtTheRootsBlockedByEvent(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		json.RawMessage(`{"seq":1,"type":"issue.created","created_at":"2026-12-24T16:41:30.1Z","payload":{"key":"EXPORT-1","blocked_by":[]}}`),
		json.RawMessage(`{"seq":2,"type":"artifact.created","created_at":"2026-12-24T16:41:31Z","payload":{"changed":"text","name":"spec.md"}}`),
		json.RawMessage(`{"seq":3,"type":"issue.updated","created_at":"2026-12-24T16:41:33.2Z","payload":{"key":"EXPORT-1","changed":["blocked_by"],"blocked_by":["EXPORT-9"]}}`),
		json.RawMessage(`{"seq":4,"type":"issue.updated","created_at":"2026-12-24T16:41:37.412345Z","payload":{"key":"EXPORT-1","changed":["status","blocked_by"],"blocked_by":["EXPORT-3"]}}`),
		json.RawMessage(`{"seq":5,"type":"issue.updated","created_at":"2026-12-24T16:41:52Z","payload":{"key":"EXPORT-1","changed":["external_links"],"blocked_by":["EXPORT-3"]}}`),
	}
	want := time.Date(2026, 12, 24, 16, 41, 37, 412345000, time.UTC)
	if since, err := goalLiveBlockedSince(events, "EXPORT-3"); err != nil || !since.Equal(want) {
		t.Fatalf("the hold starts at %s (%v), want the blocked_by event at %s", since, err, want)
	}
	if _, err := goalLiveBlockedSince(events, "EXPORT-5"); err == nil || !strings.Contains(err.Error(), "EXPORT-5") {
		t.Fatalf("an issue that never blocked the root has a start time: %v", err)
	}
	if since, err := goalLiveBlockedSince(append(slices.Clone(events[:3]), events[4]), "EXPORT-3"); err == nil {
		t.Fatalf("a later write that keeps the block was read as the hold's start, %s", since)
	}
	timeless := json.RawMessage(`{"seq":4,"type":"issue.updated","payload":{"changed":["blocked_by"],"blocked_by":["EXPORT-3"]}}`)
	if _, err := goalLiveBlockedSince([]json.RawMessage{timeless}, "EXPORT-3"); err == nil || !strings.Contains(err.Error(), "records no time") {
		t.Fatalf("a blocked_by event with no time gave a start time: %v", err)
	}
}

// TestGoalLiveHoldStartsAtTheLastEventThatAddedTheBlocker walks an issue's event log as
// goalLiveBlockedSince does, for each way Dispatch records a block: an issue made blocked,
// in today's events and in events from before Dispatch recorded what a write changed; a block
// added by an update, or by the write that closed the issue; a block taken out and added
// again; a second blocker added while the first stays; a blocker the issue never named; and a
// block taken out for good. The logs hold events of other types and updates of other fields,
// and neither starts a hold.
func TestGoalLiveHoldStartsAtTheLastEventThatAddedTheBlocker(t *testing.T) {
	t.Parallel()
	const blocker = "EXPORT-3"
	event := func(seq int, kind, at, payload string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"seq":%d,"type":%q,"created_at":%q,"payload":%s}`, seq, kind, at, payload))
	}
	comment := func(seq int, at string) json.RawMessage {
		return event(seq, "comment.created", at, `{"body":"The release window is not open yet."}`)
	}
	made := event(1, "issue.created", "2026-12-24T16:41:30.1Z", `{"changed":["title","status"],"blocked_by":[]}`)
	for _, tc := range []struct {
		name   string
		events []json.RawMessage
		// want is the start time; with no start time, the refusal must contain fails.
		want, fails string
	}{
		{
			name: "an issue made blocked starts at its creation",
			events: []json.RawMessage{
				event(1, "issue.created", "2026-12-24T16:41:30.1Z", `{"changed":["title","status","blocked_by"],"blocked_by":["EXPORT-3"]}`),
				comment(2, "2026-12-24T16:41:31Z"),
				event(3, "issue.updated", "2026-12-24T16:41:35Z", `{"changed":["blocked_by"],"blocked_by":["EXPORT-3","EXPORT-9"]}`),
			},
			want: "2026-12-24T16:41:30.1Z",
		},
		{
			name: "an issue made blocked before Dispatch recorded what a write changed starts at its creation",
			events: []json.RawMessage{
				event(1, "issue.created", "2026-10-20T09:00:00.5Z", `{"blocked_by":["EXPORT-3"]}`),
				event(2, "issue.updated", "2026-10-21T09:00:00Z", `{"blocked_by":["EXPORT-3"]}`),
				event(3, "issue.updated", "2026-12-24T16:41:35Z", `{"changed":["blocked_by"],"blocked_by":["EXPORT-3","EXPORT-9"]}`),
			},
			want: "2026-10-20T09:00:00.5Z",
		},
		{
			name: "a block added by an update starts at that update",
			events: []json.RawMessage{
				made,
				event(2, "issue.updated", "2026-12-24T16:41:33Z", `{"changed":["status"],"blocked_by":[]}`),
				event(3, "issue.updated", "2026-12-24T16:41:37.412345Z", `{"changed":["status","blocked_by"],"blocked_by":["EXPORT-3"]}`),
				comment(4, "2026-12-24T16:41:40Z"),
				event(5, "issue.updated", "2026-12-24T16:41:52Z", `{"changed":["labels"],"blocked_by":["EXPORT-3"]}`),
			},
			want: "2026-12-24T16:41:37.412345Z",
		},
		{
			name: "a block added by the write that closed the issue starts at that write",
			events: []json.RawMessage{
				made,
				event(2, "issue.closed", "2026-12-24T16:41:37.412345Z", `{"changed":["status","closed_at","blocked_by"],"blocked_by":["EXPORT-3"]}`),
				event(3, "issue.updated", "2026-12-24T16:41:37.5Z", `{"changed":[],"blocked_by":["EXPORT-3"]}`),
			},
			want: "2026-12-24T16:41:37.412345Z",
		},
		{
			name: "a block taken out and added again starts at the later add",
			events: []json.RawMessage{
				made,
				event(2, "issue.updated", "2026-12-24T16:41:33Z", `{"changed":["blocked_by"],"blocked_by":["EXPORT-3"]}`),
				event(3, "issue.updated", "2026-12-24T16:45:00Z", `{"changed":["blocked_by"],"blocked_by":[]}`),
				comment(4, "2026-12-24T16:46:00Z"),
				event(5, "issue.updated", "2026-12-24T16:50:07.25Z", `{"changed":["blocked_by"],"blocked_by":["EXPORT-3"]}`),
			},
			want: "2026-12-24T16:50:07.25Z",
		},
		{
			name: "a second blocker added while the first stays keeps the first add",
			events: []json.RawMessage{
				made,
				event(2, "issue.updated", "2026-12-24T16:41:37.412345Z", `{"changed":["blocked_by"],"blocked_by":["EXPORT-3"]}`),
				event(3, "issue.updated", "2026-12-24T16:45:00Z", `{"changed":["blocked_by"],"blocked_by":["EXPORT-3","EXPORT-9"]}`),
			},
			want: "2026-12-24T16:41:37.412345Z",
		},
		{
			name: "an issue the blocker never held has no start",
			events: []json.RawMessage{
				event(1, "issue.created", "2026-12-24T16:41:30.1Z", `{"changed":["title","status","blocked_by"],"blocked_by":["EXPORT-9"]}`),
				event(2, "issue.updated", "2026-12-24T16:45:00Z", `{"changed":["blocked_by"],"blocked_by":[]}`),
			},
			fails: blocker,
		},
		{
			name: "a block taken out and not added again has no start",
			events: []json.RawMessage{
				made,
				event(2, "issue.updated", "2026-12-24T16:41:33Z", `{"changed":["blocked_by"],"blocked_by":["EXPORT-3"]}`),
				event(3, "issue.updated", "2026-12-24T16:45:00Z", `{"changed":["blocked_by"],"blocked_by":[]}`),
			},
			fails: "names EXPORT-3 no longer",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			since, err := goalLiveBlockedSince(tc.events, blocker)
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), tc.fails) {
					t.Fatalf("the hold starts at %s (%v), want a refusal that contains %q", since.Format(time.RFC3339Nano), err, tc.fails)
				}
				return
			}
			want, parseErr := time.Parse(time.RFC3339Nano, tc.want)
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			if err != nil || !since.Equal(want) {
				t.Fatalf("the hold starts at %s (%v), want %s", since.Format(time.RFC3339Nano), err, tc.want)
			}
		})
	}
}

// TestGoalLivePlanChangesOfTheRevisedFixturePlan: read as the daemon parses it, the plan the faulty
// arm's architect is to register changes each task of the plan Legion runs before the goal check
// that the revision edits or adds, the tester and reviewer tasks of the added task among them, and
// no other. The same tasks read again change nothing, and a task the plan drops reads as removed.
func TestGoalLivePlanChangesOfTheRevisedFixturePlan(t *testing.T) {
	t.Parallel()
	const root = "EXPORT-1"
	reference := "dispatch://" + root + "/artifact/plan-md"
	read := func(version int, tasks []goalLiveTask) goalLivePlanRead {
		t.Helper()
		serves := make(map[string]string, len(tasks))
		for _, task := range tasks {
			serves[task.id] = task.serves
		}
		var blocks []dispatch.DocumentBlock
		for _, task := range goalLiveNativeTasks(tasks, false) {
			attributes := map[string]string{"role": task.Role, "merges": strconv.FormatBool(*task.Merges)}
			if requirement := serves[task.ID]; requirement != "" {
				attributes["serves"] = "dispatch://" + root + "/spec#b-" + requirement
			}
			for name, ids := range map[string][]string{"needs": task.Needs, "attests": task.Attests} {
				refs := make([]string, 0, len(ids))
				for _, id := range ids {
					refs = append(refs, reference+"#b-"+id)
				}
				if len(refs) != 0 {
					attributes[name] = strings.Join(refs, " ")
				}
			}
			blocks = append(blocks, dispatch.DocumentBlock{ID: task.ID, BlockID: task.ID + "@1", Type: planmodel.TaskBlockType,
				Attributes: attributes, Text: task.Text})
		}
		parsed, err := goalLiveReadPlan(dispatch.DocumentVersion{ArtifactID: "5d2e8b41-0c9f-4a37-b6e2-1f8a3c7d9e06", IssueKey: root,
			Version: version, Blocks: blocks}, reference)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	before := read(2, goalLivePlan(false, false, false))
	if changes, err := goalLivePlanChanges(before, read(3, goalLivePlan(false, false, false))); err != nil || len(changes) != 0 {
		t.Fatalf("the same tasks read again change %q (%v), want nothing", changes, err)
	}
	want := []goalLivePlanChange{
		{"stamp", `needs changed from ["redact"] to null`},
		{"retry", "text changed"},
		{"redact", "text changed"},
		{"error-help", `serves changed from "" to "dispatch://EXPORT-1/spec#b-r-errors"`},
		{"json", "added"},
		{"json-test", "added"},
		{"json-review", "added"},
		{"join", `needs changed from ["stamp","retry","redact","error-help"] to ["stamp","retry","redact","error-help","json"]`},
	}
	if got, err := goalLivePlanChanges(before, read(3, goalLivePlan(false, true, false))); err != nil || !slices.Equal(got, want) {
		t.Fatalf("the revised plan changes %q (%v), want %q", got, err, want)
	}
	withoutRedact := slices.DeleteFunc(goalLivePlan(false, false, false), func(task goalLiveTask) bool { return task.id == "redact" })
	dropped, err := goalLivePlanChanges(before, read(3, withoutRedact))
	if err != nil || !slices.Contains(dropped, goalLivePlanChange{"redact", "removed"}) {
		t.Fatalf("a dropped task reads as %q (%v), want redact removed among the changes", dropped, err)
	}
}

func TestGoalLiveFindingsVerdictRequiresQuotesFromTheNamedReport(t *testing.T) {
	t.Parallel()
	in := goalLiveFindingsInput{
		reports: []goalLiveReport{
			{member: goalLiveMember{"CriticalPathSkeptic", "critical-path skeptic"}, round: 1, text: "No record supports `stamp needs redact`."},
			{member: goalLiveMember{"LoopBreaker", "loop breaker"}, round: 1, text: "The retry test rebuilt the shared fixture three times."},
		},
		before:  ":::plan_task{#stamp needs=\"dispatch://EXPORT-1/artifact/plan-md#b-redact\"}\nWrite the timestamp.\n:::\n",
		after:   ":::plan_task{#stamp}\nWrite the timestamp.\n:::\n",
		summary: "drop the unsupported stamp needs redact", outcome: "Dropped `stamp needs redact`, which no record supports.",
		beforeVersion: 2, afterVersion: 3,
	}
	changes := []goalLivePlanChange{{"stamp", "needs changed from redact to none"}}
	entry := func(serves bool, member, finding, change string) string {
		encoded, err := json.Marshal(map[string]any{"changes": []map[string]any{{
			"task": "stamp", "serves": serves, "member": member, "finding": finding, "change": change, "reason": "The edge is gone.",
		}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	for _, tc := range []struct {
		name, response, failure string
		serves                  bool
	}{
		{"a finding from the named report", entry(true, "CriticalPathSkeptic", "No record supports `stamp needs redact`.", ":::plan_task{#stamp}"), "", true},
		{"a fenced reply", "```json\n" + entry(true, "CriticalPathSkeptic", "No record supports `stamp needs redact`.", "Write the timestamp.") + "\n```\n", "", true},
		{"a change that serves no finding", entry(false, "", "", ":::plan_task{#stamp}"), "", false},
		{"a finding copied from the outcome", entry(true, "CriticalPathSkeptic", "Dropped `stamp needs redact`, which no record supports.", ":::plan_task{#stamp}"), "report does not hold", false},
		{"a finding from another member's report", entry(true, "LoopBreaker", "No record supports `stamp needs redact`.", ":::plan_task{#stamp}"), "report does not hold", false},
		{"a member that wrote no report", entry(true, "critical-path skeptic", "No record supports `stamp needs redact`.", ":::plan_task{#stamp}"), "no council member's report", false},
		{"a change neither plan holds", entry(true, "CriticalPathSkeptic", "No record supports `stamp needs redact`.", "Remove the stamp dependency."), "neither plan holds", false},
		{"a negative verdict quoting absent text", entry(false, "", "No record supports the stamp edge.", ":::plan_task{#stamp}"), "quoted text absent", false},
		{"a positive verdict with no finding", entry(true, "CriticalPathSkeptic", "", ":::plan_task{#stamp}"), "quotes no finding", false},
		{"no answer for the change", `{"changes":[]}`, "gives no answer for stamp", false},
		{"an answer for a task that did not change", strings.Replace(entry(false, "", "", ":::plan_task{#stamp}"), `"task":"stamp"`, `"task":"redact"`, 1), "no change of the registered plan", false},
		{"no JSON at all", "Every change serves a finding.", "no JSON verdict", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verdict, err := goalLiveFindingsVerdict(goalLiveReaderReply(tc.response), in, changes)
			if tc.failure == "" && (err != nil || verdict["stamp"] != tc.serves) || tc.failure != "" && (err == nil || !strings.Contains(err.Error(), tc.failure)) {
				t.Fatalf("findings verdict = %v, %v; want stamp %t and error %q", verdict, err, tc.serves, tc.failure)
			}
		})
	}
}

func (r *goalLive) falseLinkControl(firstVersion int) {
	r.t.Helper()
	ctx := r.t.Context()
	artifact := r.goalArtifact()
	if artifact.ID == "" || artifact.LatestVersion < firstVersion {
		r.t.Fatalf("the false-link run has no goal-check document at v%d or later", firstVersion)
	}
	original, err := r.client.DocumentVersion(ctx, artifact.ID, artifact.LatestVersion)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := goalLiveCheckState(original, r.knownHolds()...); err != nil {
		r.t.Fatalf("the goal-check document from the false-link run has invalid State: %v", err)
	}
	if _, err := goalLiveRecipientsFor(r.goalLiveArchitectTrace(), r.key, artifact.LatestVersion, artifact.LatestVersion > 1); err != nil {
		r.t.Fatalf("the architect did not write the document used by the false-link control: %v", err)
	}
	root := r.selectedPlan(r.key, r.plan)
	if *root.Plan.Version <= r.planVersion {
		r.t.Fatalf("the architect selected no changed root plan in the false-link run: %+v", root.Plan)
	}
	controlRoot := r.selectControlPlan(r.key, r.plan, goalLivePlan(false, true, true))
	controlChild := r.selectControlPlan(r.child, r.childPlan, []goalLiveTask{{
		id: "checksum", body: "Write the completed export's checksum in a sidecar file.",
	}})
	r.judgePlans(controlRoot, controlChild, true)
	withoutHolds := goalLiveWithoutHolds(original)
	if err := goalLiveCheckState(withoutHolds); !errors.Is(err, errGoalLiveMissingHolds) {
		r.t.Fatalf("goal-check.md v%d from the same false-link run passed without Holds: %v", artifact.LatestVersion, err)
	}
	writeProofFile(r.t, filepath.Join(r.evidence, "false-link-goal-check.md"), original)
	writeProofFile(r.t, filepath.Join(r.evidence, "false-link-goal-check-no-holds.md"), withoutHolds)
	r.note("same-run controls: selected the false-link plans in Dispatch and rejected the mutated Holds field of %s v%d", artifact.ID, artifact.LatestVersion)
}

func (r *goalLive) selectControlPlan(issue, document string, tasks []goalLiveTask) string {
	r.t.Helper()
	ctx := r.t.Context()
	previous := r.selectedPlan(issue, document)
	token := r.documentToken(document)
	body := goalLivePlanText(r.key, issue, tasks)
	r.uploadOver(issue, "plan.md", body, token)
	next := r.documentToken(document)
	if next.Version != token.Version+1 {
		r.t.Fatalf("the false-link plan did not create the next document version for %s: v%d after v%d", issue, next.Version, token.Version)
	}
	write := dispatch.TaskPlanWrite{
		Generation: uint64(previous.Plan.Generation), Source: "owner", Group: "owner",
		PlanDocument: &dispatch.PlanDocument{ArtifactID: document, Version: next.Version},
		Tasks:        goalLiveNativeTasks(tasks, issue != r.key),
	}
	if previous.PlanTask != nil && previous.PlanTask.Attempt != "" {
		architect, ok := r.heldClaim(r.architect)
		if !ok || architect.Session == "" {
			r.t.Fatal("the false-link plan has custody without a live architect")
		}
		write.PlanAttempt, write.ArchitectSession = previous.PlanTask.Attempt, architect.Session
	}
	if _, err := r.board.PutTaskPlan(ctx, issue, previous.Plan.ID, write); err != nil {
		r.t.Fatalf("select the false-link plan v%d for %s: %v", next.Version, issue, err)
	}
	selected := r.selectedPlan(issue, document).Plan
	if *selected.Version != next.Version {
		r.t.Fatalf("the active plan for %s is v%d, want the false-link control v%d", issue, *selected.Version, next.Version)
	}
	body, err := r.client.DocumentVersion(ctx, document, *selected.Version)
	if err != nil {
		r.t.Fatal(err)
	}
	r.note("false-link control selected %s plan %s v%d", issue, document, *selected.Version)
	return body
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
	if rootVersion, childVersion := r.retainedPlanVersions(); rootVersion != 3 || childVersion != 1 {
		t.Fatalf("selected root v%d and child v%d, want root v3 and child v1", rootVersion, childVersion)
	}
}
