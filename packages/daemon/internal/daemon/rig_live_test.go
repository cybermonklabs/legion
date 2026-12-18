//go:build e2e

// The live-proof rig: the whole daemon, as the daemon's other live proofs boot it, among the real
// things production runs around it, and the seams the proofs on it share. RIG.md beside this file
// is how a proof uses it; this file starts it and holds the reads and the steps every proof on it
// makes, and each part it starts is in a file of its own.
//
//   - NATS: the real nats-server, with the grants production renders, as its own user for each
//     process (rig_nats_live_test.go).
//   - Envoy: normally the listener release production pins (testenvoy.PinnedBinary), built from
//     that commit. A proof of an unreleased listener can instead request this checkout's build.
//     The default session age is production's (rigSessionAge); a proof can select a shorter one.
//     Every pane and the daemon reach it through a front (rigFront, rig_runtime_live_test.go).
//     A run that leaves it out (rigLeaveOutEnv) starts none and points the front at a socket that
//     never answers, so a proof's steps read what a missing listener does to them.
//   - The daemon: run, the function `legion start` calls, over the package's run database
//     (testDSN), its own NATS user and Envoy token, and the rig's runtime (localRuntime), each
//     worker the real `legion worker-shim` around a real Oh My Pi with this head's two plugins,
//     whose shim dials the daemon's worker stream through a relay (rigRelay). Its API port is a
//     socket the rig holds for the whole run (heldSocketListen), so a daemon the rig restarts
//     serves where every pane was told.
//   - The model: the scripted stand-in of the run's own (paneStandin) or the model gateway the run
//     names, whichever the script chose and the proof takes (rigModelFor, rig_model_test.go).
//   - Dispatch: the stand-in the other proofs use, and, where a proof asks (rigOptions.dispatch), a
//     real scratch Dispatch that publishes its events on the rig's NATS as its own user.
//   - What the daemon told a role: the notices the listener stored for the role's live holder
//     (roleNotices), read with noticeIn (rig_notices_test.go).
package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The gateway a run's panes take their turns from when the run takes it (rigModelGateway): the
// base URL of an `anthropic-messages` endpoint (an issue pod's ANTHROPIC_BASE_URL when unset), the
// key as an Oh My Pi `!command` that prints it or as a file holding it, and the model id.
const (
	rigModelBaseEnv       = "LEGION_E2E_MODEL_BASE_URL"
	rigModelKeyCommandEnv = "LEGION_E2E_MODEL_KEY_COMMAND"
	rigModelKeyFileEnv    = "LEGION_E2E_MODEL_KEY_FILE"
	rigModelIDEnv         = "LEGION_E2E_MODEL"
	// rigModelDefault is the model a gateway run names none of: the one the package's other
	// gateway proof runs by default, the fleet's own (sessionsDefaultModel).
	rigModelDefault = sessionsDefaultModel
	// rigModelProvider is the provider name the run's models.yml gives the model, the stand-in's
	// or the gateway's.
	rigModelProvider = "rig-model"
	// rigSessionAge is the session bucket's age production's listener runs with: the
	// ENVOY_SESSION_MAX_AGE the deployment repository sets on it, which is also
	// session.BucketMaxAge at testenvoy.PinnedRevision. Whenever the pins move, read it again as
	// RIG.md's "The pins and how they move" says.
	rigSessionAge = 2 * time.Hour
)

// rigLeaveOutEnv names a part a run leaves out, which a negative control of a proof sets:
// rigLeaveOutListener starts no listener, and the empty value runs every part.
const (
	rigLeaveOutEnv      = "LEGION_E2E_RIG_LEAVE_OUT"
	rigLeaveOutListener = "listener"
)

// rigRunEnv is the mark of a run's processes (scripts/e2e/lib/process-tree.sh's run_marks), the
// run's scratch directory, which lib/live-rig.sh exports: the panes are told it (localRuntime's
// environment), and the listener and the nats-server carry it from this process, so the run's
// teardown names every process the run left (marked_processes).
const rigRunEnv = "LEGION_E2E_RUN"

// rigListenerClient bounds each read the rig makes of the listener itself, so a read of one that
// never answers, as the socket a run that leaves the listener out points at, ends as a read that
// got no answer.
var rigListenerClient = &http.Client{Timeout: 10 * time.Second}

// rigOptions are what a proof asks of its rig.
type rigOptions struct {
	// script is the proof's entry script under scripts/e2e, which a rig missing an input names.
	script string
	// model is the model the proof runs on (rigModelFor): rigModelStandin for a proof whose claims
	// must each do what it names, rigModelGateway for one that needs a real model's turns, and
	// rigModelEither for one that passes on either.
	model rigModel
	// dispatch starts a scratch Dispatch that publishes its events on the rig's NATS, which every
	// pane is told (DISPATCH_URL, DISPATCH_TOKEN_FILE). The daemon's own Dispatch stays the
	// stand-in unless the proof points it there before it boots (cfg.DispatchURL,
	// cfg.DispatchTokenFile).
	dispatch bool
	// listenerBinary replaces the pinned listener when the proof tests this checkout's listener.
	listenerBinary string
	// listenerEnv configures the listener process for the proof.
	listenerEnv []string
	// dispatchTokenFile names Dispatch's identity for calls to this run's listener.
	dispatchTokenFile string
	// listenerPublishDeny adds a NATS fault for a proof of a refused listener write.
	listenerPublishDeny []string
	// supervising, where set, is handed the supervisor each boot builds and the function that
	// applies one fact with the workflow's own handlers, once that boot has built both and before
	// it restores any claim (overrides.supervising): a proof posts an event to a claim's machine
	// through the supervisor, as the daemon's own passes post one (supervisor.post). Unset, the
	// boot hands them to nobody, as it does for every other proof.
	supervising func(sup *supervisor, apply func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error))
	// headListener builds the listener from this checkout for a proof of an unreleased listener.
	// The production-pin proofs leave this false.
	headListener       bool
	listenerSessionAge time.Duration
	bootOverrides      func(*overrides)
	daemonAPIProxy     bool
	sandboxLocators    bool
}

