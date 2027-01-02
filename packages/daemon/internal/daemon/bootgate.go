package daemon

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon/foreground"
	"github.com/sjawhar/legion/daemon/internal/launcher"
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
)

//go:embed names-probe.mjs
var promptNamesProbe []byte

//go:embed agents-probe.mjs
var agentsProbe []byte

const (
	probeLoadedMarker        = "LEGION_LAUNCH_PROBE=loaded"
	promptRootsVariable      = "LEGION_PROMPT_ROOTS"
	agentsMarker             = "LEGION_OMP_AGENTS=available"
	noAgentsMarker           = "LEGION_OMP_AGENTS=missing"
	maxProbeStderr           = 2048
	sessionStorageVariable   = "OMP_SESSION_STORAGE"
	sessionStorageProbeValue = "legion-launch-probe"
)

// ompGate starts Oh My Pi as a role's agent starts it, with a small extension that answers for the check.
// roleFiles is the directory of each role's skills and task agents, <role>/omp. Where it is empty, a role has
// what the profile of its Oh My Pi gives it.
type ompGate struct {
	env             map[string]string
	workDir         string
	probeTempDir    string
	invocation      string
	prefix          []string
	timeout         time.Duration
	expire          func(ctx context.Context) (context.Context, context.CancelFunc)
	retry           bootprobe.Retry
	roleFiles       string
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
	env["PI_CONFIG_FILES"] = runtime.NoSettingsFile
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
	pairs, err := launcher.ReadProviderEnv(providerEnvDir, func(name string) (string, bool) {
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

func (g ompGate) label() string {
	if g.name == "" {
		return "boot gate"
	}
	return g.name
}

func (g ompGate) verify(ctx context.Context) error {
	if g.pane != nil {
		return g.verifyAsThePaneUser(ctx)
	}
	files, err := g.readRoleFiles()
	if err != nil {
		return err
	}
	files.names.Merge(g.roleReferences)
	check := promptCheck{names: files.names, skipAgentModels: g.skipAgentModels}
	dir, probe, err := g.writeProbe("legion-names-probe-", promptNamesProbe)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := bootprobe.Run(ctx, "OMP launch", g.retry, g.log, func(ctx context.Context) bootprobe.Outcome {
		return g.probeNames(ctx, probe, files, check)
	}); err != nil {
		return err
	}
	g.log.Info("boot gate: Oh My Pi starts, and finds each skill and task agent that the prompts of the roles name", "looked", files.described)
	return nil
}

func (g ompGate) probeNames(ctx context.Context, probe string, files roleFiles, check promptCheck) bootprobe.Outcome {
	script := `exec ` + omplaunch.WithPrefix(g.prefix, g.invocation) + ` models --extension "$1" --json >/dev/null`
	exports := check.assignments()
	if len(files.roots) > 0 {
		exports = append(exports, promptRootsVariable+"="+shellprefix.Word(strings.Join(files.roots, ":")))
	}
	if len(exports) > 0 {
		script = "export " + strings.Join(exports, " ") + "; " + script
	}
	r, err := g.run(ctx, script, probe)
	if err != nil {
		return bootprobe.Outcome{Refusal: fmt.Errorf("%s: run the OMP launch probe: %w", g.label(), err)}
	}
	shown := omplaunch.WithPrefixShown(g.prefix, g.invocation)
	loaded := strings.Contains(r.output, probeLoadedMarker)
	switch {
	case r.timedOut:
		return bootprobe.Outcome{Detail: r.killed(shown, g.timeout)}
	case r.exit == 0 && loaded:
		if err := check.refusal(r.output, files.described); err != nil {
			return bootprobe.Outcome{Refusal: err}
		}
		return bootprobe.Outcome{Passed: true}
	case loaded:
		return bootprobe.Outcome{Detail: r.tail}
	case r.exit != 0:
		return bootprobe.Outcome{Refusal: errors.New(r.quoting(fmt.Sprintf("OMP launch probe failed (%s) for launch command %q", r.end, shown)))}
	}
	return bootprobe.Outcome{Refusal: errors.New(r.quoting(fmt.Sprintf("the OMP launch command %q loaded no extension that --extension names", shown)))}
}

// roleFiles are the directories that hold what each role has in its Oh My Pi, and the names that the texts in
// them use. Each has skills and agents below it.
type roleFiles struct {
	roots     []string
	names     promptrefs.Names
	described string
}

func (g ompGate) readRoleFiles() (roleFiles, error) {
	read := roleFiles{names: promptrefs.New()}
	if g.roleFiles == "" {
		_, profile, err := ompdirs.ProfileRoot(g.env, g.workDir)
		if err != nil {
			return roleFiles{}, err
		}
		read.described = "in a pane of " + profileWords(profile)
		return read, nil
	}
	staged, err := filepath.Abs(g.roleFiles)
	if err != nil {
		return roleFiles{}, fmt.Errorf("%s: resolve the role files %s: %w", g.label(), g.roleFiles, err)
	}
	if read.roots, err = filepath.Glob(filepath.Join(staged, "*", "omp")); err != nil {
		return roleFiles{}, fmt.Errorf("%s: look for role files in %s: %w", g.label(), staged, err)
	}
	if len(read.roots) == 0 {
		return roleFiles{}, fmt.Errorf("%s: %s holds no <role>/omp, where a role's Oh My Pi gets its skills and task agents from: build the worker image from this daemon's commit", g.label(), staged)
	}
	for _, root := range read.roots {
		for _, kind := range [...]string{"skills", "agents"} {
			if err := read.names.Collect(staged, filepath.Join(root, kind)); err != nil {
				return roleFiles{}, fmt.Errorf("%s: the role files in %s have %s that cannot be read: %w", g.label(), root, kind, err)
			}
		}
	}
	read.described = "with the role files in " + staged + ", as a role in a pod has them"
	return read, nil
}

func (g ompGate) verifyAsThePaneUser(ctx context.Context) error {
	asked := paneuser.GateRequest{
		Env: g.env, WorkDir: g.workDir, Invocation: g.invocation, Prefix: g.prefix,
		Timeout: g.timeout, Attempts: g.retry.Attempts, RoleFiles: g.roleFiles,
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

func (g ompGate) launchProbeBound() time.Duration {
	return g.timeout + programbound.Of(&launchProbeSpare)
}

func (g ompGate) verifyBeforeLaunch(ctx context.Context) error {
	g.retry.Attempts = 1
	ctx, cancel := paneuser.WithBoundOf(ctx, paneuser.OpGate, g.launchProbeBound())
	defer cancel()
	return g.verify(ctx)
}

func VerifyBootGate(ctx context.Context, asked paneuser.GateRequest, log *slog.Logger) error {
	switch {
	case asked.Invocation == "":
		return errors.New("the gate request names no Oh My Pi invocation, which is what every probe runs")
	case asked.WorkDir == "":
		return errors.New("the gate request names no working directory: the daemon names the directory this user may write, since the one a helper inherits is the daemon's own")
	case asked.Timeout <= 0:
		return errors.New("the gate request names no probe budget (slow_command_timeout_seconds)")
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
	return ompGate{
		env:            asked.Env,
		workDir:        asked.WorkDir,
		invocation:     asked.Invocation,
		prefix:         asked.Prefix,
		timeout:        asked.Timeout,
		retry:          retry,
		roleFiles:      asked.RoleFiles,
		roleReferences: references,
		log:            log,
	}.verify(ctx)
}

func profileWords(profile string) string {
	if profile == "" {
		return "the default OMP profile"
	}
	return "OMP profile " + profile
}

func (g ompGate) verifyAgentsCapability(ctx context.Context) error {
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

func (g ompGate) verifySessionStorage(ctx context.Context) error {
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

func (g ompGate) verifyClaude(ctx context.Context) error {
	if g.claudeCodePin == "" {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pin, err := filepath.Abs(g.claudeCodePin)
	if err != nil {
		return fmt.Errorf("%s: resolve the Claude Code pin %s: %w", g.label(), g.claudeCodePin, err)
	}
	version, err := capabilities.ReadClaudeCodePin(pin)
	if err != nil {
		return fmt.Errorf("%w: a pod on the `claude` backend installs Claude Code from that pin at launch and verifies what it installed against it, so none could start; build the worker image from this daemon's commit", err)
	}
	g.log.Info("boot gate: the Claude Code pin is one a pod can install and verify", "pin", pin, "claudeCodeVersion", version)
	return nil
}

func (g ompGate) writeProbe(pattern string, source []byte) (string, string, error) {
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

func (g ompGate) run(ctx context.Context, script string, args ...string) (ran, error) {
	attempt, cancel := g.budget(ctx)
	defer cancel()
	job := foreground.Of(g.stdin, g.echo)
	cmd := exec.CommandContext(attempt, "sh", append([]string{"-c", job.Script(script), "sh"}, args...)...)
	cmd.Env = environPairs(g.env)
	cmd.Dir = g.workDir
	cmd.Stdin = g.stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	killed := procgroup.Configure(cmd)
	job.Attach(cmd)
	started := time.Now()
	err := cmd.Run()
	job.Release()
	if ctx.Err() != nil {
		return ran{}, ctx.Err()
	}
	if job.Interrupted(cmd.ProcessState) {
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

func (g ompGate) budget(ctx context.Context) (context.Context, context.CancelFunc) {
	if g.expire != nil {
		return g.expire(ctx)
	}
	return context.WithTimeout(ctx, g.timeout)
}

// ImageProbe is the check of a worker image. RoleFiles and ClaudeCodePin are the directories in the image
// that a role's skills and task agents, and its Claude Code, come from.
type ImageProbe struct {
	Omp             string
	Env             map[string]string
	WorkDir         string
	Log             *slog.Logger
	RoleFiles       string
	ClaudeCodePin   string
	RoleReferences  promptrefs.Names
	SkipAgentModels bool
	BootRun         bool
	probeTempDir    string
}

const defaultProbeTimeout = 300 * time.Second

func ProbeImage(ctx context.Context, p ImageProbe) error {
	if p.RoleFiles == "" {
		return errors.New("image probe: ImageProbe.RoleFiles is required: the directory of the skills and task agents that each role of a pod gets")
	}
	if p.RoleReferences.Zero() {
		return errors.New("image probe: ImageProbe.RoleReferences is required: the references of the role prompts a pod is handed")
	}
	g := ompGate{
		env: p.Env, workDir: p.WorkDir, probeTempDir: p.probeTempDir, invocation: p.Omp, timeout: defaultProbeTimeout,
		retry: bootprobe.Image, roleFiles: p.RoleFiles, claudeCodePin: p.ClaudeCodePin,
		roleReferences: p.RoleReferences, skipAgentModels: p.SkipAgentModels,
		log: p.Log,
	}
	if p.BootRun {
		return g.verify(ctx)
	}
	return g.verifyImage(ctx)
}

func (g ompGate) verifyImage(ctx context.Context) error {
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
