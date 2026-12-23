//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const wakePluginOldRootEnv = "LEGION_E2E_OLD_PLUGIN_ROOT"
const wakePluginOldRevision = "f7705423a455c87742034d80b5b62f0f02a56b96"
const wakePluginCause = "it ran an older plugin and was started again on the current one"

// The omitted rate, pause's refusal at an explicit rate of 0, eager stale-worker refresh,
// stale-caller refusal, the stale registration's answer, split relaunch prompt, missing
// restored-row log and a paced first start on the four projects' settings copies each fail at a
// different runtime boundary.
func TestWakePacingAndLoadedPluginCutoverLive(t *testing.T) {
	// Not parallel: each case sets the daemon log's path with t.Setenv, and the rig gives the process back the operator's own environment (fixtureenv.Live).
	t.Run("no-rate-wave-and-pause", wakePluginNoRate)
	t.Run("explicit-rate-zero-pause", wakePluginRateZeroPause)
	for _, controller := range []bool{true, false} {
		t.Run(fmt.Sprintf("loaded-old-plugin-controller-%t", controller), func(t *testing.T) {
			wakePluginCutover(t, wakePluginVariant{controller: controller})
		})
	}
	t.Run("loaded-old-plugin-background", func(t *testing.T) {
		wakePluginCutover(t, wakePluginVariant{background: true})
	})
	t.Run("loaded-old-plugin-registration", func(t *testing.T) {
		wakePluginCutover(t, wakePluginVariant{register: true})
	})
	t.Run("held-catch-up-restarts", wakePluginCatchUps)
	t.Run("first-start-settings-copies", wakePluginFirstStarts)
}

// wakePluginVariant is one run of wakePluginCutover. register ends the run with a
// registration from the idle claim's loaded old plugin in place of its next task, so
// the variants that send that task keep a stale process to replace.
type wakePluginVariant struct {
	controller, background, register bool
}

func wakePluginRig(t *testing.T, name string) *rig {
	t.Helper()
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		dir := filepath.Join(filepath.Dir(log), name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(liveDaemonLogEnv, filepath.Join(dir, "daemon.log"))
	}
	r := startRig(t, rigOptions{script: "scripts/e2e/wake-pacing-plugin.sh", model: rigModelStandin})
	r.board.lists = true
	r.cfg.AdmissionCap = 40
	r.cfg.ControllerWakeInterval = time.Hour
	r.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
	}}
	r.rt.environment = append(r.rt.environment, "LEGION_STALL_WAITING_MS=3600000")
	r.note("boundary: the configuration names the Kubernetes runtime, as production's does; the external localRuntime runs real process groups, shims and OMP, but performs no Kubernetes operation and never executes SpawnSpec.Plugins")
	return r
}

func wakePluginConfig(r *rig, name, extra string) config.Config {
	r.t.Helper()
	body := "project: DEMO\nstate_dir: ./state\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\n" + extra
	path := filepath.Join(r.t.TempDir(), "legion.yaml")
	writeProofFile(r.t, path, body)
	cfg, err := config.LoadForValidation(path, func(string) string { return "" })
	if err != nil {
		r.fails(strings.TrimSuffix(name, ".json"), "%v", err)
	}
	wakePluginEvidence(r, name, map[string]any{"input": body, "rate": cfg.WorkerWakesPerMinute, "burst": cfg.WorkerWakeBurst})
	return cfg
}

func wakePluginNoRate(t *testing.T) {
	r := wakePluginRig(t, "no-rate")
	noKey := wakePluginConfig(r, "no-key-config.json", "")
	r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = noKey.WorkerWakesPerMinute, noKey.WorkerWakeBurst
	model := newWakePluginModel(t, "wake-wave")
	wakePluginProfiles(r, r.home, r.profile, model)
	overlay := wakePluginOverlay(r, model)
	r.rt.overlays = func(claim.Token) []string { return []string{overlay} }
	var tokens []claim.Token
	for i := 1; i <= 10; i++ {
		key := fmt.Sprintf("%s-%d", r.cfg.Project, i)
		tokens = append(tokens, r.token(key, claim.RoleImplementer))
		r.seed(rigSeed{issue: key, phase: phase.Implementing, role: claim.RoleImplementer, task: "WAKE-WAVE-" + key})
	}
	r.boot()
	r.step("ten-real-due-wakes-run-unpaced-in-one-minute", func() {
		for _, token := range tokens {
			wakePluginQuiet(r, token)
			pane := r.rt.current(token)
			if pane == nil || !pane.running() || !slices.Contains(pane.cmd.Args, "worker-shim") {
				r.fails("real-worker", "%s has no running real worker-shim: %+v", token, pane)
			}
			if _, ok := model.requestCarryingAfter(time.Time{}, "WAKE-WAVE-"+r.claim(token).Issue); !ok {
				r.fails("actual-wave-model-request", "%s's seed task never reached the real OMP model endpoint", token)
			}
		}
		wakePluginUnpaced(r, tokens, 0)
	})
	r.step("http-pause-stops-real-workers-and-resume-reconciles-held-rows", func() {
		before := map[claim.Token]*localPane{}
		for _, token := range tokens {
			before[token] = r.rt.current(token)
		}
		status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "live wake proof"}, true)
		if status != http.StatusOK {
			r.fails("http-pause", "%d %s", status, body)
		}
		wakePluginEvidence(r, "pause.json", json.RawMessage(body))
		wakePluginAwait(r, "real-processes-stopped", paneReady, func() bool {
			for _, token := range tokens {
				if before[token].running() || r.claim(token).State != string(api.ClaimQueued) {
					return false
				}
			}
			state := r.d.state()
			return state.Paused != nil && len(state.Paused.WaitsOn) == 0
		})
		for _, token := range tokens {
			// The listener's real no-holder report is the wake input.
			wakePluginPublish(r, token, "PAUSED-WAKE-"+string(token), false)
		}
		// A worker's message while its session is ended starts nothing: the report marks its claim
		// (workflow's listenerWake, markMessage), Envoy keeps the message, and the resume starts
		// the queued owner of each open step (workflow's projectResumed). Only a root architect's
		// ended session is woken by a message (sessionWake). So the pause holds no start of these
		// claims, and each claim carries the mark of its message.
		wakePluginAwait(r, "every-message-marks-its-claim", time.Minute, func() bool {
			for _, token := range tokens {
				var marked bool
				if err := r.st.Pool().QueryRow(context.Background(), `select message_mark_at is not null from claims where token = $1`,
					string(token)).Scan(&marked); err != nil {
					r.fails("message-mark-read", "%s: %v", token, err)
				}
				if !marked {
					return false
				}
			}
			return true
		})
		var held []api.PauseHeldView
		if state := r.d.state(); state.Paused != nil {
			held = state.Paused.Held
		}
		for _, row := range held {
			if slices.Contains(tokens, row.Claim) {
				r.fails("no-held-worker-start", "the pause holds row %d (%s) for %s, want no start of a worker its message reached", row.ID, row.Kind, row.Claim)
			}
		}
		wakePluginEvidence(r, "held-rows.json", held)
		mark := r.daemon.count()
		status, body = r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
		var resumed api.ProjectResumeResponse
		if status != http.StatusOK || json.Unmarshal(body, &resumed) != nil || resumed.Released != len(held) {
			r.fails("released-count", "resume = %d %s; held %d rows", status, body, len(held))
		}
		wakePluginEvidence(r, "resume.json", json.RawMessage(body))
		for _, token := range tokens {
			wakePluginAwait(r, "real-worker-resumed", paneReady, func() bool {
				pane := r.rt.current(token)
				return pane != nil && pane != before[token] && pane.running() && r.claim(token).Generation > before[token].spec.Generation
			})
			wakePluginQuiet(r, token)
		}
		released := wakePluginLines(r, mark, "pause: a held row released")
		if len(released) != len(held) {
			r.fails("released-row-ledger", "%d release lines, want %d held rows: %+v", len(released), len(held), released)
		}
		for _, row := range held {
			if !slices.ContainsFunc(released, func(line loggedRecord) bool { return line.Attrs["row"] == float64(row.ID) }) {
				r.fails("released-row-id", "held row %d missing from %+v", row.ID, released)
			}
		}
		// The resume itself starts each worker: one start of the queued owner of its issue's
		// phase (workflow's projectResumed, startQueuedOwners), not a released wake.
		starts := append(wakePluginLines(r, mark, "workflow: the resume starts a queued claim that owns its issue's phase"),
			wakePluginLines(r, mark, "workflow: the resume starts a queued claim behind the entry its run names on that entry's work")...)
		for _, token := range tokens {
			issue := r.claim(token).Issue
			if n := len(slices.DeleteFunc(slices.Clone(starts), func(line loggedRecord) bool {
				return line.Attrs["issue"] != issue || line.Attrs["role"] != string(claim.RoleImplementer)
			})); n != 1 {
				r.fails("resume-starts-owner", "the resume logged %d starts of %s's implementer, want 1: %+v", n, issue, starts)
			}
		}
		wakePluginUnpaced(r, tokens, mark)
		if r.d.state().Paused != nil {
			r.fails("pause-ended", "the state still lists an open pause")
		}
	})
}

