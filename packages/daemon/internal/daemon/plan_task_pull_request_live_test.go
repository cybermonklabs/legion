//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
			if !control {
				r.check(run.name+"/plan-taken", func() {
					t.Logf("register_plan = 200 %s", r.planTaken(artifact, "t", []string{"reviewer", "acceptance:owner"}))
				})
				r.check(run.name+"/runs-on-the-pr", r.reviewAndMergePullRequest)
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

// writePullRequestPlan is the architect's write of reviewPullRequestPlan through the real CLI
// (architectWritesPlan), kept in logs/architect-cli-write.txt. The control's build refuses the
// attribute: the command fails with its write refusal, and the issue lists its spec, no plan.md,
// and the daemon holds no plan rows. The head's build takes it (planWrittenAt), and the id of
// plan.md is the answer.
func writePullRequestPlan(r *importedRig, checkout, logs string, control bool) string {
	t := r.t
	t.Helper()
	printed, code, documents := r.architectWritesPlan(checkout, t.TempDir(), r.reviewPullRequestPlan())
	if err := os.WriteFile(filepath.Join(logs, "architect-cli-write.txt"), fmt.Appendf(nil, "exit %d\n%s", code, printed), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("dispatch artifact --issue %s --name plan.md as architect %s exited %d:\n%s", r.key, r.worker(claim.RoleArchitect).session, code, printed)
	if !slices.ContainsFunc(documents, func(document issueDocument) bool { return document.ID == r.specs[r.key] }) {
		t.Fatalf("Dispatch did not list %s's spec among its documents: %+v", r.key, documents)
	}
	if !control {
		id := r.planWrittenAt(printed, code, documents, "t", map[string]string{"pull_request": r.pullRequest(), "steps": "reviewer acceptance:owner"})
		t.Logf("plan.md version 1 holds task t with pull_request %s and steps reviewer acceptance:owner", r.pullRequest())
		return id
	}
	const refusal = `this Dispatch build reads attribute "pull_request" of typed block "plan_task" but cannot write it yet`
	if code == 0 || !strings.Contains(printed, refusal) {
		t.Fatalf("expected a nonzero CLI exit with %q, got %d: %s", refusal, code, printed)
	}
	if slices.ContainsFunc(documents, func(document issueDocument) bool { return document.Slug == "plan-md" }) {
		t.Fatalf("the refused write left a plan.md among the documents of %s: %+v", r.key, documents)
	}
	if rows := r.planRows(); rows != 0 {
		t.Fatalf("the daemon holds %d plan rows of %s after the refused write, want none", rows, r.key)
	}
	t.Logf("Dispatch lists the issue's spec and no plan.md; the daemon holds no plan, task or step rows")
	return ""
}
