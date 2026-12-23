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

// statesPaneTarget is one issue whose tester runs in a pane of its own, the pull request it tests,
// and the handoff_complete calls the pane's testing turn makes, in order, each held until the case
// releases it (statesPane.calls).
type statesPaneTarget struct {
	issue *statesIssue
	pull  statesPull
	calls []map[string]any
}

// statesPane is the pane of one target. Each pane has a model stand-in of its own, so a call armed
// for one tester is made by that tester's turn whatever order the panes start in.
type statesPane struct {
	target  statesPaneTarget
	model   *completionStandin
	calls   []*paneCall
	token   claim.Token
	session string
}

// statesTesterPane is every pane of the run, on one runtime, one Oh My Pi profile and one build of
// legion and the plugins.
type statesTesterPane struct {
	runtime           *localRuntime
	agent, work, root string
	panes             []*statesPane
}

func init() {
	registerStatesStack(statesTesterPaneStack, startStatesTesterPane)
}

// startStatesTesterPane checks what the panes run, the real Oh My Pi (LEGION_OMP_PATH) and the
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
	agent := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	rt := newLocalRuntime(t, r.cfg.StateDir, legion, omp, home, profile)
	rt.daemonURL, rt.envoyURL, rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	r.pane = &statesTesterPane{runtime: rt, agent: agent, work: work, root: root}
}

// prepareStatesTesterPanes gives each target a model stand-in of its own, which makes the target's
// calls in its tester's testing turn, writes the profile that names every stand-in and the overlay
// that routes each tester to its own, and makes each target's pull request known to the GitHub
// stand-in. Every claim but the targets' testers runs a placeholder (localRuntime.standsIn).
func (r *statesProof) prepareStatesTesterPanes(targets []statesPaneTarget) {
	p := r.pane
	var providers, enabled strings.Builder
	overlays := map[claim.Token][]string{}
	for i, target := range targets {
		token, err := claim.NewToken(r.project, target.issue.key, claim.RoleTester)
		if err != nil {
			r.t.Fatal(err)
		}
		model := newCompletionStandin(r.t, fmt.Sprintf("checkstates%d", i+1), runtime.BackendOmp)
		providers.WriteString(standinProviderEntry(model.name, model.url, false))
		enabled.WriteString("  - " + standinModel(model.name) + "\n")
		overlay := filepath.Join(p.work, fmt.Sprintf("tester-%d.yml", i+1))
		writeRoleOverlay(r.t, overlay, standinModel(model.name))
		overlays[token] = []string{overlay}
		pane := &statesPane{target: target, model: model, token: token}
		for j, input := range target.calls {
			var call *paneCall
			if j == 0 {
				call = model.arm("Phase: testing.", input, true)
			} else {
				call = pane.calls[j-1].then(input, true)
			}
			r.t.Cleanup(call.release)
			pane.calls = append(pane.calls, call)
		}
		r.github.pull(target.pull)
		p.panes = append(p.panes, pane)
	}
	writeProofFile(r.t, filepath.Join(p.agent, "models.yml"), "providers:\n"+providers.String())
	writeProofFile(r.t, filepath.Join(p.agent, "config.yml"), "enabledModels:\n"+enabled.String()+"startup:\n  setupWizard: false\n")
	p.runtime.overlays = func(token claim.Token) []string { return overlays[token] }
	p.runtime.dispatchURL, p.runtime.dispatchTokenFile = r.cfg.DispatchURL, r.cfg.DispatchTokenFile
	p.runtime.standsIn = func(token claim.Token) bool {
		_, paned := overlays[token]
		return !paned
	}
}

// awaitStatesTesterPanes waits for each pane's testing turn to reach its first call, and holds the
// session each tester registered.
func (r *statesProof) awaitStatesTesterPanes() {
	for _, pane := range r.pane.panes {
		pane.calls[0].awaitReached(r.t, paneReady)
		for _, held := range r.d.claims() {
			if held.Token == pane.token && held.Session != "" {
				pane.session = held.Session
			}
		}
		if pane.session == "" {
			r.t.Fatalf("the tester's real pane reached the model but %s has no registered session", pane.token)
		}
		r.note("tester %s registered session %s and reached its model stand-in %s", pane.token, pane.session, pane.model.name)
	}
}

// paneFor is the pane of issue's tester; a run that gave issue no pane fails.
func (r *statesProof) paneFor(issue *statesIssue) *statesPane {
	if r.pane != nil {
		for _, pane := range r.pane.panes {
			if pane.target.issue == issue {
				return pane
			}
		}
	}
	r.t.Fatalf("no tester pane tests %s", issue.key)
	return nil
}

// statesTesterCLI runs the checkout's dispatch CLI as pane's registered session.
func (r *statesProof) statesTesterCLI(pane *statesPane, args ...string) string {
	out, code := (cliShell{t: r.t, dir: r.pane.work, session: pane.session, base: r.dispatch.base, token: r.dispatch.token}).bun(nil, dispatchCLI(r.pane.root), args...)
	if code != 0 {
		r.fail("tester-cli", "dispatch %s exited %d: %s%s", strings.Join(args, " "), code, out.stdout, out.stderr)
	}
	return string(out.stdout)
}

// paneResult records verdict of check on issue at head with `dispatch result` as pane's session,
// and answers the result's id.
func (r *statesProof) paneResult(pane *statesPane, issue *statesIssue, check, verdict, head string) string {
	output := r.statesTesterCLI(pane, "result", "--issue", issue.key, "--check", check, "--verdict", verdict,
		"--commit", head, "--surface", "cli", "--run", "check "+check, "--observed", "observed "+verdict,
		"--negative-control", "the broken check fails")
	_, after, found := strings.Cut(output, "Result ")
	id, _, _ := strings.Cut(after, ".")
	if !found || len(id) != 36 {
		r.fail("record-result", "dispatch result did not print its result id: %s", output)
	}
	return id
}

// finishStatesTesterPane writes pane's test handoff with the dispatch CLI, then releases the
// pane's one call and waits for the tool's answer.
func (r *statesProof) finishStatesTesterPane(pane *statesPane) {
	issue := pane.target.issue
	path := filepath.Join(r.pane.work, issue.key+"-test-handoff.json")
	if err := os.WriteFile(path, headBody(issue.key, "test", pane.target.pull.head), 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.statesTesterCLI(pane, "handoff-write", "--issue", issue.key, "--phase", "test", "--body-file", path)
	pane.calls[0].release()
	result := pane.calls[0].awaitResult(r.t, 2*time.Minute)
	if result.isError {
		r.fail("tester-completion", "the tester's handoff_complete failed: %s", result.text)
	}
	r.note("the tester's real pane called handoff_complete and the driver wrote a test handoff under its registered session")
}
