//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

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
	checkout := liveCLICheckout(t)
	evidence := t.TempDir()
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		evidence = filepath.Dir(daemonLog)
	}
	var binary string
	var controlVersion int
	for _, run := range []struct {
		name    string
		enabled bool
	}{{name: "control"}, {name: "head", enabled: true}} {
		completed := false
		passed := t.Run(run.name, func(t *testing.T) {
			logs := filepath.Join(evidence, run.name)
			if err := os.Mkdir(logs, 0o700); err != nil {
				t.Fatal(err)
			}
			testnats.Empty(t, natsURL)
			t.Setenv(liveDaemonLogEnv, filepath.Join(logs, "daemon.log"))
			listener := startSessionsListener(t, logs, natsURL)
			env := []string{"ENVOY_URL=" + listener}
			if run.enabled {
				env = append(env, createTaskPullRequestOn)
			}
			r := newImportedRig(t, importedRigOptions{
				envoyURL: listener,
				dispatch: scratchDispatchOptions{
					natsURL: natsURL, root: checkout, env: env,
					log: evidenceFile(t, filepath.Join(logs, "dispatch.log")),
				},
			})
			if !run.enabled {
				binary = r.dispatch.binary
			} else if binary != r.dispatch.binary {
				t.Fatalf("head Dispatch uses %s, want the same binary as the control: %s", r.dispatch.binary, binary)
			}
			t.Logf("Dispatch binary %s; task pull request creation enabled: %t", r.dispatch.binary, run.enabled)
			t.Logf("issue %s, Dispatch %s, Envoy %s, Legion %s, bot pull request %s at %s", r.key, r.dispatch.base, listener, r.d.base, r.pullRequest(), r.head)
			r.check(run.name+"/served-schema", func() {
				schema := readLiveDispatchSchema(r.ownerStepsRig)
				attr := schema.attribute(t, "plan_task", "pull_request")
				const firstWriter = 23
				if schema.Version < firstWriter || attr.Kind != "string" || attr.Since != 20 {
					t.Fatalf("schema %d serves plan_task.pull_request %+v, want schema %d or later with a string readable since 20", schema.Version, attr, firstWriter)
				}
				if run.enabled {
					if schema.Version != controlVersion || attr.CreatableSince != firstWriter {
						t.Fatalf("enabled schema %d has plan_task.pull_request creatable_since=%d; want the control's schema %d with creation from %d", schema.Version, attr.CreatableSince, controlVersion, firstWriter)
					}
				} else {
					controlVersion = schema.Version
					if attr.CreatableSince <= schema.Version {
						t.Fatalf("schema %d publishes plan_task.pull_request creatable_since=%d with creation disabled, want a later version", schema.Version, attr.CreatableSince)
					}
				}
				t.Logf("served schema version %d; plan_task.pull_request since=%d creatable_since=%d", schema.Version, attr.Since, attr.CreatableSince)
			})
			var artifact string
			r.check(run.name+"/architect-cli-write", func() {
				artifact = writePullRequestPlan(r, checkout, logs, !run.enabled)
			})
			if run.enabled {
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

// writePullRequestPlan keeps the architect's CLI write in logs/architect-cli-write.txt.
// The control refuses the attribute and leaves no artifact or plan rows. The enabled run
// takes it and returns the id of plan.md (planWrittenAt).
func writePullRequestPlan(r *importedRig, checkout, logs string, control bool) string {
	t := r.t
	t.Helper()
	var artifacts int
	var conn *pgx.Conn
	if control {
		var err error
		conn, err = pgx.Connect(t.Context(), r.dispatch.database)
		if err != nil {
			t.Fatalf("connect to scratch Dispatch: %v", err)
		}
		defer conn.Close(t.Context())
		artifacts = countIssueArtifacts(t, conn, r.key)
		if artifacts == 0 {
			t.Fatalf("scratch Dispatch holds no artifact rows for %s before the write, want at least its spec", r.key)
		}
	}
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
	if after := countIssueArtifacts(t, conn, r.key); after != artifacts {
		t.Fatalf("the refused write changed the Dispatch artifact count for %s from %d to %d", r.key, artifacts, after)
	}
	if rows := r.planRows(); rows != 0 {
		t.Fatalf("the daemon holds %d plan rows of %s after the refused write, want none", rows, r.key)
	}
	t.Logf("Dispatch lists the issue's spec and no plan.md; the artifact count stayed at %d and the daemon holds no plan, task or step rows", artifacts)
	return ""
}