// rig is one run of the rig.
type rig struct {
	liveAgentProof
	opts  rigOptions
	built *built
	relay *rigRelay
	nats  *rigNATS
	// listener is the running listener, and nil where the run left it out (rigLeaveOutEnv).
	listener *testenvoy.Listener
	// listenerURL and listenerToken are where the rig's own reads of the listener go and the bearer
	// they carry: the listener's, or, where the run left it out, the socket the front points at,
	// which never answers, and the token the rig gave the daemon.
	listenerURL, listenerToken string
	front                      *rigFront
	scratch                    *scratchDispatch
	standin                    *paneStandin
	// githubAPI is an optional GitHub server for proofs that complete a phase.
	githubAPI string
	// choice is the model the run takes (rigModelFor), and model the selector every pane's turns
	// go to.
	choice   rigModel
	model    string
	home     string
	profile  string
	evidence string
	// sessionCopies is the ordinal directory of each transcript's copy under the evidence's
	// sessions/ (persistSessions), kept across calls so a copy an earlier manifest named still holds
	// its transcript.
	sessionCopies map[string]string
	// apiSocket is the daemon's API port, held from startRig until the test ends and handed to
	// each boot (heldSocketListen), so no other process takes the port while the daemon restarts.
	apiSocket      *os.File
	apiProxy       *w1ContactProxy
	diagnosticURL  string
	apiReservation *rigPortReservation
	boots          uint64
	// booted is when the latest boot began.
	booted time.Time
	// failedAt is the assertion the running step failed at (fails), which step prints.
	failedAt string
	// root is the top-level test, whose life the daemon's is: a daemon a step restarts must outlive
	// that step, which r.t is while it runs.
	root *testing.T
	// afterPanes are the cleanups a proof gave cleanupAfterPanes.
	afterPanes []func()
}

// cleanupAfterPanes registers cleanup to run once the runtime's cleanup has stopped every pane,
// where a test's own t.Cleanup runs before it, since startRig registers the runtime's first. A
// server the panes reach, such as a proof's proxy in front of the daemon, closes there:
// httptest.Server.Close waits for every request it serves, and a pane's request that nothing
// answers, held by the proxy or forwarded to the daemon's API socket, which the rig holds after
// the daemon stopped (apiSocket), ends only when its pane stops. These cleanups run last added,
// first called, each one even when an earlier one fails or panics.
func (r *rig) cleanupAfterPanes(cleanup func()) {
	r.afterPanes = append(r.afterPanes, cleanup)
}

