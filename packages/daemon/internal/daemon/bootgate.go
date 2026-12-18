package daemon

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	workershim "github.com/sjawhar/legion/daemon/internal/shim"
)

// pluginLoadProbe is the Oh My Pi extension the load probe hands `omp models`, which prints
// whether the plugin's `legion.ts` set its load marker
// (`Symbol.for("legion.pi-legion.loaded")`, packages/pi-legion/extensions/legion.ts) — which
// only a plugin Oh My Pi actually loaded has done — and, beside it, the marker's value: the
// `import.meta.url` of that `legion.ts`, where the plugin loaded from, and the Envoy plugin
// interface version it speaks. It also prints the version the Envoy plugin publishes, where
// from and each Envoy entry's URL
// (`Symbol.for("legion.pi-shared.envoy-plugin-interface")`, packages/pi-shared/src/interface.ts),
// or `none` when no Envoy entry published; and where the pre-split @sjawhar/pi-legion-envoy loaded
// from (`Symbol.for("legion.pi-envoy.legion-loaded")`) when a pane still loads it. The symbol
// strings are the wire, and a change to one is a change here and in the probe
// (packages/pi-shared/AGENTS.md). Given LEGION_PROMPT_AGENTS and LEGION_PROMPT_SKILLS (promptrefs),
// it also resolves those task agents and skills through Oh My Pi's own discovery over the launch's
// extension roots, as the task tool resolves an agent's name and a `skill://` read a skill's, and
// prints which it could not find; and, unless LEGION_SKIP_AGENT_MODELS is set, whether each of
// those agents runs on its own model as the task tool would select and resolve it.
//
//go:embed probe.mjs
var pluginLoadProbe []byte

// agentsProbe is the Oh My Pi extension the pi.agents probe hands `omp models` alone: the shipped
// probe (OMP_AGENTS_CAPABILITY_PROBE, boot-probes.ts), which prints whether the Oh My Pi
// that loaded it exposes `pi.agents`, the API every Legion phase worker's subagents run through.
//
//go:embed agents-probe.mjs
var agentsProbe []byte

const (
	loadedMarker     = "LEGION_PLUGIN_LOADED=yes"
	notLoadedMarker  = "LEGION_PLUGIN_LOADED=no"
	loadedFromMarker = "LEGION_PLUGIN_LOADED_FROM="
	// speaksMarker begins the Envoy plugin interface version the loaded pi-legion speaks;
	// envoyMarker the version the loaded pi-envoy publishes, or envoyNone when none loaded, and
	// envoyFromMarker where it loaded from; publisherMarker, one line per Envoy entry that
	// published, each one's URL; legacyFromMarker where the pre-split package loaded from.
	speaksMarker     = "LEGION_PLUGIN_ENVOY_INTERFACE="
	envoyMarker      = "LEGION_ENVOY_INTERFACE="
	envoyNone        = "none"
	envoyFromMarker  = "LEGION_ENVOY_LOADED_FROM="
	publisherMarker  = "LEGION_ENVOY_PUBLISHER="
	legacyFromMarker = "LEGION_LEGACY_PLUGIN_LOADED_FROM="
	agentsMarker     = "LEGION_OMP_AGENTS=available"
	noAgentsMarker   = "LEGION_OMP_AGENTS=missing"
	// pluginPackage is the Legion plugin, whose manifest declares the daemon API contract;
	// envoyPackage the Envoy plugin it claims its role through, which every session loads; and
	// legacyPackage the one package that carried both before the split, which no pane may still
	// load beside pluginPackage.
	pluginPackage = runtime.PiLegionPackage
	envoyPackage  = runtime.PiEnvoyPackage
	legacyPackage = runtime.PluginScope + "/pi-legion-envoy"
	// maxProbeStderr bounds how much of a failed probe's stderr a refusal quotes, keeping the tail,
	// where the error usually is (MAX_PROBE_STDERR_LENGTH, boot-probes.ts).
	maxProbeStderr = 2048
	// sessionStorageVariable is the variable a `sql` session store sets on every Oh My Pi, and
	// sessionStorageProbeValue the value no build of any age accepts for it: a build that carries
	// the setting refuses it, naming the variable; one that predates the setting never reads it
	// (SESSION_STORAGE_VARIABLE, k8s-manifests.ts; SESSION_STORAGE_PROBE_VALUE, boot-probes.ts).
	sessionStorageVariable   = "OMP_SESSION_STORAGE"
	sessionStorageProbeValue = "legion-launch-probe"
)

// pluginGate runs the Oh My Pi launch probes, for three callers: the daemon's boot gate, `legion
// probe-image` in the worker image (ProbeImage), and `legion controller start` on the operator's
// machine (ProbeController), which runs the load probe alone, before any contract check, at the
// operator's terminal. As the daemon's boot gate on the plugins every pane loads, it runs before
// the daemon opens its store, so no pane launches until it passes — under a pane user, whose Oh My
// Pi profile a pane writes, a refusal is logged and the boot goes on, and each launch then runs
// the gate again before its pane starts (verifyBeforeLaunch, sharedGate), so no pane launches
// until a run that began after it asked passes — and it
// runs under the environment a pane will have (tmux.PaneEnvironment: the daemon's own
// environment less the names Legion owns, with the operator's `runtime.tmux` block over it),
// because the profile and the overlays a pane's Oh My Pi reads are the operator's rather than
// whatever this probe's own process was started with. Two probes, in this order: the contract probe
// reads the installed pi-legion manifest and refuses a plugin that does not declare the gate's
// contract; the load probe runs Oh My Pi the way a pane or a pod does and refuses a pi-legion it
// did not load — installed but disabled, or not registered — or one it loaded from another root
// than the manifest the contract probe read, one loaded beside the pre-split package, or one
// without the pi-envoy it claims its role through, or with a pi-envoy publishing another interface
// version than it speaks, or, in a pod's lane, a pi-envoy that loaded twice; and refuses, by name,
// a task agent or a skill Legion's prompts name that the same Oh My Pi cannot find, and a task
// agent it would not run on the agent's own model. Only pi-legion declares a contract: pi-envoy is
// held to the interface version the probe reports, and to an owning manifest of its own name.
//
// Inside the worker image the same gate is `legion probe-image` (ProbeImage). The image build's
// run adds three probes that only it makes: pi.agents, the session-storage probe and the Claude
// lane. The daemon's boot run (ImageProbe.BootRun) adds none of them.
type pluginGate struct {
	// env is the environment the probes resolve and run under: a pane's, or the image's own.
	env map[string]string
	// workDir is the probes' working directory: the state directory, under which every pane's
	// workspace lives, rather than wherever the operator started the daemon.
	workDir string
	// invocation is the OMP invocation, a shell fragment (omplaunch.ResolveInvocation's).
	invocation string
	// prefix is `omp_launch_prefix`.
	prefix []string
	// timeout is each probe attempt's budget, `slow_command_timeout_seconds`.
	timeout time.Duration
	// expire, when set, ends each probe attempt in the clock's place: the attempt runs under the
	// context expire derives from its parent, and run judges that context's end as it judges the
	// budget's, a cut-off attempt. Only a test sets it, to end an attempt's budget at a fact of the
	// probe's run, which no load can move (imageprobe_test.go's hangsUnderFacts); nil is timeout's
	// clock.
	expire func(ctx context.Context) (context.Context, context.CancelFunc)
	retry  bootprobe.Retry
	// contract is the daemon API contract the plugin must declare: the daemon's own
	// DaemonAPIVersion, or the one `legion probe-image` is asked for.
	contract int
	// pluginRoot is the Legion plugin directory a pod passes Oh My Pi as an explicit extension, and
	// envoyPluginRoot the Envoy plugin directory it passes beside it (ImageProbe): the load probe
	// then runs as a pod runs, the two roots explicit with discovery on, and the contract probe
	// reads pluginRoot's manifest. Both empty on tmux, where a pane loads the installed plugins
	// through discovery alone.
	pluginRoot      string
	envoyPluginRoot string
	// claudeRoot is the claude-envoy package root the image carries, which a phase worker on the
	// `claude` backend loads as Claude Code's plugin directory, and claudeCodePin the directory of
	// the Claude Code pin a pod installs that worker's Claude Code from at launch (`legion
	// probe-image --claude-root` and `--claude-code-pin`; packages/daemon/internal/claudelaunch,
	// internal/runtime/sandbox's claudeCodeBlock). Empty everywhere else. Only the image build's
	// run makes the Claude lane (verifyClaude), as only that run makes the session-storage probe:
	// `legion probe-image` passes both paths on every run, and the daemon's boot run does not make
	// the lane on them.
	claudeRoot    string
	claudeCodePin string
	// roleReferences are the task agents and skills the role prompts the probed Oh My Pi is handed
	// name (prompts.RoleReferences), resolved beside the plugin's own. The zero Names resolves the
	// plugin's alone.
	roleReferences promptrefs.Names
	// skipAgentModels leaves the prompt-named task agents' models unresolved (ImageProbe's
	// SkipAgentModels); every other gate holds each agent to its own model.
	skipAgentModels bool
	// sessionDSN is the database URL every pane uses under tmux postgres, whose session table the
	// daemon reads over its own connection (verifySessionTable).
	sessionDSN string
	// sessionStorage makes verify also prove the Oh My Pi build carries the session.storage setting
	// (verifySessionStorage), as panes that keep their sessions in Postgres need. It travels in
	// the gate request, so under a pane user the probe runs as that user with the rest of verify.
	sessionStorage bool
	// stdin is each probe's standard input; nil is /dev/null. When it is a terminal this process
	// holds the foreground of, each attempt runs as the terminal's foreground job, and its stderr
	// is also copied to echo, so a launch prefix's prompt is seen and can be answered (terminalJob).
	// A gate that runs as the pane user (pane) has neither: nothing of the helper's is a terminal.
	stdin io.Reader
	echo  io.Writer
	// pane is the Unix user a deployment's panes run as, whose switch runs the whole gate as that
	// user where the deployment names one (verifyAsThePaneUser), and is nil for every gate that
	// runs in this process: a daemon with no pane user, the image probe and the controller probe.
	// The gate it is set on is never run here at all — the manifest, the links and the profile it
	// would read are that user's — so env, workDir, invocation, prefix, timeout, contract and
	// roleReferences travel to the helper, which builds the gate again from them
	// (paneuser.GateRequest, VerifyBootGate). The other fields are the image probe's and the
	// controller probe's, and neither of those runs as another user.
	pane *paneuser.Deployment
	// name begins the gate's own errors: "controller probe" for ProbeController; empty is the boot
	// gate's, which the image probe also is.
	name string
	log  *slog.Logger
}

