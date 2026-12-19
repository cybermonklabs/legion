//go:build e2e

// The real-process proof that a relaunch of a claim speaks this daemon's plugin contract, and that a
// pod whose plugins already speak it installs nothing: scripts/e2e/relaunch-plugin-contract.sh
// builds this driver with `-tags e2e` and runs its one test. Let D be api.DaemonAPIVersion(). A
// claim whose process registered on D and whose relaunch carries no plugin pair of its own
// (daemon/specs.go: stalePluginInstall answers none for it) is relaunched into the pod it already
// runs in. The Sandbox runtime keeps that pod and decides, in relaunch (runtime/sandbox/relaunch.go),
// whether the start installs the pair this daemon pins (sandbox.Options.Plugins): by the contract
// the pod's template records of the daemon that made it (anotherContract), and by the pod's image
// where the template records none (podImageDrift). A Resume into a kept pod on another image than
// the configured one whose template records no contract, or one below the task-branch adoption
// entry (api.DaemonAPITaskBranchAdoption), never reaches that decision: that pod's Oh My Pi may not
// take --resume-in-cwd, so the runtime refuses the Resume (resumeDirectoryUnknown,
// runtime.ErrResumeDirectoryUnknown), and the claim starts a fresh agent in the pod in its place,
// a Spawn carrying InPlaceOfResume and the pair the daemon's configuration names
// (specs.stalePluginInstall), which that Spawn installs (supervise's startFresh). Each row below
// reads what the runtime did by what really ran: the start wrapper the launch adapter saw, the
// files bun installed, the plugins Oh My Pi loaded and the contract its pi-legion registered on
// through the daemon's API.
//
// The backend is the idle rig (idle_rig_test.go): the real daemon `run` over its own PostgreSQL and
// NATS, the real Sandbox runtime over the rig's Kubernetes API stand-in (issueSandboxAPI), and one
// real single-role `launcher.Run` per role of each pod the stand-in reports Ready. Each launcher
// starts the launch adapter (testdata/launch-adapter, launch_adapter_rig_test.go) as the role's
// `legion`, which puts the pod root of that role in front of each pod path of the start command
// and execs the real `legion worker-shim` built from this checkout, so the shim runs the real start
// wrapper with its install block and plugin check (runtime/sandbox/plugins.go: startScript,
// installBlock, pluginCheckScript), the run's own bun and node, and the real Oh My Pi
// LEGION_TEST_OMP names, which loads the plugins its --extension roots name and registers through
// the daemon's API. Container isolation, uid 1000, gVisor and the worker image's own file layout
// are not proven here: the kind proofs and the Sandbox runtime's live lifecycle test
// (runtime/sandbox/live_lifecycle_test.go: checkStalePluginInstall) cover them.
//
// The builds. The driver packs, once, with scripts/e2e/lib/pack-plugin.sh, pi-envoy, a pi-legion
// that declares D and a pi-legion that declares D-1 (--daemon-contract). It refuses a D-1 below
// api.DaemonAPIFloor(), since a pod below the floor gets a floor round and the row would turn into
// a replacement, and a D-1 below api.DaemonAPITaskBranchAdoption(), since the runtime refuses a
// Resume into a pod on another image recorded below it, so older-contract and operator-resume
// would start a fresh agent in place of their Resume. Each image the stand-in serves has a
// directory of its own holding its two plugin roots, each tarball unpacked as worker.Dockerfile
// unpacks the image's (`tar xzf --strip-components=1`): the configured image (idleRigImage) and
// the other image at D (contractProofOtherImage) carry the pi-legion that declares D, the older
// image (idleRigOlderImage) the one that declares D-1, each beside pi-envoy. The adapter's pod
// root links /opt/legion/pi-envoy and /opt/legion/pi-legion through a link of the issue's own to
// the directory of the image the stand-in records for the issue's pod, which the driver moves
// whenever it moves that image. The pair this daemon pins (sandbox.Options.Plugins, set through
// the rig's launchTools) is the D pi-legion and the pi-envoy tarballs as the pack wrote them; the
// pair the daemon's configuration names (runtime.kubernetes.plugins, which a stale claim's own
// launch spec carries, and so does the Spawn of a fresh agent in place of a refused Resume,
// specs.stalePluginInstall) is a copy of the same two tarballs at paths of its own, so the start
// wrapper's install line says which of the two pairs a start installed.
//
// What each row reads:
//
//   - the relaunch's spec: every Spawn and Resume the daemon asks of the runtime, with its plugin
//     pair, the session it continues, whether it is a fresh agent's in place of a refused Resume
//     (InPlaceOfResume), and the runtime's answer, which a recorder around the runtime keeps
//     (contractProofRuntime, set through the rig's wrapRuntime);
//   - the refusal: on the row whose Resume the runtime refuses, the error the recorder kept and
//     the daemon's own line of the fresh agent it starts in its place (contractProofResumeRefused);
//   - the start command: the adapter's diff of the relaunched generation (testlaunch.Diff), whose
//     original argv holds the start wrapper and the pair its install line names, or no wrapper, and
//     whose rewritten argv names the --extension roots Oh My Pi loaded;
//   - the install: the directory
//     legion/scratch/state/<slot>/legion-plugins/g<generation>/node_modules/@sjawhar/pi-{envoy,legion}
//     under the pod root, present with each package.json on a row that installs, with the earlier
//     generation's directory the row planted removed by the install block, and absent on every
//     other row;
//   - the loaded plugins: the package.json each --extension root holds, and on a row that installs
//     nothing, the image directory that root resolves to;
//   - the registration: every call to POST /legion/v1/claims/register, kept with the daemon's
//     answer by a recorder in front of the daemon's API that every role's LEGION_DAEMON_URL names
//     (rigCalls), and GET /legion/v1/operator/claims?token= for the claim's pluginContract,
//     generation and session. The first registration of the relaunched generation must be on D: a
//     later generation on D after a refusal is no pass;
//   - the stale registration's refusal: on stale-claim/explicit-pair and replaced-pod, the
//     daemon's own "api: refused a claim request" line for the claim on D-1 (registerRefusals),
//     since the relaunch a stale registration raises can stop the registering process before the
//     daemon's answer reaches the recorder;
//   - the retirement: on every row but Spawn and operator-resume, the daemon's own "supervise:
//     retired after prompt failures" line for the claim, and the Hindsight stand-in's recall of the
//     task carrying the row's marker, which the retirement must cut off before its hold has run
//     (retired);
//   - the pod: its uid on the stand-in (controllerSandboxPodOf) and its launcher starts
//     (idleRigPods.starts).
//
// The stimulus of the rows a prompt failure relaunches is a real Oh My Pi that acknowledges a task
// and starts no turn: every pane's memory overlay names a Hindsight stand-in (newHindsightStandin,
// busy_relaunch_live_test.go), and the row has it hold the recall of the next prompt carrying the
// row's marker (holdNext) past the daemon's own wait for the turn, with prompt_failure_limit 1, so
// one silent failure retires the process, and the retirement keeps its session. Every turn that
// does start is answered by one model stand-in (newPaneStandin, claim_compaction_live_test.go).
//
// The rows, each on a claim of its own issue, each a subtest of its own, so one that fails ends
// there and the next still runs:
//
//   - older-contract: the template records D-1, at or above the task-branch adoption entry, and
//     the pod runs the older image; the Resume installs the pinned pair, and the first
//     registration declares D;
//   - no-record/other-image: the template records no contract and the pod runs the older image;
//     the runtime refuses the Resume of the claim's session, which carries no pair, and the claim's
//     fresh agent in its place, a Spawn carrying InPlaceOfResume and the configured pair, installs
//     that pair into the same pod, and its first registration, in a new session, declares D;
//   - daemons-contract/other-image: the template records D and the pod runs the other image, whose
//     pair speaks D; the Resume installs nothing and loads the image's pair, which registers D;
//   - no-record/configured-image: no recorded contract, the configured image; the Resume installs
//     nothing and loads the configured image's pair;
//   - stale-claim/explicit-pair: a claim whose own launch spec carries the configured pair. It
//     becomes stale by a real refused registration: its pod runs the older image while its template
//     records D, so the Resume after its silent failure installs nothing, its process registers on
//     D-1 and the daemon refuses it, and the relaunch that refusal raises carries the pair, which is
//     installed and loaded and registers D;
//   - replaced-pod: such a stale claim whose pod the stand-in reports ended while the runtime holds
//     that relaunch's Resume, so the launch replaces the pod onto the configured image (relaunch's
//     forced "the pod was not live"); a new pod, nothing installed into it (installing && replace
//     clears the pair), and its image's pair registers D;
//   - Spawn: the root architect's new claim, with no session, in a kept pod on the configured image
//     whose template records D-1: a new session, nothing installed, the configured image's pair
//     registers D;
//   - operator-resume: as older-contract, but the relaunch is the operator's stop and retry: the
//     stop ends only the role's process, keeps the pod and leaves the claim queued with its
//     session, and the retry resumes that session.
//
// Each row prints `== <row>`, what it read and `ok <row> (<s>s)`, or `FAIL <row> at <assertion>
// (<s>s)`. The run's evidence, the directory that holds LEGION_E2E_DAEMON_LOG, gets the adapter's
// redacted diffs (launch-adapter/), every registration with its boot token and secret redacted
// (registrations.json), each row's install-directory listing (install-<row>.txt) and the daemon's
// own log.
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
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testlaunch"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// contractProofOtherImage is a worker image other than the configured one (idleRigImage) whose own
// pi-legion declares this daemon's contract, pinned by digest: the image of a pod a daemon of this
// contract built from another configuration.
const contractProofOtherImage = "ghcr.io/example/worker@sha256:" + "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