// wakePluginRateZeroPause pauses and resumes a daemon whose file sets the rate to 0, on a rig
// of its own with no claim, so no step of another case decides whether the pause is reached.
func wakePluginRateZeroPause(t *testing.T) {
	r := wakePluginRig(t, "rate-zero-pause")
	zero := wakePluginConfig(r, "rate-zero-config.json", "worker_wakes_per_minute: 0\n")
	r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = zero.WorkerWakesPerMinute, zero.WorkerWakeBurst
	r.boot()
	r.step("explicit-rate-zero-holds-a-pause", func() {
		status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "rate zero pause"}, true)
		wakePluginEvidence(r, "rate-zero-pause.json", map[string]any{"rate": r.cfg.WorkerWakesPerMinute, "status": status, "answer": string(body)})
		if status != http.StatusOK {
			r.fails("rate-zero-pause", "pause at worker_wakes_per_minute 0 = %d %s, want 200", status, body)
		}
		wakePluginAwait(r, "rate-zero-pause-stands", time.Minute, func() bool { return r.d.state().Paused != nil })
		status, body = r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
		wakePluginEvidence(r, "rate-zero-resume.json", map[string]any{"status": status, "answer": string(body)})
		if status != http.StatusOK {
			r.fails("rate-zero-resume", "resume = %d %s, want 200", status, body)
		}
		wakePluginAwait(r, "rate-zero-pause-ended", time.Minute, func() bool { return r.d.state().Paused == nil })
	})
}