// gateEnvironment is the environment a pane's Oh My Pi runs with, which the boot gate probes under:
// the pane environment of the account the panes run as, the operator's `runtime.tmux` block — its
// pane variables, and its Oh My Pi overlays as PI_CONFIG_FILES, so a model its overlays route
// resolves as it will in a pane — and each provider key the pane's shim exports from
// providerEnvDir as the shim exports it (shim.ReadProviderEnv), so a task agent whose model's key
// comes only through a provider key resolves as it will in a pane.
//
// account is the Unix user the panes run as, and the zero Account a deployment that names none,
// whose panes are the daemon's own user (tmux.PaneUserEnvironment). Under a pane user the gate
// and the capability reads run as that user, in a helper of its own, and what they resolve —
// the Oh My Pi profile, the plugins installed in it, the sessions beside them — stands under
// that user's home: an environment carrying the daemon's own HOME and XDG base directories
// would send the gate looking for the plugins in a directory of the daemon's that the pane user
// can neither read nor is meant to, where it finds none. So this is exactly the environment a
// pane of that user gets, HOME, USER and
// LOGNAME included, and with none of the daemon account's own names.
//
// The spend attributes are composed as a pane's are (runtime.SpendResourceAttributes, which
// tmux.panePairs calls for a launch), with the zero spec: the probe serves no issue and runs in
// no role, so the composition gives the operator's own value back alone, with no legion.issue and
// no legion.role, and the probe's minutes are billed under the deployment's own attributes rather
// than under some launch's issue. The call stands here, adding no attribute of its own, so that a
// pane and the gate compose the one variable through the one function and cannot drift; an
// operator who sets none leaves the gate told none, rather than an empty variable invented for it.
func gateEnvironment(environ []string, providerEnvDir string, block *config.Tmux, account paneuser.Account) (map[string]string, error) {
	env := tmux.PaneUserEnvironment(environ, account)
	if block != nil {
		maps.Copy(env, block.PaneEnv)
		if len(block.PiConfigFiles) > 0 {
			env["PI_CONFIG_FILES"] = strings.Join(block.PiConfigFiles, ":")
		}
	}
	if attributes := runtime.SpendResourceAttributes(env[runtime.SpendAttributesVariable], runtime.SpawnSpec{}); attributes != "" {
		env[runtime.SpendAttributesVariable] = attributes
	}
	if providerEnvDir == "" {
		return env, nil
	}
	pairs, err := workershim.ReadProviderEnv(providerEnvDir, func(name string) (string, bool) {
		value, ok := env[name]
		return value, ok
	})
	if err != nil {
		return nil, fmt.Errorf("boot gate: %w", err)
	}
	for _, pair := range pairs {
		name, value, _ := strings.Cut(pair, "=")
		env[name] = value
	}
	return env, nil
}

// environPairs is env as a command's environment, KEY=VALUE pairs in name order.
func environPairs(env map[string]string) []string {
	pairs := make([]string, 0, len(env))
	for _, name := range slices.Sorted(maps.Keys(env)) {
		pairs = append(pairs, name+"="+env[name])
	}
	return pairs
}

// label is the name the gate's errors begin with.
func (g pluginGate) label() string {
	if g.name == "" {
		return "boot gate"
	}
	return g.name
}

// verify runs the two probes. A refusal names what the operator has to change; a gate the daemon's
// stop interrupted returns an error wrapping ctx's. Under a pane user the whole of it — the
// manifest, the links it resolves and the Oh My Pi it runs — belongs to that user, so it runs
// there instead (verifyAsThePaneUser) and this process reads nothing of a pane's.
func (g pluginGate) verify(ctx context.Context) error {
	if g.pane != nil {
		return g.verifyAsThePaneUser(ctx)
	}
	lane, err := g.lane()
	if err != nil {
		return err
	}
	plugin, err := readPluginManifest(lane.manifest, lane.installInto, g.contract)
	if err != nil {
		return err
	}
	names, err := promptReferences(lane.manifest, plugin.skills)
	if err != nil {
		return err
	}
	names.Merge(g.roleReferences)
	check := promptCheck{names: names, skipAgentModels: g.skipAgentModels}
	from, err := g.loadedFrom(ctx, lane, plugin.version, check)
	if err != nil {
		return err
	}
	if err := lane.verifyLoadedFrom(from.legion, g.contract); err != nil {
		return err
	}
	g.log.Info("boot gate: pi-legion speaks this daemon's contract and loads with pi-envoy",
		"lane", lane.described, "manifest", lane.manifest, "version", plugin.version, "daemonApiVersion", g.contract,
		"envoyInterface", from.envoyInterface, "envoyFrom", from.envoy)
	if g.sessionStorage {
		return g.verifySessionStorage(ctx)
	}
	return nil
}

// verifySessionTable reads the panes' session table over this daemon's own connection, so a boot
// refuses a database that does not answer or whose table Oh My Pi could not use.
func (g pluginGate) verifySessionTable(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	conn, err := ompsessions.ConnectURL(ctx, g.sessionDSN)
	if err != nil {
		return fmt.Errorf("%s: the session database runtime.tmux.session_dsn_file names does not answer: %w", g.label(), err)
	}
	defer conn.Close(context.Background())
	if err := ompsessions.Probe(ctx, conn); err != nil {
		return fmt.Errorf("%s: the session database runtime.tmux.session_dsn_file names: %w", g.label(), err)
	}
	return nil
}

// verifyAsThePaneUser sends the whole gate to `legion worker-shim host gate`, which builds it
// again from the request and runs it as the Unix user the panes run as (VerifyBootGate). The
// gate's own log lines travel back as the act's log lines, so a boot under a pane user logs what
// a boot without one logs, within the bound PaneAct relays every act's lines within
// (paneuser.Relay); the act's answer is the gate's refusal, or none. The request carries the
// attempts the load probe makes before a transient failure fails it, which every run the daemon
// sends holds to one (verifyBeforeLaunch).
//
// The daemon asks that helper for nothing while it runs: it holds no lock of the daemon's, mints
// no token and reads no file the daemon owns. The boot's budget does not bound the gate: the
// deadline its caller sets does (verifyBeforeLaunch), and the gate op's own bound where that
// comes first (paneuser.Bounds, PaneAct), which the switch holds the helper to, so a helper the
// pane user stopped holds the boot or a launch to that deadline, and is then ended, rather than
// for good.
func (g pluginGate) verifyAsThePaneUser(ctx context.Context) error {
	asked := paneuser.GateRequest{
		Env: g.env, WorkDir: g.workDir, Invocation: g.invocation, Prefix: g.prefix,
		Timeout: g.timeout, Attempts: g.retry.Attempts, Contract: g.contract, SessionStorage: g.sessionStorage,
	}
	if !g.roleReferences.Zero() {
		asked.RoleReferences = g.roleReferences.Encode()
	}
	_, err := PaneAct(ctx, g.pane.Switch(), paneuser.OpGate, asked, PaneAnswers{Log: paneuser.Lines{Log: g.log, Level: slog.LevelInfo}})
	return err
}

