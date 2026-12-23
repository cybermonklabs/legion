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

//go:embed probe.mjs
var pluginLoadProbe []byte

//go:embed agents-probe.mjs
var agentsProbe []byte

const (
	loadedMarker             = "LEGION_PLUGIN_LOADED=yes"
	notLoadedMarker          = "LEGION_PLUGIN_LOADED=no"
	loadedFromMarker         = "LEGION_PLUGIN_LOADED_FROM="
	speaksMarker             = "LEGION_PLUGIN_ENVOY_INTERFACE="
	envoyMarker              = "LEGION_ENVOY_INTERFACE="
	envoyNone                = "none"
	envoyFromMarker          = "LEGION_ENVOY_LOADED_FROM="
	publisherMarker          = "LEGION_ENVOY_PUBLISHER="
	legacyFromMarker         = "LEGION_LEGACY_PLUGIN_LOADED_FROM="
	agentsMarker             = "LEGION_OMP_AGENTS=available"
	noAgentsMarker           = "LEGION_OMP_AGENTS=missing"
	pluginPackage            = runtime.PiLegionPackage
	envoyPackage             = runtime.PiEnvoyPackage
	legacyPackage            = runtime.PluginScope + "/pi-legion-envoy"
	maxProbeStderr           = 2048
	sessionStorageVariable   = "OMP_SESSION_STORAGE"
	sessionStorageProbeValue = "legion-launch-probe"
)

type pluginGate struct {
	env             map[string]string
	workDir         string
	probeTempDir    string
	invocation      string
	prefix          []string
	timeout         time.Duration
	expire          func(ctx context.Context) (context.Context, context.CancelFunc)
	retry           bootprobe.Retry
	contract        int
	pluginRoot      string
	envoyPluginRoot string
	claudeRoot      string
	claudeCodePin   string
	roleReferences  promptrefs.Names
	skipAgentModels bool
	stdin           io.Reader
	echo            io.Writer
	pane            *paneuser.Deployment
	name            string
	log             *slog.Logger
}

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

func environPairs(env map[string]string) []string {
	pairs := make([]string, 0, len(env))
	for _, name := range slices.Sorted(maps.Keys(env)) {
		pairs = append(pairs, name+"="+env[name])
	}
	return pairs
}

func (g pluginGate) label() string {
	if g.name == "" {
		return "boot gate"
	}
	return g.name
}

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
	return nil
}

func (g pluginGate) verifyAsThePaneUser(ctx context.Context) error {
	asked := paneuser.GateRequest{
		Env: g.env, WorkDir: g.workDir, Invocation: g.invocation, Prefix: g.prefix,
		Timeout: g.timeout, Attempts: g.retry.Attempts, Contract: g.contract,
	}
	if !g.roleReferences.Zero() {
		asked.RoleReferences = g.roleReferences.Encode()
	}
	_, err := PaneAct(ctx, g.pane.Switch(), paneuser.OpGate, asked, PaneAnswers{Log: paneuser.Lines{Log: g.log, Level: slog.LevelInfo}})
	return err
}

var launchProbeSpare = time.Minute

func init() {
	programbound.Register(&launchProbeSpare)
}

func (g pluginGate) launchProbeBound() time.Duration {
	return g.timeout + programbound.Of(&launchProbeSpare)
}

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
		log:            log,
	}.verify(ctx)
}

type pluginLane struct {
	manifest      string
	installInto   string
	described     string
	flags         string
	roots         []string
	exports       []string
	envoyRoot     string
	notLoaded     func(version string) error
	elsewhere     func(owner, read string, contract int) error
	envoyAbsent   func(legionVersion string) error
	envoyMismatch func(found, expected int, from string) error
	legacyLoaded  func(from string) error
	loadedTwice   func(publishers []string) error
}

const discoveryFlags = `--extension "$1"`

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
			flags:       `--extension "$1" --extension "$2" --extension "$3"`,
			roots:       []string{envoyRoot, root},
			exports:     []string{`LEGION_PROMPT_ROOTS="$1:$2"`},
			envoyRoot:   envoyRoot,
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

func pluginManifestPath(env map[string]string, workDir string) (string, string, error) {
	root, profile, err := ompdirs.ProfileRoot(env, workDir)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(root, "plugins", "node_modules", "@sjawhar", "pi-legion", "package.json"), profile, nil
}

func profileWords(profile string) string {
	if profile == "" {
		return "the default OMP profile"
	}
	return "OMP profile " + profile
}

type pluginManifest struct {
	version string
	skills  []string
}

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

type loaded struct {
	legion         string
	envoyInterface int
	envoy          string
}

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

type loadAnswer struct {
	legion, speaks, envoy, envoyFrom, legacyFrom string
	publishers                                   []string
}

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
	if r.exit != 0 && isLoaded {
		return bootprobe.Outcome{Detail: r.tail}, loaded{}
	}
	if r.exit != 0 && !strings.Contains(r.output, notLoadedMarker) {
		return bootprobe.Outcome{Refusal: errors.New(r.quoting(fmt.Sprintf("OMP launch probe failed (%s) for launch command %q", r.end, shown)))}, loaded{}
	}
	return bootprobe.Outcome{Refusal: lane.notLoaded(version)}, loaded{}
}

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

func (g pluginGate) writeProbe(pattern string, source []byte) (string, string, error) {
	dir, err := os.MkdirTemp(g.probeTempDir, pattern)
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

type ran struct {
	exit                   int
	end                    procgroup.Ending
	stderr, stdout, output string
	tail                   string
	timedOut               bool
	elapsed                time.Duration
}

func (r ran) ended() string {
	if r.end.Signal != "" {
		return "was ended by " + r.end.Signal
	}
	return fmt.Sprintf("exited %d", r.exit)
}

func (r ran) quoting(message string) string {
	if r.tail == "" {
		return message
	}
	return message + ": " + r.tail
}

func (r ran) killed(launch string, budget time.Duration) string {
	detail := fmt.Sprintf("launch command %q timed out after %s (ran %.1f s)", launch, budget, r.elapsed.Seconds())
	if r.tail != "" {
		detail += "\n" + r.tail
	}
	return detail
}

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
	timedOut := killed()
	end := procgroup.Ended(err)
	if runErr := procgroup.Err(err); runErr != nil && !timedOut && end.Signal == "" {
		return ran{}, runErr
	}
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
	Omp             string
	Contract        int
	Env             map[string]string
	WorkDir         string
	Log             *slog.Logger
	PluginRoot      string
	EnvoyPluginRoot string
	ClaudeRoot      string
	ClaudeCodePin   string
	RoleReferences  promptrefs.Names
	SkipAgentModels bool
	BootRun         bool
	probeTempDir    string
}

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
		env: p.Env, workDir: p.WorkDir, probeTempDir: p.probeTempDir, invocation: p.Omp, timeout: defaultProbeTimeout,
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
	Omp      string
	Prefix   []string
	Env      map[string]string
	WorkDir  string
	Stdin    io.Reader
	Stderr   io.Writer
	Contract int
	Log      *slog.Logger
}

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
	launch := omplaunch.WithPrefixShown(p.Prefix, p.Omp)
	where := fmt.Sprintf("Oh My Pi, launched as the controller launches it (%q, in %s),", launch, p.WorkDir)
	runs := p.Omp
	if len(p.Prefix) > 0 {
		runs = "<your omp_launch_prefix> " + p.Omp
	}
	check := fmt.Sprintf("`cd %s && %s plugin", shellprefix.Word(p.WorkDir), runs)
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
