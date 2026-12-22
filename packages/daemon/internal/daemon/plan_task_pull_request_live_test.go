//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

func TestPlanTaskPullRequestLive(t *testing.T) {
	fixtureenv.Live(t)
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skip("scripts/e2e/plan-task-pull-request.sh starts the proof's NATS server")
	}
	controlBinary := os.Getenv("LEGION_E2E_PR_TASK_CONTROL_DISPATCH")
	writerVersion, err := strconv.Atoi(os.Getenv("LEGION_E2E_PR_TASK_WRITER_VERSION"))
	if controlBinary == "" || err != nil || writerVersion < 2 {
		t.Fatal("the proof script must supply the control Dispatch binary and the first writer's schema version")
	}
	checkout := liveCLICheckout(t)
	evidence := t.TempDir()
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		evidence = filepath.Dir(daemonLog)
	}
	for _, run := range []struct{ name, binary string }{{"control", controlBinary}, {"head", ""}} {
		completed := false
		passed := t.Run(run.name, func(t *testing.T) {
			logs := filepath.Join(evidence, run.name)
			if err := os.Mkdir(logs, 0o700); err != nil {
				t.Fatal(err)
			}
			testnats.Empty(t, natsURL)
			t.Setenv(liveDaemonLogEnv, filepath.Join(logs, "daemon.log"))
			listener := startSessionsListener(t, logs, natsURL)
			r := newImportedRig(t, importedRigOptions{
				envoyURL: listener,
				dispatch: scratchDispatchOptions{
					natsURL: natsURL, root: checkout, binary: run.binary,
					log: evidenceFile(t, filepath.Join(logs, "dispatch.log")), env: []string{"ENVOY_URL=" + listener},
				},
			})
			t.Logf("issue %s, Dispatch %s, Envoy %s, Legion %s, bot pull request %s at %s", r.key, r.dispatch.base, listener, r.d.base, r.pullRequest(), r.head)
			control := run.name == "control"
			r.check(run.name+"/served-schema", func() {
				schema := readSizeSchema(r.ownerStepsRig)
				attr := schema.attribute(t, "plan_task", "pull_request")
				if attr.Kind != "string" || attr.Since < 1 || attr.Since > schema.Version || attr.CreatableSince != writerVersion {
					t.Fatalf("version %d serves plan_task.pull_request %+v, want a readable string first writable in version %d", schema.Version, attr, writerVersion)
				}
				if control && schema.Version != writerVersion-1 || !control && schema.Version < writerVersion {
					t.Fatalf("served version %d, first writer %d, control = %t", schema.Version, writerVersion, control)
				}
				t.Logf("served schema version %d; plan_task.pull_request is readable from %d and writable from %d", schema.Version, attr.Since, writerVersion)
			})
			var artifact string
			r.check(run.name+"/architect-cli-write", func() {
				artifact = writePullRequestPlan(r, checkout, logs, control)
			})
			r.check(run.name+"/plan-taken", func() {
				registerPullRequestPlan(r, artifact, control)
			})
			if !control {
				r.check(run.name+"/runs-on-the-pr", func() {
					r.reviewAndMergePullRequest()
					if t.Failed() {
						t.FailNow()
					}
				})
			}
			completed = true
		})
		if !passed {
			return
		}
		if !completed {
			t.Fatalf("%s run did not judge its checks", run.name)
		}
	}
}