// launchProbeSpare is what a run of the gate as the pane user (verifyBeforeLaunch) is given beyond
// the budget of the one load probe it runs, the gate's timeout (slow_command_timeout_seconds):
// sudo's start, which a PAM module or a directory lookup can stretch to seconds; the contract
// probe's read of the manifest and the links the profile holds it by; the write of the probe
// extension; and, where the load probe runs to its budget, the stop of its process group
// (procgroup's StopGrace and WaitDelay, two seconds). The round-trip's whole gate, over a
// stand-in Oh My Pi, passed in 0.51 s (paneuser.Bounds). So a boot or a launch whose helper the
// pane user stopped fails slow_command_timeout_seconds and a minute after its run began, six
// minutes at the default. It is a variable registered with programbound, so a test that reads
// the run's end sets a short one of its own.
var launchProbeSpare = time.Minute

func init() {
	programbound.Register(&launchProbeSpare)
}

// launchProbeBound is the deadline of each run of the gate as the pane user (verifyBeforeLaunch):
// the load probe's budget, the gate's timeout, and launchProbeSpare.
func (g pluginGate) launchProbeBound() time.Duration {
	return g.timeout + programbound.Of(&launchProbeSpare)
}

// verifyBeforeLaunch is the gate as a deployment with a pane user runs it, at the boot and again
// before each launch's pane starts (prepareTmux's gate and launchGate): the boot goes on past a
// gate that refuses there, since the profile it reads is one a pane writes, so each launch asks
// the profile again and is refused with the gate's own reason while it does not load Legion's
// plugins, and launches once it does, with no restart. Nothing a boot's run answered stands in
// for a launch's.
//
// It makes one attempt of the load probe and waits out no transient failure: the boot logs the
// failure and goes on, and a launch the probe's own failure refuses is a launch failure, which
// the claim's supervision tries again on its own backoff. It runs under a deadline of its own,
// launchProbeBound, sized from that one attempt, and a run that reaches it fails with a
// paneuser.BoundError naming the gate op and that bound; the switch ends the helper there
// (paneuser.Switch), the deadline coming before the gate op's own bound wherever
// slow_command_timeout_seconds is under 59 minutes.
func (g pluginGate) verifyBeforeLaunch(ctx context.Context) error {
	g.retry.Attempts = 1
	ctx, cancel := paneuser.WithBoundOf(ctx, paneuser.OpGate, g.launchProbeBound())
	defer cancel()
	return g.verify(ctx)
}

// VerifyBootGate runs the boot gate of the daemon that sent asked, in the process that reads that
// request: `legion worker-shim host gate`, run as the Unix user a deployment's panes run as
// (cmd/legion's worker_shim_host.go, the one caller). Everything the gate reads — the installed
// pi-legion manifest, the links the profile holds it by, the Oh My Pi the probes run — is that
// user's, which is why the daemon sends the gate rather than its answer.
//
// The retry is the daemon's own (bootprobe.Daemon), held to the request's attempts where it names
// any (every run the daemon sends names one, verifyBeforeLaunch): the boot gate is the one gate
// that runs as another user, since the image probe runs inside the worker image and the
// controller probe at the operator's own terminal. log is where the gate's own lines go, which
// the helper sends the daemon as the act's log lines.
func VerifyBootGate(ctx context.Context, asked paneuser.GateRequest, log *slog.Logger) error {
	switch {
	case asked.Invocation == "":
		return errors.New("the gate request names no Oh My Pi invocation, which is what every probe runs")
	case asked.WorkDir == "":
		return errors.New("the gate request names no working directory: the daemon names the directory this user may write, since the one a helper inherits is the daemon's own")
	case asked.Timeout <= 0:
		return errors.New("the gate request names no probe budget (slow_command_timeout_seconds)")
	case asked.Contract <= 0:
		return errors.New("the gate request names no daemon API contract for the plugin to declare")
	}
	var references promptrefs.Names
	if asked.RoleReferences != "" {
		read, err := promptrefs.Decode(asked.RoleReferences)
		if err != nil {
			return fmt.Errorf("the gate request's role references: %w", err)
		}
		references = read
	}
	retry := bootprobe.Daemon
	retry.Attempts = asked.Attempts
	return pluginGate{
		env:            asked.Env,
		workDir:        asked.WorkDir,
		invocation:     asked.Invocation,
		prefix:         asked.Prefix,
		timeout:        asked.Timeout,
		retry:          retry,
		contract:       asked.Contract,
		roleReferences: references,
		sessionStorage: asked.SessionStorage,
		log:            log,
	}.verify(ctx)
}

// pluginLane is how the probed Oh My Pi loads pi-legion and pi-envoy, resolved once for the gate
// (lane): a pane's installed plugins through discovery, or, given the plugin roots, a pod's lane,
// those roots as Oh My Pi's two explicit extensions beside its discovery. It carries the manifest
// the contract probe reads, the load probe's arguments, and the words every refusal uses, so none
// of them sends the operator to the other lane's remedy: in a pod's lane the plugins come from the
// image's roots, which its profile must not also link — a plugin both installed and explicit loads
// twice — so the remedy is a rebuilt image, never the profile's plugin install. Only lane knows
// there are two.
type pluginLane struct {
	// manifest is the pi-legion manifest the contract probe reads.
	manifest string
	// installInto is where the contract refusal says to install the release built from this
	// daemon's commit.
	installInto string
	// described is how the probed Oh My Pi loaded the plugins, as a refusal of a task agent or
	// skill it could not find says it.
	described string
	// flags are the load probe's extension flags, and roots their arguments before the probe's own
	// path, which comes last; exports are the variables the probe reads besides the check's names.
	flags   string
	roots   []string
	exports []string
	// envoyRoot is the pi-envoy root a pod passes as an explicit extension, which the pi-envoy Oh
	// My Pi loaded must be the one under (verifyEnvoyLoadedFrom); empty in a pane's lane and the
	// controller's, which hold it to an owning manifest of its name alone.
	envoyRoot string
	// notLoaded is the refusal for an Oh My Pi that answered without loading pi-legion at version;
	// elsewhere, for one that loaded it from owner when the contract probe held read to contract;
	// envoyAbsent, for one that loaded pi-legion at legionVersion and no pi-envoy; envoyMismatch,
	// for one whose pi-envoy, loaded from from, publishes interface version found where its
	// pi-legion speaks expected; legacyLoaded, for one that loaded the pre-split package from from
	// beside pi-legion; loadedTwice, for one whose Envoy entry published from more than one module
	// instance, each listed in publishers. loadedTwice is nil where the lane ignores the count: a
	// pane's and the controller's, which name no explicit root for a profile link to double, so
	// only the pod's lane has the refusal.
	notLoaded     func(version string) error
	elsewhere     func(owner, read string, contract int) error
	envoyAbsent   func(legionVersion string) error
	envoyMismatch func(found, expected int, from string) error
	legacyLoaded  func(from string) error
	loadedTwice   func(publishers []string) error
}

// discoveryFlags adds the load probe, "$1", beside what Oh My Pi's discovery loads.
const discoveryFlags = `--extension "$1"`