// startRig builds and starts everything but the daemon: the proof seeds what the daemon holds at
// its boot (seed) and then boots it (boot). It skips the test, naming the variable and the script
// that sets it, only where the run gives no Oh My Pi, no pinned listener or no grants: a driver run
// outside its script, as every live proof of this package skips. Every other input the script
// always gives fails the test, with the reason, when it cannot be used.
func startRig(t *testing.T, opts rigOptions) *rig {
	t.Helper()
	fixtureenv.Live(t)
	for _, name := range []string{liveOmpPathEnv, testenvoy.PinnedListenerEnv, rigGrantsEnv} {
		if os.Getenv(name) == "" {
			t.Skipf("%s is unset: %s, through scripts/e2e/lib/live-rig.sh, sets it, and this driver runs under that script alone", name, opts.script)
		}
	}
	omp := os.Getenv(liveOmpPathEnv)
	natsBinary := os.Getenv(rigNATSBinEnv)
	if natsBinary == "" {
		t.Fatalf("%s is unset, and scripts/e2e/lib/live-rig.sh names the nats-server it built there beside %s", rigNATSBinEnv, rigGrantsEnv)
	}
	if _, err := exec.LookPath(natsBinary); err != nil {
		t.Fatalf("%s names %s, which is no executable: %v", rigNATSBinEnv, natsBinary, err)
	}
	leaveOut := os.Getenv(rigLeaveOutEnv)
	if leaveOut != "" && leaveOut != rigLeaveOutListener {
		t.Fatalf("%s is %q: it takes %q, which leaves the listener out, or the empty value, which runs every part", rigLeaveOutEnv, leaveOut, rigLeaveOutListener)
	}
	grants := readRigGrants(t, os.Getenv(rigGrantsEnv))
	grants.Listener.Publish.Deny = append(grants.Listener.Publish.Deny, opts.listenerPublishDeny...)
	listenerBinary, listenerRevision := opts.listenerBinary, ""
	if opts.headListener {
		listenerBinary, listenerRevision = rigHeadListener(t)
	} else if listenerBinary == "" {
		listenerBinary, listenerRevision = testenvoy.PinnedBinary(t), testenvoy.PinnedRevision
	}
	r := &rig{opts: opts, built: &built{}, root: t, sessionCopies: map[string]string{}}
	r.evidence = t.TempDir()
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		r.evidence = filepath.Dir(daemonLog)
	}
	model := r.modelInputs(t)
	r.choice = model.choice

	r.nats = startRigNATS(t, natsBinary, grants, r.evidence)
	cfg := workflowConfig(t, r.nats.url)
	r.liveAgentProof = liveAgentProof{liveProof: liveProof{
		t: t, cfg: cfg, board: newLiveDispatch(t, cfg.Project), records: record.NewStore(), js: r.nats.js,
	}, omp: omp}
	r.cfg.DispatchURL = r.board.url
	r.cfg.NatsDaemonNkeySeedFile = r.nats.daemonSeedFile
	if leaveOut == rigLeaveOutListener {
		// A socket that listens and is never accepted on: the front's request to it is taken by
		// the kernel and never answered, so each call a pane or the daemon makes through the front
		// runs out its own deadline and reads as a listener it cannot reach. A refused dial would
		// instead be answered by the front itself, with a 502, which is an answer.
		held, err := testport.ListenLoopback()
		if err != nil {
			t.Fatalf("hold a socket for the left-out listener: %v", err)
		}
		t.Cleanup(func() { _ = held.Close() })
		r.listenerURL = "http://" + held.Addr().String()
		r.listenerToken = "rig-left-out-listener-" + strings.ToLower(randomSuffix(t))
		r.cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
		writeProofFile(t, r.cfg.EnvoyTokenFile, r.listenerToken)
	} else {
		if opts.headListener || opts.listenerBinary != "" {
			// A listener of this checkout creates none of the buckets it copies.
			r.nats.provisionCopiedBuckets()
		} else if fixtureBuckets := testenvoy.PinnedFixtureBuckets(t); fixtureBuckets != "" {
			// The pinned listener's tree supplies its provisioner; an older pinned release that has
			// none creates its own buckets.
			r.nats.provisionBuckets(fixtureBuckets, r.evidence)
		}
		sessionAge := opts.listenerSessionAge
		if sessionAge == 0 {
			sessionAge = rigSessionAge
		}
		r.listener = testenvoy.Start(t, listenerBinary, r.nats.url, testenvoy.Options{
			MachineID: grants.Machine, NATSSeedFile: r.nats.listenerSeedFile, SessionAge: sessionAge,
			Env: opts.listenerEnv,
		})
		r.listenerURL, r.listenerToken = r.listener.BaseURL(), r.listener.Token()
		r.cfg.EnvoyTokenFile = r.listener.TokenFile(t)
		r.captureListener()
	}
	r.front = newRigFront(t, r.listenerURL)
	r.cfg.EnvoyURL = r.front.url
	r.apiSocket = takeHeldSocket(t, net.JoinHostPort(r.cfg.Bind, strconv.Itoa(r.cfg.Port)))
	r.diagnosticURL = "http://" + net.JoinHostPort(r.cfg.Bind, strconv.Itoa(r.cfg.Port))
	var err error
	if r.project, err = claim.ProjectToken(r.cfg.Project); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if r.st, err = store.Open(ctx, r.cfg.PostgresDSN); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(r.st.Close)
	if _, err := r.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	root := proofCheckoutRoot(t)
	if opts.dispatch {
		// The driver runs from a temporary directory, so the checkout is named rather than found
		// from the working directory.
		// Scratch Dispatch publishes its outbox as Dispatch's own NATS user (dispatchURL) in every
		// proof: a comment's mention kept for a role's first holder waits behind the issue's
		// earlier events until the outbox has published them (mentionCopyHolder in
		// internal/dispatch/api), so an outbox that cannot publish would hold it for good.
		var env []string
		if opts.dispatchTokenFile != "" {
			env = []string{"ENVOY_URL=" + r.front.url, "ENVOY_ACCOUNT_TOKEN_FILE=" + opts.dispatchTokenFile}
		}
		r.scratch = startScratchDispatchOn(t, scratchDispatchOptions{root: root, natsURL: r.nats.dispatchURL, env: env})
	}

	work := t.TempDir()
	r.legion = buildProofLegion(t, root, work)
	r.home = filepath.Join(work, "omp-home")
	r.profile = "legion-rig-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, root, work, r.home, r.profile, omp)
	r.writeProfile(model)
	// Every pane of the profile opens the profile's agent.db at its start, and two that make it at
	// once race on its tables ("table settings already exists"), so one of the first launches died
	// and was charged a launch failure. `omp config list` makes it, once, before any pane starts.
	initialise := exec.Command(omp, "config", "list")
	initialise.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home, "OMP_PROFILE=" + r.profile, "LANG=C.UTF-8"}
	if out, err := initialise.CombinedOutput(); err != nil {
		t.Fatalf("initialise the profile %s's agent.db: %v\n%s", r.profile, err, out)
	}
	overlay := filepath.Join(work, "rig-model.yml")
	writeRoleOverlay(t, overlay, r.model)

	t.Cleanup(func() {
		if r.rt != nil {
			r.persistSessions()
		}
	})
	r.relay = newRigRelay(t)
	// Registered before the runtime, so its cleanup has stopped every pane when this runs
	// (cleanupAfterPanes). Each deferred call runs even when one before it panics or ends the test.
	t.Cleanup(func() {
		for _, cleanup := range r.afterPanes {
			defer cleanup()
		}
	})
	local := newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, r.home, r.profile)
	local.daemonURL, local.envoyURL, local.natsURLs = r.cfg.DaemonURL, r.front.url, r.cfg.NatsURLs
	local.sandboxLocators = opts.sandboxLocators
	local.claudeMCPIdleBoundFor = func(role claim.Role) time.Duration { return r.cfg.StallLadderFor(role) }
	if opts.daemonAPIProxy {
		r.apiProxy = newW1ContactProxy(t, r.diagnosticURL, r.evidence)
		r.apiProxy.resolve = local.bootTokenOf
		r.cfg.DaemonURL = r.apiProxy.witnessURL()
		local.daemonURLFor = func(spec runtime.SpawnSpec) string {
			return r.apiProxy.workerURL(local.podUIDFor(spec.Claim))
		}
	}
	if r.scratch != nil {
		// Panes reach the rig's own Dispatch where the rig runs one, as a pod's roles reach the
		// deployment's (DISPATCH_URL, DISPATCH_TOKEN_FILE); the stand-in the daemon reads otherwise
		// serves the daemon's own reads alone.
		local.dispatchURL, local.dispatchTokenFile = r.scratch.base, filepath.Join(work, "dispatch-token")
		writeProofFile(t, local.dispatchTokenFile, r.scratch.token+"\n")
	}
	local.overlays = func(claim.Token) []string { return []string{overlay} }
	// Every secret of a spec is a file its pane is told, the daemon's Envoy token among them, which
	// the real listener asks for, and each claim keeps a state home of its own (the file header of
	// rig_runtime_live_test.go says why).
	local.secretFiles, local.stateHome = rigSecretFiles, rigRoleStateHome
	if run := os.Getenv(rigRunEnv); run != "" {
		local.environment = append(local.environment, rigRunEnv+"="+run)
	}
	r.rt = local
	r.relay.resolve = local.bootTokenOf
	r.daemon = newRecordingLog(r.log())

	if r.listener == nil {
		r.note("the listener is left out (%s=%s): the front and the rig's reads of the listener reach %s, a socket the rig holds and never accepts on",
			rigLeaveOutEnv, rigLeaveOutListener, r.listenerURL)
	} else {
		health := r.listenerHealth()
		if opts.headListener {
			r.note("the listener built from checkout revision %s at %s: %v, session_max_age %v", listenerRevision, r.listenerURL, health["status"], health["session_max_age"])
		} else if opts.listenerBinary != "" {
			r.note("the listener supplied by the proof at %s: %v, session_max_age %v", r.listenerURL, health["status"], health["session_max_age"])
		} else {
			r.note("the listener: %s (%s) at %s: %v, session_max_age %v, its NATS user holding core.ListenerHostPermissions(%s) of %s (%s)",
				testenvoy.PinnedRelease, testenvoy.PinnedRevision, r.listenerURL, health["status"], health["session_max_age"],
				grants.Machine, testenvoy.PinnedGrantsRelease, grants.Revision)
		}
	}
	r.note("nats-server on %s, /connz on %s:%d, sessions admitted with no credential as members (core.SessionPermissions)",
		r.nats.url, r.nats.host, r.nats.monitorPort)
	r.note("every pane's turns go to %s (%s)", r.model, r.choice)
	return r
}

