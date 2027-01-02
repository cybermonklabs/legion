//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/record"
	legionruntime "github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/omprules"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testlaunch"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const contractProofOtherImage = "ghcr.io/example/worker@sha256:" + "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

const contractProofWithin = 5 * time.Minute

const contractProofProvider = "relaunchpane"

const contractProofProfile = "legion-relaunch-plugin-contract"

const contractProofRegister = "/legion/v1/claims/register"

const contractProofRetired = "supervise: retired after prompt failures"

const contractProofResumeRefused = "supervise: the pod cannot show that its Oh My Pi takes --resume-in-cwd, so the claim does not resume the recorded session there, forgets it and starts a fresh agent in the pod's launch directory, charged nothing"

const (
	contractProofOlder         = "older-contract"
	contractProofNoRecordOther = "no-record-other-image"
	contractProofDaemons       = "daemons-contract-other-image"
	contractProofNoRecordHere  = "no-record-configured-image"
	contractProofStale         = "stale-claim"
	contractProofReplaced      = "replaced-pod"
	contractProofSpawn         = "spawn"
)

type contractProofImage struct {
	name, ref, dir string
	contract       int
}

type contractProofLive struct {
	t        *testing.T
	rig      *idleWakeRig
	recorder atomic.Pointer[contractProofRuntime]
	calls    *rigCalls
	front    string
	adapter  *launchAdapterRig
	evidence string

	contract, older               int
	configured, olderImage, other contractProofImage
	images                        map[string]contractProofImage
	links                         string
	linksMu                       sync.Mutex

	pinned, configuredPair legionruntime.PluginInstall

	adapterTool string
	agent       []string
	hindsight   *hindsightStandin
}

//nolint:paralleltest // it names the launch adapter's mapping in the process's environment (t.Setenv), which every in-process launcher hands the role it starts.
func TestARelaunchSpeaksTheDaemonsContractAndAPodThatSpeaksItInstallsNothingLive(t *testing.T) {
	l := newContractProofLive(t)
	l.row("older-contract", contractProofOlder, (*contractProofRow).olderContract)
	l.row("no-record/other-image", contractProofNoRecordOther, (*contractProofRow).noRecordOtherImage)
	l.row("daemons-contract/other-image", contractProofDaemons, (*contractProofRow).daemonsContractOtherImage)
	l.row("no-record/configured-image", contractProofNoRecordHere, (*contractProofRow).noRecordConfiguredImage)
	l.row("stale-claim/explicit-pair", contractProofStale, (*contractProofRow).staleClaim)
	l.row("replaced-pod", contractProofReplaced, (*contractProofRow).replacedPod)
	l.row("Spawn", contractProofSpawn, (*contractProofRow).spawn)
}

func newContractProofLive(t *testing.T) *contractProofLive {
	t.Helper()
	omp := testbin.OMP(t)
	contract, floor, resumeInCWD := api.DaemonAPIVersion(), api.DaemonAPIFloor(), api.DaemonAPITaskBranchAdoption()
	if contract-1 < floor {
		t.Fatalf("D-1 is %d, below the floor %d: a pod that records it may no longer run a role under this daemon, so the older rows would prove nothing", contract-1, floor)
	}
	if contract-1 < resumeInCWD {
		t.Fatalf("D-1 is %d, below the task-branch adoption contract %d: the runtime refuses a Resume into a pod on another image that records it (resumeDirectoryUnknown), "+
			"so older-contract and operator-resume would start a fresh agent in place of their Resume", contract-1, resumeInCWD)
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("no bun on PATH, which every pod root links at /usr/local/bin/bun and pack-plugin.sh packs with: %v", err)
	}
	if _, err := os.Stat("/usr/bin/flock"); err != nil {
		t.Fatalf("no /usr/bin/flock, which the start wrapper's install takes the bun cache's lock with: %v", err)
	}
	root := proofCheckoutRoot(t)
	work := t.TempDir()
	l := &contractProofLive{t: t, contract: contract, older: contract - 1, links: filepath.Join(work, "pod-images")}
	l.evidence = launchAdapterEvidence(t, work)
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", omp, err)
	}
	contractProofNote("Oh My Pi %s at %s; D %d, D-1 %d, floor %d, task-branch adoption %d; evidence %s",
		strings.TrimSpace(string(version)), omp, contract, l.older, floor, resumeInCWD, l.evidence)

	legion := buildProofLegion(t, root, work)
	l.adapterTool = buildLaunchAdapter(t, root, work)
	contractProofNote("legion %s and the launch adapter %s, both built from %s", legion, l.adapterTool, root)
	envoyTarball := packContractProofPlugin(t, root, work, "pi-envoy", "")
	legionTarball := packContractProofPlugin(t, root, work, "pi-legion", "")
	dispatchTarball := packContractProofPlugin(t, root, work, "pi-dispatch", "")
	olderTarball := packContractProofPlugin(t, root, work, "pi-legion", strconv.Itoa(l.older))
	l.configured = l.image(t, work, "configured", idleRigImage, envoyTarball, legionTarball, dispatchTarball, contract)
	l.other = l.image(t, work, "other", contractProofOtherImage, envoyTarball, legionTarball, dispatchTarball, contract)
	l.olderImage = l.image(t, work, "older", moveOlderImage, envoyTarball, olderTarball, dispatchTarball, l.older)
	l.images = map[string]contractProofImage{idleRigImage: l.configured, contractProofOtherImage: l.other, moveOlderImage: l.olderImage}
	l.pinned = legionruntime.PluginInstall{PiLegion: legionTarball, PiEnvoy: envoyTarball, PiDispatch: dispatchTarball, Contract: contract}
	l.configuredPair = legionruntime.PluginInstall{
		PiLegion:   copyContractProofFile(t, legionTarball, filepath.Join(work, "configured-pair")),
		PiEnvoy:    copyContractProofFile(t, envoyTarball, filepath.Join(work, "configured-pair")),
		PiDispatch: copyContractProofFile(t, dispatchTarball, filepath.Join(work, "configured-pair")),
		Contract:   contract,
	}
	contractProofNote("the pinned plugins %s, %s and %s; the configured plugins, the same builds, %s, %s and %s",
		l.pinned.PiLegion, l.pinned.PiEnvoy, l.pinned.PiDispatch, l.configuredPair.PiLegion, l.configuredPair.PiEnvoy, l.configuredPair.PiDispatch)
	if err := os.MkdirAll(l.links, 0o755); err != nil {
		t.Fatal(err)
	}

	stand := newPaneStandin(t, contractProofProvider)
	l.hindsight = newHindsightStandin(t)
	l.agent = l.ompAgent(t, work, omp, stand.url)
	l.adapter = newLaunchAdapterRig(t, legion, filepath.Join(l.evidence, "launch-adapter"), bun)

	t.Cleanup(l.keepEvidence)
	configuredPair, pinned := config.PluginsConfig{PiLegion: l.configuredPair.PiLegion, PiEnvoy: l.configuredPair.PiEnvoy, PiDispatch: l.configuredPair.PiDispatch}, l.pinned
	newIdleWakeRigWith(t, idleRigOptions{
		configure: func(cfg *config.Config) {
			cfg.Runtime.Kubernetes.Plugins = &configuredPair
			cfg.PromptFailureLimit = 1
			cfg.ProbeInterval = time.Second
		},
		Clock:       supervise.RealClock{},
		orphanSweep: time.Hour,
		launchTools: func(o *sandbox.Options) {
			o.Tools.Legion = l.adapterTool
			o.Agent = slices.Clone(l.agent)
			o.DaemonURL = l.front
			o.Plugins = &pinned
		},
		wrapRuntime: func(rt *sandbox.Runtime) legionruntime.Runtime {
			recorder := &contractProofRuntime{Runtime: rt}
			l.recorder.Store(recorder)
			return recorder
		},
		BeforeBoot: l.beforeBoot,
	}, nil,
		contractProofOlder, contractProofNoRecordOther, contractProofDaemons, contractProofNoRecordHere,
		contractProofStale, contractProofReplaced, contractProofSpawn)
	contractProofNote("nats-server %s, the server testnats.URL handed the rig", l.rig.natsVersion())
	return l
}

