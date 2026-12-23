package capabilities

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// Image is what the image-site checks read.
type Image struct {
	Launch        string
	Shown         string
	Prefix        []string
	Env           []string
	WorkDir       string
	ClaudeRoot    string
	ClaudeCodePin string
	SkipBrowser   bool
	PaneUser      *paneuser.Deployment
	cuts          *atomic.Int32
}

var commandTimeout = 60 * time.Second

var errCommandTimeout = errors.New("the command's own budget passed")

const maxDetail = 300

type imageCheck func(ctx context.Context, img Image) (detail string, ok bool)

var imageChecks = map[Name]imageCheck{
	EvalJS: evalJS, EvalPython: evalPython, Browser: browser, LSP: lsp, CodeGraph: codeGraph, Skills: skills, Toolchain: toolchain, ClaudeCode: claudeCode,
}

// CheckImage checks every image-site row under img and renders every row of Table, in its order:
// image rows present or missing with their evidence (with img.SkipBrowser, the browser row
// unchecked and no browser run), live rows reported as what a claimed session reports while it
// runs, which the probe cannot check and `legion state` renders, deployment rows reported as what
// the daemon measures, each naming what it measures that row from (Capability.MeasuredFrom: its
// configuration, what boot learned, or the repository caches' health), withheld rows with their
// citations. It runs after the launch probes (daemon.ProbeImage) passed: the eval-js and skills
// rows are present by those probes, which ran Oh My Pi — its own JavaScript runtime — and resolved
// the prompt-named skills. err is nil when every image row checked passed; otherwise it names
// every missing one, so one rebuild of the image fixes them all rather than the first alone. An
// image row a command of whose check the end of ctx stopped, or kept from starting (img.cuts
// counts each such command), and every image row render reaches after ctx ended, which is not
// run, is unanswered and left out of err. Every other image row keeps what its check decided,
// whenever the check returned: a row found missing while ctx was alive is still named, one whose
// command its own timeout stopped among them, also where that command's stop outlasted ctx.
func CheckImage(ctx context.Context, img Image) ([]State, error) {
	img.cuts = new(atomic.Int32)
	states := render(ctx, renderer{
		image: func(row Capability) State {
			if row.Name == Browser && img.SkipBrowser {
				return State{Name: row.Name, Status: StatusUnchecked, Detail: "not checked (--skip-browser): the image is for a deployment that turns Oh My Pi's browser off"}
			}
			cuts := img.cuts.Load()
			detail, ok := imageChecks[row.Name](ctx, img)
			if img.cuts.Load() != cuts {
				return unanswered(row.Name, ctx.Err())
			}
			if !ok {
				return State{Name: row.Name, Status: StatusMissing, Detail: detail}
			}
			return State{Name: row.Name, Status: StatusPresent, Detail: detail}
		},
		live: func(row Capability) State {
			return State{Name: row.Name, Status: StatusReported, Detail: "a claimed session reports it while it runs, so the probe cannot check it; `legion state` renders it: " + row.Summary}
		},
		deployment: func(row Capability) State {
			return State{Name: row.Name, Status: StatusReported, Detail: "the daemon reports it from " + row.MeasuredFrom + ": " + row.Summary}
		},
	})
	var absent []string
	for _, state := range states {
		if state.Status == StatusMissing {
			absent = append(absent, fmt.Sprintf("capability %s is missing: %s", state.Name, state.Detail))
		}
	}
	if len(absent) > 0 {
		return states, errors.New(strings.Join(absent, "; "))
	}
	return states, nil
}