// contractProofWithin bounds each wait of a row: a relaunch, its install of the pair and its
// registration, or a claim settling after its turn. A relaunch into a kept pod starts Oh My Pi in
// seconds and the install from tarballs takes seconds more, so the bound is a fault's and no
// measure: a row whose relaunch never comes fails at it, by name, and the next row runs.
const contractProofWithin = 5 * time.Minute

// contractProofProvider is the provider name the run's models.yml gives the one model stand-in
// every pane talks to.
const contractProofProvider = "relaunchpane"

// contractProofProfile is the Oh My Pi profile every pane runs under, in the run's own HOME.
const contractProofProfile = "legion-relaunch-plugin-contract"

// contractProofRegister is the route a pane's pi-legion registers on.
const contractProofRegister = "/legion/v1/claims/register"

// contractProofResumeRefused is the daemon's line of a Resume the runtime refused with
// runtime.ErrResumeDirectoryUnknown, written before the claim spawns a fresh agent in its place
// (supervise's forgetLine for SessionLossResumeDirectoryUnknown, which startFresh writes with the
// claim and the session it forgets).
const contractProofResumeRefused = "supervise: the pod cannot show that its Oh My Pi takes --resume-in-cwd, so the claim does not resume the recorded session there, forgets it and starts a fresh agent in the pod's launch directory, charged nothing"

// The issues of the rows, by the name the rig calls each.
const (
	contractProofOlder           = "older-contract"
	contractProofNoRecordOther   = "no-record-other-image"
	contractProofDaemons         = "daemons-contract-other-image"
	contractProofNoRecordHere    = "no-record-configured-image"
	contractProofStale           = "stale-claim"
	contractProofReplaced        = "replaced-pod"
	contractProofSpawn           = "spawn"
	contractProofOperatorResumed = "operator-resume"
)

// contractProofImage is one image the stand-in serves: its reference, the directory of its plugin
// roots, and the contract its pi-legion declares.
type contractProofImage struct {
	name, ref, dir string
	contract       int
}

// contractProofLive is one run of the proof: the rig, what wraps the runtime and the daemon's API,
// the launch adapter's half, the images, the two pairs and the stand-ins.
type contractProofLive struct {
	t        *testing.T
	rig      *idleWakeRig
	recorder atomic.Pointer[contractProofRuntime]
	calls    *rigCalls
	adapter  *launchAdapterRig
	evidence string

	// contract is D, this daemon's contract, and older is D-1.
	contract, older int
	// configured, older and other are the three images; images is them by reference.
	configured, olderImage, other contractProofImage
	images                        map[string]contractProofImage
	// links holds, for each issue, the link its pods' roots name for /opt/legion's plugins, to the
	// directory of the image its pod runs (pointImage).
	links   string
	linksMu sync.Mutex

	// pinned is the pair this daemon pins (sandbox.Options.Plugins), and configured the pair its
	// configuration names (runtime.kubernetes.plugins), which a stale claim's launch spec carries.
	pinned, configuredPair legionruntime.PluginInstall

	adapterTool string
	agent       []string
	hindsight   *hindsightStandin
}

// TestARelaunchSpeaksTheDaemonsContractAndAPodThatSpeaksItInstallsNothingLive runs the eight rows
// over one rig, each on a claim of its own issue.
func TestARelaunchSpeaksTheDaemonsContractAndAPodThatSpeaksItInstallsNothingLive(t *testing.T) {
	// Not parallel: it names the launch adapter's mapping in the process's environment, which every in-process launcher hands its role (t.Setenv, newLaunchAdapterRig).
	l := newContractProofLive(t)
	l.row("older-contract", contractProofOlder, (*contractProofRow).olderContract)
	l.row("no-record/other-image", contractProofNoRecordOther, (*contractProofRow).noRecordOtherImage)
	l.row("daemons-contract/other-image", contractProofDaemons, (*contractProofRow).daemonsContractOtherImage)
	l.row("no-record/configured-image", contractProofNoRecordHere, (*contractProofRow).noRecordConfiguredImage)
	l.row("stale-claim/explicit-pair", contractProofStale, (*contractProofRow).staleClaim)
	l.row("replaced-pod", contractProofReplaced, (*contractProofRow).replacedPod)
	l.row("Spawn", contractProofSpawn, (*contractProofRow).spawn)
	l.row("operator-resume", contractProofOperatorResumed, (*contractProofRow).operatorResume)
}