// lane resolves the gate's plugin lane. A relative plugin root is resolved against this process's
// working directory, so the directory the load probe hands Oh My Pi and the manifest the contract
// probe reads are the same one, and the loaded-from checks compare absolute paths.
func (g pluginGate) lane() (pluginLane, error) {
	if g.pluginRoot != "" {
		root, err := filepath.Abs(g.pluginRoot)
		if err != nil {
			return pluginLane{}, fmt.Errorf("%s: resolve the plugin root %s: %w", g.label(), g.pluginRoot, err)
		}
		envoyRoot, err := filepath.Abs(g.envoyPluginRoot)
		if err != nil {
			return pluginLane{}, fmt.Errorf("%s: resolve the Envoy plugin root %s: %w", g.label(), g.envoyPluginRoot, err)
		}
		return pluginLane{
			manifest:    filepath.Join(root, "package.json"),
			installInto: "the plugin root " + root + ", which a pod loads as an explicit extension beside the Envoy plugin root " + envoyRoot,
			described:   "loading the plugins from " + envoyRoot + " and " + root + " with discovery on, as a pod does",
			// The Envoy plugin root, the Legion plugin root, then the probe, in the order a pod's
			// argv names them (internal/runtime/sandbox agentArgv), with discovery on as a pod runs;
			// the two roots are also the extension roots the probe's own discovery of task agents and
			// skills reads: with the profile linking neither plugin, they are the only place the
			// plugins' skills and agents live, so the export is load-bearing.
			flags:     `--extension "$1" --extension "$2" --extension "$3"`,
			roots:     []string{envoyRoot, root},
			exports:   []string{`LEGION_PROMPT_ROOTS="$1:$2"`},
			envoyRoot: envoyRoot,
			notLoaded: func(version string) error {
				return fmt.Errorf("pi-legion %s at %s did not load with %s as one of Oh My Pi's two explicit extensions, discovery on, as a pod loads it: the plugin root holds no plugin Oh My Pi can load; build the worker image from this daemon's commit",
					version, root, root)
			},
			elsewhere: func(owner, read string, contract int) error {
				return fmt.Errorf("pi-legion loads from %s, but the probe passed %s as one of Oh My Pi's two explicit extensions, discovery on, and held its manifest %s to daemon API contract %d: the OMP invocation, or its launch prefix, loads another copy of the plugin",
					owner, root, read, contract)
			},
			envoyAbsent: func(legionVersion string) error {
				return fmt.Errorf("pi-legion %s loaded from %s, but no pi-envoy loaded from %s, the other explicit extension a pod passes: the worker image is incomplete; build it from this daemon's commit",
					legionVersion, root, envoyRoot)
			},
			envoyMismatch: func(found, expected int, from string) error {
				return fmt.Errorf("pi-envoy at %s publishes plugin interface %d; the pi-legion at %s speaks %d: build the worker image from this daemon's commit",
					from, found, root, expected)
			},
			legacyLoaded: func(from string) error {
				return fmt.Errorf("the worker image loads %s from %s beside pi-legion: build the worker image from this daemon's commit", legacyPackage, from)
			},
			loadedTwice: func(publishers []string) error {
				return fmt.Errorf("pi-envoy loaded %d times (%s): the worker image's profile links it beside the explicit root %s, so a pod would load it twice — build the worker image from this daemon's commit",
					len(publishers), strings.Join(publishers, ", "), envoyRoot)
			},
		}, nil
	}
	manifest, profile, err := pluginManifestPath(g.env, g.workDir)
	if err != nil {
		return pluginLane{}, err
	}
	// The `omp` a remedy tells the operator to run, under the profile the pane environment names.
	omp := "omp"
	if profile != "" {
		omp = "OMP_PROFILE=" + profile + " omp"
	}
	return pluginLane{
		manifest:    manifest,
		installInto: profileWords(profile),
		described:   "in a pane of " + profileWords(profile),
		flags:       discoveryFlags,
		notLoaded: func(version string) error {
			return fmt.Errorf("pi-legion %s is installed but not loaded by omp (disabled or unregistered): run %s plugin list", version, omp)
		},
		elsewhere: func(owner, read string, contract int) error {
			return fmt.Errorf("pi-legion loads in a pane from %s, but the manifest this gate held to daemon API contract %d is %s, at the plugin root of %s in the pane environment: the launch prefix, or a dotenv file Oh My Pi reads, selects another plugin root. Select the OMP profile in the daemon's own environment, which every pane inherits",
				owner, contract, read, profileWords(profile))
		},
		envoyAbsent: func(legionVersion string) error {
			return fmt.Errorf("pi-legion %s is loaded in a pane of %s, but no pi-envoy is: install the %s release built from this daemon's commit into %s",
				legionVersion, profileWords(profile), envoyPackage, profileWords(profile))
		},
		envoyMismatch: func(found, expected int, from string) error {
			return fmt.Errorf("pi-envoy at %s publishes plugin interface %d; pi-legion speaks %d: install both releases built from this daemon's commit into %s",
				from, found, expected, profileWords(profile))
		},
		legacyLoaded: func(from string) error {
			return fmt.Errorf("a pane of %s still loads %s from %s: run `%s plugin uninstall %s`",
				profileWords(profile), legacyPackage, from, omp, legacyPackage)
		},
	}, nil
}

// pluginManifestPath is the installed pi-legion manifest where Oh My Pi, started under env in
// workDir, looks for its plugins, and the profile that decided it ("" for the default profile):
// the package's own `package.json` under `plugins/node_modules` of the profile root Oh My Pi
// resolves over env (ompdirs.ProfileRoot; getPluginsDir, getPluginsNodeModules). A dotenv file Oh
// My Pi reads itself, or a launch prefix, can move that root without reaching env, and then this
// names another manifest than the one Oh My Pi loads. The daemon's gate then refuses, because its
// load probe holds what Oh My Pi loaded to this manifest (verifyLoadedFrom); `legion controller
// start` reads no manifest this names, and holds the one Oh My Pi loaded instead (ProbeController).
func pluginManifestPath(env map[string]string, workDir string) (string, string, error) {
	root, profile, err := ompdirs.ProfileRoot(env, workDir)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(root, "plugins", "node_modules", "@sjawhar", "pi-legion", "package.json"), profile, nil
}

// profileWords names a profile the way a refusal tells the operator where to install.
func profileWords(profile string) string {
	if profile == "" {
		return "the default OMP profile"
	}
	return "OMP profile " + profile
}

// pluginManifest is what the gate reads from a pi-legion manifest: its package version and
// the skills directories it ships (`legion.skills`, relative to the plugin root). The field is the
// daemon's, not Oh My Pi's: the plugin declares no `omp.skills`, since Oh My Pi would then give
// every session every skill it ships, and its extension gives each role the skills of its row
// instead (packages/pi-legion/src/role-skills.ts).
type pluginManifest struct {
	version string
	skills  []string
}

// readDeclaredContract reads a plugin manifest once and is the contract probe, which both lanes
// that have a manifest run: its `legion.daemonApiVersion` must be contract. A manifest that is
// missing, unreadable, or without the field is the same refusal, never a fallback — the load
// probe would call such a plugin merely "not loaded" and send the operator to `omp plugin list`
// when the fix is a reinstall. name is how the refusal spells the plugin ("pi-legion",
// "claude-envoy") and remedy the sentence that ends it, which is the lane's: a pane installs a
// release, an image is rebuilt. It answers the manifest's own record, which pi-legion's read
// takes its version and skills from.
func readDeclaredContract(manifest, name string, contract int, remedy string) (map[string]any, error) {
	raw, err := os.ReadFile(manifest)
	var parsed any
	if err == nil {
		err = json.Unmarshal(raw, &parsed)
	}
	if err != nil {
		return nil, fmt.Errorf("%s manifest at %s could not be read (%v); this daemon requires a plugin speaking daemon API contract %d. %s",
			name, manifest, err, contract, remedy)
	}
	record, _ := parsed.(map[string]any)
	legion, _ := record["legion"].(map[string]any)
	declared, present := legion["daemonApiVersion"]
	if number, ok := declared.(float64); ok && number == float64(contract) {
		return record, nil
	}
	version, ok := record["version"].(string)
	if !ok {
		version = "unknown"
	}
	spoken := "none"
	if present {
		encoded, _ := json.Marshal(declared)
		spoken = string(encoded)
	}
	return nil, fmt.Errorf("%s at %s (package %s) speaks daemon API contract %s; this daemon requires %d. %s",
		name, manifest, version, spoken, contract, remedy)
}

// readPluginManifest is the pod and pane lanes' contract probe on pi-legion (readDeclaredContract),
// and the skills its manifest ships beside it. installInto names where the refusal says to install
// the release.
func readPluginManifest(manifest, installInto string, contract int) (pluginManifest, error) {
	install := fmt.Sprintf("Install the %s release built from this daemon's commit into %s.", pluginPackage, installInto)
	record, err := readDeclaredContract(manifest, "pi-legion", contract, install)
	if err != nil {
		return pluginManifest{}, err
	}
	version, ok := record["version"].(string)
	if !ok {
		version = "unknown"
	}
	plugin := pluginManifest{version: version}
	// readDeclaredContract read `legion` as an object already, so only its `skills` is judged
	// here: absent or null ships none, and any other shape is a manifest the gate cannot read the
	// shipped skills from, whose every dispatched agent would go unchecked.
	legion, _ := record["legion"].(map[string]any)
	listed, isList := legion["skills"].([]any)
	if value := legion["skills"]; value != nil && !isList {
		return pluginManifest{}, fmt.Errorf("pi-legion manifest at %s has a `legion.skills` that is not a list of directories (%v). %s", manifest, value, install)
	}
	for _, entry := range listed {
		dir, ok := entry.(string)
		if !ok {
			return pluginManifest{}, fmt.Errorf("pi-legion manifest at %s lists a skills entry %v that is not a directory name. %s", manifest, entry, install)
		}
		plugin.skills = append(plugin.skills, dir)
	}
	return plugin, nil
}

// loaded is what a passed load probe reports: where pi-legion loaded from (its `legion.ts`, a
// `file:` URL as import.meta.url renders it), the Envoy plugin interface version pi-envoy
// publishes, and where pi-envoy loaded from.
type loaded struct {
	legion         string
	envoyInterface int
	envoy          string
}