// modelInputs reads the model the run takes (rigModelFor) and, for the gateway, where it is and its
// key, and fails the test on a model the proof does not take and on a gateway run that names no
// base URL or no key.
func (r *rig) modelInputs(t *testing.T) rigModelInputs {
	t.Helper()
	choice, err := rigModelFor(r.opts.model, os.Getenv(rigModelEnv))
	if err != nil {
		t.Fatalf("the panes' model: %v; %s, through scripts/e2e/lib/live-rig.sh, names it", err, r.opts.script)
	}
	in := rigModelInputs{choice: choice}
	if choice == rigModelStandin {
		return in
	}
	in.base, in.command, in.file, in.id = os.Getenv(rigModelBaseEnv), os.Getenv(rigModelKeyCommandEnv), os.Getenv(rigModelKeyFileEnv), os.Getenv(rigModelIDEnv)
	if in.base == "" {
		in.base = os.Getenv("ANTHROPIC_BASE_URL")
	}
	if in.id == "" {
		in.id = rigModelDefault
	}
	if in.base == "" {
		t.Fatalf("the run takes the gateway and names no base URL: set %s, or ANTHROPIC_BASE_URL; %s says how", rigModelBaseEnv, r.opts.script)
	}
	if in.command == "" && in.file == "" {
		t.Fatalf("the run takes the gateway and names no key: set %s or %s; %s says how", rigModelKeyCommandEnv, rigModelKeyFileEnv, r.opts.script)
	}
	if in.command == "" {
		info, err := os.Stat(in.file)
		if err != nil {
			t.Fatalf("%s names %s, which cannot be read: %v", rigModelKeyFileEnv, in.file, err)
		}
		if !info.Mode().IsRegular() {
			t.Fatalf("%s names %s, which is no file", rigModelKeyFileEnv, in.file)
		}
	}
	return in
}

// rigModelInputs is the model a run takes and, for the gateway, the base URL it names, its key as a
// command or a file, and the model id.
type rigModelInputs struct {
	choice                  rigModel
	base, command, file, id string
}

// writeProfile writes the profile every pane runs: the one provider its turns go to and the
// settings a pane needs to run unattended. The stand-in's provider is a server of the run's own;
// the gateway's names its key as an Oh My Pi command, which Oh My Pi runs at each call, as
// scripts/e2e/lib/install-key-file-model-route.sh names its key: the key is written into no file
// of the run, and a key file the operator's volume refreshes is read afresh.
func (r *rig) writeProfile(in rigModelInputs) {
	t := r.t
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	var provider string
	switch in.choice {
	case rigModelStandin:
		r.standin = newPaneStandin(t, rigModelProvider)
		r.model = standinModel(rigModelProvider)
		provider = fmt.Sprintf("  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        input: [text]\n        contextWindow: 200000\n        maxTokens: 8192\n",
			rigModelProvider, r.standin.url, rigModelProvider+standinModelID, rigModelProvider)
	default:
		key := "!cat " + shellprefix.Word(in.file)
		if in.command != "" {
			key = "!" + strings.TrimPrefix(in.command, "!")
		}
		r.model = rigModelProvider + "/" + in.id
		// The gateway passes Anthropic's signatures through and signs nothing itself, so earlier
		// thinking goes as text, as an issue pod's own gateway provider sets it.
		provider = fmt.Sprintf("  %s:\n    baseUrl: %s\n    auth: apiKey\n    api: anthropic-messages\n    apiKey: %s\n"+
			"    compat:\n      replayUnsignedThinking: false\n"+
			"    models:\n      - {id: %s, name: %s, reasoning: true, input: [text], contextWindow: 1000000, maxTokens: 128000}\n",
			rigModelProvider, in.base, strconv.Quote(key), in.id, in.id)
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"),
		"# Written by packages/daemon/internal/daemon/rig_live_test.go.\nproviders:\n"+provider)
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/rig_live_test.go.\nenabledModels:\n  - "+r.model+"\n"+
			// A fresh profile opens Oh My Pi's setup wizard, and a pane waiting on it never starts.
			"startup:\n  setupWizard: false\n")
}