func (l *contractProofLive) beforeBoot(r *idleWakeRig) {
	l.rig = r
	t := l.t
	if busyRecallHold <= r.cfg.WorkerRPCTimeout || busyRecallHold >= busyRecallClientBound {
		t.Fatalf("the held recall (%s) must outlast the daemon's wait for a turn (%s) and stay under Oh My Pi's own bound on a recall (%s)",
			busyRecallHold, r.cfg.WorkerRPCTimeout, busyRecallClientBound)
	}
	l.ompSessionTables(r)
	transport := &http.Transport{}
	l.calls = &rigCalls{target: r.cfg.DaemonURL, client: &http.Client{Transport: transport}}
	front := httptest.NewServer(contractProofCalls{rigCalls: l.calls, heard: r.agents.heardRegistration})
	t.Cleanup(func() {
		front.Close()
		transport.CloseIdleConnections()
	})
	l.front = front.URL
	r.kube.mu.Lock()
	r.kube.onPodReady = l.podReady
	r.kube.mu.Unlock()
}

func (l *contractProofLive) ompSessionTables(r *idleWakeRig) {
	t := l.t
	ctx := context.Background()
	if _, err := r.pool.Exec(ctx, "drop table if exists omp_session_files"); err != nil {
		t.Fatalf("drop the rig's own session table: %v", err)
	}
	dsn, err := testdb.DatabaseURL(r.pool.Config().ConnString(), "")
	if err != nil {
		t.Fatalf("the session database's URL: %v", err)
	}
	conn, err := ompsessions.ConnectURL(ctx, dsn)
	if err != nil {
		t.Fatalf("open the session database: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if err := ompsessions.CreateTables(ctx, conn); err != nil {
		t.Fatalf("make Oh My Pi's session tables: %v", err)
	}
}

func (l *contractProofLive) podReady(pod, uid string, roles map[string]string) {
	r := l.rig
	issue, ok := l.issueOfPod(pod)
	if !ok {
		r.podReady(r.kube, pod, uid, roles)
		return
	}
	if err := l.pointImage(issue.key, r.kube.podImage(pod)); err != nil {
		l.t.Errorf("the pod %s of %s: %v", pod, issue.key, err)
		return
	}
	workspace, err := rolestart.WorkspaceDir(ghrepo.MustParse(liveRepo), issue.key)
	if err != nil {
		l.t.Errorf("the workspace of %s: %v", issue.key, err)
		return
	}
	wanted := map[string]string{}
	for role, token := range roles {
		if role == string(claim.RoleImplementer) || role == string(claim.RoleArchitect) {
			wanted[role] = token
		}
	}
	at := launchAdapterPod{issue: issue.key, image: l.imageLink(issue.key), workspace: workspace, workspaceDir: r.pods.workspace}
	r.pods.podReady(r.kube.prefix, pod, uid, issue.key, wanted, nil, func(role, dir string, _ *idleRigPodProcesses) {
		r.agents.setPrivate(issue.key, role, dir)
		if err := l.adapter.record(at, role, dir); err != nil {
			l.t.Errorf("record the pod root of %s/%s for the launch adapter: %v", pod, role, err)
		}
	})
}

func (l *contractProofLive) issueOfPod(pod string) (idleRigIssue, bool) {
	for _, issue := range l.rig.issues {
		if issue.pod == pod {
			return issue, true
		}
	}
	return idleRigIssue{}, false
}

func (l *contractProofLive) imageLink(issue string) string { return filepath.Join(l.links, issue) }

func (l *contractProofLive) pointImage(issue, ref string) error {
	image, ok := l.images[ref]
	if !ok {
		return fmt.Errorf("the image %s is none this run built plugins for", ref)
	}
	l.linksMu.Lock()
	defer l.linksMu.Unlock()
	link := l.imageLink(issue)
	next := link + ".next"
	_ = os.Remove(next)
	if err := os.Symlink(image.dir, next); err != nil {
		return err
	}
	return os.Rename(next, link)
}

func packContractProofPlugin(t *testing.T, root, work, pkg, contract string) string {
	t.Helper()
	out := filepath.Join(work, "pack-"+pkg)
	args := []string{filepath.Join(root, "scripts", "e2e", "lib", "pack-plugin.sh"), pkg, out}
	if contract != "" {
		out += "-" + contract
		args = []string{args[0], pkg, out, "--daemon-contract", contract}
	}
	pack := exec.Command("bash", args...)
	pack.Dir = root
	tarball, err := pack.Output()
	if err != nil {
		var exited *exec.ExitError
		if errors.As(err, &exited) {
			t.Fatalf("pack %s %s: %v\n%s", pkg, contract, err, exited.Stderr)
		}
		t.Fatalf("pack %s %s: %v", pkg, contract, err)
	}
	return strings.TrimSpace(string(tarball))
}

func (l *contractProofLive) image(t *testing.T, work, name, ref, envoy, legion, dispatch string, contract int) contractProofImage {
	t.Helper()
	dir := filepath.Join(work, "images", name)
	for pkg, tarball := range map[string]string{"pi-envoy": envoy, "pi-legion": legion, "pi-dispatch": dispatch} {
		dest := filepath.Join(dir, pkg)
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("tar", "xzf", tarball, "-C", dest, "--strip-components=1").CombinedOutput(); err != nil {
			t.Fatalf("unpack %s into the %s image's %s: %v\n%s", tarball, name, dest, err, out)
		}
	}
	manifest, err := readContractProofManifest(filepath.Join(dir, "pi-legion"))
	if err != nil || manifest.Legion.DaemonAPIVersion != contract {
		t.Fatalf("the %s image's pi-legion declares contract %d (%v), want %d", name, manifest.Legion.DaemonAPIVersion, err, contract)
	}
	contractProofNote("the %s image %s: %s, pi-legion %s declaring %d", name, ref, dir, manifest.Version, contract)
	return contractProofImage{name: name, ref: ref, dir: dir, contract: contract}
}

func copyContractProofFile(t *testing.T, path, dir string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(dir, filepath.Base(path))
	if err := os.WriteFile(copied, body, 0o644); err != nil {
		t.Fatal(err)
	}
	return copied
}

type contractProofManifest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Legion  struct {
		DaemonAPIVersion int `json:"daemonApiVersion"`
	} `json:"legion"`
}

func readContractProofManifest(root string) (contractProofManifest, error) {
	var manifest contractProofManifest
	body, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return manifest, err
	}
	err = json.Unmarshal(body, &manifest)
	return manifest, err
}