// loadedFrom is the load probe (verifyLegionPluginLoaded, boot-probes.ts), under the gate's
// retry, and answers where the plugins loaded from: Oh My Pi, launched as a pane or a pod launches
// it — through the launch prefix, under the gate's environment — lists its models with the probe
// extension added in lane's way,
// and passes only when the probe saw pi-legion's load marker and no pre-split package's, saw
// pi-envoy publishing the interface version pi-legion speaks from a manifest of its name (under
// the lane's Envoy root, when it has one), found every task agent and skill check names (none for
// the controller probe), and answered that each of those agents runs on its own model (unless the
// gate skips that). An Oh My Pi that answered without loading pi-legion gets the lane's notLoaded,
// naming version, the plugin the contract probe read ("" when it read none). The classification is
// the shipped one (killedOutcome, and verifyLegionPluginLoaded's own transient and definitive
// rule).
func (g pluginGate) loadedFrom(ctx context.Context, lane pluginLane, version string, check promptCheck) (loaded, error) {
	dir, probe, err := g.writeProbe("legion-plugin-probe-", pluginLoadProbe)
	if err != nil {
		return loaded{}, err
	}
	defer os.RemoveAll(dir)
	launch := omplaunch.WithPrefix(g.prefix, g.invocation)
	var from loaded
	err = bootprobe.Run(ctx, "pi-legion load", g.retry, g.log, func(ctx context.Context) bootprobe.Outcome {
		outcome, passed := g.probeLoad(ctx, launch, probe, lane, version, check)
		from = passed
		return outcome
	})
	return from, err
}

// verifyLoadedFrom holds the pi-legion Oh My Pi loaded to the manifest the contract probe read: the
// load probe reports the URL its `legion.ts` loaded from, and the pi-legion manifest above that
// file must be the same file, links resolved, as the lane's manifest. In a pane's lane they part
// when something in the launch picks its own plugin root — a launch prefix that sets OMP_PROFILE
// (`env OMP_PROFILE=… --`), a dotenv file Oh My Pi reads; in a pod's, when the invocation or its
// launch prefix loads another copy beside the explicit root. Either way the contract probe would
// otherwise have vouched for a plugin no pane or pod runs.
func (l pluginLane) verifyLoadedFrom(location string, contract int) error {
	owner, err := loadedManifest(location, pluginPackage)
	if err != nil {
		return err
	}
	read, err := filepath.EvalSymlinks(l.manifest)
	if err != nil {
		return fmt.Errorf("boot gate: resolve the manifest %s the contract probe read: %w", l.manifest, err)
	}
	if owner == read {
		return nil
	}
	return l.elsewhere(owner, read, contract)
}

// verifyEnvoyLoadedFrom holds the pi-envoy Oh My Pi loaded to a manifest of its name: the load
// probe reports the URL the Envoy entry published from, and an @sjawhar/pi-envoy manifest must own
// that file. In a pod's lane that manifest must be the Envoy root's, links resolved, as the Legion
// root's must be pi-legion's (verifyLoadedFrom); a pane's lane and the controller's read no
// pi-envoy manifest of their own, since pi-envoy declares no contract to hold it to — only the
// interface version the probe reports — so any owning manifest will do there.
func (l pluginLane) verifyEnvoyLoadedFrom(location string) error {
	owner, err := loadedManifest(location, envoyPackage)
	if err != nil {
		return err
	}
	if l.envoyRoot == "" {
		return nil
	}
	read, err := filepath.EvalSymlinks(filepath.Join(l.envoyRoot, "package.json"))
	if err != nil {
		return fmt.Errorf("boot gate: resolve the Envoy plugin root's manifest under %s: %w", l.envoyRoot, err)
	}
	if owner == read {
		return nil
	}
	return fmt.Errorf("pi-envoy loads from %s, but the probe passed %s as one of Oh My Pi's two explicit extensions, discovery on: the OMP invocation, its launch prefix, or what discovery finds loads another copy of the plugin in the root's place",
		owner, l.envoyRoot)
}

// loadedManifest is the manifest named pkg of the file the load probe reported a plugin loaded
// from (a `file:` URL, as import.meta.url renders it), links resolved.
func loadedManifest(location, pkg string) (string, error) {
	parsed, err := url.Parse(location)
	if err != nil || parsed.Scheme != "file" || parsed.Path == "" {
		return "", fmt.Errorf("the load probe reported %s loaded from %q, which is not a file the gate can hold to a manifest", pkg, location)
	}
	owner, err := owningManifest(parsed.Path, pkg)
	if err != nil {
		return "", fmt.Errorf("%s loads from %s, and the gate cannot hold it to a manifest: %w", pkg, parsed.Path, err)
	}
	return owner, nil
}

// owningManifest is the `package.json` named pkg nearest above file, links resolved.
func owningManifest(file, pkg string) (string, error) {
	for dir := filepath.Dir(file); ; {
		candidate := filepath.Join(dir, "package.json")
		if raw, err := os.ReadFile(candidate); err == nil {
			var manifest struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(raw, &manifest) == nil && manifest.Name == pkg {
				return filepath.EvalSymlinks(candidate)
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no %s package.json above %s", pkg, file)
		}
		dir = parent
	}
}

// loadAnswer is what the load probe printed about the plugins once it saw pi-legion's load marker:
// each line's value after its marker, read by probeLoad, and publishers every publisherMarker line
// in the order printed — one per Envoy entry that published, so their count is how many module
// instances the Envoy plugin loaded as. A probe of an older shape prints none, and the pane lane's
// fakes print none: no count there means no refusal, as before the line existed.
type loadAnswer struct {
	legion, speaks, envoy, envoyFrom, legacyFrom string
	publishers                                   []string
}

// readLoadAnswer reads the probe's lines from output; a line that is repeated keeps its last value,
// except a publisherMarker line, which is collected: the probe prints one per Envoy entry that
// published.
func readLoadAnswer(output string) loadAnswer {
	var answer loadAnswer
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if from, ok := strings.CutPrefix(line, publisherMarker); ok {
			answer.publishers = append(answer.publishers, from)
			continue
		}
		for _, field := range [...]struct {
			marker string
			into   *string
		}{
			{loadedFromMarker, &answer.legion}, {speaksMarker, &answer.speaks}, {envoyMarker, &answer.envoy},
			{envoyFromMarker, &answer.envoyFrom}, {legacyFromMarker, &answer.legacyFrom},
		} {
			if rest, ok := strings.CutPrefix(line, field.marker); ok {
				*field.into = rest
			}
		}
	}
	return answer
}

// probeLoad is one load-probe attempt, and, on a pass, where the plugins loaded from. An Oh My Pi
// that answered without loading pi-legion gets the lane's notLoaded for version; one that loaded
// it is then judged in this order, each a definitive refusal: the pre-split package loaded beside
// it, no pi-envoy, a pi-envoy at another interface version than pi-legion speaks, a pi-envoy that
// published from more than one module instance (in a pod's lane), a pi-envoy from no manifest of
// its name (or another than the lane's Envoy root), then the task agents and skills the check
// names and their models. So an operator with no pi-envoy installed reads "install
// @sjawhar/pi-envoy", never that a skill it ships is missing.
func (g pluginGate) probeLoad(ctx context.Context, launch, probe string, lane pluginLane, version string, check promptCheck) (bootprobe.Outcome, loaded) {
	script := `exec ` + launch + ` models ` + lane.flags + ` --json >/dev/null`
	if exports := append(check.assignments(), lane.exports...); len(exports) > 0 {
		script = "export " + strings.Join(exports, " ") + "; " + script
	}
	args := append(slices.Clone(lane.roots), probe)
	r, err := g.run(ctx, script, args...)
	if err != nil {
		return bootprobe.Outcome{Refusal: fmt.Errorf("%s: run the pi-legion load probe: %w", g.label(), err)}, loaded{}
	}
	// A budget kill is transient when the probe never answered; a probe that said "not loaded" and
	// only then hung has answered, and is judged below like any other answer. Every line names the
	// launch as WithPrefixShown shows it, never the prefix's arguments.
	shown := omplaunch.WithPrefixShown(g.prefix, g.invocation)
	if r.timedOut && !strings.Contains(r.output, notLoadedMarker) {
		return bootprobe.Outcome{Detail: r.killed(shown, g.timeout)}, loaded{}
	}
	isLoaded := strings.Contains(r.output, loadedMarker)
	if r.exit == 0 && isLoaded {
		from, err := lane.judgeLoaded(readLoadAnswer(r.output), version)
		if err == nil {
			err = check.refusal(r.output, lane.described)
		}
		if err != nil {
			return bootprobe.Outcome{Refusal: err}, loaded{}
		}
		return bootprobe.Outcome{Passed: true}, from
	}
	// Oh My Pi loaded the plugin and then died: under load, not for want of the plugin.
	if r.exit != 0 && isLoaded {
		return bootprobe.Outcome{Detail: r.tail}, loaded{}
	}
	// The launch failed before Oh My Pi answered — the launch prefix refusing a key, an invocation
	// that is not Oh My Pi: its own refusal, since "not loaded" would send the operator to
	// `omp plugin list` when the fix is the prefix or the invocation.
	if r.exit != 0 && !strings.Contains(r.output, notLoadedMarker) {
		return bootprobe.Outcome{Refusal: errors.New(r.quoting(fmt.Sprintf("OMP launch probe failed (%s) for launch command %q", r.end, shown)))}, loaded{}
	}
	return bootprobe.Outcome{Refusal: lane.notLoaded(version)}, loaded{}
}