// ReadModelFallback runs `<Launch> config get retry.modelFallback --json` under img and answers
// bootprobe.ModelFallbackOn or bootprobe.ModelFallbackOff, the JSON's `value`: whether the pod's
// Oh My Pi, under the operator's configuration, falls back to another model when the agent's own
// is unavailable. An error names the command and its output.
func ReadModelFallback(ctx context.Context, img Image) (string, error) {
	const args = "config get retry.modelFallback --json"
	r, err := img.answer(ctx, args)
	if err != nil {
		return "", err
	}
	var answer struct {
		Value *bool `json:"value"`
	}
	if err := json.NewDecoder(strings.NewReader(r.stdout)).Decode(&answer); err != nil || answer.Value == nil {
		return "", fmt.Errorf("%s %s printed no JSON object with a boolean value: %s", img.shown(), args, r.output())
	}
	if *answer.Value {
		return bootprobe.ModelFallbackOn, nil
	}
	return bootprobe.ModelFallbackOff, nil
}

// ReadOmpVersion runs `<Launch> --version` under img and answers the first non-blank line it
// printed on stdout, trimmed: which Oh My Pi the image carries. It cannot say which flags that Oh
// My Pi takes (ReadOmpSessionFlags): every release of the fork's 18.18.6 line prints
// `omp/18.18.6`, those with --session-id or --resume-in-cwd and those without them. An error names
// the command and its output.
func ReadOmpVersion(ctx context.Context, img Image) (string, error) {
	const args = "--version"
	r, err := img.answer(ctx, args)
	if err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(strings.TrimSpace(r.stdout), "\n")
	if first = strings.TrimSpace(first); first == "" {
		return "", fmt.Errorf("%s %s printed no version: %s", img.shown(), args, r.output())
	}
	return first, nil
}

const (
	ompFlagLine = `(?m)^[ \t]*(?:-\w,[ \t]+)?--`
	ompFlagEnd  = `(?:[=\s]|$)`
)

var (
	ompSessionIDFlag   = regexp.MustCompile(ompFlagLine + "session-id" + ompFlagEnd)
	ompResumeInCWDFlag = regexp.MustCompile(ompFlagLine + "resume-in-cwd" + ompFlagEnd)
)

// OmpSessionFlags is what one read of Oh My Pi's `--help` says of the two session flags the daemon
// may pass: --session-id, which every new Oh My Pi role of a pod that trades an exchange identity
// starts with, and --resume-in-cwd, which every Oh My Pi resume carries so the session runs in its
// launch directory rather than the directory it was saved in. Each is bootprobe.OmpFlagTaken or
// bootprobe.OmpFlagAbsent.
type OmpSessionFlags struct {
	SessionID, ResumeInCWD bootprobe.OmpFlagState
}

// ReadOmpSessionFlags runs `<Launch> --help` under img once and answers, for each session flag,
// bootprobe.OmpFlagTaken when the help it printed on stdout defines the flag and
// bootprobe.OmpFlagAbsent when it printed help that defines no such flag. The help is the one
// answer Oh My Pi gives: its version does not tell (ReadOmpVersion), and `<omp> --session-id <uuid>
// --version` exits 0 on a release without the flag, since --version answers before Oh My Pi checks
// its flags. The first release of the fork whose help defines --session-id is
// v18.18.6-sami.20261117-074351, and the first that defines --resume-in-cwd is
// v18.18.6-sami.20261203-024609. An error names the command and its output; the caller tells such
// an unread help from a flag that valid help leaves out, and takes neither flag from it.
func ReadOmpSessionFlags(ctx context.Context, img Image) (OmpSessionFlags, error) {
	const args = "--help"
	r, err := img.answer(ctx, args)
	if err != nil {
		return OmpSessionFlags{}, err
	}
	if strings.TrimSpace(r.stdout) == "" {
		return OmpSessionFlags{}, fmt.Errorf("%s %s printed no help: %s", img.shown(), args, r.output())
	}
	flags := OmpSessionFlags{SessionID: bootprobe.OmpFlagAbsent, ResumeInCWD: bootprobe.OmpFlagAbsent}
	if ompSessionIDFlag.MatchString(r.stdout) {
		flags.SessionID = bootprobe.OmpFlagTaken
	}
	if ompResumeInCWDFlag.MatchString(r.stdout) {
		flags.ResumeInCWD = bootprobe.OmpFlagTaken
	}
	return flags, nil
}