func wakePluginUnpaced(r *rig, tokens []claim.Token, mark int) {
	r.t.Helper()
	var first, last time.Time
	var evidence []map[string]any
	for _, token := range tokens {
		var lines []loggedRecord
		for _, line := range wakePluginLines(r, mark, wakePluginRan) {
			if line.Attrs["claim"] == string(token) {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 {
			r.fails("one-due-wake", "%s has %d wake lines: %+v", token, len(lines), lines)
		}
		line := lines[0]
		evidence = append(evidence, map[string]any{"at": line.at, "fields": line.Attrs})
		if first.IsZero() || line.at.Before(first) {
			first = line.at
		}
		if last.IsZero() || line.at.After(last) {
			last = line.at
		}
		if line.Attrs["paced"] != false || line.Attrs["waited"] != false || line.Attrs["rate"] != float64(0) {
			r.fails("unpaced-no-rate-wait", "%s: %+v", token, line.Attrs)
		}
	}
	wakePluginEvidence(r, fmt.Sprintf("wave-%d.json", mark), evidence)
	if len(tokens) <= 8 || last.Sub(first) >= time.Minute {
		r.fails("more-than-eight-in-one-minute", "%d wakes span %s", len(tokens), last.Sub(first))
	}
	for _, line := range wakePluginLines(r, mark, "") {
		if strings.HasPrefix(line.Message, "supervise: this launch waits for its turn in the wake pacing") {
			r.fails("no-rate-wait", "%+v", line.Attrs)
		}
	}
	r.note("%d real wake launches span %s; every wake says paced=false, waited=false, rate=0", len(tokens), last.Sub(first))
}

// wakePluginOldTree checks the clean old plugin checkout the run names (wakePluginOldRootEnv) and
// answers its path, its revision and the plugin contract its source declares, which is below this
// daemon's.
func wakePluginOldTree(r *rig) (root, revision string, contract int) {
	r.t.Helper()
	root = os.Getenv(wakePluginOldRootEnv)
	if root == "" {
		r.fails("old-tree-input", "%s must name the clean old plugin checkout", wakePluginOldRootEnv)
	}
	revision = wakePluginCommand(r, root, "git", "rev-parse", "HEAD")
	if revision != wakePluginOldRevision {
		r.fails("old-source-revision", "%s is %s, want %s", root, revision, wakePluginOldRevision)
	}
	wakePluginCommand(r, root, "git", "diff", "--exit-code", "HEAD", "--", "packages", "scripts", "skills", "bun.lock", "package.json")
	contract, err := strconv.Atoi(wakePluginCommand(r, root, "bash", "scripts/daemon-contract.sh"))
	if err != nil || contract >= api.DaemonAPIVersion() {
		r.fails("genuine-older-contract", "old tree contract %d (%v), daemon %d", contract, err, api.DaemonAPIVersion())
	}
	return root, revision, contract
}

func wakePluginCutover(t *testing.T, v wakePluginVariant) {
	controller, background := v.controller, v.background
	r := wakePluginRig(t, fmt.Sprintf("cutover-%t-background-%t-register-%t", controller, background, v.register))
	oldRoot, oldRevision, oldContract := wakePluginOldTree(r)
	work := t.TempDir()
	oldHome, oldProfile := filepath.Join(work, "old-home"), "older-plugin"
	installProofPlugins(t, oldRoot, work, oldHome, oldProfile, r.omp)
	idleModel, workModel, controllerModel := newWakePluginModel(t, "wake-idle"), newWakePluginModel(t, "wake-working"), newWakePluginModel(t, "wake-controller")
	models := []*wakePluginModel{idleModel, workModel, controllerModel}
	idleKey, workingKey := r.cfg.Project+"-1", r.cfg.Project+"-2"
	idle, working, controllerToken := r.token(idleKey, claim.RoleImplementer), r.token(workingKey, claim.RoleImplementer), claim.ControllerToken(r.project)
	overlays := map[claim.Token]string{idle: wakePluginOverlay(r, idleModel), working: wakePluginOverlay(r, workModel), controllerToken: wakePluginOverlay(r, controllerModel)}
	seeds := []rigSeed{{issue: idleKey, phase: phase.Implementing, role: claim.RoleImplementer, task: "OLD-IDLE-SEED"},
		{issue: workingKey, phase: phase.Implementing, role: claim.RoleImplementer, task: "OLD-WORKING-SEED"}}
	// The registration variant keeps a second idle session on the old plugin. Under one wake a
	// minute, a build that relaunches idle sessions at boot leaves one of the two waiting, and
	// that build's answer to a waiting stale session's calls is read.
	var idle2 claim.Token
	var idle2Model *wakePluginModel
	if v.register {
		idle2Key := r.cfg.Project + "-3"
		idle2, idle2Model = r.token(idle2Key, claim.RoleImplementer), newWakePluginModel(t, "wake-idle-two")
		models = append(models, idle2Model)
		overlays[idle2] = wakePluginOverlay(r, idle2Model)
		seeds = append(seeds, rigSeed{issue: idle2Key, phase: phase.Implementing, role: claim.RoleImplementer, task: "OLD-IDLE-TWO-SEED"})
	}
	// The managed-controller variant also adopts a worker that has registered and is not yet
	// ready: the observing proxy holds its genuine old plugin's `claims/ready` until after the
	// new-contract boot, so the stop and the adoption both find it registered (v-wake-refresh:
	// an idle managed controller, an idle worker, a registered worker and a worker in a turn,
	// each on an older plugin, in one boot).
	var registered claim.Token
	if controller {
		registeredKey := r.cfg.Project + "-4"
		registeredModel := newWakePluginModel(t, "wake-registered")
		registered = r.token(registeredKey, claim.RoleImplementer)
		models = append(models, registeredModel)
		overlays[registered] = wakePluginOverlay(r, registeredModel)
		seeds = append(seeds, rigSeed{issue: registeredKey, phase: phase.Implementing, role: claim.RoleImplementer, task: "OLD-REGISTERED-SEED"})
	}
	wakePluginProfiles(r, r.home, r.profile, models...)
	wakePluginProfiles(r, oldHome, oldProfile, models...)
	r.rt.overlays = func(token claim.Token) []string { return []string{overlays[token]} }
	var profileMu sync.Mutex
	oldLaunches := true
	// oldNext is one claim whose next launch alone takes the old bundles again.
	var oldNext claim.Token
	r.rt.claimEnvironment = func(token claim.Token) []string {
		profileMu.Lock()
		defer profileMu.Unlock()
		if oldLaunches || token == oldNext {
			if token == oldNext {
				oldNext = ""
			}
			return []string{"HOME=" + oldHome, "OMP_PROFILE=" + oldProfile}
		}
		return nil
	}
	observer := newWakePluginHTTP(t, r.cfg.DaemonURL)
	r.rt.daemonURL = observer.url
	if controller {
		observer.holdReady(registered)
	}
	r.seed(seeds...)
	if controller {
		r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	} else {
		r.cfg.ControllerLaunch = config.ControllerLaunchOperator
	}
	noKey := wakePluginConfig(r, "cutover-no-key-config.json", "")
	r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = noKey.WorkerWakesPerMinute, noKey.WorkerWakeBurst
	if v.register {
		r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 8, 1
	}
	// With no relaunch source the production degraded mode accepts the old
	// registration unchanged. This is fixture bootstrap, not an older daemon.
	r.cfg.Runtime.Kubernetes.Plugins = nil
	r.boot()
	wakePluginQuiet(r, idle)
	wakePluginQuiet(r, working)
	wakePluginReadBuild(r, idle, idleModel, oldContract, "BOOTSTRAP-IDLE")
	wakePluginReadBuild(r, working, workModel, oldContract, "BOOTSTRAP-WORKING")
	stales := []claim.Token{idle, working}
	if v.register {
		wakePluginQuiet(r, idle2)
		wakePluginReadBuild(r, idle2, idle2Model, oldContract, "BOOTSTRAP-IDLE-TWO")
		stales = append(stales, idle2)
	}
	if controller {
		r.awaitReady(controllerToken)
		wakePluginReadBuild(r, controllerToken, controllerModel, oldContract, "BOOTSTRAP-CONTROLLER")
	}
	if controller {
		wakePluginAwait(r, "registered-worker-ready-held", time.Minute, func() bool {
			pane := r.rt.current(registered)
			return observer.heldReadies(registered) > 0 && r.claim(registered).Session != "" && pane != nil && pane.running()
		})
		stales = append(stales, registered)
	}
	for _, token := range stales {
		c := r.claim(token)
		if c.PluginContract != oldContract || !observer.servedSince(time.Time{}, c.Session, "/legion/v1/claims/register", oldContract) {
			r.fails("unchanged-old-registration", "%s did not register with its genuine old contract %d: %+v", token, oldContract, c)
		}
	}
	r.note("bootstrap only: actual bundles from %s, contract %d, registered unchanged under Plugins=nil; read_build was executed inside each old process; no claim contract was rewritten", oldRevision, oldContract)
	wakePluginEvidence(r, "bootstrap.json", map[string]any{"source": oldRoot, "revision": oldRevision, "oldContract": oldContract,
		"daemonContract": api.DaemonAPIVersion(), "oldHome": oldHome, "oldProfile": oldProfile, "replacementHome": r.home, "replacementProfile": r.profile,
		"mode": "production degraded mode, Plugins=nil; no registration or durable-contract rewrite", "http": observer.snapshot()})
	busyMarker := "OLD-WORKING-HELD-" + randomSuffix(t)
	held := workModel.holdPrompt(busyMarker)
	defer held.let()
	wakePluginDeliver(r, working, busyMarker)
	wakePluginHeld(r, held)
	if request, ok := workModel.requestCarryingAfter(time.Time{}, busyMarker); ok {
		wakePluginEvidence(r, "working-held-model-request.json", json.RawMessage(request.body))
	} else {
		r.fails("held-request-evidence", "the held working turn has no captured model request")
	}
	wakePluginAwait(r, "real-old-turn-is-working", time.Minute, func() bool { return wakePluginInTurn(r.claim(working)) })
	oldIdle, oldWorking := r.rt.current(idle), r.rt.current(working)
	idleBefore, workingBefore := r.claim(idle), r.claim(working)
	idles := map[claim.Token]*localPane{idle: oldIdle}
	if v.register {
		idles[idle2] = r.rt.current(idle2)
	}
	sessions := map[claim.Token]string{}
	for token := range idles {
		sessions[token] = r.claim(token).Session
	}
	var oldController, oldRegistered *localPane
	var controllerBefore, registeredBefore api.OperatorClaim
	if controller {
		oldController = r.rt.current(controllerToken)
		controllerBefore = r.claim(controllerToken)
		oldRegistered = r.rt.current(registered)
		registeredBefore = r.claim(registered)
	}
	// adoptedKept says whether every adopted session but the working one still runs on the process,
	// session and launch generation it had at the stop, with no boot relaunch decided since mark: the
	// idle workers, and the managed controller and the registered worker where the variant has them.
	adoptedKept := func(mark int) bool {
		for token, pane := range idles {
			c := r.claim(token)
			if !pane.running() || r.rt.current(token) != pane || c.Session != sessions[token] || c.PluginContract != oldContract {
				return false
			}
		}
		if controller {
			for _, kept := range []struct {
				token  claim.Token
				pane   *localPane
				before api.OperatorClaim
			}{{controllerToken, oldController, controllerBefore}, {registered, oldRegistered, registeredBefore}} {
				c := r.claim(kept.token)
				if !kept.pane.running() || r.rt.current(kept.token) != kept.pane || c.Generation != kept.before.Generation ||
					c.Session != kept.before.Session || c.PluginContract != oldContract || wakePluginRelaunchDecided(r, mark, kept.token, "boot") {
					return false
				}
			}
		}
		return r.claim(idle).Generation == idleBefore.Generation
	}
	r.d.stop()
	profileMu.Lock()
	oldLaunches = false
	profileMu.Unlock()
	r.cfg.Runtime.Kubernetes.Plugins = wakePluginCurrentSources(r)
	if v.register {
		r.cfg.WorkerWakesPerMinute = 1
	}
	mark := r.daemon.count()
	measured := time.Now()
	r.boot()
	r.step("new-contract-boot-keeps-idle-and-working-processes", func() {
		if !controller && len(r.rt.LaunchesOf(controllerToken)) != 0 {
			r.fails("no-controller-boot", "the operator-configured boot launched a controller")
		}
		wakePluginStable(r, "idle-process-session-generation-preserved", 2*localObserveInterval, func() bool {
			_, prompted := idleModel.firstTurnAfter(measured)
			return adoptedKept(mark) && !prompted && (controller || len(r.rt.LaunchesOf(controllerToken)) == 0)
		})
		if !oldWorking.running() || r.rt.current(working) != oldWorking || r.claim(working).Generation != workingBefore.Generation || !wakePluginInTurn(r.claim(working)) {
			r.fails("working-turn-not-cut", "the held real old-model request did not retain its old process/generation")
		}
		if controller {
			wakePluginReadBuild(r, controllerToken, controllerModel, oldContract, "ADOPTED-CONTROLLER")
		}
		boot := map[string]any{"began": measured, "idlePid": oldIdle.pid, "workingPid": oldWorking.pid,
			"idle": r.claim(idle), "working": r.claim(working), "enabledPluginSource": r.cfg.Runtime.Kubernetes.Plugins, "logs": wakePluginLogEvidence(r, mark)}
		if controller {
			boot["registered"], boot["registeredPid"] = r.claim(registered), oldRegistered.pid
		}
		wakePluginEvidence(r, "measured-boot.json", boot)
	})
	if controller {
		r.step("registered-old-worker-completes-its-start-on-its-process", func() {
			// The registration the old daemon took is adopted: the old process's held ready now
			// reaches the new daemon, which takes it on the same process and launch generation.
			observer.releaseReady(registered)
			wakePluginAwait(r, "registered-worker-ready-on-its-process", time.Minute, func() bool {
				c := r.claim(registered)
				return c.State == string(api.ClaimRunning) && oldRegistered.running() && r.rt.current(registered) == oldRegistered &&
					c.Generation == registeredBefore.Generation && c.Session == registeredBefore.Session && c.PluginContract == oldContract
			})
			if !slices.ContainsFunc(observer.callsSince(measured, registeredBefore.Session), func(call wakePluginHTTPCall) bool {
				return call.Route == "/legion/v1/claims/ready" && call.Status >= 200 && call.Status < 300
			}) {
				r.fails("registered-ready-served", "the new daemon did not take %s's held ready: %+v", registered, observer.callsSince(measured, registeredBefore.Session))
			}
			wakePluginEvidence(r, "registered-after-ready.json", map[string]any{"before": registeredBefore, "after": r.claim(registered), "pid": oldRegistered.pid,
				"calls": observer.callsSince(time.Time{}, registeredBefore.Session)})
		})
	}
	if v.register {
		r.step("a-stale-idle-sessions-calls-are-served-right-after-the-boot", func() {
			// A build that relaunches idle sessions at boot runs one relaunch at once and leaves
			// the other waiting its turn; the session no wake has run for is the stale one.
			for _, token := range []claim.Token{idle2, idle} {
				ran := slices.ContainsFunc(wakePluginLines(r, mark, wakePluginRan), func(line loggedRecord) bool { return line.Attrs["claim"] == string(token) })
				if pane := idles[token]; !ran && pane.running() && r.rt.current(token) == pane {
					model := map[claim.Token]*wakePluginModel{idle: idleModel, idle2: idle2Model}[token]
					wakePluginIdleActivity(r, observer, token, model, sessions[token], pane, oldContract, "stale-idle-activity")
					wakePluginOldCalls(r, observer, token, model, sessions[token], pane, oldContract, "stale-idle-calls")
					return
				}
			}
			r.fails("a-stale-idle-session", "no idle session still runs its old process with no wake run after the boot")
		})
	}
	r.step("finished-old-worker-turn-does-not-raise-a-launch", func() {
		held.let()
		wakePluginQuiet(r, working)
		wakePluginStable(r, "finished-worker-process-session-generation-preserved", 2*localObserveInterval, func() bool {
			c := r.claim(working)
			return oldWorking.running() && r.rt.current(working) == oldWorking && c.Generation == workingBefore.Generation &&
				c.Session == workingBefore.Session && c.PluginContract == oldContract && !wakePluginInTurn(c) && c.Pending == nil
		})
		wakePluginReadBuild(r, working, workModel, oldContract, "ADOPTED-WORKER-AFTER-TURN")
		wakePluginStable(r, "adopted-processes-kept-after-the-turn", 2*localObserveInterval, func() bool { return adoptedKept(mark) })
	})
	r.step("idle-old-plugin-calls-are-served-before-its-next-task", func() {
		wakePluginOldCalls(r, observer, idle, idleModel, idleBefore.Session, oldIdle, oldContract, "old-caller")
	})
	if v.register {
		r.step("a-marked-attempt-that-registers-below-its-floor-is-accepted-once", func() {
			wakePluginStaleRegistration(r, observer, idle, idleModel, idleBefore.Session, oldIdle, oldContract, func() {
				profileMu.Lock()
				defer profileMu.Unlock()
				oldNext = idle
			})
		})
		return
	}
	r.step("next-task-first-real-model-message-holds-record-then-task", func() {
		var job *wakePluginOwnedProcess
		if background {
			job = wakePluginStartBackground(r, idle, idleModel)
		}
		beforeActivity := wakePluginRestingActivity(r, idle, background)
		wakePluginEvidence(r, "before-task-activity.json", beforeActivity)
		if job != nil {
			ticks, running, err := startTicks(job.PID)
			if err != nil || !running || ticks != job.Ticks {
				r.fails("background-hold-still-live-before-task", "owned pid %d: ticks=%d running=%t error=%v", job.PID, ticks, running, err)
			}
		}
		task := "UNIQUE-CURRENT-TASK-" + randomSuffix(t)
		call := idleModel.arm(task, map[string]any{"op": "read_build", "i": "Reading replacement plugin"}, false)
		boundary := time.Now()
		wakePluginQueueMarked(r, idle, task)
		var first wakePluginRequest
		wakePluginAwait(r, "first-replacement-model-request", paneReady, func() bool {
			var ok bool
			first, ok = idleModel.firstTurnAfter(boundary)
			return ok
		})
		wakePluginEvidence(r, "first-replacement-model-request.json", json.RawMessage(first.body))
		// Inspect only the newly appended user messages, never the old history.
		var request messagesRequest
		if err := json.Unmarshal([]byte(first.body), &request); err != nil {
			r.fails("first-request-json", "%v", err)
		}
		start := 0
		for i, message := range request.Messages {
			if message.Role == "assistant" {
				start = i + 1
			}
		}
		var newUsers []string
		for _, message := range request.Messages[start:] {
			if message.Role == "user" && !isDateCwdReminder(message.Content) {
				newUsers = append(newUsers, blocksText(contentBlocks(message.Content)))
			}
		}
		var recordText string
		for _, text := range newUsers {
			taskAt := strings.Index(text, task)
			if taskAt >= 0 {
				recordText = text[:taskAt]
				break
			}
		}
		wakePluginBuildResult(r, call.awaitResult(r.t, time.Minute), api.DaemonAPIVersion(), "replacement-read-build.json")
		wakePluginAwait(r, "old-process-ended-new-generation-registered", paneReady, func() bool {
			c := r.claim(idle)
			return !oldIdle.running() && r.rt.current(idle) != oldIdle && c.Generation > idleBefore.Generation && c.Session == idleBefore.Session && c.PluginContract == api.DaemonAPIVersion() && observer.servedSince(boundary, c.Session, "/legion/v1/claims/register", api.DaemonAPIVersion())
		})
		ended, err := readEndedWork(r.st, idle)
		wakePluginEvidence(r, "replacement.json", map[string]any{"claim": r.claim(idle), "ended": ended, "endedReadError": fmt.Sprint(err),
			"beforeActivity": beforeActivity, "firstNewUsers": newUsers, "http": observer.snapshot(), "logs": wakePluginLogEvidence(r, mark)})
		wantKinds := []string(nil)
		if background {
			wantKinds = []string{"async-job"}
		}
		recordOK := err == nil && ended.Cause == wakePluginCause && ended.Generation == idleBefore.Generation &&
			!ended.Turn && !ended.TaskTurn && ended.Reported && ended.Background == background && slices.Equal(ended.Kinds, wantKinds) &&
			!ended.At.Before(boundary) && !ended.At.After(first.at) && ended.Told
		if !recordOK {
			r.t.Errorf("durable-relaunch-record: ended=%+v error=%v; before task %+v, want cause=%q generation=%d turn=false taskTurn=false reported=true background=%t kinds=%v and a told record dated between task and first model request",
				ended, err, beforeActivity, wakePluginCause, idleBefore.Generation, background, wantKinds)
		}
		messageOK := strings.Contains(recordText, "Your previous process ended because "+wakePluginCause+".") &&
			strings.Contains(recordText, "You were not in a turn then.") && strings.Contains(recordText, "Then continue the task.") &&
			!strings.Contains(recordText, "The turn you were in was interrupted.") && !strings.Contains(recordText, "The daemon has no report")
		if background {
			messageOK = messageOK && strings.Contains(recordText, "Each background job that you started stopped with that process.")
		} else {
			messageOK = messageOK && !strings.Contains(recordText, "Each background job")
		}
		if !messageOK {
			r.fails("record-and-task-in-first-same-new-user-message", "the relaunched session's first turn request's new user messages: %q; ended=%+v", newUsers, ended)
		}
		if !recordOK {
			r.fails("durable-relaunch-record", "the first prompt did not carry the independently observed ended-work facts")
		}
		if job != nil {
			wakePluginAwait(r, "exact-owned-background-job-ended-with-old-process", 10*time.Second, func() bool {
				ticks, running, err := startTicks(job.PID)
				if err != nil {
					r.fails("read-background-process", "%v", err)
				}
				return !running || ticks != job.Ticks
			})
		}
	})
}

// The same driver runs against the pre-change daemon, which served raw states.
func wakePluginInTurn(c api.OperatorClaim) bool {
	return c.State == "working" || (c.State == "running" && c.LastTurnStart != nil &&
		(c.LastTurnEnd == nil || c.LastTurnEnd.Before(*c.LastTurnStart)))
}

func wakePluginBetweenTurns(c api.OperatorClaim) bool {
	return c.State == "ready" || c.State == "idle" || (c.State == "running" && !wakePluginInTurn(c))
}

type wakePluginActivity struct {
	Generation        uint64
	At, LastTurnStart time.Time
	Background        bool
	Kinds             []string
}

func wakePluginRestingActivity(r *rig, token claim.Token, background bool) wakePluginActivity {
	r.t.Helper()
	var activity wakePluginActivity
	wakePluginAwait(r, "real-idle-activity-covers-last-turn", time.Minute, func() bool {
		c := r.claim(token)
		if c.Pending != nil || !wakePluginBetweenTurns(c) || c.LastTurnStart == nil {
			return false
		}
		report, known, err := r.st.ClaimActivity(context.Background(), token, c.Generation)
		if err != nil {
			r.fails("read-real-idle-activity", "%v", err)
		}
		wantKinds := []string(nil)
		if background {
			wantKinds = []string{"async-job"}
		}
		if !known || report.At.Before(*c.LastTurnStart) || report.Background != background || !slices.Equal(report.Kinds, wantKinds) {
			return false
		}
		activity = wakePluginActivity{Generation: c.Generation, At: report.At, LastTurnStart: *c.LastTurnStart, Background: report.Background, Kinds: report.Kinds}
		return true
	})
	return activity
}

type wakePluginOwnedProcess struct {
	PID   int
	Ticks uint64
}

func wakePluginStartBackground(r *rig, token claim.Token, model *wakePluginModel) *wakePluginOwnedProcess {
	r.t.Helper()
	dir := r.t.TempDir()
	fifo, pidFile := filepath.Join(dir, "job.fifo"), filepath.Join(dir, "job.pid")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		r.fails("background-fifo", "%v", err)
	}
	// The FIFO has no writer. This real async job cannot finish merely because
	// the proof is slow, and its recorded pid/start ticks bound the cleanup.
	command := "printf '%s\\n' \"$$\" > " + shellprefix.Word(pidFile) + "; IFS= read -r held < " + shellprefix.Word(fifo)
	marker := "REAL-OLD-BACKGROUND-" + randomSuffix(r.t)
	model.callBash(marker, "sh -c "+shellprefix.Word(command))
	wakePluginPublish(r, token, marker, true)
	var job wakePluginOwnedProcess
	wakePluginAwait(r, "actual-old-plugin-starts-owned-background-job", time.Minute, func() bool {
		body, err := os.ReadFile(pidFile)
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		if err != nil {
			r.fails("background-pid-file", "%v", err)
		}
		job.PID, err = strconv.Atoi(strings.TrimSpace(string(body)))
		if err != nil || job.PID <= 0 {
			return false
		}
		var running bool
		job.Ticks, running, err = startTicks(job.PID)
		if err != nil {
			r.fails("background-start-ticks", "%v", err)
		}
		return running
	})
	root, pid, ticks := r.root, job.PID, job.Ticks
	root.Cleanup(func() {
		current, running, err := startTicks(pid)
		if err != nil {
			root.Errorf("read owned background process %d: %v", pid, err)
			return
		}
		if running && current == ticks {
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				root.Errorf("end owned background process %d: %v", pid, err)
			}
		}
	})
	wakePluginQuiet(r, token)
	wakePluginRestingActivity(r, token, true)
	wakePluginEvidence(r, "real-background-job.json", map[string]any{"pid": job.PID, "startTicks": job.Ticks, "fifo": fifo, "marker": marker})
	return &job
}