// listenerHealth is the listener's /healthz, read directly, and nil where the run left the
// listener out.
func (r *rig) listenerHealth() map[string]any {
	r.t.Helper()
	if r.listener == nil {
		return nil
	}
	response, err := rigListenerClient.Get(r.listenerURL + "/healthz")
	if err != nil {
		r.t.Fatalf("read the listener's /healthz: %v", err)
	}
	defer response.Body.Close()
	var health map[string]any
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		r.t.Fatalf("decode the listener's /healthz: %v", err)
	}
	return health
}

// ---- what the daemon holds at its boot ----------------------------------------------------------

// rigSeed is one issue a proof seeds, with the worker of its phase mid-launch and the task that
// phase's start left pending on its claim: the state admission's repair of a slotted worker
// passes over (provider_error_retry_live_test.go's seed says why).
type rigSeed struct {
	issue string
	phase phase.Phase
	role  claim.Role
	task  string
}

// seed records issues as the daemon holds them at its boot, before it boots: each a root handed to
// Legion in its phase, holding its tree's admission slot with its lifecycle open, its worker's
// claim mid-launch, which the boot launches again, and the task that phase's start left pending on
// the claim.
func (r *rig) seed(seeds ...rigSeed) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	keys := make([]string, 0, len(seeds))
	for _, s := range seeds {
		r.board.show(s.issue, "in_progress")
		keys = append(keys, s.issue)
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, s := range seeds {
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: s.issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: s.issue,
				Project: r.cfg.Project, Title: "the rig's issue " + s.issue, Phase: s.phase, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
			}, s.phase); err != nil {
				return err
			}
		}
		return r.admit(ctx, tx, keys...)
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, s := range seeds {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, s.issue, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", s.issue, err)
		}
		token := r.admitLaunching(s.issue, s.role)
		// Unconfirmed and unread: the launch this seed interrupts never put the task in front of an
		// agent, so the relaunched pane is sent it once it reports ready.
		if err := r.st.PutDelivery(ctx, token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: s.task, Generation: 1, Phase: s.phase, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record the task %s's start left pending: %v", token, err)
		}
		writePrompt(t, r.cfg, token)
		r.note("seeded %s (%s, %s), its claim %s mid-launch with its start's task pending", s.issue, s.phase, s.role, token)
	}
}

// token is the claim token of role on key, as the daemon spells it.
func (r *rig) token(key string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// admitLaunching records role's claim on issue, a root, mid-launch, as a launch the boot finds
// interrupted leaves it: generation 1, launching, with a boot token no process holds, so the boot
// launches it again. It answers the claim's token.
func (r *rig) admitLaunching(issue string, role claim.Role) claim.Token {
	t := r.t
	t.Helper()
	token := r.token(issue, role)
	if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
		Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role,
		Generation: 1, State: supervise.StateLaunching,
		BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the unfinished launch of %s: %v", token, err)
	}
	return token
}

// ---- the daemon ---------------------------------------------------------------------------------

// boot starts the daemon over the rig, on the API port every pane was told. The daemon is the
// top-level test's, so one a step restarts runs on into the next step. A boot that fails, a daemon
// that exits before it serves or does not answer /healthz, fails the running test (r.t) rather than
// the top-level one (startDaemonLoggingFor), at the assertion daemon-boot, and the daemon's reads
// fail that test too: in a step, that step alone.
func (r *rig) boot() {
	r.bootWith(nil)
}

// bootWith starts the same daemon with the proof's extra overrides, if any.
func (r *rig) bootWith(edit func(*overrides)) {
	r.t.Helper()
	r.reacquireAPISocket()
	r.boots++
	r.booted = time.Now()
	r.failedAt = "daemon-boot"
	o := r.overrides()
	if edit != nil {
		edit(&o)
	}
	r.d = startDaemonLoggingFor(r.root, r.t, r.cfg, o, slog.New(r.daemon).With("rig_boot", r.boots))
	r.failedAt = ""
	r.d.t = r.t
}

// restartDaemon stops the daemon and starts it again on the same API port, whose socket the rig
// holds throughout (apiSocket); the runtime, its panes and the relay stay, as a daemon restart
// leaves a pod's processes, and each shim's redial reaches the new daemon's worker stream through
// the relay, which the boot hands the stream's new address (overrides). The new daemon's reads
// fail the running step, as the old one's did (step), and so does a new daemon that does not come
// up (boot): the step prints its FAIL line and the next step runs. It answers when the old daemon
// stopped and when the new one answered /healthz.
func (r *rig) restartDaemon() (stopped, serving time.Time) {
	r.t.Helper()
	r.d.stop()
	stopped = time.Now()
	r.boot()
	return stopped, time.Now()
}