func (l *contractProofLive) ompAgent(t *testing.T, work, omp, model string) []string {
	t.Helper()
	home := filepath.Join(work, "omp-home")
	if err := os.MkdirAll(filepath.Join(home, ".omp"), 0o700); err != nil {
		t.Fatalf("make the run's Oh My Pi home %s: %v", home, err)
	}
	t.Cleanup(func() { takeDownOmpHome(t, home) })
	testbin.OMPHome(t, omp, home)
	agent := filepath.Join(home, ".omp", "profiles", contractProofProfile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), fmt.Sprintf(
		"providers:\n"+
			"  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        contextWindow: 200000\n        maxTokens: 8192\n",
		contractProofProvider, model, contractProofProvider+standinModelID, contractProofProvider))
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"enabledModels:\n  - "+standinModel(contractProofProvider)+"\nstartup:\n  setupWizard: false\n")
	overlays := filepath.Join(work, "overlays")
	if err := os.MkdirAll(overlays, 0o700); err != nil {
		t.Fatal(err)
	}
	operator, role, memory := filepath.Join(overlays, "operator.yml"), filepath.Join(overlays, "role.yml"), filepath.Join(overlays, "memory.yml")
	writeProofFile(t, operator, "retry:\n  enabled: false\n")
	writeRoleOverlay(t, role, standinModel(contractProofProvider))
	writeProofFile(t, memory, fmt.Sprintf(
		"memory:\n  backend: hindsight\nhindsight:\n  apiUrl: %s\n  mentalModelsEnabled: false\n  autoRetain: false\n  recallCooldownMs: 0\n", l.hindsight.url))
	env, err := exec.LookPath("env")
	if err != nil {
		t.Fatalf("no env on PATH, which the agent command sets the run's Oh My Pi home with: %v", err)
	}
	contractProofNote("Oh My Pi home %s, profile %s, overlays %s", home, contractProofProfile, overlays)
	return []string{env, "HOME=" + home, "OMP_PROFILE=" + contractProofProfile,
		"PI_CONFIG_FILES=" + strings.Join([]string{operator, role, memory}, ":"), omp}
}

func (l *contractProofLive) keepEvidence() {
	if l.calls != nil {
		var kept []map[string]any
		for _, call := range l.calls.all() {
			if call.Path != contractProofRegister {
				continue
			}
			kept = append(kept, map[string]any{"at": call.At, "status": call.Status,
				"body": contractProofRedacted(call.Body, "bootToken"), "answer": contractProofRedacted(call.Answer, "secret")})
		}
		encoded, err := json.MarshalIndent(kept, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(l.evidence, "registrations.json"), append(encoded, '\n'), 0o644)
		}
		if err != nil {
			l.t.Errorf("write the registrations into the evidence: %v", err)
		}
	}
	if log := os.Getenv(liveDaemonLogEnv); log != "" && l.rig != nil {
		if err := os.WriteFile(log, []byte(l.rig.logs.String()), 0o644); err != nil {
			l.t.Errorf("write the daemon's log into the evidence: %v", err)
		}
	}
}

func contractProofRedacted(body json.RawMessage, key string) any {
	var object map[string]any
	if json.Unmarshal(body, &object) != nil {
		return body
	}
	if _, ok := object[key]; ok {
		object[key] = testlaunch.Redacted
	}
	return object
}

func contractProofNote(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

type contractProofRuntime struct {
	*sandbox.Runtime

	mu    sync.Mutex
	asks  []contractProofAsk
	holds []*contractProofHold
}

type contractProofAsk struct {
	op                        string
	claim                     claim.Token
	generation                uint64
	plugins                   *legionruntime.PluginInstall
	resumeFile, resumeSession string
	inPlace                   bool
	bootToken                 string
	at                        time.Time
	answered                  bool
	err                       error
}

type contractProofHold struct {
	claim   claim.Token
	taken   bool
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *contractProofHold) let() { h.once.Do(func() { close(h.release) }) }

func (w *contractProofRuntime) Spawn(ctx context.Context, spec legionruntime.SpawnSpec) (legionruntime.Locator, error) {
	ask := w.keep("Spawn", spec)
	loc, err := w.Runtime.Spawn(ctx, spec)
	w.answer(ask, err)
	return loc, err
}

func (w *contractProofRuntime) Resume(ctx context.Context, prev *legionruntime.Locator, spec legionruntime.SpawnSpec) (legionruntime.Locator, error) {
	ask := w.keep("Resume", spec)
	if hold := w.heldBy(spec); hold != nil {
		close(hold.reached)
		select {
		case <-hold.release:
		case <-ctx.Done():
			return legionruntime.Locator{}, ctx.Err()
		}
	}
	loc, err := w.Runtime.Resume(ctx, prev, spec)
	w.answer(ask, err)
	return loc, err
}

func (w *contractProofRuntime) keep(op string, spec legionruntime.SpawnSpec) int {
	ask := contractProofAsk{op: op, claim: spec.Claim, generation: spec.Generation,
		resumeFile: spec.ResumeSessionFile, resumeSession: spec.ResumeSession, inPlace: spec.InPlaceOfResume, bootToken: spec.BootToken, at: time.Now()}
	if spec.Plugins != nil {
		pair := *spec.Plugins
		ask.plugins = &pair
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asks = append(w.asks, ask)
	return len(w.asks) - 1
}

func (w *contractProofRuntime) answer(i int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asks[i].answered, w.asks[i].err = true, err
}

func (w *contractProofRuntime) heldBy(spec legionruntime.SpawnSpec) *contractProofHold {
	if spec.Plugins == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, hold := range w.holds {
		if hold.claim == spec.Claim && !hold.taken {
			hold.taken = true
			return hold
		}
	}
	return nil
}

func (w *contractProofRuntime) holdInstallingResume(t *testing.T, token claim.Token) *contractProofHold {
	hold := &contractProofHold{claim: token, reached: make(chan struct{}), release: make(chan struct{})}
	w.mu.Lock()
	w.holds = append(w.holds, hold)
	w.mu.Unlock()
	t.Cleanup(hold.let)
	return hold
}

func (w *contractProofRuntime) recorded() []contractProofAsk {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.asks)
}

type contractProofCalls struct {
	*rigCalls
	heard func(claim.RegisterResponse)
}

func (c contractProofCalls) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || req.URL.Path != contractProofRegister {
		c.rigCalls.ServeHTTP(w, req)
		return
	}
	answered := httptest.NewRecorder()
	c.rigCalls.ServeHTTP(answered, req)
	if answered.Code == http.StatusOK {
		var registered claim.RegisterResponse
		if json.Unmarshal(answered.Body.Bytes(), &registered) == nil {
			c.heard(registered)
		}
	}
	maps.Copy(w.Header(), answered.Header())
	w.WriteHeader(answered.Code)
	_, _ = w.Write(answered.Body.Bytes())
}

func (a *idleRigAgents) heardRegistration(registered claim.RegisterResponse) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := idleRigKey(registered.Issue, string(registered.Role))
	seen, ok := a.roles[key]
	if !ok {
		seen = &idleRigRole{}
		a.roles[key] = seen
	}
	seen.Claim = string(registered.ClaimToken)
	seen.Registered++
}

type contractProofRegistration struct {
	at         time.Time
	status     int
	contract   int
	session    string
	bootToken  string
	claim      claim.Token
	generation uint64
}

func (l *contractProofLive) registrations() []contractProofRegistration {
	var seen []contractProofRegistration
	for _, call := range l.calls.all() {
		if call.Path != contractProofRegister {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, call.At)
		var asked claim.RegisterRequest
		_ = json.Unmarshal(call.Body, &asked)
		registration := contractProofRegistration{at: at, status: call.Status, contract: asked.PluginContract, session: asked.SessionID, bootToken: asked.BootToken}
		if call.Status == http.StatusOK {
			var answered claim.RegisterResponse
			if json.Unmarshal(call.Answer, &answered) == nil {
				registration.claim, registration.generation = answered.ClaimToken, answered.Generation
			}
		}
		seen = append(seen, registration)
	}
	return seen
}

