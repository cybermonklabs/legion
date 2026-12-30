//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const statesTesterPaneStack = "tester-pane"

type statesPaneTarget struct {
	issue *statesIssue
	pull  statesPull
}

type statesTesterPane struct {
	runtime    *localRuntime
	model      *completionStandin
	call       *paneCall
	target     statesPaneTarget
	token      claim.Token
	session    string
	work, root string
}

func init() {
	registerStatesStack(statesTesterPaneStack, startStatesTesterPane)
}

func startStatesTesterPane(r *statesProof) {
	t := r.t
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" || !filepath.IsAbs(omp) {
		t.Fatalf("%s must name the real Oh My Pi executable by absolute path", liveOmpPathEnv)
	}
	info, err := os.Stat(omp)
	if err != nil || info.Mode()&0o111 == 0 {
		t.Fatalf("%s is not executable: %v", omp, err)
	}
	root, work := proofCheckoutRoot(t), t.TempDir()
	if _, err := exec.LookPath("bun"); err != nil {
		t.Fatalf("bun is not on PATH; the tester pane runs the dispatch CLI under it")
	}
	if info, err := os.Stat(filepath.Join(root, "node_modules")); err != nil || !info.IsDir() {
		t.Fatalf("%s is missing; run `bun install` at the checkout's root first", filepath.Join(root, "node_modules"))
	}
	home, profile := filepath.Join(work, "home"), "check-states-tester"
	legion := buildProofLegion(t, root, work)
	installProofPlugins(t, root, work, home, profile, omp)
	model := newCompletionStandin(t, "checkstates", runtime.BackendOmp)
	agent := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), fmt.Sprintf("providers:\n  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: fixture-key\n    models:\n      - id: %s\n        name: %s\n        contextWindow: 200000\n        maxTokens: 8192\n", model.name, model.url, model.name+standinModelID, model.name))
	writeProofFile(t, filepath.Join(agent, "config.yml"), "enabledModels:\n  - "+standinModel(model.name)+"\nstartup:\n  setupWizard: false\n")
	overlay := filepath.Join(work, "tester.yml")
	writeRoleOverlay(t, overlay, standinModel(model.name))
	rt := newLocalRuntime(t, r.cfg.StateDir, legion, omp, home, profile)
	rt.daemonURL, rt.envoyURL, rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	rt.overlays = func(claim.Token) []string { return []string{overlay} }
	r.pane = &statesTesterPane{runtime: rt, model: model, work: work, root: root}
}

func (r *statesProof) prepareStatesTesterPane(target statesPaneTarget) {
	p := r.pane
	p.target = target
	r.github.pull(target.pull)
	var err error
	p.token, err = claim.NewToken(r.project, target.issue.key, claim.RoleTester)
	if err != nil {
		r.t.Fatal(err)
	}
	p.runtime.dispatchURL = r.dispatch.base
	p.runtime.environment = append(p.runtime.environment, sharedScratchBroker().withDaemonIdentity([]string{"DISPATCH_TOKEN_BROKER=1"})...)
	p.runtime.standsIn = func(token claim.Token) bool { return token != p.token }
	p.call = p.model.arm(handoffReportMarker, map[string]any{"op": "handoff_complete", "summary": "Testing is complete.", "verdict": "pass", "report": string(headBody(target.issue.key, "test", target.pull.head))}, true)
	// The pane's harness ends a request after five minutes and sends it again; the cases before this one can take longer.
	p.call.again = true
	r.t.Cleanup(p.call.release)
	if !r.row(statesTesterPaneStack, r.planStatesTester) {
		r.t.FailNow()
	}
}

// planStatesTester leaves the tester as the plan's one open task, so the daemon starts it.
func (r *statesProof) planStatesTester() {
	target := r.pane.target
	r.approveDocuments(target.issue.key, target.issue.checks)
	c := &statesPublishedRun{statesProof: r, client: r.statesDaemonClient("tester-plan")}
	if _, err := c.client.PutTaskPlan(r.t.Context(), target.issue.key, workflow.PlanID(target.issue.key, 1),
		dispatch.TaskPlanWrite{Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
			{ID: "work", Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(false), Repository: target.pull.repo},
			{ID: "check", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{"work"}, Attests: []string{"work"}, Merges: new(false), Repository: target.pull.repo},
		}}); err != nil {
		r.fail("tester-plan", "write the plan of %s: %v", target.issue.key, err)
	}
	c.complete(&statesPublishedIssue{statesIssue: &statesIssue{key: target.issue.key}, team: uuid.NewString(),
		pull: statesPull{repo: target.pull.repo, head: target.pull.head}}, "work")
}

func (r *statesProof) awaitStatesTesterPane() {
	p := r.pane
	p.call.awaitReached(r.t, paneReady)
	for _, held := range r.d.claims() {
		if held.Token == p.token && held.Session != "" {
			p.session = held.Session
			r.note("tester %s registered session %s and reached the model stand-in", p.token, p.session)
			return
		}
	}
	r.t.Fatalf("the tester's real pane reached the model but %s has no registered session", p.token)
}

func (r *statesProof) statesTesterCLI(args ...string) string {
	p := r.pane
	out, code := (cliShell{t: r.t, dir: p.work, session: p.session, base: r.dispatch.base, token: r.dispatch.token}).bun(nil, dispatchCLI(p.root), args...)
	if code != 0 {
		r.fail("tester-cli", "dispatch %s exited %d: %s%s", strings.Join(args, " "), code, out.stdout, out.stderr)
	}
	return string(out.stdout)
}

func (r *statesProof) finishStatesTesterPane() {
	issue := r.pane.target.issue
	path := filepath.Join(r.pane.work, "test-handoff.json")
	if err := os.WriteFile(path, headBody(issue.key, "test", r.pane.target.pull.head), 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.statesTesterCLI("handoff-write", "--issue", issue.key, "--phase", "test", "--body-file", path)
	if handoffTaskReport(r.t, r.pane.call) == nil {
		r.fail("tester-completion", "the tester's brief carries no report identity")
	}
	r.pane.call.release()
	result := r.pane.call.awaitResult(r.t, 2*time.Minute)
	if result.isError {
		r.fail("tester-completion", "the tester's handoff_complete failed: %s", result.text)
	}
	r.note("the tester's real pane called handoff_complete and the driver wrote a test handoff under its registered session")
}