// overrides is the daemon the rig boots: the local runtime's own wiring (daemonOverrides) over the
// rig's runtime, whose factory also records what the daemon handed it (built), points every shim's
// worker-shim command at the relay (localRuntime.stream, which agentCommand reads) and hands the
// daemon's own stream address to the relay; the API listener on the socket the rig holds; the
// workflow's App tokens stood in for; and, where the proof asks for them (rigOptions.supervising),
// the supervisor the boot builds and its function that applies a fact, handed to the proof.
func (r *rig) overrides() overrides {
	o := r.rt.daemonOverrides(r.rt)
	build := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository) (runtime.Runtime, error) {
		rt, err := build(ctx, listener, address, apps, roleApps, repository, st, cached)
		if err != nil {
			return nil, err
		}
		r.built.mu.Lock()
		r.built.conns, r.built.address = listener, address
		r.built.mu.Unlock()
		r.rt.stream = r.relay.address
		r.relay.setUpstream(address)
		return rt, nil
	}
	o.listen = heldSocketListen(r.apiSocket, r.cfg.Port)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.githubAPI
	o.supervising = r.opts.supervising
	if r.opts.bootOverrides != nil {
		r.opts.bootOverrides(&o)
	}
	return o
}

type rigAPIPortMode string

const (
	rigAPIPortHeld   rigAPIPortMode = "held"
	rigAPIPortClosed rigAPIPortMode = "closed"
)

func (r *rig) stopDaemonAPI(mode rigAPIPortMode) time.Time {
	r.t.Helper()
	if mode != rigAPIPortHeld && mode != rigAPIPortClosed {
		r.t.Fatalf("unknown daemon API port mode %q", mode)
	}
	r.d.stop()
	if mode == rigAPIPortClosed && r.apiSocket != nil {
		if err := r.apiSocket.Close(); err != nil {
			r.t.Fatalf("close the retained daemon API listener: %v", err)
		}
		r.apiSocket = nil
		reservation, err := reserveRigPort(r.cfg.Port)
		if err != nil {
			r.t.Fatalf("reserve the daemon's closed address %s: %v", r.diagnosticURL, err)
		}
		r.apiReservation = reservation
		r.root.Cleanup(reservation.close)
	}
	return time.Now()
}

type rigPortReservation struct {
	fd int
}

func reserveRigPort(port int) (*rigPortReservation, error) {
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, err
	}
	p := &rigPortReservation{fd: fd}
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		p.close()
		return nil, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		p.close()
		return nil, err
	}
	// A second SO_REUSEADDR listener could otherwise bind beside this non-listening socket.
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 0); err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

func (p *rigPortReservation) close() {
	if p.fd >= 0 {
		_ = syscall.Close(p.fd)
		p.fd = -1
	}
}

func (r *rig) reacquireAPISocket() {
	r.t.Helper()
	if r.apiSocket != nil {
		return
	}
	p := r.apiReservation
	if p == nil || p.fd < 0 {
		r.t.Fatal("the daemon's API address has neither a listener nor a closed-port reservation")
	}
	// Reuse the bound descriptor so the address is never offered to another process at restart.
	if err := syscall.SetsockoptInt(p.fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		r.t.Fatalf("prepare the reserved daemon API address for listening: %v", err)
	}
	if err := syscall.Listen(p.fd, syscall.SOMAXCONN); err != nil {
		r.t.Fatalf("listen again on the reserved daemon API address %s: %v", r.diagnosticURL, err)
	}
	socket := os.NewFile(uintptr(p.fd), "rig-daemon-api")
	p.fd = -1
	r.apiSocket, r.apiReservation = socket, nil
	r.root.Cleanup(func() { _ = socket.Close() })
}

type rigSessionLink struct {
	Claim          claim.Token `json:"claim"`
	Generation     uint64      `json:"generation"`
	Source         string      `json:"source"`
	UpstreamStatus int         `json:"upstream_status,omitempty"`
	Answer         string      `json:"answer,omitempty"`
}

type rigSessionEvidence struct {
	Source        string           `json:"source"`
	Copy          string           `json:"copy"`
	SessionID     string           `json:"session_id,omitempty"`
	Timestamp     string           `json:"timestamp,omitempty"`
	Cwd           string           `json:"cwd,omitempty"`
	ParentSession string           `json:"parent_session,omitempty"`
	RoleClaim     string           `json:"role_claim,omitempty"`
	Links         []rigSessionLink `json:"links"`
}