// newContractProofLive builds everything a pane needs before the daemon boots — `legion`, the
// launch adapter, the three plugin builds, the image directories, the two pairs, an Oh My Pi home
// and profile of the run's own and the stand-ins — then boots the rig with one issue per row and
// waits until every row's implementer registered and took its phase's task.
func newContractProofLive(t *testing.T) *contractProofLive {
	t.Helper()
	omp := testbin.OMP(t)
	contract, floor, resumeInCWD := api.DaemonAPIVersion(), api.DaemonAPIFloor(), api.DaemonAPITaskBranchAdoption()
	if contract-1 < floor {
		t.Fatalf("D-1 is %d, below the floor %d: a pod that records it gets a floor round, so the older rows would replace their pods", contract-1, floor)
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
	olderTarball := packContractProofPlugin(t, root, work, "pi-legion", strconv.Itoa(l.older))
	l.configured = l.image(t, work, "configured", idleRigImage, envoyTarball, legionTarball, contract)
	l.other = l.image(t, work, "other", contractProofOtherImage, envoyTarball, legionTarball, contract)
	l.olderImage = l.image(t, work, "older", idleRigOlderImage, envoyTarball, olderTarball, l.older)
	l.images = map[string]contractProofImage{idleRigImage: l.configured, contractProofOtherImage: l.other, idleRigOlderImage: l.olderImage}
	l.pinned = legionruntime.PluginInstall{PiLegion: legionTarball, PiEnvoy: envoyTarball, Contract: contract}
	l.configuredPair = legionruntime.PluginInstall{
		PiLegion: copyContractProofFile(t, legionTarball, filepath.Join(work, "configured-pair")),
		PiEnvoy:  copyContractProofFile(t, envoyTarball, filepath.Join(work, "configured-pair")),
		Contract: contract,
	}
	contractProofNote("the pinned pair %s and %s; the configured pair, the same builds, %s and %s",
		l.pinned.PiLegion, l.pinned.PiEnvoy, l.configuredPair.PiLegion, l.configuredPair.PiEnvoy)
	if err := os.MkdirAll(l.links, 0o755); err != nil {
		t.Fatal(err)
	}

	stand := newPaneStandin(t, contractProofProvider)
	l.hindsight = newHindsightStandin(t)
	l.agent = l.ompAgent(t, work, omp, stand.url)
	l.adapter = newLaunchAdapterRig(t, legion, filepath.Join(l.evidence, "launch-adapter"), bun)

	// Registered before the rig, so it runs after the rig's own cleanups have stopped the daemon
	// and every pod: the evidence it writes is the whole run's.
	t.Cleanup(l.keepEvidence)
	l.rig = newIdleWakeRigWith(t, idleRigOptions{Tune: l.tune}, nil,
		contractProofOlder, contractProofNoRecordOther, contractProofDaemons, contractProofNoRecordHere,
		contractProofStale, contractProofReplaced, contractProofSpawn, contractProofOperatorResumed)
	l.noteNATS()
	return l
}

// tune is the rig's Tune: the pairs, the budget and clocks a silent failure is measured by, the
// session table Oh My Pi writes, the recorders around the daemon's API and its runtime, the tools
// every role runs, and the record of each pod root the launch adapter reads.
func (l *contractProofLive) tune(r *idleWakeRig) {
	// The stand-in reports each pod Ready during the rig's boot, before newIdleWakeRigWith answers
	// the rig, and podReady reads the rig's issues.
	l.rig = r
	t := l.t
	r.cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: l.configuredPair.PiLegion, PiEnvoy: l.configuredPair.PiEnvoy}
	// One acknowledged prompt that starts no turn retires the process, and the retirement keeps the
	// claim's session, so the relaunch is a Resume of it.
	r.cfg.PromptFailureLimit = 1
	// Real timers: the wait for an acknowledged prompt's turn is the machine's own (noTurn), and the
	// runtime looks at its processes every second.
	r.clock = supervise.RealClock{}
	r.cfg.ProbeInterval = time.Second
	// No update round opens over a pod while a row reads it: the rows' pods drift by image or by
	// recorded contract, as an earlier release's pods do while their rounds wait.
	r.orphanSweep = time.Hour
	l.ompSessionTables(r)

	transport := &http.Transport{}
	l.calls = &rigCalls{target: r.cfg.DaemonURL, client: &http.Client{Transport: transport}}
	front := httptest.NewServer(contractProofCalls{rigCalls: l.calls, heard: r.agents.heardRegistration})
	t.Cleanup(func() {
		front.Close()
		transport.CloseIdleConnections()
	})
	// The Sandbox runtime tells each pane the board's Dispatch URL. The real plugins also read
	// their identity, open asks, delivered answers and an issue's graph and coverage there; this
	// proof's front answers those reads as Dispatch answers them for this board and delegates
	// every other request to the strict board.
	dispatch := httptest.NewServer(contractProofDispatch{board: r.board})
	t.Cleanup(dispatch.Close)
	pinned := l.pinned
	r.launchTools = func(o *sandbox.Options) {
		o.Tools.Legion = l.adapterTool
		o.Agent = slices.Clone(l.agent)
		o.DaemonURL = front.URL
		o.DispatchURL = dispatch.URL
		o.Plugins = &pinned
	}
	r.wrapRuntime = func(rt *sandbox.Runtime) legionruntime.Runtime {
		recorder := &contractProofRuntime{Runtime: rt}
		l.recorder.Store(recorder)
		return recorder
	}
	r.kube.mu.Lock()
	r.kube.onPodReady = l.podReady
	r.kube.mu.Unlock()
}