func writePullRequestPlan(r *importedRig, checkout, logs string, control bool) string {
	t := r.t
	t.Helper()
	owner := r.worker(claim.RoleArchitect)
	shell := cliShell{t: t, dir: t.TempDir(), session: owner.session, base: r.dispatch.base, token: r.dispatch.token}
	out, code := shell.bun(nil, dispatchCLI(checkout), "artifact", "--issue", r.key, "--name", "plan.md", "--content", r.reviewPullRequestPlan())
	if err := os.WriteFile(filepath.Join(logs, "architect-cli-write.txt"),
		fmt.Appendf(nil, "exit %d\nstdout:\n%s\nstderr:\n%s", code, out.stdout, out.stderr), 0o600); err != nil {
		t.Fatal(err)
	}
	printed := string(out.stdout) + string(out.stderr)
	t.Logf("dispatch artifact --issue %s --name plan.md as architect %s exited %d:\n%s", r.key, owner.session, code, printed)

	var summary struct {
		Key       string `json:"key"`
		Documents []struct {
			ID            string `json:"id"`
			Slug          string `json:"slug"`
			LatestVersion int    `json:"latest_version"`
		} `json:"documents"`
	}
	if err := r.personRead("/api/v1/issues/"+r.key+"/summary", &summary); err != nil {
		t.Fatalf("read the documents of %s: %v", r.key, err)
	}
	var listedSpec bool
	var id string
	for _, doc := range summary.Documents {
		listedSpec = listedSpec || doc.ID == r.specs[r.key]
		if doc.Slug == "plan-md" {
			if control || doc.ID == "" || doc.LatestVersion != 1 || id != "" {
				t.Fatalf("unexpected plan.md in the documents of %s: %+v", r.key, summary.Documents)
			}
			id = doc.ID
		}
	}
	if summary.Key != r.key || !listedSpec {
		t.Fatalf("Dispatch did not list %s and its known primary document: %+v", r.key, summary)
	}
	if control {
		const refusal = `this Dispatch build reads attribute "pull_request" of typed block "plan_task" but cannot write it yet`
		if code == 0 || !strings.Contains(printed, refusal) {
			t.Fatalf("expected a nonzero CLI exit with %q, got %d: %s", refusal, code, printed)
		}
		t.Logf("Dispatch lists the issue's spec and no plan.md")
		return ""
	}
	ref := "dispatch://" + r.key + "/artifact/plan-md"
	if code != 0 || !strings.Contains(printed, ref) || id == "" {
		t.Fatalf("the CLI must exit 0 and print %s, and Dispatch must list a plan.md: exit %d, documents %+v", ref, code, summary.Documents)
	}
	read, err := dispatch.New(r.dispatch.base, dispatch.BearerTransport(r.dispatch.token, nil)).PlanDocument(t.Context(), id, 1)
	if err != nil {
		t.Fatalf("read plan.md version 1 with ?blocks=true: %v", err)
	}
	if read.ArtifactID != id || read.IssueKey != r.key || read.Version != 1 || len(read.Blocks) != 1 {
		t.Fatalf("read %+v, want plan.md version 1 with one block on %s", read, r.key)
	}
	block := read.Blocks[0]
	if block.Type != "plan_task" || block.ID != "t" || block.Attributes["pull_request"] != r.pullRequest() || block.Attributes["steps"] != "reviewer acceptance:owner" {
		t.Fatalf("read block %+v, want plan_task t with pull_request=%q and steps=%q", block, r.pullRequest(), "reviewer acceptance:owner")
	}
	t.Logf("plan.md version 1 read with ?blocks=true: %+v", block)
	return id
}

func registerPullRequestPlan(r *importedRig, artifact string, control bool) {
	t := r.t
	t.Helper()
	if control {
		// Use a valid ID so the request reaches Dispatch's document lookup rather than failing input validation.
		const missing = "197fe33d-a79f-430b-8102-c8e714e756a6"
		status, body := r.registerPlan(missing, 1)
		var refusal api.Failure
		decodeInto(t, "register_plan refusal", body, &refusal)
		if rows := r.planRows(); status != http.StatusNotFound || refusal.Code != "ARTIFACT_NOT_ON_ISSUE" || rows != 0 {
			t.Fatalf("register_plan = %d %s, stored plan rows = %d; want 404 ARTIFACT_NOT_ON_ISSUE and no rows", status, body, rows)
		}
		t.Logf("register_plan = %d %s; no plan, task or step rows", status, body)
		return
	}
	status, body := r.registerPlan(artifact, 1)
	if status != http.StatusOK {
		t.Fatalf("register_plan = %d %s, want 200", status, body)
	}
	var taken api.PlanRegisterResponse
	decodeInto(t, "register_plan response", body, &taken)
	if taken.Plan.Version != 1 || len(taken.Plan.Tasks) != 1 || taken.Plan.Tasks[0].ID != "t" ||
		!slices.Equal(taken.Plan.Tasks[0].Steps, []string{"reviewer", "acceptance:owner"}) || r.planRows() == 0 {
		t.Fatalf("register_plan = %s, want a recorded version 1 with task t and its two steps", body)
	}
	t.Logf("register_plan = %d %s", status, body)
}