// judgeLoaded is probeLoad's judgement of a loaded pi-legion against the Envoy lines the probe
// printed beside its marker, in probeLoad's order, and what a pass reports. A line the gate cannot
// read — a probe answering in another shape than this daemon's — is refused as such rather than
// taken for any answer.
func (l pluginLane) judgeLoaded(answer loadAnswer, version string) (loaded, error) {
	if answer.legacyFrom != "" {
		return loaded{}, l.legacyLoaded(answer.legacyFrom)
	}
	if answer.envoy == envoyNone {
		return loaded{}, l.envoyAbsent(version)
	}
	expected, err := strconv.Atoi(answer.speaks)
	if err != nil {
		return loaded{}, fmt.Errorf("the load probe answered %q on the Envoy plugin interface pi-legion speaks, which the gate cannot read", speaksMarker+answer.speaks)
	}
	found, err := strconv.Atoi(answer.envoy)
	if err != nil {
		return loaded{}, fmt.Errorf("the load probe answered %q on the Envoy plugin interface pi-envoy publishes, which the gate cannot read", envoyMarker+answer.envoy)
	}
	if found != expected {
		return loaded{}, l.envoyMismatch(found, expected, answer.envoyFrom)
	}
	if l.loadedTwice != nil && len(answer.publishers) > 1 {
		return loaded{}, l.loadedTwice(answer.publishers)
	}
	if err := l.verifyEnvoyLoadedFrom(answer.envoyFrom); err != nil {
		return loaded{}, err
	}
	return loaded{legion: answer.legion, envoyInterface: found, envoy: answer.envoyFrom}, nil
}

// verifyAgentsCapability is the pi.agents probe (verifyOmpAgentsCapability, boot-probes.ts):
// Oh My Pi, with no extension but the probe's, lists its models, and passes only when
// the probe saw `pi.agents` and Oh My Pi exited cleanly. Its `--no-extensions` isolates the
// probe's own question — whether this Oh My Pi build exposes `pi.agents` — from whatever discovery
// would load; it is not the pod's lane, which the load probe runs (lane). Oh My Pi dying after the
// probe answered yes, or an attempt the budget cut off before it answered, is transient; everything
// else — the `missing` answer, a clean exit without an answer, a launch that failed before Oh My
// Pi — is an answer no retry changes.
func (g pluginGate) verifyAgentsCapability(ctx context.Context) error {
	dir, probe, err := g.writeProbe("legion-omp-probe-", agentsProbe)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	launch, shown := omplaunch.WithPrefix(g.prefix, g.invocation), omplaunch.WithPrefixShown(g.prefix, g.invocation)
	return bootprobe.Run(ctx, "OMP pi.agents", g.retry, g.log, func(ctx context.Context) bootprobe.Outcome {
		r, err := g.run(ctx, `exec `+launch+` models --no-extensions --extension "$1" --json >/dev/null`, probe)
		if err != nil {
			return bootprobe.Outcome{Refusal: fmt.Errorf("boot gate: run the OMP pi.agents probe: %w", err)}
		}
		answeredNo := strings.Contains(r.output, noAgentsMarker)
		if r.timedOut && !answeredNo {
			return bootprobe.Outcome{Detail: r.killed(shown, g.timeout)}
		}
		available := strings.Contains(r.output, agentsMarker)
		if r.exit == 0 && available {
			return bootprobe.Outcome{Passed: true}
		}
		if r.exit != 0 && available && !answeredNo {
			return bootprobe.Outcome{Detail: fmt.Sprintf("launch command %q %s after Oh My Pi answered: %s", shown, r.ended(), r.tail)}
		}
		return bootprobe.Outcome{Refusal: errors.New(r.quoting(fmt.Sprintf("the OMP launch command %q does not expose pi.agents", shown)))}
	})
}

// verifySessionStorage is the session-storage probe (verifySessionStorageSetting, boot-probes.ts),
// which only the image build's run makes, and not the daemon's probe pod: it proves the Oh My Pi
// build carries the `session.storage` setting, so a deployment that sets OMP_SESSION_STORAGE=sql
// gets its sessions in its database rather than a build that ignores the variable and silently
// keeps them on files.
//
// It starts Oh My Pi in RPC mode with stdin on /dev/null, where the setting resolves before the
// first command is read and the closed stdin then ends the run with exit 0, calling no model; an
// interactive start without a terminal is refused (exit 2) before the resolver runs. Every
// `--no-*` flag, `--no-extensions` included, keeps the profile's plugins, sessions and tools out of
// the run: the probe isolates its own question — whether the setting resolves — and is not the
// pod's lane, which the load probe runs (lane).
//
// A carrying build dies on the nonsense value, naming the variable (a pass). A clean exit is a
// build that accepted the value, so predates the setting (refused). Any other failure is the
// launch dying before the resolver ran (transient).
func (g pluginGate) verifySessionStorage(ctx context.Context) error {
	launch, shown := omplaunch.WithPrefix(g.prefix, g.invocation), omplaunch.WithPrefixShown(g.prefix, g.invocation)
	script := "export " + sessionStorageVariable + "=" + sessionStorageProbeValue + "; exec " + launch +
		" --mode rpc --no-session --no-extensions --no-skills --no-rules --no-lsp --no-tools </dev/null >/dev/null"
	return bootprobe.Run(ctx, "OMP session storage setting", g.retry, g.log, func(ctx context.Context) bootprobe.Outcome {
		r, err := g.run(ctx, script)
		if err != nil {
			return bootprobe.Outcome{Refusal: fmt.Errorf("boot gate: run the OMP session storage probe: %w", err)}
		}
		switch {
		case r.timedOut:
			return bootprobe.Outcome{Detail: r.killed(shown, g.timeout)}
		case r.exit != 0 && strings.Contains(r.stderr, sessionStorageVariable):
			return bootprobe.Outcome{Passed: true}
		case r.exit == 0:
			return bootprobe.Outcome{Refusal: fmt.Errorf("OMP launch command %q started with %s=%s (exit 0): this build predates the session.storage setting and would silently keep sessions on files under a sql session store; pin a fork release that carries the setting",
				shown, sessionStorageVariable, sessionStorageProbeValue)}
		}
		return bootprobe.Outcome{Detail: r.quoting(fmt.Sprintf("launch command %q %s without naming %s", shown, r.ended(), sessionStorageVariable))}
	})
}

// verifyClaude is the Claude lane, which only the image build's run makes, and only when it is
// given the claude-envoy root and the Claude Code pin (`legion probe-image --claude-root
// --claude-code-pin`). The daemon's probe pod does not make it.
// The image carries no Claude Code — its licence grants no redistribution, and the worker image is
// public — so the lane proves the two facts a phase worker on the `claude` backend needs of it
// instead. First, the image carries the plugin that worker loads: the root holds the two files
// Claude Code loads, each a regular file (capabilities.CheckClaudePlugin; a directory at either
// path is no file a worker could load), and the root's manifest declares this gate's contract,
// held exactly as the pod lane holds pi-legion's (readDeclaredContract) — claude-envoy ships in the
// image alone, so the remedy is always a rebuilt image, never an install. Second, a pod can fetch
// and verify the binary: the pin is readable, names one exact version, and locks that release and
// the per-platform package whose binary the install runs on this machine — linux-x64 on amd64,
// linux-arm64 on arm64, as each architecture's image runs its own build of this binary — with the
// sha512 integrity `npm ci` holds each tarball to (capabilities.ReadClaudeCodePin), the pin a
// Claude role's start script installs from and then holds the installed binary's --version to
// (claudeCodeBlock, internal/runtime/sandbox/plugins.go).
//
// The lane reads the pin and does not perform the install. Performing it once would prove the
// fetch end to end, but it would make the image's publish depend on the npm registry, and it would
// need cleaning up within the same step so no layer of a public image kept a binary the image may
// not redistribute. And it would prove less than it seems: a registry that answered the build is
// no promise that it answers a pod days later. So the image proves it is self-consistent — what a
// pod installs from is here, exact and checksummed — and the fetch itself is proved where it
// happens: every Claude launch's start script installs and verifies it and fails that launch
// loudly when it cannot.
//
// None of the checks is retried, unlike the probes above: they read the image's own filesystem
// and no network, so a failure is the image's and no further attempt answers differently.
func (g pluginGate) verifyClaude(ctx context.Context) error {
	if g.claudeRoot == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := filepath.Abs(g.claudeRoot)
	if err != nil {
		return fmt.Errorf("%s: resolve the claude-envoy root %s: %w", g.label(), g.claudeRoot, err)
	}
	pin, err := filepath.Abs(g.claudeCodePin)
	if err != nil {
		return fmt.Errorf("%s: resolve the Claude Code pin %s: %w", g.label(), g.claudeCodePin, err)
	}
	rebuild := "build the worker image from this daemon's commit"
	if err := capabilities.CheckClaudePlugin(root); err != nil {
		return fmt.Errorf("%w; %s", err, rebuild)
	}
	manifest := filepath.Join(root, "package.json")
	if _, err := readDeclaredContract(manifest, "claude-envoy", g.contract, "Build the worker image from this daemon's commit."); err != nil {
		return err
	}
	version, err := capabilities.ReadClaudeCodePin(pin)
	if err != nil {
		return fmt.Errorf("%w: a pod on the `claude` backend installs Claude Code from that pin at launch and verifies what it installed against it, so none could start; %s", err, rebuild)
	}
	g.log.Info("boot gate: the claude-envoy root speaks this daemon's contract and the Claude Code pin is one a pod can install and verify",
		"root", root, "manifest", manifest, "daemonApiVersion", g.contract, "pin", pin, "claudeCodeVersion", version)
	return nil
}