// wakePluginOldCalls has token's loaded old plugin take a message turn and reads the daemon's
// answers to that turn's activity, owed and turn-outcome calls at the old contract. The calls
// that follow the turn's end can come after the daemon reads the claim idle again, so the answers
// are read once the calls stop, and every one of them must be served.
func wakePluginOldCalls(r *rig, observer *wakePluginHTTP, token claim.Token, model *wakePluginModel, session string, pane *localPane, oldContract int, evidence string) {
	r.t.Helper()
	marker := "OLD-SURFACE-" + randomSuffix(r.t)
	call := model.arm(marker, map[string]any{"op": "read_build", "i": "Reading loaded old plugin"}, false)
	model.finishWithoutWaiting(marker)
	since := time.Now()
	wakePluginPublish(r, token, marker, true)
	routes := []string{"/legion/v1/claims/activity", "/legion/v1/claims/owed", "/legion/v1/claims/turn-outcome"}
	answered := func() bool {
		for _, route := range routes {
			if !slices.ContainsFunc(observer.callsSince(since, session), func(c wakePluginHTTPCall) bool { return c.Route == route }) {
				return false
			}
		}
		return true
	}
	// The calls are kept and judged before the turn's own tool result is awaited, so a build that
	// refuses them is shown refusing them even where the refused process never finishes its turn.
	testwait.Holds(time.Minute, 50*time.Millisecond, answered)
	seen, settled := len(observer.callsSince(since, session)), time.Now()
	testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
		if n := len(observer.callsSince(since, session)); n != seen {
			seen, settled = n, time.Now()
		}
		return time.Since(settled) >= 2*time.Second
	})
	calls := observer.callsSince(since, session)
	wakePluginEvidence(r, evidence+".json", map[string]any{"claim": token, "session": session, "calls": calls})
	for _, route := range routes {
		if !observer.servedSince(since, session, route, oldContract) {
			r.fails("old-activity-owed-and-turn-outcome-served", "%s's %s at contract %d was not served; its calls: %+v", token, route, oldContract, calls)
		}
	}
	for _, c := range calls {
		if c.Status < 200 || c.Status >= 300 {
			r.fails("old-activity-owed-and-turn-outcome-served", "%s's %s at contract %d was answered %d %s; its calls: %+v", token, c.Route, c.Contract, c.Status, c.Body, calls)
		}
	}
	result := call.awaitResult(r.t, time.Minute)
	wakePluginBuildResult(r, result, oldContract, evidence+"-build.json")
	if !pane.running() || r.rt.current(token) != pane || r.claim(token).PluginContract != oldContract {
		r.fails("still-real-old-plugin", "the message/call path replaced %s's old worker before its task", token)
	}
	wakePluginQuiet(r, token)
}