func (r *contractProofRow) registrationsOf(token claim.Token, since time.Time) []contractProofRegistration {
	booted := map[string]bool{}
	for _, ask := range r.runtime().recorded() {
		if ask.claim == token && ask.bootToken != "" {
			booted[ask.bootToken] = true
		}
	}
	var of []contractProofRegistration
	for _, registration := range r.registrations() {
		if !registration.at.After(since) {
			continue
		}
		if (registration.status == http.StatusOK && registration.claim == token) ||
			(registration.status != http.StatusOK && booted[registration.bootToken]) {
			of = append(of, registration)
		}
	}
	return of
}

func (r contractProofRegistration) String() string {
	if r.status == http.StatusOK {
		return fmt.Sprintf("%d on contract %d, generation %d, session %s", r.status, r.contract, r.generation, r.session)
	}
	return fmt.Sprintf("%d on contract %d, session %s", r.status, r.contract, r.session)
}

func (a *issueSandboxAPI) podImage(name string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	pod := a.objects["pods"][name]
	spec, _ := pod["spec"].(map[string]any)
	containers, _ := spec["containers"].([]any)
	for _, c := range containers {
		if container, ok := c.(map[string]any); ok {
			if image, _ := container["image"].(string); image != "" {
				return image
			}
		}
	}
	return ""
}

func (a *issueSandboxAPI) endPod(t *testing.T, name string) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	pod := a.objects["pods"][name]
	if pod == nil {
		t.Fatalf("the API holds no pod %s to end", name)
	}
	ended := kubeClone(pod)
	status, _ := ended["status"].(map[string]any)
	if status == nil {
		status = map[string]any{}
		ended["status"] = status
	}
	status["phase"] = "Failed"
	containers, _ := status["containerStatuses"].([]any)
	for _, c := range containers {
		if container, ok := c.(map[string]any); ok {
			container["ready"] = false
			container["state"] = map[string]any{"terminated": map[string]any{"exitCode": float64(137), "reason": "Error"}}
		}
	}
	a.putLocked("pods", name, ended)
}

func (a *launchAdapterRig) root(issue, role string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	pod, ok := a.held.Pod(issue, role)
	return pod.Root, ok
}

type contractProofRow struct {
	*contractProofLive
	t        *testing.T
	name     string
	api      *daemon
	issue    idleRigIssue
	token    claim.Token
	failedAt string
}

func (l *contractProofLive) row(name, issueName string, body func(*contractProofRow)) {
	l.t.Run(name, func(t *testing.T) {
		started := time.Now()
		issue := l.rig.issue(issueName)
		r := &contractProofRow{contractProofLive: l, t: t, name: name, issue: issue, token: l.rig.token(issue),
			api: &daemon{t: t, cfg: l.rig.cfg, transport: l.rig.api.transport, client: l.rig.api.client, base: l.rig.api.base}}
		defer func() {
			if t.Failed() {
				at := r.failedAt
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
				t.Log(l.rig.diagnose())
				r.quietAfterFailure()
			}
		}()
		fmt.Printf("== %s\n", name)
		body(r)
		fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	})
}

func (r *contractProofRow) quietAfterFailure() {
	var since time.Time
	quiet := testwait.Holds(contractProofWithin, idleRigPoll, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.api.base+"/legion/v1/operator/claims?token="+url.QueryEscape(string(r.token)), nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+testOperatorToken)
		req.Header.Set("Legion-Plugin-Contract", strconv.Itoa(api.DaemonAPIVersion()))
		response, err := r.api.client.Do(req)
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var listed api.OperatorClaims
		settled := false
		if response.StatusCode == http.StatusOK && json.NewDecoder(response.Body).Decode(&listed) == nil && len(listed.Claims) == 1 {
			held := listed.Claims[0]
			settled = held.Pending == nil && claimHeldIn(held, supervise.StateIdle, nil)
		}
		switch {
		case !settled:
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		default:
			return time.Since(since) >= liveSettle
		}
		return false
	})
	contractProofNote("after the failure, %s settled: %t", r.token, quiet)
}

func (r *contractProofRow) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.failedAt = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

func (r *contractProofRow) within(assertion, what string, condition func() bool) {
	r.t.Helper()
	if !testwait.Holds(contractProofWithin, idleRigPoll, condition) {
		r.fails(assertion, "timed out after %s waiting for %s", contractProofWithin, what)
	}
}

func (r *contractProofRow) runtime() *contractProofRuntime {
	r.t.Helper()
	recorder := r.recorder.Load()
	if recorder == nil {
		r.fails("setup", "the daemon built no runtime through the rig's wrapRuntime")
	}
	return recorder
}

func (r *contractProofRow) claim(token claim.Token) (api.OperatorClaim, bool) {
	r.t.Helper()
	status, body := r.api.request(http.MethodGet, "/legion/v1/operator/claims?token="+url.QueryEscape(string(token)), nil, true)
	if status != http.StatusOK {
		r.fails("claim", "GET the claim %s = %d %s", token, status, body)
	}
	var listed api.OperatorClaims
	if err := json.Unmarshal(body, &listed); err != nil {
		r.fails("claim", "decode the claim %s from %s: %v", token, body, err)
	}
	for _, held := range listed.Claims {
		if held.Token == token {
			return held, true
		}
	}
	return api.OperatorClaim{}, false
}

func (r *contractProofRow) settle(token claim.Token) api.OperatorClaim {
	r.t.Helper()
	var held api.OperatorClaim
	var since time.Time
	r.within("settled", string(token)+" to hold no task and run no turn", func() bool {
		var found bool
		held, found = r.claim(token)
		switch {
		case !found || held.Pending != nil || !claimHeldIn(held, supervise.StateIdle, nil):
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		default:
			return time.Since(since) >= liveSettle
		}
		return false
	})
	return held
}

type contractProofBefore struct {
	claim           api.OperatorClaim
	uid             string
	starts          int
	asks            int
	retired         int
	registerRefused int
	refused         int
}

func (r *contractProofRow) ready() contractProofBefore {
	r.t.Helper()
	held := r.settle(r.token)
	if held.PluginContract != r.contract || held.Session == "" {
		r.fails("registered-current", "%s records contract %d in session %q, want this daemon's %d in a session of its own, before its relaunch",
			r.token, held.PluginContract, held.Session, r.contract)
	}
	before := r.snapshot(held)
	contractProofNote("%s is %s on contract %d in session %s at generation %d, in pod uid %s (launcher starts %d)",
		r.token, held.State, held.PluginContract, held.Session, held.Generation, before.uid, before.starts)
	return before
}

func (r *contractProofRow) snapshot(held api.OperatorClaim) contractProofBefore {
	r.t.Helper()
	seen, ok := r.rig.kube.controllerSandboxPodOf(r.issue.pod)
	if !ok {
		r.fails("pod", "the stand-in holds no pod of %s", r.issue.key)
	}
	return contractProofBefore{claim: held, uid: seen.uid, starts: r.rig.pods.starts(r.issue.pod), asks: len(r.runtime().recorded()),
		retired:         r.rig.logged(contractProofRetired, map[string]string{"claim": string(r.token)}),
		registerRefused: r.registerRefusals(r.token, r.older),
		refused:         r.rig.logged(contractProofResumeRefused, map[string]string{"claim": string(r.token)})}
}

func (r *contractProofRow) registerRefusals(token claim.Token, contract int) int {
	speaks := "daemon API contract " + strconv.Itoa(contract) + ";"
	return r.rig.loggedWhere("api: refused a claim request", func(entry map[string]any) bool {
		return entry["request"] == "register" && fmt.Sprint(entry["claim"]) == string(token) && strings.Contains(fmt.Sprint(entry["reason"]), speaks)
	})
}