func evalJS(context.Context, Image) (string, bool) {
	return "Oh My Pi is its JavaScript runtime, and the launch probes ran it", true
}

func skills(context.Context, Image) (string, bool) {
	return "the launch probes resolved every skill the role prompts name", true
}

func evalPython(ctx context.Context, img Image) (string, bool) {
	r := img.launch(ctx, "setup python --check --json")
	if r.err != nil {
		return "omp setup python --check --json: " + r.err.Error(), false
	}
	var answer struct {
		Available *bool `json:"available"`
	}
	if err := json.NewDecoder(strings.NewReader(r.stdout)).Decode(&answer); err != nil || answer.Available == nil {
		return fmt.Sprintf("omp setup python --check --json exited %d without a JSON available field: %s", r.exit, r.output()), false
	}
	if !*answer.Available {
		return "omp setup python --check reports available=false", false
	}
	return "omp setup python --check reports available=true", true
}

func browser(ctx context.Context, img Image) (string, bool) {
	path, how := envValue(img.Env, "PUPPETEER_EXECUTABLE_PATH"), "PUPPETEER_EXECUTABLE_PATH"
	switch {
	case path == "":
		found, ok := lookpath.On(envValue(img.Env, "PATH"), "chromium")
		if !ok {
			return "chromium is not on PATH, and PUPPETEER_EXECUTABLE_PATH names no executable", false
		}
		path, how = found, "chromium on PATH"
	case !strings.Contains(path, "/"):
		found, ok := lookpath.On(envValue(img.Env, "PATH"), path)
		if !ok {
			return fmt.Sprintf("%s (%s) is not on PATH", path, how), false
		}
		path = found
	case !filepath.IsAbs(path):
		path = filepath.Join(img.WorkDir, path)
	}
	r := img.run(ctx, path, "--version")
	if r.err != nil || r.exit != 0 {
		return fmt.Sprintf("%s (%s) --version: %s", path, how, r.failure()), false
	}
	return fmt.Sprintf("%s (%s) --version: %s", path, how, r.output()), true
}

func lsp(_ context.Context, img Image) (string, bool) {
	_, detail, ok := onPath(img, "gopls", "typescript-language-server", "pyright-langserver")
	return detail, ok
}

func claudeCode(_ context.Context, img Image) (string, bool) {
	var evidence, why []string
	if img.ClaudeRoot == "" {
		why = append(why, "no claude-envoy root was given to check")
	} else if err := CheckClaudePlugin(img.ClaudeRoot); err != nil {
		why = append(why, err.Error())
	} else {
		evidence = append(evidence, img.ClaudeRoot+" holds "+claudePluginEvidence)
	}
	if img.ClaudeCodePin == "" {
		why = append(why, "no Claude Code pin was given to check")
	} else if version, err := ReadClaudeCodePin(img.ClaudeCodePin); err != nil {
		why = append(why, err.Error())
	} else {
		evidence = append(evidence, fmt.Sprintf("%s pins %s %s with the sha512 integrity of %s", img.ClaudeCodePin, claudeCodePackage, version, claudeCodePlatformPackages[runtime.GOARCH]))
	}
	if _, detail, ok := onPath(img, "npm", "node"); ok {
		evidence = append(evidence, detail)
	} else {
		why = append(why, detail)
	}
	if len(why) > 0 {
		return strings.Join(why, "; "), false
	}
	return strings.Join(evidence, "; "), true
}

const claudePluginEvidence = "dist/envoy-channel.js and legion/roles/<role>/<plugin>/.claude-plugin/plugin.json for every rebuilt role plugin"