func (r *rig) persistSessions() {
	r.root.Helper()
	dir := filepath.Join(r.evidence, "sessions")
	byPath, bySession := map[string][]rigSessionLink{}, map[string][]rigSessionLink{}
	directories := map[string]bool{}
	stored := map[claim.Token]bool{}
	for _, pane := range r.rt.startedPanes() {
		spec := pane.spec
		if spec.ResumeSessionFile != "" {
			byPath[spec.ResumeSessionFile] = append(byPath[spec.ResumeSessionFile],
				rigSessionLink{Claim: spec.Claim, Generation: spec.Generation, Source: "launch-resume-session-file"})
		}
		env := make(map[string]string, len(pane.cmd.Env))
		for _, pair := range pane.cmd.Env {
			name, value, _ := strings.Cut(pair, "=")
			env[name] = value
		}
		if sessions, err := ompdirs.SessionsDir(env, pane.cmd.Dir); err != nil {
			r.root.Errorf("resolve the Oh My Pi sessions directory of %s generation %d: %v", spec.Claim, spec.Generation, err)
		} else {
			directories[sessions] = true
		}
		if stored[spec.Claim] {
			continue
		}
		stored[spec.Claim] = true
		if held, found, err := r.st.ReadClaim(context.Background(), spec.Claim); err != nil {
			r.root.Errorf("read %s for session evidence: %v", spec.Claim, err)
		} else if found && held.SessionFile != "" {
			byPath[held.SessionFile] = append(byPath[held.SessionFile],
				rigSessionLink{Claim: spec.Claim, Generation: held.Generation, Source: "stored-claim-session-file"})
		}
	}
	if r.apiProxy != nil {
		for _, exchange := range r.apiProxy.records() {
			if exchange.Route == "/legion/v1/claims/register" && exchange.Claim != "" && exchange.Session != "" {
				bySession[exchange.Session] = append(bySession[exchange.Session], rigSessionLink{
					Claim: exchange.Claim, Generation: exchange.Generation, Source: fmt.Sprintf("daemon-api-exchange-%d-register", exchange.ID),
					UpstreamStatus: exchange.UpstreamStatus, Answer: exchange.Answer,
				})
			}
		}
	}
	paths := map[string]bool{}
	required := map[string]bool{}
	for path := range byPath {
		paths[path] = true
		directories[filepath.Dir(path)] = true
		required[filepath.Dir(path)] = true
	}
	for directory := range directories {
		err := filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.IsDir() && strings.HasSuffix(path, ".jsonl") {
				paths[path] = true
			}
			return nil
		})
		// A launch that never started Oh My Pi has no sessions directory; a recorded session's does.
		if err != nil && (required[directory] || !errors.Is(err, fs.ErrNotExist)) {
			r.root.Errorf("find session evidence under %s: %v", directory, err)
		}
	}
	var manifest []rigSessionEvidence
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		// Not the source's own path: upload-artifact leaves out a path with a component that starts
		// with a dot, as the profile's .omp does.
		ordinal, named := r.sessionCopies[path]
		if !named {
			ordinal = strconv.Itoa(len(r.sessionCopies))
			r.sessionCopies[path] = ordinal
		}
		copied := filepath.Join("sessions", ordinal, filepath.Base(path))
		dest := filepath.Join(r.evidence, copied)
		body, err := os.ReadFile(path)
		if err != nil {
			r.root.Errorf("read required session evidence %s: %v", path, err)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			r.root.Errorf("make session evidence directory: %v", err)
			continue
		}
		if err := os.WriteFile(dest, body, 0o600); err != nil {
			r.root.Errorf("persist required session evidence %s: %v", path, err)
			continue
		}
		described := ompsessions.Describe(body)
		links := append(slices.Clone(byPath[path]), bySession[described.ID]...)
		if links == nil {
			links = []rigSessionLink{}
		}
		manifest = append(manifest, rigSessionEvidence{
			Source: path, Copy: copied, SessionID: described.ID, Timestamp: described.Timestamp, Cwd: described.Cwd,
			ParentSession: described.ParentSession, RoleClaim: described.RoleClaim, Links: links,
		})
	}
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "manifest.json"), append(body, '\n'), 0o600)
	}
	if err != nil {
		r.root.Errorf("persist the session evidence manifest: %v", err)
	}
}