// writeProbe writes an extension probe into a directory of its own, which the caller removes.
func (g pluginGate) writeProbe(pattern string, source []byte) (string, string, error) {
	dir, err := os.MkdirTemp("", pattern)
	if err != nil {
		return "", "", fmt.Errorf("%s: create a probe directory: %w", g.label(), err)
	}
	probe := filepath.Join(dir, "probe.mjs")
	if err := os.WriteFile(probe, source, 0o600); err != nil {
		os.RemoveAll(dir)
		return "", "", fmt.Errorf("%s: write the probe extension: %w", g.label(), err)
	}
	return dir, probe, nil
}

// ran is one probe command's run: its exit code (-1 when killed), how it ended (procgroup.Ended:
// its exit, or the signal that ended it), its stderr, its stdout, stderr and stdout together, the
// tail of stderr a refusal quotes, and whether the budget killed it.
type ran struct {
	exit                   int
	end                    procgroup.Ending
	stderr, stdout, output string
	tail                   string
	timedOut               bool
	elapsed                time.Duration
}

// ended is how the probe's command ended, as a message's verb says it: `exited 3`, or `was ended
// by signal: killed`.
func (r ran) ended() string {
	if r.end.Signal != "" {
		return "was ended by " + r.end.Signal
	}
	return fmt.Sprintf("exited %d", r.exit)
}

// quoting is message followed by the stderr tail, after ": ", when stderr said anything.
func (r ran) quoting(message string) string {
	if r.tail == "" {
		return message
	}
	return message + ": " + r.tail
}

// killed is a budget kill's detail.
func (r ran) killed(launch string, budget time.Duration) string {
	detail := fmt.Sprintf("launch command %q timed out after %s (ran %.1f s)", launch, budget, r.elapsed.Seconds())
	if r.tail != "" {
		detail += "\n" + r.tail
	}
	return detail
}

// run runs `sh -c script sh args…` once within the gate's budget, under the gate's environment and
// working directory. `exec` in every probe's script replaces the shell with the launch prefix and
// Oh My Pi, and the attempt runs in its own process group, so a timeout or the daemon's stop kills
// what is actually running — a prompting `secrets`, Oh My Pi and its children — rather than a
// shell that leaves them holding the pipes (the doc comment on verifyOmpAgentsCapability,
// boot-probes.ts). That group is a background one, except at the operator's terminal, where it is
// the terminal's foreground job (terminalJob). It errs when the command could not be run at all,
// when ctx ended, whose attempt is then not judged, and when the terminal's Ctrl-C ended the
// attempt. A probe some other signal ended (Oh My Pi crashing, the kernel's out-of-memory kill)
// is no error: it is judged as a run that exited -1, which each probe reads as its doc says, and
// its messages name the signal (ran.end, ran.ended).
func (g pluginGate) run(ctx context.Context, script string, args ...string) (ran, error) {
	attempt, cancel := g.budget(ctx)
	defer cancel()
	job := foregroundOf(g.stdin, g.echo)
	cmd := exec.CommandContext(attempt, "sh", append([]string{"-c", job.script(script), "sh"}, args...)...)
	cmd.Env = environPairs(g.env)
	cmd.Dir = g.workDir
	cmd.Stdin = g.stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	killed := procgroup.Configure(cmd)
	job.attach(cmd)
	started := time.Now()
	err := cmd.Run()
	job.release()
	if ctx.Err() != nil {
		return ran{}, ctx.Err()
	}
	if job.interrupted(cmd.ProcessState) {
		return ran{}, errors.New("the probe was interrupted at the terminal")
	}
	// The budget's kill is read before the run's own error is propagated: the attempt's end stops
	// the group with SIGTERM before its SIGKILL (procgroup.Configure), and exec reports a command
	// whose Cancel succeeded and which then exited cleanly as the context's error (watchCtx),
	// which procgroup.Err passes through. A probe that handles its SIGTERM and leaves inside the
	// grace is the budget killing it, judged below like any other budget kill, not a probe that
	// could not be run.
	timedOut := killed()
	end := procgroup.Ended(err)
	if runErr := procgroup.Err(err); runErr != nil && !timedOut && end.Signal == "" {
		return ran{}, runErr
	}
	// The tail of the probe's stderr is cut by redact.Tail, which reads it whole through the URL
	// rule first: Oh My Pi and a plugin can quote a URL with a token, and a tail cut first could
	// start inside its userinfo or its query, where the rule no longer finds either. The launch
	// prefix's words, and each NAME=value word's value, are taken out before that
	// (omplaunch.PrefixMasked): a prefix that refuses or fails can echo them.
	tail, _ := redact.Tail(omplaunch.PrefixMasked(strings.TrimSpace(stderr.String()), g.prefix), maxProbeStderr)
	return ran{
		exit:     cmd.ProcessState.ExitCode(),
		end:      end,
		stderr:   stderr.String(),
		stdout:   stdout.String(),
		output:   stderr.String() + "\n" + stdout.String(),
		tail:     tail,
		timedOut: timedOut,
		elapsed:  time.Since(started),
	}, nil
}

// budget is the context one probe attempt runs under: ctx, ended once the attempt has spent the
// gate's budget (timeout), or by expire where a test set it.
func (g pluginGate) budget(ctx context.Context) (context.Context, context.CancelFunc) {
	if g.expire != nil {
		return g.expire(ctx)
	}
	return context.WithTimeout(ctx, g.timeout)
}

// ImageProbe is `legion probe-image`, run inside the worker image: by its build's final step, and
// by the daemon's probe Sandbox (internal/runtime/sandbox/probe.go). These are two runs, and
// BootRun says which one it is: the image build's run makes every launch probe, and the daemon's
// boot run makes only the contract probe and the plugin load probe.
type ImageProbe struct {
	// Omp is the OMP invocation as the shell runs it: the image's LEGION_OMP_PATH, or --omp, a path
	// quoted as one shell word (shellprefix.Word).
	Omp string
	// Contract is the daemon API contract the image's plugin must declare.
	Contract int
	// Env is the environment the probes resolve the plugin under and run Oh My Pi with: the
	// image's own, since the command runs where a pod's Oh My Pi runs.
	Env map[string]string
	// WorkDir is the probes' working directory.
	WorkDir string
	// Log receives each transient failure the retry waits out.
	Log *slog.Logger
	// PluginRoot is the Legion plugin directory the pod's Oh My Pi loads as an explicit extension,
	// and EnvoyPluginRoot the Envoy plugin directory it loads beside it (`--extension <envoy root>
	// --extension <legion root>`, with discovery on); both are required: the load probe runs the
	// same way, and the contract probe reads PluginRoot's manifest, so the probe certifies the lane
	// a pod uses. A relative root is resolved against this process's working directory.
	PluginRoot      string
	EnvoyPluginRoot string
	// ClaudeRoot is the claude-envoy package root the image carries and ClaudeCodePin the
	// directory of the Claude Code pin a pod installs Claude Code from at launch, which the Claude
	// lane checks together (verifyClaude): the root holds its built channel server and its generated
	// Legion plugin and its manifest declares Contract, and the pin is one a pod can install and
	// verify. Both empty runs no Claude lane; one without the other is refused. `legion
	// probe-image` passes both on every run, the image's own paths unless told others. Only the
	// image build's run makes the lane on them: the boot run (BootRun) does not.
	ClaudeRoot    string
	ClaudeCodePin string
	// RoleReferences are the task agents and skills the role prompts a pod is handed name
	// (prompts.RoleReferences), and are required: the daemon's own, which it inlines into every
	// Sandbox pod, or the image's when the command is given none.
	RoleReferences promptrefs.Names
	// SkipAgentModels leaves the task agents' models unresolved: the image build's probe, which runs
	// with none of the operator's model configuration.
	SkipAgentModels bool
	// BootRun is the daemon's boot run: `legion probe-image` under LEGION_IMAGE_PROBE_RUN=boot
	// (bootprobe.ImageProbeRunBoot), which the daemon's probe Sandbox sets. ProbeImage then makes
	// only the contract probe and the plugin load probe, with the prompt references and the agents'
	// models, and not the pi.agents probe, the session-storage probe or the Claude lane, which the
	// image build's run (false) makes beside them.
	BootRun bool
}