// ClaudePluginFiles are the files under the claude-envoy root a worker on the `claude` backend
// loads (packages/daemon/internal/claudelaunch), slash-separated: the built channel server and
// every rebuilt role plugin's manifest.
func ClaudePluginFiles() []string {
	return claudelaunch.PluginFiles()
}

// CheckClaudePlugin holds the claude-envoy root to the files a worker on the `claude` backend
// loads from it (ClaudePluginFiles), each a regular file: a directory at any of those paths is no
// file a worker could load. The error names the first that is not, and why.
func CheckClaudePlugin(root string) error {
	for _, name := range ClaudePluginFiles() {
		file := filepath.Join(root, filepath.FromSlash(name))
		info, err := os.Stat(file)
		if err == nil && !info.Mode().IsRegular() {
			err = fmt.Errorf("%s is not a regular file (mode %s)", file, info.Mode())
		}
		if err != nil {
			return fmt.Errorf("the claude-envoy root %s holds no %s (%v): a worker on the `claude` backend loads it as Claude Code's plugin directory",
				root, name, err)
		}
	}
	return nil
}

const claudeCodePackage = "@anthropic-ai/claude-code"

var claudeCodePlatformPackages = map[string]string{
	"amd64": "@anthropic-ai/claude-code-linux-x64",
	"arm64": "@anthropic-ai/claude-code-linux-arm64",
}

var exactVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

// ReadClaudeCodePin reads the Claude Code pin in dir — packages/daemon/docker/claude-code's
// package.json and package-lock.json, which the image carries and a Claude role's start script
// runs `npm ci --ignore-scripts --omit=dev` from, then holds the installed binary's --version to
// (claudeCodeBlock) — and answers the version it pins when a pod could install and verify that
// release from it: package.json pins claudeCodePackage at an exact version, since a range would let
// the version check refuse a release the lockfile allowed; the lockfile records that same
// version for the root package, as `npm ci` refuses a lockfile out of step with its package.json;
// and it locks both claudeCodePackage and the per-platform package of this machine
// (claudeCodePlatformPackages) at that version, each with a sha512 integrity, which is what `npm
// ci` holds every fetched tarball to — the checksum of the binary a pod runs. Reading the pin is
// all it does: whether the registry still serves those tarballs is a pod's launch to find, never
// the image's build or a boot probe's (verifyClaude, internal/daemon/bootgate.go, says why). The
// error names the file and what it lacks.
func ReadClaudeCodePin(dir string) (string, error) {
	return readClaudeCodePin(dir, runtime.GOARCH)
}

func readClaudeCodePin(dir, goarch string) (string, error) {
	platform, ok := claudeCodePlatformPackages[goarch]
	if !ok {
		return "", fmt.Errorf("no package of the Claude Code pin %s runs on GOARCH %s: a pod installs Claude Code only on amd64 and arm64", dir, goarch)
	}
	manifest, lock := filepath.Join(dir, "package.json"), filepath.Join(dir, "package-lock.json")
	var pinned struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := readPinFile(manifest, &pinned); err != nil {
		return "", err
	}
	version := pinned.Dependencies[claudeCodePackage]
	if !exactVersion.MatchString(version) {
		return "", fmt.Errorf("the Claude Code pin %s pins %s at %q, not an exact version", manifest, claudeCodePackage, version)
	}
	var locked struct {
		Packages map[string]struct {
			Version      string            `json:"version"`
			Integrity    string            `json:"integrity"`
			Dependencies map[string]string `json:"dependencies"`
		} `json:"packages"`
	}
	if err := readPinFile(lock, &locked); err != nil {
		return "", err
	}
	if recorded := locked.Packages[""].Dependencies[claudeCodePackage]; recorded != version {
		return "", fmt.Errorf("the Claude Code lockfile %s records %s at %q where %s pins %s: npm ci refuses a lockfile out of step with its package.json",
			lock, claudeCodePackage, recorded, manifest, version)
	}
	for _, name := range []string{claudeCodePackage, platform} {
		entry, ok := locked.Packages["node_modules/"+name]
		switch {
		case !ok:
			return "", fmt.Errorf("the Claude Code lockfile %s locks no %s", lock, name)
		case entry.Version != version:
			return "", fmt.Errorf("the Claude Code lockfile %s locks %s at %q, not the %s %s pins", lock, name, entry.Version, version, manifest)
		case !strings.HasPrefix(entry.Integrity, "sha512-"):
			return "", fmt.Errorf("the Claude Code lockfile %s carries no sha512 integrity for %s (%q): npm ci would have nothing to verify its tarball against",
				lock, name, entry.Integrity)
		}
	}
	return version, nil
}