func (r *contractProofRow) buildOn(image contractProofImage, contract int, recorded bool, held api.OperatorClaim) {
	r.t.Helper()
	if !r.rig.kube.madeByAnOlderDaemon(r.issue.pod, image.ref) || !r.rig.kube.recordMakerContract(r.issue.pod, contract) {
		r.fails("stored", "the stand-in holds no Sandbox %s with a pod to build on the %s image", r.issue.pod, image.name)
	}
	if !recorded {
		r.rig.kube.editTemplateMetadata(r.t, r.issue.pod, func(metadata map[string]any) {
			annotations, _ := metadata["annotations"].(map[string]any)
			delete(annotations, olderDaemonContractAnnotation)
		})
	}
	if err := r.pointImage(r.issue.key, image.ref); err != nil {
		r.fails("image", "point the pod roots of %s at the %s image: %v", r.issue.key, image.name, err)
	}
	want := strconv.Itoa(contract)
	drifts := image.ref != idleRigImage
	rt := r.runtime()
	r.within("stored", "the runtime to read "+r.issue.key+"'s pod on the "+image.name+" image", func() bool {
		pod, live := rt.IssuePodContract(r.issue.key)
		if !live || pod.Present != recorded || (recorded && pod.Recorded != want) {
			return false
		}
		reasons, err := rt.PodDrift(context.Background(), legionruntime.Known{Claim: held.Token, Locator: held.Locator})
		if err != nil {
			return false
		}
		return slices.ContainsFunc(reasons, func(reason legionruntime.DriftReason) bool { return reason.Kind == legionruntime.DriftImage }) == drifts
	})
	record := "no contract"
	if recorded {
		record = "contract " + want
	}
	contractProofNote("the pod of %s runs the %s image (%s, whose pi-legion declares %d), and its template records %s",
		r.issue.key, image.name, image.ref, image.contract, record)
}

func (r *contractProofRow) plant(role claim.Role, generation uint64) string {
	r.t.Helper()
	root, ok := r.adapter.root(r.issue.key, string(role))
	if !ok {
		r.fails("install", "the launch adapter's mapping holds no pod root of %s/%s", r.issue.key, role)
	}
	dir := filepath.Join(contractProofPlugins(root, r.slot(role)), "g"+strconv.FormatUint(generation, 10))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.fails("install", "plant an earlier generation's install at %s: %v", dir, err)
	}
	writeProofFile(r.t, filepath.Join(dir, "planted"), "an earlier generation's install, which the next install removes\n")
	return dir
}

func (r *contractProofRow) silent() string {
	r.t.Helper()
	marker := "RELAUNCH-" + randomSuffix(r.t)
	r.hindsight.holdNext(marker, busyRecallHold)
	r.deliver(r.token, "Say the word "+marker+" and nothing else.")
	contractProofNote("gave %s a task carrying %s, whose memory recall the Hindsight stand-in holds %s", r.token, marker, busyRecallHold)
	return marker
}

func (r *contractProofRow) deliver(token claim.Token, task string) {
	r.t.Helper()
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.fails("deliver", "deliver %q to %s = %d %s", task, token, status, body)
	}
}

func (r *contractProofRow) awaitAsk(assertion, what string, from int, match func(contractProofAsk) bool) contractProofAsk {
	r.t.Helper()
	var found contractProofAsk
	rt := r.runtime()
	r.within(assertion, what, func() bool {
		asks := rt.recorded()
		for _, ask := range asks[min(from, len(asks)):] {
			if match(ask) {
				found = ask
				return true
			}
		}
		return false
	})
	return found
}

func (r *contractProofRow) slot(role claim.Role) string {
	r.t.Helper()
	token, err := claim.NewToken(r.rig.project, r.issue.key, role)
	if err != nil {
		r.fails("claim", "the token of %s/%s: %v", r.issue.key, role, err)
	}
	slot, _ := token.Slot()
	return string(slot)
}

func contractProofPlugins(root, slot string) string {
	return filepath.Join(root, "legion", "scratch", "state", slot, "legion-plugins")
}

type contractProofWant struct {
	op       string
	inPlace  bool
	token    claim.Token
	role     claim.Role
	spec     *legionruntime.PluginInstall
	installs *legionruntime.PluginInstall
	image    contractProofImage
	replaced bool
	planted  string
}