// defaultProbeTimeout is each image-probe and controller-probe attempt's budget: the default
// slow_command_timeout_seconds, so both agree with a default-configured daemon's gate
// (IMAGE_PROBE_TIMEOUT_MS, boot-probes.ts).
const defaultProbeTimeout = 300 * time.Second

// ProbeImage runs the image's launch probes in one of two runs, which BootRun picks. The image
// build's run (verifyImage) makes pi.agents; then the daemon's own gate — pi-legion held to
// Contract, then loaded with pi-envoy, from the manifest it was held by; then the session-storage
// setting, and the Claude lane, which only that run makes (the launch probes' comment atop
// boot-probes.ts). The daemon's boot run (BootRun) makes the daemon's own gate alone (verify): the
// contract probe, then the load probe with the prompt references and the agents' models. The
// contract comes before the load, as in the daemon's gate, so a plugin of another contract is
// refused as a reinstall rather than sent to `omp plugin list`. Each attempt is bounded by
// defaultProbeTimeout and retried under bootprobe.Image: an image build has no supervisor and must
// finish.
func ProbeImage(ctx context.Context, p ImageProbe) error {
	if p.PluginRoot == "" {
		return errors.New("image probe: ImageProbe.PluginRoot is required: the Legion plugin directory a pod loads as an explicit extension")
	}
	if p.EnvoyPluginRoot == "" {
		return errors.New("image probe: ImageProbe.EnvoyPluginRoot is required: the Envoy plugin directory a pod loads as its other explicit extension")
	}
	if p.RoleReferences.Zero() {
		return errors.New("image probe: ImageProbe.RoleReferences is required: the references of the role prompts a pod is handed")
	}
	if (p.ClaudeRoot == "") != (p.ClaudeCodePin == "") {
		return errors.New("image probe: ImageProbe.ClaudeRoot and ImageProbe.ClaudeCodePin go together: the Claude lane checks the claude-envoy plugin and the Claude Code pin a worker on the `claude` backend needs both of")
	}
	g := pluginGate{
		env: p.Env, workDir: p.WorkDir, invocation: p.Omp, timeout: defaultProbeTimeout,
		retry: bootprobe.Image, contract: p.Contract,
		pluginRoot: p.PluginRoot, envoyPluginRoot: p.EnvoyPluginRoot, claudeRoot: p.ClaudeRoot, claudeCodePin: p.ClaudeCodePin,
		roleReferences: p.RoleReferences, skipAgentModels: p.SkipAgentModels,
		log: p.Log,
	}
	if p.BootRun {
		return g.verify(ctx)
	}
	return g.verifyImage(ctx)
}

// verifyImage is the image build's run: it makes the image's launch probes in ProbeImage's order.
func (g pluginGate) verifyImage(ctx context.Context) error {
	if err := g.verifyAgentsCapability(ctx); err != nil {
		return err
	}
	if err := g.verify(ctx); err != nil {
		return err
	}
	if err := g.verifySessionStorage(ctx); err != nil {
		return err
	}
	return g.verifyClaude(ctx)
}

// ControllerProbe is `legion controller start`'s gate on the operator's Oh My Pi, run before the
// command's one daemon call: the mint that call asks for revokes the incumbent controller, and no
// boot gate runs on the operator's machine.
type ControllerProbe struct {
	// Omp is the resolved OMP invocation and Prefix the launch prefix: what the controller runs.
	Omp    string
	Prefix []string
	// Env is the environment the controller's Oh My Pi runs under, and WorkDir the directory it
	// runs in, `<state_dir>/controller`, which must exist.
	Env     map[string]string
	WorkDir string
	// Stdin is the operator's standard input, which the controller then reads: a launch prefix
	// like `secrets` scopes a human-tier grant by the terminal it runs on, and refuses a stdin that
	// is not one. When it is the terminal the command runs at, each attempt runs as its foreground
	// job, so a prefix may also read it (a PIN) or change its modes. The prefix must keep its
	// command in that job: one that moves it into a foreground process group of its own (`sudo`
	// under `use_pty`, anything with job control) takes the terminal's Ctrl-C away from the
	// attempt's recording shell, and a Ctrl-C the command then answers with exit 0 passes the
	// probe and mints. `secrets` execs its command and keeps it there.
	Stdin io.Reader
	// Stderr also receives each foreground attempt's stderr, where a prefix's prompt goes.
	Stderr io.Writer
	// Contract is the daemon API contract the loaded plugin must declare.
	Contract int
	// Log receives each transient failure the retry waits out.
	Log *slog.Logger
}

// controllerProbeRetry is the controller probe's retry: short, since the operator waits at the
// terminal, and bounded, since nothing supervises the command.
var controllerProbeRetry = bootprobe.Retry{Initial: 2 * time.Second, Max: 10 * time.Second, Attempts: 3}

// ProbeController launches Oh My Pi as the controller launches it — the launch prefix and the
// invocation, under the controller's environment, in its directory — and holds the pi-legion it
// loaded to Contract: the manifest of the file Oh My Pi reports loading it from. Which copy loads
// is Oh My Pi's own resolution rather than a port of it, so a `--profile` in the invocation, a
// project plugin root above the directory, a dotenv file Oh My Pi reads itself, the launch prefix,
// or a symlinked state directory cannot make the check read another copy than the one the
// controller runs. Unlike the daemon's gate, which names every variable of the pane environment it
// probes, the load comes first: on the operator's machine only Oh My Pi can say which manifest to
// read. Each attempt has the default slow-command budget, defaultProbeTimeout, as the image probe's
// does.
func ProbeController(ctx context.Context, p ControllerProbe) error {
	g := pluginGate{
		env: p.Env, workDir: p.WorkDir, invocation: p.Omp, prefix: p.Prefix, timeout: defaultProbeTimeout,
		retry: controllerProbeRetry, contract: p.Contract, stdin: p.Stdin, echo: p.Stderr,
		name: "controller probe", log: p.Log,
	}
	// No refusal names a profile: which one Oh My Pi reads is its own resolution, which this does
	// not port, so the words say only what Oh My Pi did, where it ran, and how. The launch is named
	// as WithPrefixShown shows it, the prefix's program and how many arguments it takes, never the
	// arguments; the check the operator pastes names the setting the prefix comes from in its place,
	// since they run it with their own.
	launch := omplaunch.WithPrefixShown(p.Prefix, p.Omp)
	where := fmt.Sprintf("Oh My Pi, launched as the controller launches it (%q, in %s),", launch, p.WorkDir)
	runs := p.Omp
	if len(p.Prefix) > 0 {
		runs = "<your omp_launch_prefix> " + p.Omp
	}
	check := fmt.Sprintf("`cd %s && %s plugin", shellprefix.Word(p.WorkDir), runs)
	// The controller's lane is discovery's, with its own refusals: it reads no manifest, so it
	// names no version, and a check that names nothing needs no words for how the plugin loaded.
	lane := pluginLane{
		flags: discoveryFlags,
		notLoaded: func(string) error {
			return fmt.Errorf("%s did not load pi-legion (not installed, disabled, or unregistered). Install the %s release built from this daemon's commit into the Oh My Pi the controller runs, and check it with %s list` under the controller's environment: a .env or a project plugin root there applies",
				where, pluginPackage, check)
		},
		envoyAbsent: func(string) error {
			return fmt.Errorf("%s loaded pi-legion but no pi-envoy. Install the %s release built from this daemon's commit into the Oh My Pi the controller runs, and check it with %s list`",
				where, envoyPackage, check)
		},
		envoyMismatch: func(found, expected int, from string) error {
			return fmt.Errorf("%s loaded pi-envoy from %s, which publishes plugin interface %d, and a pi-legion that speaks %d. Install both releases built from this daemon's commit into the Oh My Pi the controller runs, and check them with %s list`",
				where, from, found, expected, check)
		},
		legacyLoaded: func(from string) error {
			return fmt.Errorf("%s loaded %s from %s beside pi-legion. Run %s uninstall %s` under the controller's environment",
				where, legacyPackage, from, check, legacyPackage)
		},
	}
	from, err := g.loadedFrom(ctx, lane, "", promptCheck{})
	if err != nil {
		return err
	}
	manifest, err := loadedManifest(from.legion, pluginPackage)
	if err != nil {
		return err
	}
	_, err = readPluginManifest(manifest, "the Oh My Pi installation it loaded from", p.Contract)
	return err
}