func readPinFile(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the Claude Code pin cannot be read: %v", err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("the Claude Code pin %s is not JSON: %v", path, err)
	}
	return nil
}

const codeGraphPlugin = "@bopstack/pi-codegraph"

func codeGraph(_ context.Context, img Image) (string, bool) {
	var evidence, why []string
	if path, ok := lookpath.On(envValue(img.Env, "PATH"), "codegraph"); ok {
		evidence = append(evidence, path+" on PATH")
	} else {
		why = append(why, "codegraph is not on PATH")
	}
	if lock, err := pluginLock(img.Env, img.WorkDir); err != nil {
		why = append(why, err.Error())
	} else if detail, ok := pluginEnabled(lock, codeGraphPlugin); ok {
		evidence = append(evidence, detail)
	} else {
		why = append(why, detail)
	}
	if len(why) > 0 {
		return strings.Join(why, "; "), false
	}
	return strings.Join(evidence, "; "), true
}

func pluginLock(env []string, workDir string) (string, error) {
	root, _, err := ompdirs.ProfileRoot(envMap(env), workDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "plugins", "omp-plugins.lock.json"), nil
}

func pluginEnabled(lock, name string) (string, bool) {
	raw, err := os.ReadFile(lock)
	if err != nil {
		return fmt.Sprintf("cannot read the plugin lock %s: %v", lock, err), false
	}
	var recorded struct {
		Plugins map[string]struct {
			Enabled bool `json:"enabled"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		return fmt.Sprintf("the plugin lock %s is not the lock's JSON: %v", lock, err), false
	}
	plugin, ok := recorded.Plugins[name]
	switch {
	case !ok:
		return fmt.Sprintf("%s is not in the plugin lock %s", name, lock), false
	case !plugin.Enabled:
		return fmt.Sprintf("%s is disabled in the plugin lock %s", name, lock), false
	}
	return fmt.Sprintf("%s enabled in %s", name, lock), true
}

func toolchain(ctx context.Context, img Image) (string, bool) {
	paths, detail, ok := onPath(img, "go", "gcc", "curl", "wget", "python3", "node", "bun", "uv", "kubectl", "jq", "ssh-keygen", "flock", "psql", "redis-cli", "sqlite3", "nc", "dig")
	if !ok {
		return detail, false
	}
	r := img.run(ctx, paths[0], "version")
	if r.err != nil || r.exit != 0 {
		return fmt.Sprintf("%s; go version: %s", detail, r.failure()), false
	}
	return fmt.Sprintf("%s; %s", detail, r.output()), true
}

func onPath(img Image, names ...string) ([]string, string, bool) {
	searchPath := envValue(img.Env, "PATH")
	var found, absent []string
	for _, name := range names {
		if path, ok := lookpath.On(searchPath, name); ok {
			found = append(found, path)
		} else {
			absent = append(absent, name)
		}
	}
	switch len(absent) {
	case 0:
		return found, "on PATH: " + strings.Join(found, ", "), true
	case 1:
		return found, absent[0] + " is not on PATH", false
	}
	return found, strings.Join(absent, ", ") + " are not on PATH", false
}

func envValue(env []string, name string) string {
	prefix := name + "="
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], prefix); ok {
			return v
		}
	}
	return ""
}

func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, pair := range env {
		if name, value, ok := strings.Cut(pair, "="); ok {
			m[name] = value
		}
	}
	return m
}

type ran struct {
	exit           int
	stdout, stderr string
	err            error
	cut            bool
}

func (r ran) output() string { return oneLine(r.stderr + "\n" + r.stdout) }

func (r ran) failure() string {
	if r.err != nil {
		return r.err.Error()
	}
	if out := r.output(); out != "" {
		return fmt.Sprintf("exited %d: %s", r.exit, out)
	}
	return fmt.Sprintf("exited %d with no output", r.exit)
}

func (img Image) launch(ctx context.Context, args string) ran {
	return img.run(ctx, "sh", "-c", "exec "+img.Launch+" "+args)
}

func (img Image) shown() string {
	if img.Shown != "" {
		return img.Shown
	}
	return img.Launch
}

func (img Image) answer(ctx context.Context, args string) (ran, error) {
	command := img.shown() + " " + args
	r := img.launch(ctx, args)
	if r.err != nil {
		return r, fmt.Errorf("%s: %w", command, r.err)
	}
	if r.exit != 0 {
		return r, fmt.Errorf("%s exited %d: %s", command, r.exit, r.output())
	}
	return r, nil
}

func (img Image) run(ctx context.Context, name string, args ...string) ran {
	return img.runWithin(ctx, commandTimeout, name, args...)
}

func (img Image) runWithin(ctx context.Context, budget time.Duration, name string, args ...string) ran {
	attempt, cancel := context.WithTimeoutCause(ctx, budget, errCommandTimeout)
	defer cancel()
	if img.PaneUser != nil {
		return img.counted(img.runAsThePaneUser(attempt, budget, name, args))
	}
	cmd := exec.CommandContext(attempt, name, args...)
	cmd.Env = img.Env
	cmd.Dir = img.WorkDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	killed := procgroup.Configure(cmd)
	err := cmd.Run()
	cause := context.Cause(attempt)
	timedOut := errors.Is(cause, errCommandTimeout)
	r := ran{stdout: omplaunch.PrefixMasked(stdout.String(), img.Prefix), stderr: omplaunch.PrefixMasked(stderr.String(), img.Prefix),
		cut: cause != nil && !timedOut && (killed() || cmd.Process == nil)}
	switch {
	case killed() && timedOut:
		r.err = fmt.Errorf("timed out after %s", budget)
	case procgroup.Err(err) != nil:
		r.err = procgroup.Said(procgroup.Err(err), r.output())
	default:
		r.exit = cmd.ProcessState.ExitCode()
	}
	return img.counted(r)
}

func (img Image) counted(r ran) ran {
	if r.cut && img.cuts != nil {
		img.cuts.Add(1)
	}
	return r
}

func (img Image) runAsThePaneUser(attempt context.Context, budget time.Duration, name string, args []string) ran {
	asked := paneuser.RunRequest{Argv: append([]string{name}, args...), Dir: img.WorkDir, Env: envMap(img.Env)}
	answer, unfinished := paneuser.HostOne[paneuser.RunAnswer](attempt, img.PaneUser.Switch(), paneuser.OpRun, asked)
	cause := context.Cause(attempt)
	timedOut := errors.Is(cause, errCommandTimeout)
	r := ran{stdout: omplaunch.PrefixMasked(answer.Stdout, img.Prefix), stderr: omplaunch.PrefixMasked(answer.Stderr, img.Prefix)}
	switch {
	case unfinished == nil:
		r.exit = answer.Exit
	case timedOut:
		r.err = fmt.Errorf("timed out after %s", budget)
	default:
		r.err, r.cut = unfinished, cause != nil
	}
	return r
}

func oneLine(text string) string {
	line, cut := redact.Bytes(strings.Join(strings.Fields(text), " "), maxDetail)
	if cut {
		line += "…"
	}
	return line
}