func (r *contractProofRow) observe(before contractProofBefore, ask contractProofAsk, want contractProofWant) {
	r.t.Helper()
	var missed []string
	miss := func(assertion, format string, args ...any) {
		r.t.Helper()
		r.t.Errorf(assertion+": "+format, args...)
		if !slices.Contains(missed, assertion) {
			missed = append(missed, assertion)
		}
	}

	if ask.op != want.op || !samePair(ask.plugins, want.spec) || want.inPlace && !ask.inPlace {
		miss("spec", "the daemon asked %s of generation %d with %s%s, want %s with %s%s",
			ask.op, ask.generation, describePair(ask.plugins), describeInPlace(ask.inPlace), want.op, describePair(want.spec), describeInPlace(want.inPlace))
	}
	contractProofNote("the daemon asked the runtime a %s of %s, generation %d, whose spec carries %s%s",
		ask.op, want.token, ask.generation, describePair(ask.plugins), describeInPlace(ask.inPlace))

	var registrations []contractProofRegistration
	registered := false
	if !testwait.Holds(contractProofWithin, idleRigPoll, func() bool {
		registrations = r.registrationsOf(want.token, ask.at)
		return len(registrations) > 0
	}) {
		miss("registration", "no registration of %s came within %s of its relaunch", want.token, contractProofWithin)
	} else if first := registrations[0]; first.status != http.StatusOK || first.contract != r.contract || first.generation != ask.generation {
		miss("registration", "the first registration of %s after its relaunch was %s, want 200 on this daemon's contract %d at generation %d",
			want.token, first, r.contract, ask.generation)
	} else {
		registered = true
		contractProofNote("the first registration after the relaunch: %s", first)
	}

	var after api.OperatorClaim
	live := func() bool {
		var found bool
		after, found = r.claim(want.token)
		return found && idleRigWorking(after) && after.Generation == ask.generation && after.PluginContract == r.contract
	}
	if registered && !testwait.Holds(contractProofWithin, idleRigPoll, live) || !registered && !live() {
		miss("registration", "%s reads %s at generation %d on contract %d, want it live at generation %d on this daemon's %d",
			want.token, after.State, after.Generation, after.PluginContract, ask.generation, r.contract)
	}

	seen, ok := r.rig.kube.controllerSandboxPodOf(r.issue.pod)
	starts := r.rig.pods.starts(r.issue.pod)
	switch {
	case !ok:
		miss("pod", "the stand-in holds no pod of %s after the relaunch", r.issue.key)
	case want.replaced && (seen.uid == before.uid || starts != before.starts+1):
		miss("pod", "the pod of %s is uid %s with %d launcher starts after the relaunch, want a new pod (not %s) and %d starts",
			r.issue.key, seen.uid, starts, before.uid, before.starts+1)
	case !want.replaced && (seen.uid != before.uid || starts != before.starts):
		miss("pod", "the pod of %s is uid %s with %d launcher starts after the relaunch, want the kept pod %s with %d",
			r.issue.key, seen.uid, starts, before.uid, before.starts)
	}
	contractProofNote("the pod of %s is uid %s, launcher starts %d (before: %s, %d)", r.issue.key, seen.uid, starts, before.uid, before.starts)

	switch {
	case want.op == "Resume" && ask.resumeFile != before.claim.SessionFile && ask.resumeSession != before.claim.Session:
		miss("session", "the Resume continues %q (file %q), want the claim's session %s (file %s)",
			ask.resumeSession, ask.resumeFile, before.claim.Session, before.claim.SessionFile)
	case want.op == "Resume" && after.Session != before.claim.Session:
		miss("session", "%s is in session %s after its Resume, want %s", want.token, after.Session, before.claim.Session)
	case want.inPlace && (after.Session == "" || after.Session == before.claim.Session || ask.resumeFile != "" || ask.resumeSession != ""):
		miss("session", "the Spawn of %s in place of its refused Resume continues %q (file %q) and the claim records session %q, want a new session, not %s",
			want.token, ask.resumeSession, ask.resumeFile, after.Session, before.claim.Session)
	case want.op == "Spawn" && (after.Session == "" || ask.resumeFile != "" || ask.resumeSession != ""):
		miss("session", "the Spawn of %s continues %q (file %q) and the claim records session %q, want a new session",
			want.token, ask.resumeSession, ask.resumeFile, after.Session)
	}
	contractProofNote("%s is %s in session %s, contract %d, generation %d", want.token, after.State, after.Session, after.PluginContract, after.Generation)

	root, rooted := r.adapter.root(r.issue.key, string(want.role))
	if !rooted {
		miss("install", "the launch adapter's mapping holds no pod root of %s/%s", r.issue.key, want.role)
	}
	diff, err := r.diff(want.role, ask.generation)
	if err != nil {
		miss("install", "%v", err)
	}
	script, wrapped := startWrapperOf(diff.Original.Argv)
	switch {
	case err != nil:
	case want.installs != nil && !wrapped:
		miss("install", "the start command of generation %d carries no start wrapper, want one that installs %s", ask.generation, describePair(want.installs))
	case want.installs != nil && !strings.Contains(script, installLine(*want.installs)):
		miss("install", "the start wrapper of generation %d installs no %s:\n%s", ask.generation, describePair(want.installs), script)
	case want.installs == nil && wrapped:
		miss("install", "the start command of generation %d carries a start wrapper, want none:\n%s", ask.generation, script)
	}
	if wrapped {
		contractProofNote("generation %d's start wrapper runs `%s`", ask.generation, installLineOf(script))
	} else if err == nil {
		contractProofNote("generation %d's start command carries no start wrapper", ask.generation)
	}

	plugins := contractProofPlugins(root, r.slot(want.role))
	generationDir := "g" + strconv.FormatUint(ask.generation, 10)
	installed := filepath.Join(plugins, generationDir, "node_modules", "@sjawhar")
	if rooted {
		listing := r.keepListing(plugins)
		entries, readErr := os.ReadDir(plugins)
		names := contractProofNames(entries)
		if want.installs != nil {
			if readErr != nil || !slices.Equal(names, []string{generationDir}) {
				miss("install", "%s holds %v (%v), want %s alone:\n%s", plugins, names, readErr, generationDir, listing)
			}
			for _, pkg := range []string{"pi-envoy", "pi-legion", "pi-dispatch"} {
				if _, statErr := os.Stat(filepath.Join(installed, pkg, "package.json")); statErr != nil {
					miss("install", "the install of generation %d holds no %s package.json: %v\n%s", ask.generation, pkg, statErr, listing)
				}
			}
			if want.planted != "" {
				if _, statErr := os.Stat(want.planted); !errors.Is(statErr, fs.ErrNotExist) {
					miss("install", "the earlier generation's install %s is still there (%v): the install block removes every g* before it installs", want.planted, statErr)
				}
			}
		} else if readErr == nil && len(entries) > 0 || readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
			miss("install", "%s holds %v (%v), want no install directory:\n%s", plugins, names, readErr, listing)
		}
		contractProofNote("the install directory, %s", strings.TrimSpace(listing))
	}

	if err != nil || !rooted {
		miss("load", "the --extension roots of generation %d cannot be read without its diff and its pod root", ask.generation)
	} else {
		roots := extensionRoots(diff.Rewritten.Argv)
		// Each launcher here is a launcher.Run built from this checkout, whose hello says nestedFiles, and each role
		// runs Oh My Pi, so the daemon writes its Oh My Pi rules as start files of the generation (launcherCommand,
		// internal/runtime/sandbox/launcher.go) and names their directory as a third --extension, after the two
		// plugin roots (agentArgv, internal/runtime/sandbox/manifest.go).
		rules := filepath.Join(root, sandbox.LauncherPrivateDir, generationDir, omprules.Dir)
		wantRoots := []string{filepath.Join(root, "opt", "legion", "pi-envoy"), filepath.Join(root, "opt", "legion", "pi-legion"), rules}
		if want.installs != nil {
			wantRoots = []string{filepath.Join(installed, "pi-envoy"), filepath.Join(installed, "pi-legion"), rules, filepath.Join(installed, "pi-dispatch")}
		}
		if !slices.Equal(roots, wantRoots) {
			miss("load", "generation %d's Oh My Pi loads %v, want %v", ask.generation, roots, wantRoots)
		}
		for i, pkg := range []string{"@sjawhar/pi-envoy", "@sjawhar/pi-legion"} {
			if i >= len(roots) {
				break
			}
			manifest, readErr := readContractProofManifest(roots[i])
			if readErr != nil || manifest.Name != pkg {
				miss("load", "the --extension root %s holds the package %q (%v), want %s", roots[i], manifest.Name, readErr, pkg)
			}
			if pkg == "@sjawhar/pi-legion" && manifest.Legion.DaemonAPIVersion != r.contract {
				miss("load", "the pi-legion %s loads declares contract %d, want this daemon's %d", roots[i], manifest.Legion.DaemonAPIVersion, r.contract)
			}
			contractProofNote("loaded %s %s from %s, declaring contract %d", manifest.Name, manifest.Version, roots[i], manifest.Legion.DaemonAPIVersion)
		}
		if want.installs != nil && len(roots) >= 4 {
			manifest, readErr := readContractProofManifest(roots[3])
			if readErr != nil || manifest.Name != "@sjawhar/pi-dispatch" {
				miss("load", "the --extension root %s holds the package %q (%v), want @sjawhar/pi-dispatch", roots[3], manifest.Name, readErr)
			}
			contractProofNote("loaded %s %s from %s", manifest.Name, manifest.Version, roots[3])
		}
		if slices.Contains(roots, rules) {
			held := map[string]string{}
			walkErr := filepath.WalkDir(rules, func(path string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				rel, err := filepath.Rel(filepath.Dir(rules), path)
				if err != nil {
					return err
				}
				content, err := os.ReadFile(path)
				held[filepath.ToSlash(rel)] = string(content)
				return err
			})
			sent := omprules.Files()
			differ := map[string]bool{}
			for name, content := range sent {
				if got, ok := held[name]; !ok || got != content {
					differ[name] = true
				}
			}
			for name := range held {
				if _, ok := sent[name]; !ok {
					differ[name] = true
				}
			}
			if walkErr != nil || len(differ) > 0 {
				miss("load", "the rule extension %s holds %v (%v), want exactly this legiond's rules %v; missing, extra or changed: %v",
					rules, slices.Sorted(maps.Keys(held)), walkErr, slices.Sorted(maps.Keys(sent)), slices.Sorted(maps.Keys(differ)))
			} else {
				contractProofNote("the rule extension %s holds this legiond's rules %v", rules, slices.Sorted(maps.Keys(held)))
			}
		}
		if want.installs == nil && len(roots) > 1 {
			loaded, loadErr := filepath.EvalSymlinks(roots[1])
			image, imageErr := filepath.EvalSymlinks(filepath.Join(want.image.dir, "pi-legion"))
			if loadErr != nil || imageErr != nil || loaded != image {
				miss("load", "the pi-legion root %s is %s (%v), want the %s image's %s (%v)", roots[1], loaded, loadErr, want.image.name, image, imageErr)
			} else {
				contractProofNote("that pi-legion is the %s image's own", want.image.name)
			}
		}
	}

	if len(missed) > 0 {
		r.failedAt = strings.Join(missed, ", ")
		r.t.FailNow()
	}
}