// wakePluginIdleActivity has token's loaded old plugin start an owned job that outlives the
// message turn that starts it, and keeps the plugin's own activity report that says the job
// runs and reaches the daemon after the daemon recorded that turn's end. The claim is read all
// along: the last read that ended before the report reached the daemon shows the claim idle on
// its old process with the message turn ended, and the first read that began after the answer
// shows the same process, session, generation and turn, so the daemon read the claim idle when
// it answered. The job's end starts a turn of its own, since Oh My Pi hands the session the
// job's result, and the helper waits that turn out before it returns.
func wakePluginIdleActivity(r *rig, observer *wakePluginHTTP, token claim.Token, model *wakePluginModel, session string, pane *localPane, oldContract int, evidence string) {
	r.t.Helper()
	const job = "sleep 12"
	marker := "OLD-IDLE-JOB-" + randomSuffix(r.t)
	model.callBash(marker, job)
	since := time.Now()
	wakePluginPublish(r, token, marker, true)
	turnEnded := func(c api.OperatorClaim) bool {
		return wakePluginBetweenTurns(c) && pane.running() && r.rt.current(token) == pane && c.Session == session && c.PluginContract == oldContract &&
			c.LastTurnStart != nil && c.LastTurnStart.After(since) && c.LastTurnEnd != nil && !c.LastTurnEnd.Before(*c.LastTurnStart)
	}
	activity := func(after time.Time, running bool) (wakePluginHTTPCall, bool) {
		for _, c := range observer.callsSince(after, session) {
			if c.Route == "/legion/v1/claims/activity" && c.Activity != nil && c.Activity.Running == running && c.Received.After(after) {
				return c, true
			}
		}
		return wakePluginHTTPCall{}, false
	}
	var reads []wakePluginClaimRead
	var idleAt time.Time
	var report wakePluginHTTPCall
	answered := testwait.Holds(time.Minute, 25*time.Millisecond, func() bool {
		read := wakePluginClaimRead{Began: time.Now(), Claim: r.claim(token)}
		read.Ended = time.Now()
		reads = append(reads, read)
		if idleAt.IsZero() {
			if turnEnded(read.Claim) {
				idleAt = read.Ended
			}
			return false
		}
		var sent bool
		report, sent = activity(idleAt, true)
		return sent && read.Began.After(report.At)
	})
	var before, after wakePluginClaimRead
	for _, read := range reads {
		if answered && read.Ended.Before(report.Received) {
			before = read
		}
		if answered && after.Began.IsZero() && read.Began.After(report.At) {
			after = read
		}
	}
	wakePluginEvidence(r, evidence+".json", map[string]any{"claim": token, "session": session, "job": job,
		"trigger": "the old plugin's own activity report that its job runs, sent after the daemon recorded its message turn's end",
		"before":  before, "report": report, "after": after, "calls": observer.callsSince(since, session),
		"turns": model.turnsCarrying(since, marker)})
	if !answered {
		r.fails("old-plugin-reports-its-running-job-while-idle", "%s's old plugin sent no activity report of its running job after the daemon read its message turn ended (idle from %v); its calls: %+v",
			token, idleAt, observer.callsSince(since, session))
	}
	if !turnEnded(before.Claim) || !turnEnded(after.Claim) || after.Claim.Generation != before.Claim.Generation ||
		!sameMoment(after.Claim.LastTurnStart, before.Claim.LastTurnStart) || !sameMoment(after.Claim.LastTurnEnd, before.Claim.LastTurnEnd) {
		r.fails("activity-sent-while-idle", "a turn or a relaunch came between the reads around %s's report: before %+v, after %+v", token, before, after)
	}
	if report.Status < 200 || report.Status >= 300 {
		r.fails("idle-old-activity-served", "%s's activity report at contract %d, sent while the daemon read it idle, was answered %d %s", token, report.Contract, report.Status, report.Body)
	}
	if !testwait.Holds(time.Minute, 50*time.Millisecond, func() bool { _, ended := activity(report.At, false); return ended }) {
		r.fails("owned-job-ended", "%s's old plugin reported no end of its job %q; its calls: %+v", token, job, observer.callsSince(since, session))
	}
	wakePluginQuiet(r, token)
	// Every call of the step is judged once the job's own turn has ended: the message turn's, the
	// running-job report's and the job end's alike.
	calls := observer.callsSince(since, session)
	wakePluginEvidence(r, evidence+"-calls.json", map[string]any{"claim": token, "session": session, "calls": calls})
	for _, c := range calls {
		if c.Status < 200 || c.Status >= 300 {
			r.fails("every-idle-old-call-served", "%s's %s at contract %d was answered %d %s; its calls: %+v", token, c.Route, c.Contract, c.Status, c.Body, calls)
		}
	}
}

// wakePluginClaimRead is one read of a claim from the daemon, with when it began and ended.
type wakePluginClaimRead struct {
	Began time.Time         `json:"began"`
	Ended time.Time         `json:"ended"`
	Claim api.OperatorClaim `json:"claim"`
}