func (r *rig) captureListener() {
	t := r.root
	t.Helper()
	file, err := os.OpenFile(filepath.Join(r.evidence, "listener.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	finish, done := make(chan struct{}), make(chan error, 1)
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		offset := 0
		appendOutput := func() error {
			output := r.listener.Output()
			if _, err := io.WriteString(file, output[offset:]); err != nil {
				return err
			}
			offset = len(output)
			return file.Sync()
		}
		for {
			select {
			case <-ticker.C:
				if err := appendOutput(); err != nil {
					done <- err
					return
				}
			case <-finish:
				done <- appendOutput()
				return
			}
		}
	}()
	t.Cleanup(func() {
		r.listener.Stop(t)
		close(finish)
		if err := <-done; err != nil {
			t.Errorf("append complete listener output: %v", err)
		}
		if err := file.Close(); err != nil {
			t.Errorf("close listener evidence: %v", err)
		}
	})
}

// conn is the daemon's own connection to token's shim, as its worker stream holds it now.
func (r *rig) conn(token claim.Token) (runtime.Conn, bool) {
	r.built.mu.Lock()
	conns := r.built.conns
	r.built.mu.Unlock()
	if conns == nil {
		return nil, false
	}
	return conns.Conn(token)
}

// ---- what the listener holds --------------------------------------------------------------------

// rigSessionRow is one row of the listener's session list (GET /v1/sessions,
// listenerwire.SessionInfo at testenvoy.PinnedRevision): the session, the state its last
// registration puts it in, that registration in Unix milliseconds, and the row as the listener
// wrote it.
type rigSessionRow struct {
	SessionID string `json:"session_id"`
	State     string `json:"state"`
	LastSeen  int64  `json:"last_seen"`
	raw       json.RawMessage
}

// sessionRow is session's row of the listener's own session list, the sessions that stopped
// answering listed too (include=unresponsive), with found false where the list holds no row for
// it, and the error of a list the listener did not answer.
func (r *rig) sessionRow(session string) (rigSessionRow, bool, error) {
	req, err := http.NewRequest(http.MethodGet, r.listenerURL+"/v1/sessions?include=unresponsive", nil)
	if err != nil {
		return rigSessionRow{}, false, err
	}
	req.Header.Set("Authorization", "Bearer "+r.listenerToken)
	response, err := rigListenerClient.Do(req)
	if err != nil {
		return rigSessionRow{}, false, fmt.Errorf("read the listener's session list: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return rigSessionRow{}, false, fmt.Errorf("read the listener's session list: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return rigSessionRow{}, false, fmt.Errorf("the listener's session list answered %s: %s", response.Status, body)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		return rigSessionRow{}, false, fmt.Errorf("decode the listener's session list %s: %w", body, err)
	}
	for _, raw := range rows {
		var row rigSessionRow
		if err := json.Unmarshal(raw, &row); err != nil {
			return rigSessionRow{}, false, fmt.Errorf("decode a row of the listener's session list %s: %w", raw, err)
		}
		if row.SessionID == session {
			row.raw = raw
			return row, true, nil
		}
	}
	return rigSessionRow{}, false, nil
}

// lastSeen is the session's last registration as the listener's own list reads it, 0 when the
// list has no row for it.
func (r *rig) lastSeen(session string) int64 {
	r.t.Helper()
	row, _, err := r.sessionRow(session)
	if err != nil {
		r.t.Fatal(err)
	}
	return row.LastSeen
}

// roleHolder is the session the listener names as the holder of token's role, and that holder's
// state (GET /v1/roles/<token>, read as the daemon reads it: notify.HTTPPublisher.RoleHolder).
func (r *rig) roleHolder(token claim.Token) (holder, state string, err error) {
	return notify.New(r.listenerURL, r.listenerToken).RoleHolder(context.Background(), string(token))
}

// storedFor is every message the listener's stream holds for session, on either form of its agent
// subject (notifications.agent.<session>, which the pinned listener stores a role's message for
// its holder on, and notifications.agent.<project or _>.<session>, agentSubjectDelivery in its
// cmd/listener/delivery.go), oldest first.
func (r *rig) storedFor(session string) []storedMessage {
	stored := r.nats.storedOn("notifications.agent." + session)
	stored = append(stored, r.nats.storedOn("notifications.agent.*."+session)...)
	slices.SortFunc(stored, func(a, b storedMessage) int { return cmp.Compare(a.seq, b.seq) })
	return stored
}

// ---- what the daemon told -----------------------------------------------------------------------

// roleNotices is every notice of kind the listener stored for the live holder of token's role
// (noticesFor). The daemon publishes a role's notice to notifications.role.<token>
// (notify.RoleTopicPrefix), and the listener stores it on its holder's own agent subject
// (storedFor). It fails the running step where the listener names no live holder of the role, so
// no check reads an absence from a role that nobody held.
func (r *rig) roleNotices(token claim.Token, kind string) []rigNotice {
	r.t.Helper()
	holder, state, err := r.roleHolder(token)
	if err != nil || holder == "" || state != notify.StateLive {
		r.fails("role-holder", "the listener names no live holder of %s (holder %q, state %q, %v), so nothing it stored for the role can be read",
			token, holder, state, err)
	}
	return r.noticesFor(holder, kind)
}

// noticesFor is every notice of kind the listener stored for session (storedFor), oldest first,
// with the moment and the sequence the stream stored each at.
func (r *rig) noticesFor(session, kind string) []rigNotice {
	var notices []rigNotice
	for _, stored := range r.storedFor(session) {
		notice, ok := noticeIn(stored.data)
		if !ok || notice.kind != kind {
			continue
		}
		notice.at, notice.seq, notice.data = stored.at, stored.seq, stored.data
		notices = append(notices, notice)
	}
	return notices
}

// heldClaim is token as the operator's claim listing shows it now, and false while the daemon holds
// no claim of it: the controller's claim is the daemon's own, made at its keeper's first launch.
func (r *rig) heldClaim(token claim.Token) (api.OperatorClaim, bool) {
	for _, held := range r.d.claims() {
		if held.Token == token {
			return held, true
		}
	}
	return api.OperatorClaim{}, false
}

// ---- what the run left running ------------------------------------------------------------------

// markedProcesses is what the run's teardown reads, marked_processes over the run's mark: each
// process of the run still alive, by its pid, with its start time, the clock ticks /proc/<pid>/stat
// gives (process-tree.sh's proc_start, as startTicks reads it). It is run through bash from this
// driver with the driver's own environment, so it fails the step where the driver runs outside the
// script, which marks the run.
func (r *rig) markedProcesses() map[int]uint64 {
	r.t.Helper()
	run := os.Getenv(rigRunEnv)
	if run == "" {
		r.fails("run-mark", "%s is unset, so the run's processes carry no mark: scripts/e2e/lib/live-rig.sh sets it, and this driver runs under it", rigRunEnv)
	}
	library := filepath.Join(proofCheckoutRoot(r.t), "scripts", "e2e", "lib", "process-tree.sh")
	read := exec.Command("bash", "-c", `. "$1" && marked_processes "$LEGION_E2E_RUN"`, "marked-processes", library)
	var stderr strings.Builder
	read.Stderr = &stderr
	out, err := read.Output()
	if err != nil {
		r.fails("marked-processes", "marked_processes %s: %v\n%s", run, err, stderr.String())
	}
	marked := map[int]uint64{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		start, startErr := strconv.ParseUint(fields[1], 10, 64)
		if pidErr != nil || startErr != nil {
			r.fails("marked-processes", "marked_processes printed %q, which is no `PID START`", line)
		}
		marked[pid] = start
	}
	return marked
}

// ---- how a step runs and fails ------------------------------------------------------------------

// step runs one step as a subtest of its own, between its `== name` and `ok name (<s>s)` lines,
// with the rig's reads failing that subtest rather than the whole run: the step's test is every
// handle's a step reads through (the rig's own, the runtime's, the daemon's and the nats-server's),
// since a FailNow of the top-level test from inside a subtest ends the whole run. A step that fails
// prints `FAIL name at <assertion> (<s>s)`, naming the assertion it failed at (fails), which a
// script's negative control reads back; the next step runs.
func (r *rig) step(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t, r.failedAt = t, ""
		r.rt.t, r.d.t, r.nats.t = t, t, t
		started := time.Now()
		defer func() {
			r.t = parent
			r.rt.t, r.d.t, r.nats.t = parent, parent, parent
			if t.Failed() {
				at := r.failedAt
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
			}
		}()
		fmt.Printf("== %s\n", name)
		body()
		fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	})
}

// fails ends the running step at its named assertion.
func (r *rig) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.failedAt = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

// clockAt is a moment as the run's records print it.
func clockAt(at time.Time) string {
	if at.IsZero() {
		return "never"
	}
	return at.UTC().Format("15:04:05.000Z")
}
