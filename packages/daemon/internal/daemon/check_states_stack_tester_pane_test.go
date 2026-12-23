//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const statesTesterPaneStack = "tester-pane"

// statesPaneTarget is the issue whose tester runs in the pane, and the pull request it tests.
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

// startStatesTesterPane checks what the pane runs, the real Oh My Pi (LEGION_OMP_PATH) and the
// checkout's dispatch CLI under bun, before it starts anything.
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
	// The tester takes its task from the same live listener that receives the proof's GitHub events.
	// Keep the daemon's notice stand-in for the paths this pane does not observe.
	envoy := paneEnvoyOn(t, r.listener.base, r.listener.natsURL, r.notices)
	r.cfg.EnvoyURL = envoy.url
	rt.daemonURL, rt.envoyURL, rt.natsURLs = r.cfg.DaemonURL, envoy.listener, r.cfg.NatsURLs
	rt.overlays = func(claim.Token) []string { return []string{overlay} }
	r.pane = &statesTesterPane{runtime: rt, model: model, work: work, root: root}
}

// prepareStatesTesterPane makes target's pull request known to the GitHub stand-in and arms the
// model stand-in for the tester of target's issue, whose handoff_complete names that head.
func (r *statesProof) prepareStatesTesterPane(target statesPaneTarget) {
	p := r.pane
	p.target = target
	r.github.pull(target.pull)
	var err error
	p.token, err = claim.NewToken(r.project, target.issue.key, claim.RoleTester)
	if err != nil {
		r.t.Fatal(err)
	}
	p.runtime.dispatchURL, p.runtime.dispatchTokenFile = r.cfg.DispatchURL, r.cfg.DispatchTokenFile
	p.runtime.standsIn = func(token claim.Token) bool { return token != p.token }
	p.call = p.model.arm("Phase: testing.", map[string]any{"op": "handoff_complete", "summary": "Testing is complete.", "verdict": "pass", "report": string(headBody(target.issue.key, "test", target.pull.head))}, true)
	r.t.Cleanup(p.call.release)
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
	r.pane.call.release()
	result := r.pane.call.awaitResult(r.t, 2*time.Minute)
	if result.isError {
		r.fail("tester-completion", "the tester's handoff_complete failed: %s", result.text)
	}
	r.note("the tester's real pane called handoff_complete and the driver wrote a test handoff under its registered session")
}
