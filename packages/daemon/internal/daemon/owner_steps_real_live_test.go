//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudebridge"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

func TestOwnerStepsThroughRealOmpLive(t *testing.T) {
	ownerStepsRealHost(t, runtime.BackendOmp)
}

func TestOwnerStepsThroughRealClaudeLive(t *testing.T) {
	ownerStepsRealHost(t, runtime.BackendClaude)
}

func ownerStepsRealHost(t *testing.T, backend runtime.Backend) {
	rig := startRig(t, rigOptions{script: "scripts/e2e/owner-steps-real.sh", model: rigModelStandin, dispatch: true})
	work := t.TempDir()
	rig.cfg.DispatchURL = rig.scratch.base
	writeProofFile(t, rig.cfg.DispatchTokenFile, rig.scratch.token+"\n")
	rig.cfg.AdmissionCap = 8
	if backend == runtime.BackendClaude {
		rig.cfg.WorkerBackends = map[claim.Role]runtime.Backend{
			claim.RoleImplementer: backend, claim.RoleTester: backend, claim.RoleReviewer: backend, claim.RoleMerger: backend,
		}
	}
	r := &lateCompletionLive{
		liveAgentProof: rig.liveAgentProof,
		dispatch:       &handoffDispatch{scratchDispatch: rig.scratch, client: &http.Client{Timeout: 10 * time.Second}},
		tokens:         &workflowTokenRecorder{}, title: "A real worker completes and waits for checks",
		number: 197, panes: map[claim.Token]*completionStandin{}, home: rig.home, profile: rig.profile,
	}
	r.setUpDispatch()
	r.rt.canonicalWorkspaces(liveRepo)
	r.initWorkspace(work)
	r.serveGitHub()
	for role, provider := range map[claim.Role]string{
		claim.RoleImplementer: lateImplementerProvider, claim.RoleTester: lateTesterProvider,
		claim.RoleReviewer: lateReviewerProvider, claim.RoleMerger: lateMergerProvider,
	} {
		r.panes[r.token(role)] = newCompletionStandin(t, provider, backend)
	}
	r.panes[r.token(claim.RoleArchitect)] = newCompletionStandin(t, lateArchitectProvider, runtime.BackendOmp)
	r.spare = newPaneStandin(t, lateSpareProvider)
	r.writeOmpProfile()
	r.writeOverlays(work)
	r.rt.overlays = func(token claim.Token) []string {
		if pane := r.panes[token]; pane != nil && pane.harness == runtime.BackendClaude {
			return nil
		}
		if overlays, ok := r.overlays[token]; ok {
			return overlays
		}
		return r.spareOverlays
	}
	var launch tmux.ClaudeLaunch
	if backend == runtime.BackendClaude {
		bun, err := exec.LookPath("bun")
		if err != nil {
			t.Fatal(err)
		}
		launch = tmux.ClaudeLaunch{Binary: testbin.Claude(t), Bun: bun, PluginDir: buildClaudeEnvoy(t, proofCheckoutRoot(t), work, bun)}
		r.rt.claude = launch
		environments := map[claim.Token][]string{}
		for token, pane := range r.panes {
			if pane.harness == runtime.BackendClaude {
				environments[token] = append(claudeStandinEnvironment(pane.url), "TMPDIR="+testtmp.Dir(t, claudebridge.InboxLongestPath))
			}
		}
		r.rt.claimEnvironment = func(token claim.Token) []string { return environments[token] }
	}
	bad := r.panes[r.token(claim.RoleImplementer)].arm("Phase: implementing.", map[string]any{
		"op": "handoff_complete", "summary": "Implemented without a report.",
	}, true)
	good := bad.then(map[string]any{"op": "handoff_complete", "summary": "Implemented the change.", "report": r.report("implement")}, true)
	wake := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	r.testerCall = r.panes[r.token(claim.RoleTester)].arm("Phase: testing.", map[string]any{
		"op": "declare_wait", "waiting_on": ownerStepsWaitingOn, "wake_at": wake.Format(time.RFC3339),
	}, true)
	r.seed()
	rig.bootWith(func(o *overrides) {
		o.workflowTokens, o.githubAPI = r.tokens, r.github.url
		if backend == runtime.BackendClaude {
			o.environ = append(os.Environ(), tmuxBootEnviron(r.cfg.StateDir,
				toolEnv("claude")+"="+launch.Binary, toolEnv("bun")+"="+launch.Bun, claudePluginDirEnv+"="+launch.PluginDir)...)
		}
	})
	r.d = rig.d
	implementer := r.heldTurn(claim.RoleImplementer, phase.Implementing, bad)
	bad.release()
	refusal := bad.awaitResult(t, 2*time.Minute)
	if !refusal.isError || !strings.Contains(refusal.text, "report") || len(r.dispatch.handoffs(r.key)) != 0 || r.issue(r.key).Phase != phase.Implementing {
		t.Fatalf("reportless completion control: tool=%+v records=%+v phase=%s", refusal, r.dispatch.handoffs(r.key), r.issue(r.key).Phase)
	}
	r.note("control: real %s session %s refused its reportless completion: %s; no handoff was written", backend, implementer.Session, refusal.text)
	mark := time.Now()
	good.release()
	result := good.awaitResult(t, 2*time.Minute)
	line := r.settledAnswer("the implementer's completion", mark, r.token(claim.RoleImplementer))
	if result.isError || line.Attrs["status"] != float64(http.StatusOK) {
		t.Fatalf("real %s completion: tool=%+v daemon=%+v", backend, result, line)
	}
	written := r.recorded(implementer.Session, "implement", line)
	r.note("real %s completion: record %s, author %s, report %q", backend, written.ID, implementer.Session, written.Body)
	r.waitPhase(phase.Testing)
	tester := r.heldTurn(claim.RoleTester, phase.Testing, r.testerCall)
	for _, want := range []string{r.report("implement"), implementer.Session, fmt.Sprintf("implement version %d", written.Version), r.head} {
		if !strings.Contains(r.testerCall.task, strings.TrimSpace(want)) {
			t.Fatalf("tester task %q lacks %q", r.testerCall.task, want)
		}
	}
	r.note("real %s tester session %s received task %q", backend, tester.Session, r.testerCall.task)
	for _, tc := range []struct{ marker, report, code string }{
		{"same report", r.report("implement"), "HANDOFF_ALREADY_RECORDED"},
		{"changed report", strings.Replace(r.report("implement"), "the head this report names", "changed retry", 1), "HANDOFF_RETRY_CHANGED"},
	} {
		retry, _ := r.repeatCompletion(claim.RoleImplementer, tc.marker, map[string]any{"op": "handoff_complete", "summary": "Retry completion.", "report": tc.report})
		if !retry.isError || !strings.Contains(retry.text, tc.code) {
			t.Fatalf("%s retry control: got %+v, want %s", tc.marker, retry, tc.code)
		}
		r.oneRecord("implement", written)
		r.note("control: %s retry refused %s", tc.marker, tc.code)
	}
	if !slices.Contains(r.d.state().Admission.Active, r.key) {
		t.Fatalf("slot control: %s does not hold a slot before declaring a wait", r.key)
	}
	r.note("control: %s holds its slot before the wait", r.key)
	r.testerCall.release()
	waiting := r.testerCall.awaitResult(t, 2*time.Minute)
	if waiting.isError {
		t.Fatalf("real %s declare_wait: %s", backend, waiting.text)
	}
	var declaration api.WaitResponse
	decodeInto(t, "real host's declare_wait", waiting.text, &declaration)
	if declaration.Wait == nil || declaration.Wait.ID == "" {
		t.Fatalf("declare_wait answered %s", waiting.text)
	}
	waitID := declaration.Wait.ID
	standing := func() bool {
		for _, w := range r.issue(r.key).Waits {
			if w != nil && w.ID == waitID {
				return true
			}
		}
		return false
	}
	r.await("the wait to give back the admission slot", time.Minute, func() bool {
		return standing() && !slices.Contains(r.d.state().Admission.Active, r.key)
	})
	r.note("real %s wait %s stands and %s holds no slot", backend, waitID, r.key)
	time.Sleep(liveSettle)
	if !standing() || slices.Contains(r.d.state().Admission.Active, r.key) {
		t.Fatal("unsettled-CI control: the wait did not remain standing without a slot")
	}
	for _, message := range rig.storedFor(tester.Session) {
		if strings.Contains(string(message.data), "CI settled") {
			t.Fatalf("unsettled-CI control: tester was told %s", message.data)
		}
	}
	if r.panes[r.token(claim.RoleTester)].requestsHolding("CI settled") != 0 {
		t.Fatal("unsettled-CI control: the host sent CI settlement to the model before it happened")
	}
	r.note("control: unsettled CI left the wait standing and the tester unnotified for %s", liveSettle)
	r.publishSettlementOf(r.number, r.head, 1, []string{"unit"}, nil)
	var told bool
	r.await("the real listener to deliver CI news and the host to end its wait", 2*time.Minute, func() bool {
		for _, message := range rig.storedFor(tester.Session) {
			if strings.Contains(string(message.data), "CI settled") {
				told = true
			}
		}
		return told && r.panes[r.token(claim.RoleTester)].requestsHolding("CI settled") > 0 &&
			!standing() && slices.Contains(r.d.state().Admission.Active, r.key)
	})
	if !time.Now().Before(wake) {
		t.Fatal("the wait ended at or after its deadline")
	}
	r.note("real %s tester %s received CI settlement through the listener; its wait %s ended and its slot returned before %s", backend, tester.Session, waitID, wake.Format(time.RFC3339))
}