func sameMoment(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

// Make the next process of this marked claim load the same older bundles. Its registration stands
// (R43): the replacement keeps running on the older plugin, its claim records no failure, no
// second replacement starts, and the marked task stays owed and reaches no model. The ready logs
// the owed work with both contracts.
func wakePluginStaleRegistration(r *rig, observer *wakePluginHTTP, token claim.Token, model *wakePluginModel, session string, pane *localPane, oldContract int, armOld func()) {
	r.t.Helper()
	panesOf := func() []*localPane {
		var panes []*localPane
		for _, p := range r.rt.startedPanes() {
			if p.spec.Claim == token {
				panes = append(panes, p)
			}
		}
		return panes
	}
	mark, boundary, before := r.daemon.count(), time.Now(), len(panesOf())
	armOld()
	task := "MARKED-OLDER-REPLACEMENT-" + randomSuffix(r.t)
	wakePluginQueueMarked(r, token, task)
	var accepted wakePluginHTTPCall
	wakePluginAwait(r, "old-plugin-registration-answered-200", paneReady, func() bool {
		for _, call := range observer.callsSince(boundary, session) {
			if call.Route == "/legion/v1/claims/register" && call.Contract == oldContract && call.Status == http.StatusOK {
				accepted = call
				return true
			}
		}
		return false
	})
	// The line is spelled out rather than read from the supervise package, so a build that logs
	// another line, or refuses the registration instead, fails here.
	const owedLine = "supervise: the ready process cannot take the work it owes; the work stays owed"
	var owed []loggedRecord
	wakePluginAwait(r, "owed-work-line-names-both-contracts", paneReady, func() bool {
		owed = nil
		for _, line := range wakePluginLines(r, mark, owedLine) {
			if line.Attrs["claim"] == string(token) && fmt.Sprint(line.Attrs["registered"]) == fmt.Sprint(oldContract) &&
				fmt.Sprint(line.Attrs["required"]) == fmt.Sprint(api.DaemonAPIVersion()) {
				owed = append(owed, line)
			}
		}
		return len(owed) > 0
	})
	wakePluginStable(r, "one-accepted-replacement-keeps-the-task-owed", 2*localObserveInterval, func() bool {
		panes := panesOf()
		c := r.claim(token)
		return !pane.running() && len(panes) == before+1 && panes[before].running() && c.Locator != nil && c.Failure == nil &&
			c.PluginContract == oldContract && c.Pending != nil && c.Pending.Task == task && c.Pending.ConfirmedAt == nil &&
			len(model.turnsCarrying(boundary, task)) == 0
	})
	replacement := panesOf()[before]
	replacementLog, err := os.ReadFile(replacement.log)
	if err != nil {
		r.fails("accepted-replacement-log", "%v", err)
	}
	wakePluginEvidence(r, "stale-registration.json", map[string]any{"accepted": accepted, "owedLines": len(owed),
		"acceptedLaunch": map[string]any{"pid": replacement.pid, "generation": replacement.spec.Generation, "log": string(replacementLog)},
		"claim":          r.claim(token), "calls": observer.callsSince(boundary, session), "logs": wakePluginLogEvidence(r, mark)})
}

func wakePluginCatchUps(t *testing.T) {
	for _, rate := range []int{8, 0} {
		t.Run(fmt.Sprintf("restart-rate-%d", rate), func(t *testing.T) {
			r := wakePluginRig(t, fmt.Sprintf("catch-ups-%d", rate))
			model := newWakePluginModel(t, "wake-architect")
			wakePluginProfiles(r, r.home, r.profile, model)
			overlay := wakePluginOverlay(r, model)
			r.rt.overlays = func(claim.Token) []string { return []string{overlay} }
			key := r.cfg.Project + "-1"
			token := r.token(key, claim.RoleArchitect)
			r.seed(rigSeed{issue: key, phase: phase.Accepting, role: claim.RoleArchitect, task: "ARCHITECT-SEED"})
			r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 8, 1
			boot := func() {
				r.bootWith(func(o *overrides) { o.outboxSweep = 50 * time.Millisecond })
			}
			boot()
			wakePluginQuiet(r, token)
			var held wakePluginHeldCatchUp
			r.step("running-daemon-paces-and-holds-real-workflow-catch-up", func() {
				mark := r.daemon.count()
				warmStart := wakePluginArchitectStart(r, key)
				wakePluginAwait(r, "first-real-catch-up-consumes-pacing-turn", time.Minute, func() bool {
					for _, line := range wakePluginLines(r, mark, wakePluginRan) {
						if line.Attrs["claim"] == string(token) && line.Attrs["kind"] == "catch-up" && line.Attrs["rate"] == float64(8) && line.Attrs["paced"] == true {
							return true
						}
					}
					return false
				})
				queued := time.Now()
				start := wakePluginArchitectStart(r, key)
				wakePluginAwait(r, "actual-held-row-and-live-pacing-place", time.Minute, func() bool {
					var payload []byte
					err := r.st.Pool().QueryRow(context.Background(), `select id, created_at, next_at, payload from outbox
						where issue = $1 and id > $2 and kind = 'notice' and payload->>'kind' = 'catch-up'
						and next_at = $3 order by id limit 1`, key, start, record.CatchUpHeldAt).Scan(&held.ID, &held.CreatedAt, &held.NextAt, &payload)
					if errors.Is(err, pgx.ErrNoRows) {
						return false
					}
					if err != nil {
						r.fails("read-live-held-row", "%v", err)
					}
					if err := json.Unmarshal(payload, &held.Notice); err != nil {
						r.fails("decode-live-held-row", "%v", err)
					}
					if !held.Notice.PacedAt.Equal(record.CatchUpHeldAt) || held.Notice.PacedFrom.IsZero() || held.Notice.PacedFrom.Before(queued) || held.Notice.PacedFrom.After(time.Now()) {
						r.fails("genuine-workflow-hold-metadata", "untouched row %+v, queued at %s", held, queued)
					}
					held.Waiting = r.d.state().WakesWaiting
					for _, wake := range held.Waiting {
						if wake.Claim == token && wake.Issue == key && wake.Kind == "catch-up" {
							held.StartRow, held.ObservedAt = start, time.Now()
							return true
						}
					}
					return false
				})
				held.Process, held.Generation, held.Session = r.rt.current(token), r.claim(token).Generation, r.claim(token).Session
				wakePluginEvidence(r, "live-held-catch-up.json", map[string]any{"warmStart": warmStart, "start": held.StartRow, "row": held.ID,
					"queued": queued, "observed": held.ObservedAt, "createdAt": held.CreatedAt, "nextAt": held.NextAt,
					"payload": held.Notice, "liveWaiting": held.Waiting, "pid": held.Process.pid, "generation": held.Generation, "session": held.Session})
				r.d.stop()
				var stillHeld bool
				if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from outbox where id = $1 and next_at = $2)`,
					held.ID, record.CatchUpHeldAt).Scan(&stillHeld); err != nil || !stillHeld {
					r.fails("same-actual-held-row-survives-stop", "row %d held=%t error=%v", held.ID, stillHeld, err)
				}
			})
			if held.ID == 0 || held.Process == nil {
				t.Fatal("restore prerequisite: no actual live held catch-up row and real architect process were captured")
			}
			r.step(fmt.Sprintf("restore-held-catch-up-rate-%d", rate), func() {
				r.cfg.WorkerWakesPerMinute = rate
				mark, boundary := r.daemon.count(), time.Now()
				boot()
				wakePluginAwait(r, "daemon-started-after-restore", time.Minute, func() bool { return len(wakePluginLines(r, mark, "legion daemon started")) > 0 })
				restored, started := wakePluginLines(r, mark, wakePluginRestored), wakePluginLines(r, mark, "legion daemon started")
				heldFrom, parseErr := time.Time{}, errors.New("no single restore line")
				if len(restored) == 1 {
					heldFrom, parseErr = time.Parse("2006-01-02 15:04:05.999999999 -0700 MST", fmt.Sprint(restored[0].Attrs["heldFrom"]))
				}
				if len(restored) != 1 || restored[0].Attrs["row"] != float64(held.ID) || restored[0].Attrs["issue"] != key || parseErr != nil || !heldFrom.Equal(held.Notice.PacedFrom) || restored[0].at.After(started[0].at) {
					r.fails("startup-row-issue-heldFrom-before-started", "actual held row %d held from %s: restore %+v; started %+v", held.ID, held.Notice.PacedFrom, restored, started)
				}
				var ran loggedRecord
				wakePluginAwait(r, "same-restored-row-wake-ran", time.Minute, func() bool {
					for _, line := range wakePluginLines(r, mark, wakePluginRan) {
						if line.Attrs["row"] == float64(held.ID) && line.Attrs["claim"] == string(token) && line.Attrs["kind"] == "catch-up" {
							ran = line
							return true
						}
					}
					return false
				})
				if ran.Attrs["rate"] != float64(rate) || ran.Attrs["paced"] != (rate > 0) || (rate == 0 && ran.Attrs["waited"] != false) {
					r.fails("restored-rate", "%+v, want rate %d", ran.Attrs, rate)
				}
				var notice rigNotice
				var request wakePluginRequest
				wakePluginAwait(r, "actual-catch-up-reaches-architect-model", time.Minute, func() bool {
					for _, n := range r.noticesFor(held.Session, "catch-up") {
						if !n.at.Before(boundary) && n.reason != "" {
							if seen, ok := model.requestCarryingAfter(boundary, n.reason); ok {
								notice, request = n, seen
								return true
							}
						}
					}
					return false
				})
				c := r.claim(token)
				if !held.Process.running() || r.rt.current(token) != held.Process || c.Generation != held.Generation || c.Session != held.Session {
					r.fails("restored-notice-reaches-existing-real-architect", "architect changed process/session/generation: %+v", c)
				}
				wakePluginEvidence(r, "restored-catch-up.json", map[string]any{"row": held.ID, "heldFrom": held.Notice.PacedFrom,
					"restore": restored[0].Attrs, "ran": ran.Attrs, "notice": json.RawMessage(notice.data), "modelRequest": json.RawMessage(request.body)})
				wakePluginQuiet(r, token)
			})
		})
	}
}

type wakePluginHeldCatchUp struct {
	ID, StartRow                  int64
	CreatedAt, NextAt, ObservedAt time.Time
	Notice                        record.Notice
	Waiting                       []api.WakeWaiting
	Process                       *localPane
	Generation                    uint64
	Session                       string
}

func wakePluginArchitectStart(r *rig, key string) int64 {
	r.t.Helper()
	// Only the ordinary start input is queued here. The running daemon's outbox
	// applies its paced ready; the workflow and pacer alone write the catch-up.
	row, err := record.NewOutboxRow(key, record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleArchitect, Generation: 1}, time.Now())
	if err != nil {
		r.fails("architect-start-row", "%v", err)
	}
	var id int64
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		r.fails("enqueue-architect-start", "%v", err)
	}
	return id
}

func wakePluginCurrentSources(r *rig) *config.PluginsConfig {
	r.t.Helper()
	packed := func(pkg string) string {
		paths, err := filepath.Glob(filepath.Join(filepath.Dir(r.home), "pack-"+pkg, "*.tgz"))
		if err != nil || len(paths) != 1 {
			r.fails("current-packed-source", "%s: %v, %v", pkg, paths, err)
		}
		return paths[0]
	}
	return &config.PluginsConfig{PiLegion: packed("pi-legion"), PiEnvoy: packed("pi-envoy")}
}

func wakePluginReadBuild(r *rig, token claim.Token, model *wakePluginModel, contract int, marker string) {
	r.t.Helper()
	wakePluginQuiet(r, token)
	marker += "-" + randomSuffix(r.t)
	call := model.arm(marker, map[string]any{"op": "read_build", "i": "Reading loaded plugin build"}, false)
	wakePluginDeliver(r, token, marker)
	wakePluginBuildResult(r, call.awaitResult(r.t, time.Minute), contract, marker+".json")
	wakePluginQuiet(r, token)
}

func wakePluginBuildResult(r *rig, result toolResult, contract int, file string) {
	r.t.Helper()
	var build struct {
		Plugin         string `json:"plugin"`
		Version        string `json:"version"`
		PluginContract int    `json:"pluginContract"`
		DaemonContract int    `json:"daemonContract"`
	}
	if result.isError || json.Unmarshal([]byte(result.text), &build) != nil || build.Plugin != "@sjawhar/pi-legion" || build.Version == "" || build.PluginContract != contract || build.DaemonContract != api.DaemonAPIVersion() {
		r.fails("actual-loaded-read-build", "error=%t result=%s, want loaded contract %d and daemon %d", result.isError, result.text, contract, api.DaemonAPIVersion())
	}
	wakePluginEvidence(r, file, json.RawMessage(result.text))
	r.note("actual legion read_build: %s", result.text)
}

func wakePluginQuiet(r *rig, token claim.Token) {
	r.t.Helper()
	proof := &busyRelaunchLive{liveAgentProof: r.liveAgentProof}
	if !proof.quietWithin(token, paneReady) {
		r.fails("claim-settled", "%s did not hold no task and no turn", token)
	}
}

func wakePluginDeliver(r *rig, token claim.Token, task string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		r.fails("operator-http-delivery", "%s = %d %s", token, status, body)
	}
}

func wakePluginQueueMarked(r *rig, token claim.Token, task string) {
	r.t.Helper()
	c := r.claim(token)
	issue := readIssue(r.t, r.st.Pool(), c.Issue)
	enqueueOutbox(r.t, r.st.Pool(), r.records, mustOutboxRow(r.t, c.Issue, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: c.Role, Claim: token, Generation: issue.Generation,
		Task: task, MinPluginContract: api.DaemonAPIVersion(),
	}, time.Now().Add(-time.Minute)))
}

func wakePluginPublish(r *rig, token claim.Token, marker string, requireDelivery bool) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	holder, err := notify.New(r.front.url, r.listenerToken).Publish(ctx, notify.RoleTopicPrefix+string(token), marker,
		map[string]string{"kind": "wake-plugin-proof", "claim": string(token), "reason": marker}, marker)
	if requireDelivery && err != nil {
		r.fails("real-listener-delivery", "%s: %v", token, err)
	}
	r.note("actual listener publish to %s: holder=%q error=%v", token, holder, err)
}

func wakePluginHeld(r *rig, held *heldRequest) {
	r.t.Helper()
	select {
	case <-held.arrived:
	case <-time.After(paneReady):
		r.fails("real-model-request-held", "no model request reached the hold")
	}
}

func wakePluginAwait(r *rig, assertion string, within time.Duration, want func() bool) {
	r.t.Helper()
	if !testwait.Holds(within, 50*time.Millisecond, want) {
		r.fails(assertion, "condition did not hold within %s", within)
	}
}

func wakePluginStable(r *rig, assertion string, within time.Duration, want func() bool) {
	r.t.Helper()
	if testwait.Holds(within, 50*time.Millisecond, func() bool { return !want() }) {
		r.fails(assertion, "condition stopped holding during the %s settling window", within)
	}
}

func wakePluginLines(r *rig, mark int, msg string) []loggedRecord {
	var lines []loggedRecord
	r.daemon.mu.Lock()
	defer r.daemon.mu.Unlock()
	for _, line := range r.daemon.records[mark:] {
		if msg == "" || line.Message == msg {
			lines = append(lines, line)
		}
	}
	return lines
}

// The local runtime waits for an old process to exit before resuming its
// session, so the daemon's unpaced boot decision is the "at once" evidence.
func wakePluginRelaunchDecided(r *rig, mark int, token claim.Token, trigger string) bool {
	decided, ran := false, false
	for _, line := range wakePluginLines(r, mark, "") {
		if line.Attrs["claim"] != string(token) {
			continue
		}
		switch line.Message {
		case "supervise: the process speaks another plugin contract; relaunching it onto the current plugin":
			decided = decided || line.Attrs["trigger"] == trigger
		case wakePluginRan:
			ran = ran || (line.Attrs["kind"] == "plugin-refresh" && line.Attrs["paced"] == false && line.Attrs["waited"] == false)
		}
	}
	return decided && ran
}

func wakePluginLogEvidence(r *rig, mark int) []map[string]any {
	var result []map[string]any
	for _, line := range wakePluginLines(r, mark, "") {
		result = append(result, map[string]any{"at": line.at, "message": line.Message, "fields": line.Attrs})
	}
	return result
}

func wakePluginEvidence(r *rig, name string, value any) {
	r.t.Helper()
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		r.fails("encode-evidence", "%s: %v", name, err)
	}
	writeProofFile(r.t, filepath.Join(r.evidence, name), string(body)+"\n")
}

func wakePluginCommand(r *rig, dir, name string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.fails("old-source-command", "%s %v in %s: %v\n%s", name, args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func wakePluginProfiles(r *rig, home, profile string, models ...*wakePluginModel) {
	r.t.Helper()
	agent := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		r.fails("profile-directory", "%s: %v", agent, err)
	}
	var providers, enabled strings.Builder
	for _, model := range models {
		providers.WriteString(standinProviderEntry(model.name, model.url, true))
		enabled.WriteString("  - " + standinModel(model.name) + "\n")
	}
	writeProofFile(r.t, filepath.Join(agent, "models.yml"), "providers:\n"+providers.String())
	writeProofFile(r.t, filepath.Join(agent, "config.yml"), "startup:\n  setupWizard: false\nretry:\n  enabled: false\nenabledModels:\n"+enabled.String())
	cmd := exec.Command(r.omp, "config", "list")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "OMP_PROFILE=" + profile, "LANG=C.UTF-8"}
	if out, err := cmd.CombinedOutput(); err != nil {
		r.fails("initialise-profile", "%s: %v\n%s", profile, err, out)
	}
}

func wakePluginOverlay(r *rig, model *wakePluginModel) string {
	path := filepath.Join(r.t.TempDir(), model.name+".yml")
	writeRoleOverlay(r.t, path, standinModel(model.name))
	return path
}

type wakePluginRequest struct {
	at   time.Time
	body string
}

type wakePluginModel struct {
	*completionStandin
	mu                      sync.Mutex
	seen                    []wakePluginRequest
	marker                  string
	activeResult            string
	bashMarker, bashCommand string
	held                    *heldRequest
	stopped                 chan struct{}
}

func newWakePluginModel(t *testing.T, name string) *wakePluginModel {
	model := &wakePluginModel{completionStandin: &completionStandin{modelStandin: &modelStandin{name: name}}, stopped: make(chan struct{})}
	model.serve(t, model)
	t.Cleanup(func() { close(model.stopped) })
	return model
}

func (m *wakePluginModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		m.completionStandin.ServeHTTP(w, req)
		return
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	seen := readStandinRequest(body, time.Now(), "\x00no-subagents-in-this-proof")
	m.mu.Lock()
	m.seen = append(m.seen, wakePluginRequest{at: seen.at, body: string(body)})
	var held *heldRequest
	if m.held != nil && promptCarrying(m.marker)(seen) {
		held, m.held = m.held, nil
	}
	activeResult := m.activeResult != "" && !seen.side && !seen.prompt && strings.Contains(seen.conversation, m.activeResult)
	if activeResult {
		m.activeResult = ""
	}
	bashCommand := ""
	if m.bashMarker != "" && openingTurnCarrying(body, seen, m.bashMarker) {
		bashCommand, m.bashMarker, m.bashCommand = m.bashCommand, "", ""
	}
	bashID := fmt.Sprintf("toolu_%s_background_%d", m.name, len(m.seen))
	m.mu.Unlock()
	if held != nil && !held.take(req.Context(), m.stopped) {
		return
	}
	if bashCommand != "" {
		streamAnthropicToolUse(w, m.name, bashID, "bash", map[string]any{"i": "Starting owned background hold", "command": bashCommand, "async": true})
		return
	}
	if activeResult {
		var request messagesRequest
		if json.Unmarshal(body, &request) == nil {
			if call, result, answered := m.resultIn(turnOf(request)); answered {
				select {
				case call.result <- result:
				default:
				}
				// A non-WAITING settle makes the real phase reminder ask claims/owed.
				streamAnthropicText(w, m.name, "The loaded build has been read.")
				return
			}
		}
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	m.completionStandin.ServeHTTP(w, req)
}

func (m *wakePluginModel) callBash(marker, command string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bashMarker, m.bashCommand = marker, command
}

func (m *wakePluginModel) finishWithoutWaiting(marker string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activeResult = marker
}

// openingTurnCarrying is whether a role turn's opening request carries marker anywhere in its
// turn (turnOf), not only in its newest message: a notice the host or a plugin adds beside the
// published message, such as one a daemon restart raises, can come after it.
func openingTurnCarrying(body []byte, seen seenRequest, marker string) bool {
	if seen.side || seen.subagent {
		return false
	}
	var request messagesRequest
	if json.Unmarshal(body, &request) != nil {
		return false
	}
	turn := turnOf(request)
	if slices.ContainsFunc(turn, func(block requestBlock) bool { return block.Type == "tool_result" }) {
		return false
	}
	return strings.Contains(blocksText(turn), marker)
}

func (m *wakePluginModel) holdPrompt(marker string) *heldRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.marker, m.held = marker, &heldRequest{arrived: make(chan struct{}), release: make(chan struct{})}
	return m.held
}

// firstTurnAfter is the first request after at that is a turn of the session: neither the
// plugin's own side question (isSideQuestion) nor Oh My Pi's own upkeep. Every turn of a session
// offers the session's tools, and an upkeep request offers none; the step-models stand-in reads
// requests the same way (step_models_live_test.go). A process Oh My Pi has just started asks its
// small model, which is this same stand-in, to rewrite each skill's description into a routing
// hint (roleProfileSkillHintMarker), so a relaunched process's first request can be one of those
// rewrites, before the session's first prompt. A body that does not decode is returned, so that the
// caller fails on it.
func (m *wakePluginModel) firstTurnAfter(at time.Time) (wakePluginRequest, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, request := range m.seen {
		var asked messagesRequest
		if !request.at.After(at) || isSideQuestion(request.body) ||
			(json.Unmarshal([]byte(request.body), &asked) == nil && len(asked.Tools) == 0) {
			continue
		}
		return request, true
	}
	return wakePluginRequest{}, false
}

func (m *wakePluginModel) requestCarryingAfter(at time.Time, text string) (wakePluginRequest, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, request := range m.seen {
		seen := readStandinRequest([]byte(request.body), request.at, "\x00no-subagents-in-this-proof")
		if request.at.After(at) && !seen.side && strings.Contains(seen.last, text) {
			return request, true
		}
	}
	return wakePluginRequest{}, false
}

// turnsCarrying is the turn text (turnOf) of each request after at whose conversation carries
// text: where the host put the message that carried it, and what it put beside it.
func (m *wakePluginModel) turnsCarrying(at time.Time, text string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var turns []string
	for _, seen := range m.seen {
		var request messagesRequest
		if seen.at.After(at) && strings.Contains(seen.body, text) && json.Unmarshal([]byte(seen.body), &request) == nil {
			turns = append(turns, blocksText(turnOf(request)))
		}
	}
	return turns
}

type wakePluginHTTPCall struct {
	// Received is when the call reached the observer, and At when the daemon's answer left it.
	Received time.Time `json:"received"`
	At       time.Time `json:"at"`
	Route    string    `json:"route"`
	Session  string    `json:"session"`
	Claim    string    `json:"claim"`
	Contract int       `json:"contract"`
	Status   int       `json:"status"`
	// Body is the daemon's answer to a refused call; a served call's answer is not kept.
	Body string `json:"body,omitempty"`
	// Activity is what an activity report said, without the claim's secret beside it.
	Activity *wakePluginActivityReport `json:"activity,omitempty"`
}

type wakePluginActivityReport struct {
	At      time.Time `json:"at"`
	Running bool      `json:"running"`
	Kinds   []string  `json:"kinds"`
}

// This proxy observes the actual plugin calls without changing requests, responses
// or registration contracts, including during the degraded bootstrap. The one thing it can do
// beside observing is hold a claim's `claims/ready` (holdReady) until releaseReady: the request
// is forwarded unchanged then, so the claim stays registered and not ready meanwhile.
type wakePluginHTTP struct {
	url   string
	proxy *httputil.ReverseProxy
	mu    sync.Mutex
	calls []wakePluginHTTPCall
	// readyGates holds the ready of each claim held, until its channel is closed; readyHeld
	// counts the ready calls each gate has held.
	readyGates map[claim.Token]chan struct{}
	readyHeld  map[claim.Token]int
}

// holdReady holds every `claims/ready` of token from now until releaseReady.
func (o *wakePluginHTTP) holdReady(token claim.Token) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.readyGates == nil {
		o.readyGates, o.readyHeld = map[claim.Token]chan struct{}{}, map[claim.Token]int{}
	}
	o.readyGates[token] = make(chan struct{})
}

// releaseReady lets token's held ready calls, and every later one, through to the daemon.
func (o *wakePluginHTTP) releaseReady(token claim.Token) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if gate, ok := o.readyGates[token]; ok {
		close(gate)
		delete(o.readyGates, token)
	}
}

// heldReadies is how many ready calls of token the proxy has held.
func (o *wakePluginHTTP) heldReadies(token claim.Token) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.readyHeld[token]
}

// readyGate answers the gate a ready call of token waits on, counting the call, or nil.
func (o *wakePluginHTTP) readyGate(token claim.Token) chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	gate := o.readyGates[token]
	if gate != nil {
		o.readyHeld[token]++
	}
	return gate
}

func newWakePluginHTTP(t *testing.T, target string) *wakePluginHTTP {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	o := &wakePluginHTTP{proxy: httputil.NewSingleHostReverseProxy(parsed)}
	server := httptest.NewServer(o)
	o.url = server.URL
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return o
}

func (o *wakePluginHTTP) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	received := time.Now()
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var identity struct {
		Session  string `json:"sessionId"`
		Claim    string `json:"claimToken"`
		Contract int    `json:"pluginContract"`
		Activity *struct {
			At             time.Time `json:"at"`
			BackgroundWork struct {
				Running bool     `json:"running"`
				Kinds   []string `json:"kinds"`
			} `json:"backgroundWork"`
		} `json:"activity"`
	}
	_ = json.Unmarshal(body, &identity)
	contract, _ := strconv.Atoi(req.Header.Get("Legion-Plugin-Contract"))
	if identity.Contract != 0 {
		contract = identity.Contract
	}
	var activity *wakePluginActivityReport
	if identity.Activity != nil {
		activity = &wakePluginActivityReport{At: identity.Activity.At, Running: identity.Activity.BackgroundWork.Running, Kinds: identity.Activity.BackgroundWork.Kinds}
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	if req.URL.Path == "/legion/v1/claims/ready" {
		if gate := o.readyGate(claim.Token(identity.Claim)); gate != nil {
			select {
			case <-gate:
			case <-req.Context().Done():
				return
			}
		}
	}
	capture := &wakePluginStatus{ResponseWriter: w, status: http.StatusOK}
	o.proxy.ServeHTTP(capture, req)
	o.mu.Lock()
	o.calls = append(o.calls, wakePluginHTTPCall{Received: received, At: time.Now(), Route: req.URL.Path, Session: identity.Session, Claim: identity.Claim,
		Contract: contract, Status: capture.status, Body: capture.refused.String(), Activity: activity})
	o.mu.Unlock()
}

type wakePluginStatus struct {
	http.ResponseWriter
	status  int
	refused strings.Builder
}

func (w *wakePluginStatus) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *wakePluginStatus) Write(p []byte) (int, error) {
	if w.status >= http.StatusBadRequest && w.refused.Len() < 4096 {
		w.refused.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func (w *wakePluginStatus) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (o *wakePluginHTTP) servedSince(at time.Time, session, route string, contract int) bool {
	for _, call := range o.snapshot() {
		if call.At.After(at) && call.Session == session && call.Route == route && call.Contract == contract && call.Status >= 200 && call.Status < 300 {
			return true
		}
	}
	return false
}

// callsSince is every call of session after at, in the order the daemon answered them.
func (o *wakePluginHTTP) callsSince(at time.Time, session string) []wakePluginHTTPCall {
	var calls []wakePluginHTTPCall
	for _, call := range o.snapshot() {
		if call.At.After(at) && call.Session == session {
			calls = append(calls, call)
		}
	}
	return calls
}

func (o *wakePluginHTTP) snapshot() []wakePluginHTTPCall {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.calls)
}