func (r *contractProofRow) diff(role claim.Role, generation uint64) (testlaunch.Diff, error) {
	var diff testlaunch.Diff
	pattern := filepath.Join(r.evidence, "launch-adapter", fmt.Sprintf("%s-%s-g%d-*.json", r.issue.key, role, generation))
	files, err := filepath.Glob(pattern)
	if err != nil || len(files) == 0 {
		return diff, fmt.Errorf("the launch adapter wrote no diff %s (%v): the launch of generation %d never reached it", pattern, err, generation)
	}
	newest, newestAt := "", time.Time{}
	for _, file := range files {
		if info, err := os.Stat(file); err == nil && info.ModTime().After(newestAt) {
			newest, newestAt = file, info.ModTime()
		}
	}
	body, err := os.ReadFile(newest)
	if err != nil {
		return diff, fmt.Errorf("read the launch adapter's diff %s: %w", newest, err)
	}
	if err := json.Unmarshal(body, &diff); err != nil {
		return diff, fmt.Errorf("decode the launch adapter's diff %s: %w", newest, err)
	}
	contractProofNote("the launch adapter's diff of generation %d: %s", generation, newest)
	return diff, nil
}

func (r *contractProofRow) keepListing(plugins string) string {
	r.t.Helper()
	var lines []string
	err := filepath.WalkDir(plugins, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(plugins, path)
		depth := strings.Count(rel, string(filepath.Separator))
		switch {
		case entry.IsDir() && depth > 3:
			return fs.SkipDir
		case entry.IsDir(), entry.Name() == "package.json", entry.Name() == "planted":
			lines = append(lines, rel)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		lines = []string{"(" + plugins + " does not exist)"}
	} else if err != nil {
		lines = append(lines, "(walk: "+err.Error()+")")
	}
	listing := plugins + ":\n  " + strings.Join(lines, "\n  ") + "\n"
	name := "install-" + strings.NewReplacer("/", "-", " ", "-").Replace(r.name) + ".txt"
	if err := os.WriteFile(filepath.Join(r.evidence, name), []byte(listing), 0o644); err != nil {
		r.t.Errorf("write the install listing %s: %v", name, err)
	}
	return listing
}

func contractProofNames(entries []fs.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func startWrapperOf(argv []string) (string, bool) {
	at := slices.Index(argv, "--")
	if at < 0 || len(argv) < at+4 || argv[at+1] != "/bin/sh" || argv[at+2] != "-c" {
		return "", false
	}
	return argv[at+3], true
}

func installLine(plugins legionruntime.PluginInstall) string {
	line := "/usr/local/bin/bun add --backend=copyfile --exact " + shellprefix.Literal(plugins.PiLegion) + " " + shellprefix.Literal(plugins.PiEnvoy)
	if plugins.PiDispatch != "" {
		line += " " + shellprefix.Literal(plugins.PiDispatch)
	}
	return line
}

func installLineOf(script string) string {
	for _, line := range strings.Split(script, "\n") {
		if strings.Contains(line, "/usr/local/bin/bun add") {
			return strings.TrimSpace(line)
		}
	}
	return "no bun add"
}

func extensionRoots(argv []string) []string {
	var roots []string
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "--extension" {
			roots = append(roots, argv[i+1])
		}
	}
	return roots
}

func samePair(got, want *legionruntime.PluginInstall) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return *got == *want
}

func describePair(pair *legionruntime.PluginInstall) string {
	if pair == nil {
		return "no plugins"
	}
	if pair.PiDispatch != "" {
		return fmt.Sprintf("plugins %s, %s and %s (contract %d)", pair.PiLegion, pair.PiEnvoy, pair.PiDispatch, pair.Contract)
	}
	return fmt.Sprintf("plugins %s and %s (contract %d)", pair.PiLegion, pair.PiEnvoy, pair.Contract)
}

func describeInPlace(inPlace bool) string {
	if !inPlace {
		return ""
	}
	return ", in place of a refused Resume (InPlaceOfResume)"
}

func (r *contractProofRow) retired(before contractProofBefore, marker string) {
	r.t.Helper()
	if logged := r.rig.logged(contractProofRetired, map[string]string{"claim": string(r.token)}); logged <= before.retired {
		r.fails("retired", "the daemon logged no retirement of %s for prompt failures, so the relaunch is no retirement's", r.token)
	}
	var recall hindsightRecall
	var asked bool
	r.within("recall-held", "the end of the hold of the recall of the task carrying "+marker, func() bool {
		recall, asked = r.hindsight.recallCarrying(marker)
		return asked && !recall.ended.IsZero()
	})
	if recall.held < busyRecallHold || recall.ended.Sub(recall.at) >= busyRecallHold {
		r.fails("recall-held", "the task carrying %s was to wait on its memory recall until the retirement cut the %s hold off, and the stand-in read %s",
			marker, busyRecallHold, recall.describe(asked))
	}
	contractProofNote("the retirement of %s cut off the recall of the task carrying %s: %s", r.token, marker, recall.describe(asked))
}

func (r *contractProofRow) staleBy(before contractProofBefore) contractProofAsk {
	r.t.Helper()
	first := r.staleAsk(before)
	r.staleRefusal(before, first)
	return first
}

func (r *contractProofRow) staleAsk(before contractProofBefore) contractProofAsk {
	r.t.Helper()
	first := r.awaitAsk("stale", "the Resume after "+string(r.token)+"'s retirement", before.asks, func(ask contractProofAsk) bool {
		return ask.claim == r.token
	})
	if first.op != "Resume" || first.plugins != nil {
		r.fails("stale", "the relaunch after the retirement was a %s carrying %s, want a Resume carrying no plugins", first.op, describePair(first.plugins))
	}
	return first
}

func (r *contractProofRow) staleRefusal(before contractProofBefore, first contractProofAsk) {
	r.t.Helper()
	r.within("stale", "the daemon's refusal of a registration of "+string(r.token)+" on D-1 ("+strconv.Itoa(r.older)+")", func() bool {
		return r.registerRefusals(r.token, r.older) > before.registerRefused
	})
	diff, err := r.diff(r.issue.role, first.generation)
	if err != nil {
		r.fails("stale", "%v", err)
	}
	if script, wrapped := startWrapperOf(diff.Original.Argv); wrapped {
		r.fails("stale", "the start command of generation %d, a Resume carrying no plugins, carries a start wrapper, want none:\n%s", first.generation, script)
	}
	contractProofNote("the Resume of generation %d carried no plugins and its start command no start wrapper, so it installed nothing; the daemon refused a registration of %s on contract %d after it: the claim is stale",
		first.generation, r.token, r.older)
}