// ompSessionTables replaces the rig's session table, which its scripted agent writes a row of at
// each registration (idleRigSessionTable), with Oh My Pi's own two tables, which the real Oh My Pi
// writes every session to under OMP_SESSION_STORAGE=sql, made once here so the panes that start
// together at the boot each find them.
func (l *contractProofLive) ompSessionTables(r *idleWakeRig) {
	t := l.t
	ctx := context.Background()
	if _, err := r.pool.Exec(ctx, "drop table if exists omp_session_files"); err != nil {
		t.Fatalf("drop the rig's own session table: %v", err)
	}
	// The pool's DSN carries pgxpool's own keys (pool_max_conns), which a pgx connection sends to the
	// server as settings the server refuses. The session database is read with no pool, as the
	// launcher's client and Oh My Pi's read it, so its URL is the same database's with none of them.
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

// podReady is the stand-in's onPodReady: it points the issue's image link at the directory of the
// image the stand-in made the pod on, and starts a launcher for the implementer and the architect
// of the pod as the rig's own podReady does, recording, before each launcher starts, the pod root
// the launch adapter runs that role in.
func (l *contractProofLive) podReady(pod, uid string, roles map[string]string) {
	r := l.rig
	issue, ok := l.issueOfPod(pod)
	if !ok {
		// A pod of no issue, the repository cache's, gets what the rig's own podReady gives it.
		r.podReady(pod, uid, roles)
		return
	}
	if err := l.pointImage(issue.key, r.kube.podImage(pod)); err != nil {
		l.t.Errorf("the pod %s of %s: %v", pod, issue.key, err)
		return
	}
	workspace, err := sandbox.WorkspaceDir(ghrepo.MustParse(liveRepo), issue.key)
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
	at := launchAdapterPod{issue: issue.key, image: l.imageLink(issue.key), workspace: workspace, workspaceDir: r.pods.issueWorkspace(issue.key)}
	r.pods.podReady(pod, uid, issue.key, wanted, func(role, dir string, _ *idleRigPodProcesses) {
		r.agents.setPrivate(issue.key, role, dir)
		if err := l.adapter.record(at, role, dir); err != nil {
			l.t.Errorf("record the pod root of %s/%s for the launch adapter: %v", pod, role, err)
		}
	})
}

// issueOfPod is the rig's issue whose claims run in pod.
func (l *contractProofLive) issueOfPod(pod string) (idleRigIssue, bool) {
	for _, issue := range l.rig.issues {
		if issue.pod == pod {
			return issue, true
		}
	}
	return idleRigIssue{}, false
}

// imageLink is the link the pod roots of issue name for /opt/legion's two plugin roots.
func (l *contractProofLive) imageLink(issue string) string { return filepath.Join(l.links, issue) }

// pointImage points issue's image link at the directory of the image ref: the image the stand-in
// records for the issue's pod, which a pod root's /opt/legion follows. The link is replaced whole,
// so a launch that reads it meanwhile finds the one image or the other.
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

// noteNATS prints the version of the nats-server the rig's testnats.URL handed it.
func (l *contractProofLive) noteNATS() {
	contractProofNote("nats-server %s, the server testnats.URL handed the rig", l.rig.natsVersion())
}

// ---- the builds ------------------------------------------------------------------------------------

// packContractProofPlugin packs pkg with scripts/e2e/lib/pack-plugin.sh into a directory of its own
// and answers the tarball's path; contract, where it is not empty, is the --daemon-contract the
// packed pi-legion declares in place of the tree's.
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

// image makes the directory of one image's plugin roots, pi-envoy and pi-legion, each tarball
// unpacked as worker.Dockerfile unpacks the image's, and holds the unpacked pi-legion to the
// contract the image's pi-legion declares.
func (l *contractProofLive) image(t *testing.T, work, name, ref, envoy, legion string, contract int) contractProofImage {
	t.Helper()
	dir := filepath.Join(work, "images", name)
	for pkg, tarball := range map[string]string{"pi-envoy": envoy, "pi-legion": legion} {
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

// copyContractProofFile copies the file at path into dir and answers the copy's path.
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

// contractProofManifest is what a row reads of a plugin root's package.json.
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

// ompAgent makes the run's Oh My Pi home and profile and answers the agent command every role runs
// (sandbox.Options.Agent): the run's Oh My Pi under that home and profile and the overlays the
// panes are told, before the arguments the runtime appends. The home holds the natives the binary
// would otherwise extract (testbin.OMPHome) and no plugin, since a pod's plugins are --extension
// roots its profile leaves unlinked; the profile names the one model stand-in. The overlays are
// the operator's, which turns the host's own retry off, the role's, which names the stand-in's
// model for every model role, and the memory overlay, which turns Hindsight on at the run's
// stand-in with the features that would call it beside the recall off and the pause after a failed
// recall off too, so every prompt recalls and a row can hold the recall of its task.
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
		"# Written by packages/daemon/internal/daemon/relaunch_plugin_contract_live_test.go.\nproviders:\n"+
			"  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        contextWindow: 200000\n        maxTokens: 8192\n",
		contractProofProvider, model, contractProofProvider+standinModelID, contractProofProvider))
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/relaunch_plugin_contract_live_test.go.\n"+
			"enabledModels:\n  - "+standinModel(contractProofProvider)+"\n"+
			// A fresh profile opens Oh My Pi's setup wizard, and a pane waiting on it never starts.
			"startup:\n  setupWizard: false\n")
	overlays := filepath.Join(work, "overlays")
	if err := os.MkdirAll(overlays, 0o700); err != nil {
		t.Fatal(err)
	}
	operator, role, memory := filepath.Join(overlays, "operator.yml"), filepath.Join(overlays, "role.yml"), filepath.Join(overlays, "memory.yml")
	writeProofFile(t, operator, "# The operator's pane overlay, which every pane names first.\nretry:\n  enabled: false\n")
	writeRoleOverlay(t, role, standinModel(contractProofProvider))
	writeProofFile(t, memory, fmt.Sprintf("# The pane's memory overlay: Hindsight, at the run's own stand-in.\n"+
		"memory:\n  backend: hindsight\nhindsight:\n  apiUrl: %s\n  mentalModelsEnabled: false\n  autoRetain: false\n  recallCooldownMs: 0\n", l.hindsight.url))
	env, err := exec.LookPath("env")
	if err != nil {
		t.Fatalf("no env on PATH, which the agent command sets the run's Oh My Pi home with: %v", err)
	}
	contractProofNote("Oh My Pi home %s, profile %s, overlays %s", home, contractProofProfile, overlays)
	return []string{env, "HOME=" + home, "OMP_PROFILE=" + contractProofProfile,
		"PI_CONFIG_FILES=" + strings.Join([]string{operator, role, memory}, ":"), omp}
}

// keepEvidence writes what the run keeps beyond the adapter's diffs: every registration, with its
// boot token and its secret redacted, and the daemon's own log, into the file
// LEGION_E2E_DAEMON_LOG names where the script names one.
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

// contractProofRedacted is body with the value of key replaced by testlaunch.Redacted where body is
// a JSON object that holds key: the registration's boot token, and its answer's secret.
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

// contractProofNote prints what the run built or a row read, under its heading.
func contractProofNote(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

// ---- the recorders ---------------------------------------------------------------------------------

// contractProofRuntime is the runtime the daemon is handed: the Sandbox runtime itself, every one
// of its methods kept, with each Spawn and Resume the daemon asks of it recorded before the runtime
// acts on it and the runtime's answer kept once it comes, and the next installing Resume of a
// claim held where a row asks for it (holdInstallingResume).
type contractProofRuntime struct {
	*sandbox.Runtime

	mu    sync.Mutex
	asks  []contractProofAsk
	holds []*contractProofHold
}

// contractProofAsk is one launch the daemon asked of the runtime: Spawn or Resume, its claim and
// generation, the plugin pair its spec carries, the session it continues, whether it is a fresh
// agent's in place of a Resume the runtime refused (runtime.SpawnSpec.InPlaceOfResume), when it was
// asked, and, once the runtime has answered it (answered), the error it answered, nil for a launch
// it started.
type contractProofAsk struct {
	op                        string
	claim                     claim.Token
	generation                uint64
	plugins                   *legionruntime.PluginInstall
	resumeFile, resumeSession string
	inPlace                   bool
	// bootToken is the boot token the launch hands its process, which that process's registration
	// carries, so a refused registration names the claim it came from (registrationsOf).
	bootToken string
	at        time.Time
	answered  bool
	err       error
}

// contractProofHold is a held Resume: reached closes once the Resume is held, and closing release
// lets it go on.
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

// keep records the ask op of spec, and answers its place among the asks.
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

// answer keeps err as the runtime's answer to the ask at place i, before the daemon reads it: a
// launch the daemon asks next of the same claim is recorded after it.
func (w *contractProofRuntime) answer(i int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asks[i].answered, w.asks[i].err = true, err
}

// heldBy is the hold that takes spec, a Resume of the hold's claim whose spec carries a pair, and
// nil where none does.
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

// holdInstallingResume holds the next Resume of token whose spec carries a plugin pair inside the
// runtime, before it reads the pod, until the hold is let go; a row that ends first lets it go at
// its cleanup, ahead of the daemon's stop, which waits for the held decision.
func (w *contractProofRuntime) holdInstallingResume(t *testing.T, token claim.Token) *contractProofHold {
	hold := &contractProofHold{claim: token, reached: make(chan struct{}), release: make(chan struct{})}
	w.mu.Lock()
	w.holds = append(w.holds, hold)
	w.mu.Unlock()
	t.Cleanup(hold.let)
	return hold
}

// recorded is every ask recorded so far, in order.
func (w *contractProofRuntime) recorded() []contractProofAsk {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.asks)
}

// contractProofCalls is the recorder in front of the daemon's API that every role's
// LEGION_DAEMON_URL names: rigCalls, which keeps each call with the daemon's answer, and for each
// registration the daemon took, the rig's own record of it (heard), which the rig's wait for a
// pod's role reads (idleWakeRig.launch).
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