func (r *contractProofRow) refusedResume(before contractProofBefore) contractProofAsk {
	r.t.Helper()
	rt := r.runtime()
	at := -1
	r.within("spec", "the relaunch of "+string(r.token), func() bool {
		asks := rt.recorded()
		for i := min(before.asks, len(asks)); i < len(asks); i++ {
			if asks[i].claim == r.token {
				at = i
				return true
			}
		}
		return false
	})
	var resume contractProofAsk
	r.within("refused", "the runtime's answer to the relaunch of "+string(r.token), func() bool {
		resume = rt.recorded()[at]
		return resume.answered
	})
	switch {
	case resume.op != "Resume" || resume.plugins != nil:
		r.fails("spec", "the relaunch after the retirement was a %s carrying %s, want a Resume carrying no plugins", resume.op, describePair(resume.plugins))
	case resume.resumeFile != before.claim.SessionFile && resume.resumeSession != before.claim.Session:
		r.fails("session", "the Resume continues %q (file %q), want the claim's session %s (file %s)",
			resume.resumeSession, resume.resumeFile, before.claim.Session, before.claim.SessionFile)
	case !errors.Is(resume.err, legionruntime.ErrResumeDirectoryUnknown):
		r.fails("refused", "the runtime answered the Resume of %s at generation %d with %v, want runtime.ErrResumeDirectoryUnknown: the kept pod runs the older image and records no contract",
			r.token, resume.generation, resume.err)
	}
	contractProofNote("the daemon asked the runtime a Resume of %s, generation %d, whose spec carries %s, and the runtime refused it: %v",
		r.token, resume.generation, describePair(resume.plugins), resume.err)
	next := r.awaitAsk("spec", "the launch of "+string(r.token)+" in place of its refused Resume", at+1, func(ask contractProofAsk) bool {
		return ask.claim == r.token
	})
	if next.generation != resume.generation {
		r.fails("spec", "the launch after the refused Resume of generation %d is of generation %d, want the same: the fresh agent starts in the Resume's own try",
			resume.generation, next.generation)
	}
	if logged := r.rig.logged(contractProofResumeRefused, map[string]string{"claim": string(r.token)}); logged != before.refused+1 {
		r.fails("refused", "the daemon logged %d lines %q for %s since before its relaunch, want one", logged-before.refused, contractProofResumeRefused, r.token)
	}
	contractProofNote("the daemon logged %q for %s", contractProofResumeRefused, r.token)
	return next
}

func (r *contractProofRow) olderContract() {
	before := r.ready()
	r.buildOn(r.olderImage, r.older, true, before.claim)
	planted := r.plant(r.issue.role, before.claim.Generation)
	marker := r.silent()
	ask := r.awaitAsk("spec", "the relaunch of "+string(r.token), before.asks, func(ask contractProofAsk) bool { return ask.claim == r.token })
	r.observe(before, ask, contractProofWant{op: "Resume", token: r.token, role: r.issue.role, installs: &r.pinned, image: r.olderImage, planted: planted})
	r.retired(before, marker)
	r.settle(r.token)
}

func (r *contractProofRow) noRecordOtherImage() {
	before := r.ready()
	r.buildOn(r.olderImage, r.older, false, before.claim)
	planted := r.plant(r.issue.role, before.claim.Generation)
	marker := r.silent()
	ask := r.refusedResume(before)
	r.observe(before, ask, contractProofWant{op: "Spawn", inPlace: true, token: r.token, role: r.issue.role, spec: &r.configuredPair,
		installs: &r.configuredPair, image: r.olderImage, planted: planted})
	r.retired(before, marker)
	r.settle(r.token)
}

func (r *contractProofRow) daemonsContractOtherImage() {
	before := r.ready()
	r.buildOn(r.other, r.contract, true, before.claim)
	marker := r.silent()
	ask := r.awaitAsk("spec", "the relaunch of "+string(r.token), before.asks, func(ask contractProofAsk) bool { return ask.claim == r.token })
	r.observe(before, ask, contractProofWant{op: "Resume", token: r.token, role: r.issue.role, image: r.other})
	r.retired(before, marker)
	r.settle(r.token)
}

func (r *contractProofRow) noRecordConfiguredImage() {
	before := r.ready()
	r.buildOn(r.configured, r.contract, false, before.claim)
	marker := r.silent()
	ask := r.awaitAsk("spec", "the relaunch of "+string(r.token), before.asks, func(ask contractProofAsk) bool { return ask.claim == r.token })
	r.observe(before, ask, contractProofWant{op: "Resume", token: r.token, role: r.issue.role, image: r.configured})
	r.retired(before, marker)
	r.settle(r.token)
}

func (r *contractProofRow) staleClaim() {
	before := r.ready()
	r.buildOn(r.olderImage, r.contract, true, before.claim)
	planted := r.plant(r.issue.role, before.claim.Generation)
	marker := r.silent()
	r.staleBy(before)
	r.retired(before, marker)
	ask := r.awaitAsk("spec", "a relaunch of "+string(r.token)+" whose spec carries plugins", before.asks, func(ask contractProofAsk) bool {
		return ask.claim == r.token && ask.plugins != nil
	})
	r.observe(before, ask, contractProofWant{op: "Resume", token: r.token, role: r.issue.role, spec: &r.configuredPair,
		installs: &r.configuredPair, image: r.olderImage, planted: planted})
	r.settle(r.token)
}

func (r *contractProofRow) replacedPod() {
	before := r.ready()
	r.buildOn(r.olderImage, r.contract, true, before.claim)
	rt := r.runtime()
	hold := rt.holdInstallingResume(r.t, r.token)
	marker := r.silent()
	first := r.staleAsk(before)
	select {
	case <-hold.reached:
	case <-time.After(contractProofWithin):
		r.fails("spec", "no Resume of %s carrying plugins reached the runtime within %s", r.token, contractProofWithin)
	}
	r.rig.kube.endPod(r.t, r.issue.pod)
	r.within("pod", "the runtime to read "+r.issue.key+"'s pod as not live", func() bool {
		_, live := rt.IssuePodContract(r.issue.key)
		return !live
	})
	contractProofNote("held the Resume of %s carrying plugins, and the stand-in reported its pod %s ended", r.token, before.uid)
	hold.let()
	r.staleRefusal(before, first)
	r.retired(before, marker)
	ask := r.awaitAsk("spec", "the held relaunch of "+string(r.token), before.asks, func(ask contractProofAsk) bool {
		return ask.claim == r.token && ask.plugins != nil
	})
	r.observe(before, ask, contractProofWant{op: "Resume", token: r.token, role: r.issue.role, spec: &r.configuredPair,
		image: r.configured, replaced: true})
	r.settle(r.token)
}

func (r *contractProofRow) spawn() {
	implementer := r.ready()
	r.buildOn(r.configured, r.older, true, implementer.claim)
	architect, err := claim.NewToken(r.rig.project, r.issue.key, claim.RoleArchitect)
	if err != nil {
		r.fails("claim", "the architect's token of %s: %v", r.issue.key, err)
	}
	if held, found := r.claim(architect); found {
		r.fails("claim", "the daemon already holds the architect's claim %s (%s, session %q), want a new claim", architect, held.State, held.Session)
	}
	before := implementer
	before.claim = api.OperatorClaim{Token: architect}
	enqueueOutbox(r.t, r.rig.pool, r.rig.records, mustOutboxRow(r.t, r.issue.key,
		record.SuperviseRequest{Op: "start", Tree: r.issue.key, Role: claim.RoleArchitect, Generation: 1}, time.Now()))
	contractProofNote("started the root architect %s of %s, a claim with no session", architect, r.issue.key)
	ask := r.awaitAsk("spec", "the launch of "+string(architect), before.asks, func(ask contractProofAsk) bool { return ask.claim == architect })
	r.observe(before, ask, contractProofWant{op: "Spawn", token: architect, role: claim.RoleArchitect, image: r.configured})
	r.settle(architect)
}