// contractProofDispatch answers the reads the real plugins make of Dispatch beside the work the
// rig gives them, each as Dispatch answers it for this board, which holds no ask, answer,
// document or reference: whoami for the rig's shared credential; open asks and delivered answers
// with nothing for the session; and, for an issue the board holds, the three reads `dispatch read
// --issue` makes beside the issue and its events, which the capability report's
// dispatch-envoy-tools check runs (packages/pi-legion/src/capability-report.ts): the issue's
// references and its graph with no row, and its coverage with no spec. Every other request, a
// read of an issue the board does not hold included, reaches the board unchanged, which still
// fails the test on a route it does not serve. Only this proof's panes use this front; the daemon
// and every other test keep the board's own URL.
type contractProofDispatch struct {
	board *liveDispatch
}

func (d contractProofDispatch) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		d.board.ServeHTTP(w, req)
		return
	}
	var answer any
	path, key := req.URL.Path, issueOfDispatchPath(req.URL.Path)
	session, agents := strings.CutPrefix(path, "/api/v1/agents/")
	session, answers := strings.CutSuffix(session, "/answers")
	var referenced string
	if path == "/api/v1/references" {
		referenced = d.referencedIssue(req.URL.Query())
	}
	switch {
	case path == "/api/v1/whoami":
		// A shared token proves no person, service, session, project or historical cut and has no
		// scopes (Dispatch's whoamiAgent); no origins are configured for this stand-in.
		answer = map[string]any{
			"kind": "agent", "owner": nil, "service": nil, "session": nil, "project": nil,
			"scopes": []string{}, "cut": nil, "sign_in_required": false,
		}
	case path == "/api/v1/asks/open":
		answer = map[string]any{
			"session_id": req.URL.Query().Get("author_session"),
			"as_of":      time.Now().UTC().Format(time.RFC3339Nano),
			"asks":       []any{}, "count": 0, "opened_since": false,
			"waiting_on_agent": 0, "waiting_on_human": 0,
		}
	case agents && answers && session != "" && !strings.Contains(session, "/"):
		since := req.URL.Query().Get("since")
		if since == "" {
			since = time.Now().UTC().Add(-72 * time.Hour).Format(time.RFC3339Nano)
		}
		answer = map[string]any{
			"session_id": session, "since": since, "items": []any{}, "total": 0,
		}
	case key != "" && path == "/api/v1/issues/"+key+"/references" && d.holds(key):
		// One hop each way, which is never cut (Dispatch's getIssueReferences).
		answer = map[string]any{"members": []any{}, "truncated": false, "links": []any{}, "linked_from": []any{}}
	case key != "" && path == "/api/v1/issues/"+key+"/coverage" && d.holds(key):
		// An issue with no spec answers no requirements and the one gap line (Dispatch's
		// issueCoverage, noRequirementsGap).
		answer = map[string]any{
			"issue": key, "spec_artifact_id": "", "has_plan": false,
			"requirements": []any{}, "gaps": []string{"the spec marks no requirements"},
		}
	case referenced != "":
		// The issue's node, as Dispatch's loadIssueNodes names it, with no edge either way. The
		// board records no maker, change or parent of an issue.
		answer = map[string]any{
			"node": map[string]any{
				"kind": "issue", "id": referenced, "issue_key": referenced, "project": d.board.project,
				"ref": "dispatch://" + referenced, "parent": nil, "parent_version": nil,
				"made_by": nil, "made_at": nil, "changed_by": nil, "changed_at": nil,
			},
			"edges": []any{},
		}
	default:
		d.board.ServeHTTP(w, req)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

// holds is whether the board holds the issue key.
func (d contractProofDispatch) holds(key string) bool {
	d.board.mu.Lock()
	defer d.board.mu.Unlock()
	_, held := d.board.issues[key]
	return held
}

// referencedIssue is the issue a graph read's query names, where it names exactly one node, in
// one direction, and that node is an issue the board holds; "" otherwise.
func (d contractProofDispatch) referencedIssue(query url.Values) string {
	if query.Has("to") == query.Has("from") {
		return ""
	}
	key, ok := strings.CutPrefix(query.Get("to")+query.Get("from"), "dispatch://")
	if !ok || key == "" || strings.Contains(key, "/") || !d.holds(key) {
		return ""
	}
	return key
}

// heardRegistration counts a registration the daemon took from a real pane, which the rig's
// scripted agent would have told the rig of itself (idleRigAgents.registered).
func (a *idleRigAgents) heardRegistration(registered claim.RegisterResponse) {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen := a.roleLocked(registered.Issue, string(registered.Role))
	seen.Claim = string(registered.ClaimToken)
	seen.Registered++
}

// contractProofRegistration is one registration call as a row reads it: when it came, the daemon's
// status, the contract and session it declared, and on a registration the daemon took, the claim
// and generation it answered.
type contractProofRegistration struct {
	at         time.Time
	status     int
	contract   int
	session    string
	bootToken  string
	claim      claim.Token
	generation uint64
}

// registrations is every registration call kept so far, in the order each was answered.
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

// registrationsOf is every registration of token's processes that came after since: one the daemon
// took for token, and one it refused whose boot token a launch of token handed its process, which a
// fresh agent in a new session carries too.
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

// podImage is the image the stand-in made pod name's containers on, "" while it holds no such pod.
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

// endPod reports the live pod of the Sandbox name ended, as the kubelet reports a pod whose
// containers all exited: its phase Failed and every container terminated. The controller stand-in
// makes no new pod for a Sandbox whose pod still exists, so the pod and its launchers stay until a
// launch replaces it.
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

// root is the pod root the mapping names for issue's role now, the latest pod's.
func (a *launchAdapterRig) root(issue, role string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	pod, ok := a.held.Pod(issue, role)
	return pod.Root, ok
}

// ---- how a row runs and fails ----------------------------------------------------------------------

// contractProofRow is one row as it runs: its own testing.T, the daemon's API read through it, the
// issue and the claim the row relaunches, and the assertion it failed at.
type contractProofRow struct {
	*contractProofLive
	t        *testing.T
	name     string
	api      *daemon
	issue    idleRigIssue
	token    claim.Token
	failedAt string
}

// row runs one row as a subtest of its own, between its `== name` and `ok name (<s>s)` lines; a row
// that fails prints `FAIL name at <assertion> (<s>s)`, and the next row runs.
func (l *contractProofLive) row(name, issueName string, body func(*contractProofRow)) {
	l.t.Run(name, func(t *testing.T) {
		started := time.Now()
		issue := l.rig.issue(issueName)
		r := &contractProofRow{contractProofLive: l, t: t, name: name, issue: issue, token: l.rig.token(issue),
			api: &daemon{t: t, cfg: l.rig.cfg, ctx: l.rig.api.ctx, transport: l.rig.api.transport, client: l.rig.api.client, base: l.rig.api.base}}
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

// quietAfterFailure waits, up to the row's bound and failing nothing, for the claim of a row that
// failed to hold no task and run no turn for liveSettle: a relaunch the failure left running would
// otherwise send its task's recall to the Hindsight stand-in while the next row has it hold one.
// It reads the claim over the daemon's client directly, since the row has already failed.
func (r *contractProofRow) quietAfterFailure() {
	var since time.Time
	quiet := testwait.Holds(contractProofWithin, idleRigPoll, func() bool {
		ctx := r.api.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.api.base+"/legion/v1/operator/claims?token="+url.QueryEscape(string(r.token)), nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+testOperatorToken)
		response, err := r.api.client.Do(req)
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var listed api.OperatorClaims
		settled := false
		if response.StatusCode == http.StatusOK && json.NewDecoder(response.Body).Decode(&listed) == nil && len(listed.Claims) == 1 {
			held := listed.Claims[0]
			settled = held.Pending == nil && (held.State == string(supervise.StateReady) || held.State == string(supervise.StateIdle))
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

// fails ends the row at its named assertion, which row prints.
func (r *contractProofRow) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.failedAt = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

// within waits for condition under the row's bound, and ends the row at assertion when it passes.
func (r *contractProofRow) within(assertion, what string, condition func() bool) {
	r.t.Helper()
	if !testwait.Holds(contractProofWithin, idleRigPoll, condition) {
		r.fails(assertion, "timed out after %s waiting for %s", contractProofWithin, what)
	}
}

// runtime is the recorder around the Sandbox runtime the daemon was handed.
func (r *contractProofRow) runtime() *contractProofRuntime {
	r.t.Helper()
	recorder := r.recorder.Load()
	if recorder == nil {
		r.fails("setup", "the daemon built no runtime through the rig's wrapRuntime")
	}
	return recorder
}

// claim is token as GET /legion/v1/operator/claims?token= answers it, and false where the daemon
// holds no such claim.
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

// settle waits until token's claim holds no task and is ready or idle, and has stayed so for
// liveSettle: an Oh My Pi phase worker's turn can run on past its prompt's result.
func (r *contractProofRow) settle(token claim.Token) api.OperatorClaim {
	r.t.Helper()
	var held api.OperatorClaim
	var since time.Time
	r.within("settled", string(token)+" to hold no task and run no turn", func() bool {
		var found bool
		held, found = r.claim(token)
		switch {
		case !found || held.Pending != nil ||
			(held.State != string(supervise.StateReady) && held.State != string(supervise.StateIdle)):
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

// contractProofBefore is what a row reads before it relaunches its claim: the claim, its pod's uid
// and launcher starts, how many asks the runtime had been asked, and how many retirements of the
// claim, refusals of its registrations on D-1 (registerRefusals) and Resumes of it refused for an
// unknown resume directory the daemon had logged (contractProofResumeRefused).
type contractProofBefore struct {
	claim           api.OperatorClaim
	uid             string
	starts          int
	asks            int
	retired         int
	registerRefused int
	refused         int
}

// ready settles the row's claim and reads what the relaunch is measured from, holding the
// precondition every kept-pod row starts from: the claim already registered on this daemon's
// contract.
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

// snapshot reads what a relaunch of the row's claim is measured from, beside held.
func (r *contractProofRow) snapshot(held api.OperatorClaim) contractProofBefore {
	r.t.Helper()
	seen, ok := r.rig.kube.controllerSandboxPodOf(r.issue.pod)
	if !ok {
		r.fails("pod", "the stand-in holds no pod of %s", r.issue.key)
	}
	return contractProofBefore{claim: held, uid: seen.uid, starts: r.rig.pods.starts(r.issue.pod), asks: len(r.runtime().recorded()),
		retired:         r.rig.logged("supervise: retired after prompt failures", map[string]string{"claim": string(r.token)}),
		registerRefused: r.registerRefusals(r.token, r.older),
		refused:         r.rig.logged(contractProofResumeRefused, map[string]string{"claim": string(r.token)})}
}

// registerRefusals is how many registrations of token the daemon refused on contract, read from
// its own log line of the refusal (api's claimFailure) whatever became of the answer: the relaunch
// a stale registration raises can stop the registering process before the answer reaches it.
func (r *contractProofRow) registerRefusals(token claim.Token, contract int) int {
	speaks := "daemon API contract " + strconv.Itoa(contract) + ";"
	return r.rig.loggedWhere("api: refused a claim request", func(entry map[string]any) bool {
		return entry["request"] == "register" && fmt.Sprint(entry["claim"]) == string(token) && strings.Contains(fmt.Sprint(entry["reason"]), speaks)
	})
}

// buildOn makes the row's pod one built on image whose template records contract, or records none
// where recorded is false (a stand-in's delete of the key: buildOnImage with 0 would record "0"),
// points the issue's pod roots at that image's plugins, and waits until the runtime's own store
// reads the pod so: the contract its template records (IssuePodContract), and an image drift of its
// pod exactly where the image is not the configured one (PodDrift).
func (r *contractProofRow) buildOn(image contractProofImage, contract int, recorded bool, held api.OperatorClaim) {
	r.t.Helper()
	r.rig.kube.buildOnImage(r.t, r.issue.pod, image.ref, contract)
	if !recorded {
		r.rig.kube.editTemplateMetadata(r.t, r.issue.pod, func(metadata map[string]any) {
			annotations, _ := metadata["annotations"].(map[string]any)
			delete(annotations, idleRigContractKey)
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

// plant makes, where the row's relaunch is to install a pair, the directory an earlier
// generation's install left under the slot's plugins root, which the install block removes before
// it installs (installBlock's `rm -rf -- <root>/g*`), and answers its path.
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

// silent gives the row's claim a task whose recall the Hindsight stand-in holds past the daemon's
// wait for its turn: Oh My Pi acknowledges it and starts no turn, and with prompt_failure_limit 1
// that one silent failure retires the process.
func (r *contractProofRow) silent() string {
	r.t.Helper()
	marker := "RELAUNCH-" + randomSuffix(r.t)
	r.hindsight.holdNext(marker, busyRecallHold)
	r.deliver(r.token, "Say the word "+marker+" and nothing else.")
	contractProofNote("gave %s a task carrying %s, whose memory recall the Hindsight stand-in holds %s", r.token, marker, busyRecallHold)
	return marker
}

// deliver gives token one task of the operator's own, through the route `legion claims deliver`
// posts to.
func (r *contractProofRow) deliver(token claim.Token, task string) {
	r.t.Helper()
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.fails("deliver", "deliver %q to %s = %d %s", task, token, status, body)
	}
}

// awaitAsk waits for the first launch the daemon asks of the runtime after the from-th that match
// takes, and answers it.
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

// slot is the slot of role's claim of the row's issue, the directory its state home is named for.
func (r *contractProofRow) slot(role claim.Role) string {
	r.t.Helper()
	token, err := claim.NewToken(r.rig.project, r.issue.key, role)
	if err != nil {
		r.fails("claim", "the token of %s/%s: %v", r.issue.key, role, err)
	}
	slot, _ := token.Slot()
	return string(slot)
}

// contractProofPlugins is the plugins root of slot under a pod root: the directory every installing
// launch of the slot installs its generation's pair under (runtime/sandbox's pluginsRoot).
func contractProofPlugins(root, slot string) string {
	return filepath.Join(root, "legion", "scratch", "state", slot, "legion-plugins")
}

// ---- what a relaunch is held to ---------------------------------------------------------------------

// contractProofWant is what a row holds its relaunch to.
type contractProofWant struct {
	// op is the launch the daemon asks of the runtime: Resume, or Spawn for a new claim or for a
	// fresh agent in place of a refused Resume (inPlace).
	op string
	// inPlace is whether the launch is the Spawn of a fresh agent in place of a Resume of the
	// claim's session that the runtime refused with runtime.ErrResumeDirectoryUnknown
	// (refusedResume): its spec carries InPlaceOfResume, and its agent runs in a new session.
	inPlace bool
	// token and role are the claim relaunched.
	token claim.Token
	role  claim.Role
	// spec is the pair the launch's spec carries, nil for none.
	spec *legionruntime.PluginInstall
	// installs is the pair the start wrapper installs, nil for none.
	installs *legionruntime.PluginInstall
	// image is the image whose pair Oh My Pi loads where nothing is installed.
	image contractProofImage
	// replaced is whether the launch replaces the pod.
	replaced bool
	// planted is the earlier generation's install the row planted, which the install removes; ""
	// where the row planted none.
	planted string
}

// observe holds the relaunch ask began to want, reading in turn its spec, its registration, its
// pod, its session, its start command, its install and the plugins it loaded, and keeps the
// install directory's listing. It reads every observation whatever an earlier one found, and ends
// the row at the end naming each assertion that failed, in that order: a negative control that
// breaks one part of the decision shows each observation that part reaches, the registration of a
// pair never installed beside the install that did not happen.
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

	// The spec.
	if ask.op != want.op || !samePair(ask.plugins, want.spec) || want.inPlace && !ask.inPlace {
		miss("spec", "the daemon asked %s of generation %d with %s%s, want %s with %s%s",
			ask.op, ask.generation, describePair(ask.plugins), describeInPlace(ask.inPlace), want.op, describePair(want.spec), describeInPlace(want.inPlace))
	}
	contractProofNote("the daemon asked the runtime a %s of %s, generation %d, whose spec carries %s%s",
		ask.op, want.token, ask.generation, describePair(ask.plugins), describeInPlace(ask.inPlace))

	// The registration: the first of the relaunched generation's processes, on this daemon's
	// contract, and no refusal before it.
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

	// The claim, read back once its registration is in: where the first registration failed, the
	// claim is read as it stands, and waited for no further.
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

	// The pod.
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

	// The session.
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

	// The start command the adapter saw.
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

	// The install the start wrapper made.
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
			for _, pkg := range []string{"pi-envoy", "pi-legion"} {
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

	// The plugins Oh My Pi loaded: the --extension roots of the rewritten command.
	if err != nil || !rooted {
		miss("load", "the --extension roots of generation %d cannot be read without its diff and its pod root", ask.generation)
	} else {
		roots := extensionRoots(diff.Rewritten.Argv)
		wantRoots := []string{filepath.Join(root, "opt", "legion", "pi-envoy"), filepath.Join(root, "opt", "legion", "pi-legion")}
		if want.installs != nil {
			wantRoots = []string{filepath.Join(installed, "pi-envoy"), filepath.Join(installed, "pi-legion")}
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
		if want.installs == nil && len(roots) == 2 {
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

// diff is the launch adapter's diff of the launch of role's generation on the row's issue: the
// newest, where a generation's launch was tried more than once.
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

// keepListing writes the listing of the plugins root at plugins into the evidence as the row's
// install-directory listing, and answers it: each directory down to the packages, and each
// package.json.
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

// contractProofNames is the names of entries, in order.
func contractProofNames(entries []fs.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// startWrapperOf is the script of the start wrapper an original start argv runs its agent in
// (`/bin/sh -c '<script>' legion-start …` after the shim's `--`), and whether it runs one.
func startWrapperOf(argv []string) (string, bool) {
	at := slices.Index(argv, "--")
	if at < 0 || len(argv) < at+4 || argv[at+1] != "/bin/sh" || argv[at+2] != "-c" {
		return "", false
	}
	return argv[at+3], true
}

// installLine is the bun install the start wrapper runs for pair (runtime/sandbox's installBlock):
// each source a tarball path, which bun is handed as written, shell-quoted.
func installLine(pair legionruntime.PluginInstall) string {
	return "/usr/local/bin/bun add --backend=copyfile --exact " + shellprefix.Literal(pair.PiLegion) + " " + shellprefix.Literal(pair.PiEnvoy)
}

// installLineOf is the line of script that runs bun, for a row's note.
func installLineOf(script string) string {
	for _, line := range strings.Split(script, "\n") {
		if strings.Contains(line, "/usr/local/bin/bun add") {
			return strings.TrimSpace(line)
		}
	}
	return "no bun add"
}

// extensionRoots is every value an argv gives --extension, in order.
func extensionRoots(argv []string) []string {
	var roots []string
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "--extension" {
			roots = append(roots, argv[i+1])
		}
	}
	return roots
}

// samePair is whether got and want name the same pair, both none included.
func samePair(got, want *legionruntime.PluginInstall) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return *got == *want
}

func describePair(pair *legionruntime.PluginInstall) string {
	if pair == nil {
		return "no plugin pair"
	}
	return fmt.Sprintf("the pair %s and %s (contract %d)", pair.PiLegion, pair.PiEnvoy, pair.Contract)
}

// describeInPlace is what a launch's note says of InPlaceOfResume: nothing for a launch that does
// not carry it.
func describeInPlace(inPlace bool) string {
	if !inPlace {
		return ""
	}
	return ", in place of a refused Resume (InPlaceOfResume)"
}

// retired holds that the daemon logged the retirement of the row's claim for prompt failures after
// before, which makes the relaunch a retirement's, and measures the recall of the task carrying
// marker: from when it came to the end of its hold, by its answer or by the client giving up on it.
// The stand-in answers a held recall only once its whole hold has run, so a time below that hold is
// a recall the process's end cut off, the silent failure the retirement answers.
func (r *contractProofRow) retired(before contractProofBefore, marker string) {
	r.t.Helper()
	if logged := r.rig.logged("supervise: retired after prompt failures", map[string]string{"claim": string(r.token)}); logged <= before.retired {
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

// staleBy holds that the relaunch first after before, a Resume carrying no pair into a pod whose
// template records this daemon's contract on the older image, installed nothing and that its
// process's registration on D-1 was refused: that refusal is what makes the claim stale, so its
// next launch spec carries the configured pair. It answers that first relaunch.
func (r *contractProofRow) staleBy(before contractProofBefore) contractProofAsk {
	r.t.Helper()
	first := r.staleAsk(before)
	r.staleRefusal(before, first)
	return first
}

// staleAsk holds that the relaunch first after before is a Resume carrying no pair, and answers it.
func (r *contractProofRow) staleAsk(before contractProofBefore) contractProofAsk {
	r.t.Helper()
	first := r.awaitAsk("stale", "the Resume after "+string(r.token)+"'s retirement", before.asks, func(ask contractProofAsk) bool {
		return ask.claim == r.token
	})
	if first.op != "Resume" || first.plugins != nil {
		r.fails("stale", "the relaunch after the retirement was a %s carrying %s, want a Resume carrying no pair", first.op, describePair(first.plugins))
	}
	return first
}

// staleRefusal holds that the daemon refused a registration of the row's claim on D-1 after before,
// read from the daemon's own log line of the refusal (registerRefusals) rather than from the call
// the recorder kept, since the relaunch the refusal raises can stop the registering process before
// the answer reaches it, and that the process first, a Resume carrying no pair, started installed
// nothing: its start command carries no start wrapper, the only part of a launch that installs.
// That refusal is what makes the claim stale. The daemon logs it once the relaunch it raises has
// run (staleRegistration's relaunchStale replaces the process in the same decision), so a row that
// holds that relaunch's Resume reads the refusal only once it has let the Resume go.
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
		r.fails("stale", "the start command of generation %d, a Resume carrying no pair, carries a start wrapper, want none:\n%s", first.generation, script)
	}
	contractProofNote("the Resume of generation %d carried no pair and its start command no start wrapper, so it installed nothing; the daemon refused a registration of %s on contract %d after it: the claim is stale",
		first.generation, r.token, r.older)
}

// refusedResume holds the relaunch first after before, ahead of the launch observe reads: a Resume
// of the claim's session whose spec carries no pair, which the runtime answered with
// runtime.ErrResumeDirectoryUnknown, since the kept pod runs another image than the configured one
// and records no contract (resumeDirectoryUnknown), and which the daemon logged once as such
// (contractProofResumeRefused) before it spawned a fresh agent in its place. A Resume the runtime
// answered any other way ends the row at refused, before any read of what ran. It answers the
// launch the daemon asked of the claim next, the fresh agent's, which the daemon asks in the
// Resume's own try, so at its generation, after the line.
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
		r.fails("spec", "the relaunch after the retirement was a %s carrying %s, want a Resume carrying no pair", resume.op, describePair(resume.plugins))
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

// ---- the rows ----------------------------------------------------------------------------------------

// olderContract is the row whose pod's template records D-1, at or above the task-branch adoption
// entry, so the runtime keeps the Resume (resumeDirectoryUnknown), and whose pod runs the older
// image, whose own pair speaks D-1: the claim registered on D, its relaunch's spec carries no pair,
// and the Resume after its silent failure installs the pinned pair, which registers D.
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

// noRecordOtherImage is olderContract with a template that records no contract: the older image is
// not the configured one, and a pod that records no contract counts as made below the task-branch
// adoption entry, so the runtime refuses the Resume of the claim's session (refusedResume) before
// any install decision. The claim spawns a fresh agent in the kept pod in its place, whose spec
// carries InPlaceOfResume and the configured pair (specs.stalePluginInstall for
// SessionLossResumeDirectoryUnknown): that pair is installed and loaded, and the fresh agent's first
// registration, in a new session, declares D.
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

// daemonsContractOtherImage is the row whose template records D on another image, whose own pair
// speaks D: the Resume installs nothing and loads that image's pair, which registers D.
func (r *contractProofRow) daemonsContractOtherImage() {
	before := r.ready()
	r.buildOn(r.other, r.contract, true, before.claim)
	marker := r.silent()
	ask := r.awaitAsk("spec", "the relaunch of "+string(r.token), before.asks, func(ask contractProofAsk) bool { return ask.claim == r.token })
	r.observe(before, ask, contractProofWant{op: "Resume", token: r.token, role: r.issue.role, image: r.other})
	r.retired(before, marker)
	r.settle(r.token)
}

// noRecordConfiguredImage is the row whose template records no contract on the configured image:
// the Resume installs nothing and loads the configured image's pair, which registers D.
func (r *contractProofRow) noRecordConfiguredImage() {
	before := r.ready()
	r.buildOn(r.configured, r.contract, false, before.claim)
	marker := r.silent()
	ask := r.awaitAsk("spec", "the relaunch of "+string(r.token), before.asks, func(ask contractProofAsk) bool { return ask.claim == r.token })
	r.observe(before, ask, contractProofWant{op: "Resume", token: r.token, role: r.issue.role, image: r.configured})
	r.retired(before, marker)
	r.settle(r.token)
}

// staleClaim is the row whose claim's own launch spec carries the configured pair: its pod runs the
// older image while its template records D, so the Resume after its silent failure installs
// nothing and its process's registration on D-1 is refused (staleBy), and the relaunch that refusal
// raises carries the pair, which is installed into the kept pod and loaded, and registers D.
func (r *contractProofRow) staleClaim() {
	before := r.ready()
	r.buildOn(r.olderImage, r.contract, true, before.claim)
	planted := r.plant(r.issue.role, before.claim.Generation)
	marker := r.silent()
	r.staleBy(before)
	r.retired(before, marker)
	ask := r.awaitAsk("spec", "a relaunch of "+string(r.token)+" whose spec carries a pair", before.asks, func(ask contractProofAsk) bool {
		return ask.claim == r.token && ask.plugins != nil
	})
	r.observe(before, ask, contractProofWant{op: "Resume", token: r.token, role: r.issue.role, spec: &r.configuredPair,
		installs: &r.configuredPair, image: r.olderImage, planted: planted})
	r.settle(r.token)
}

// replacedPod is staleClaim's stale claim whose pod the stand-in reports ended while the runtime
// holds the Resume that carries the pair: the launch reads a pod that is not live and replaces it
// onto the configured image, which clears the pair, so the new pod installs nothing and its image's
// pair registers D. The refusal that made the claim stale is read only once the held Resume is let
// go, since the daemon answers that registration once the relaunch it raises has run
// (staleRefusal).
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
		r.fails("spec", "no Resume of %s carrying a pair reached the runtime within %s", r.token, contractProofWithin)
	}
	r.rig.kube.endPod(r.t, r.issue.pod)
	r.within("pod", "the runtime to read "+r.issue.key+"'s pod as not live", func() bool {
		_, live := rt.IssuePodContract(r.issue.key)
		return !live
	})
	contractProofNote("held the Resume of %s carrying a pair, and the stand-in reported its pod %s ended", r.token, before.uid)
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

// spawn is the row of a new claim with no session: the root architect of the issue, started in the
// kept pod of its implementer on the configured image, whose template records D-1. The Spawn
// installs nothing whatever the pod records (relaunch installs the pinned pair for a Resume alone),
// and the configured image's pair registers D in a new session.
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

// operatorResume is olderContract relaunched by the operator's stop and retry in place of a prompt
// failure: the stop ends the role's process alone, keeps the pod and leaves the claim queued with
// its session, and the retry's Resume of that session installs the pinned pair, which registers D.
func (r *contractProofRow) operatorResume() {
	before := r.ready()
	r.buildOn(r.olderImage, r.older, true, before.claim)
	planted := r.plant(r.issue.role, before.claim.Generation)
	if status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/stop", nil, true); status != http.StatusOK && status != http.StatusAccepted {
		r.fails("stop", "the operator's stop of %s = %d %s", r.token, status, body)
	}
	r.within("stop", string(r.token)+" queued with its session and no process", func() bool {
		held, found := r.claim(r.token)
		return found && claimHeldIn(held, supervise.StateQueued, nil) && held.Session == before.claim.Session && held.Locator == nil
	})
	if seen, ok := r.rig.kube.controllerSandboxPodOf(r.issue.pod); !ok || seen.uid != before.uid {
		r.fails("stop", "the stop of %s left the pod uid %s (%t), want the kept pod %s", r.token, seen.uid, ok, before.uid)
	}
	contractProofNote("the operator stopped %s: its process ended, its session %s is kept and its pod %s stays", r.token, before.claim.Session, before.uid)
	if status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/retry", nil, true); status != http.StatusOK && status != http.StatusAccepted {
		r.fails("retry", "the operator's retry of %s = %d %s", r.token, status, body)
	}
	ask := r.awaitAsk("spec", "the Resume of "+string(r.token)+" the operator's retry asked for", before.asks, func(ask contractProofAsk) bool { return ask.claim == r.token })
	r.observe(before, ask, contractProofWant{op: "Resume", token: r.token, role: r.issue.role, installs: &r.pinned, image: r.olderImage, planted: planted})
	r.settle(r.token)
}
