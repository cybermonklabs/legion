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
	// Launch is the Oh My Pi invocation as a shell fragment: every check runs it as
	// `exec <Launch> <args>` under `sh -c` (launch), and ReadModelFallback's and CheckOverlays'
	// errors name it as it stands. Two callers build it. `legion probe-image` gives its --omp or
	// LEGION_OMP_PATH, a path, as one shell word (shellprefix.Word). The daemon's boot gate
	// (daemon_tmux.go) gives omplaunch.ResolveInvocation's invocation with the operator's
	// OmpLaunchPrefix before it (omplaunch.WithPrefix), as a pane launches Oh My Pi. The shell
	// parses it as a pod's shim parses its launch, so a prefix runs as it would there.
	Launch string
	// Shown is Launch as a refusal names it, when the daemon's launch prefix is in Launch: its
	// program and how many arguments follow (omplaunch.WithPrefixShown), never an argument, which
	// can carry a credential. Empty, the refusals name Launch, which then holds no prefix.
	Shown string
	// Prefix is the daemon's launch prefix in Launch, whose words, and each NAME=value word's
	// value, every check's output is quoted without (omplaunch.PrefixMasked): a prefix that
	// refuses or fails can echo a credential it carries. Nil when Launch holds no prefix.
	Prefix []string
	// Env is the environment the checks run under (PATH, PUPPETEER_EXECUTABLE_PATH, HOME,
	// OMP_PROFILE, PI_CONFIG_FILES, …): the one the pod's Oh My Pi starts with, after the pod
	// baseline and the operator's pod env shaped it. A binary is looked up on Env's PATH, never
	// this process's, and a variable is read from Env, so a value the operator's pod env sets is
	// checked as Oh My Pi would honour it.
	Env []string
	// WorkDir is where the checks run.
	WorkDir string
	// ClaudeRoot is the claude-envoy package root the image carries, which a phase worker on the
	// `claude` backend loads as Claude Code's plugin directory, and ClaudeCodePin the directory of
	// the package.json and package-lock.json a pod installs Claude Code from at launch: the
	// claude-code row's two facts (claudeCode), named by `legion probe-image --claude-root` and
	// `--claude-code-pin`.
	ClaudeRoot    string
	ClaudeCodePin string
	// SkipBrowser leaves the browser row unchecked (`probe-image --skip-browser`): an image built
	// for a deployment that turns Oh My Pi's browser off (`browser.enabled: false`) carries no
	// Chromium. The daemon's probe Sandbox never sets it, so a Sandbox pod's image is always
	// checked for the browser.
	SkipBrowser bool
	// PaneUser is the Unix user a deployment's panes run as, whose switch runs every command of
	// a check as that user, in a `legion worker-shim host run` of its own (runWithin); nil where
	// the deployment names no pane user, which runs each command in this process as it always
	// has. Only the daemon's boot gate sets it (internal/daemon's prepareTmux): the capability
	// reads it makes — the model-fallback read and each role's overlays — start the Oh My Pi a
	// pane starts, which under a pane user resolves that user's profile, plugins and sessions and
	// may write in none of the daemon's own directories. `legion probe-image` sets none: it runs
	// inside the worker image, where there is one user.
	PaneUser *paneuser.Deployment
	// cuts counts the commands the end of the caller's context stopped, or kept from starting
	// (ran.cut), so CheckImage, which sets it on its own copy, tells a row whose check that end cut
	// from one its own commands decided. A copy of the Image keeps the same count; nil counts
	// nothing.
	cuts *atomic.Int32
}

// commandTimeout bounds each command a check runs: a `--version` or a `--check` that has not
// answered in a minute is hanging, not slow, and the probe's own budget is not to be spent on it.
var commandTimeout = 60 * time.Second

// errCommandTimeout is the cause a command's own budget gives its attempt's context when it
// passes (runWithin). The context keeps the cause of whichever end fired first, the budget's or the
// caller's, so the run tells the two apart by that record, and never by ctx.Err() read once the
// command is gone.
var errCommandTimeout = errors.New("the command's own budget passed")

// maxDetail caps a command's quoted output in a State's detail, so a chatty command cannot push
// the table past the log tail the daemon reads back.
const maxDetail = 300

// imageCheck is one image row's check: its evidence, and whether the capability is present.
type imageCheck func(ctx context.Context, img Image) (detail string, ok bool)

// imageChecks are the image rows' checks, by name. TestEveryImageRowHasACheck holds the map to
// Table's image rows, so a row added to one is added to the other.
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

// ompFlagLine and ompFlagEnd bound a line of Oh My Pi's `--help` that defines a flag: its flags
// table's flag column, after an optional short flag (`  -r, --resume=<value>`), names the whole
// flag, followed by `=<value>`, a space or the line's end. A description that mentions the words,
// and a longer flag that begins with them, are not it.
const (
	ompFlagLine = `(?m)^[ \t]*(?:-\w,[ \t]+)?--`
	ompFlagEnd  = `(?:[=\s]|$)`
)

// ompSessionIDFlag and ompResumeInCWDFlag are the help lines that define --session-id and
// --resume-in-cwd.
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

// evalJS: Oh My Pi is its JavaScript runtime, and the launch probes ran it.
func evalJS(context.Context, Image) (string, bool) {
	return "Oh My Pi is its JavaScript runtime, and the launch probes ran it", true
}

// skills: the launch probes' load resolved every skill the role prompts name.
func skills(context.Context, Image) (string, bool) {
	return "the launch probes resolved every skill the role prompts name", true
}

// evalPython asks Oh My Pi itself whether its Python is available: `omp setup python --check
// --json` answers `{"available": true}`, or `{"available": false, …}` and exit 1 when it is not.
// The JSON is the verdict, not the exit code, so the detail says what Oh My Pi said.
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

// browser runs the executable Oh My Pi's browser tools would launch, resolved as Oh My Pi
// resolves it — PUPPETEER_EXECUTABLE_PATH, else `chromium` on PATH — with --version.
// The worker image's chromium is a first-use downloader: --version reads only its pin and
// downloads nothing. This row proves that launcher runs, not that Chrome or its shared libraries
// load; the first real browser launch checks those. An operator-supplied executable still runs
// its own --version here, so a wrong PUPPETEER_EXECUTABLE_PATH fails before workers start.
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
		// A bare name: Oh My Pi spawns it, and the spawn looks it up on PATH.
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

// lsp: the language servers Oh My Pi's LSP tools start for Go, TypeScript and Python.
func lsp(_ context.Context, img Image) (string, bool) {
	_, detail, ok := onPath(img, "gopls", "typescript-language-server", "pyright-langserver")
	return detail, ok
}

// claudeCode: what a phase worker on the `claude` backend needs of the image, which carries no
// Claude Code — its licence grants no redistribution and the image is public — so the row
// measures the two facts that stand in for it: the image carries the claude-envoy plugin that
// worker loads (CheckClaudePlugin), and it carries a pin a pod can install Claude Code from and
// verify what it installed against (ReadClaudeCodePin). The image build's Claude lane
// (internal/daemon's verifyClaude) proves the same two before this check, and holds the root's
// manifest to the daemon API contract as well. The daemon's boot run makes no Claude lane, so in
// that run this row is the one check of the two. Beside them, npm and node on
// PATH, as the lsp and toolchain rows find theirs: the start script's install runs npm and its
// version check runs node (claudeCodeBlock, internal/runtime/sandbox/plugins.go). Every image
// carries all of it whatever a deployment's worker_backends names — one image serves both
// harnesses — so every probe of every image checks this row; whether the registry answers a
// pod's fetch is the pod's own launch to find out, which fails loudly when it does not. Every
// failure is named at once, as codegraph names both of its halves.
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

// claudePluginEvidence is what the Claude Code capability reports of a root that holds every file
// ClaudePluginFiles names.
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

// claudeCodePackage is the npm package the Claude Code pin pins.
const claudeCodePackage = "@anthropic-ai/claude-code"

// claudeCodePlatformPackages are the per-platform packages of claudeCodePackage whose binary a
// pod's install runs, by the GOARCH of the machine it runs on: the one `npm ci` installs there,
// which the start script picks by `uname -m` (claudeCodeBlock, internal/runtime/sandbox/plugins.go),
// since the install runs no scripts and the package's own `bin` stays a placeholder stub. An image
// carries the `legion` built for the machine it runs on, so `legion probe-image` holds the pin to
// the entry of its own runtime.GOARCH, the package a pod of that image runs.
var claudeCodePlatformPackages = map[string]string{
	"amd64": "@anthropic-ai/claude-code-linux-x64",
	"arm64": "@anthropic-ai/claude-code-linux-arm64",
}

// exactVersion is a version npm resolves to itself alone: no range, tag, URL or path.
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

// readClaudeCodePin is ReadClaudeCodePin on a machine of goarch.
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

// readPinFile decodes the Claude Code pin's JSON file at path into v; the error names the file.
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

// codeGraphPlugin is the Oh My Pi plugin that fronts the CodeGraph CLI.
const codeGraphPlugin = "@bopstack/pi-codegraph"

// codeGraph needs both halves: the CodeGraph CLI on PATH, and its plugin enabled in the profile's
// plugin lock, where the image's `omp plugin link` of its frozen install recorded it
// (packages/daemon/image/omp-home.sh); a CLI without the plugin, or a plugin disabled behind the
// CLI, gives an agent no codegraph tool. Both failures are named at once.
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

// pluginLock is the profile's plugin lock, `plugins/omp-plugins.lock.json` under the profile root
// Oh My Pi, started under env in workDir, keeps its plugins in (ompdirs.ProfileRoot). The error is
// Oh My Pi's own refusal of the profile env names, or no home directory to resolve under.
func pluginLock(env []string, workDir string) (string, error) {
	root, _, err := ompdirs.ProfileRoot(envMap(env), workDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "plugins", "omp-plugins.lock.json"), nil
}

// pluginEnabled reads whether lock records name enabled, with the detail either way.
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

// toolchain: the generic toolchain on PATH, and `go version` running, since Go is the one of them
// whose own toolchain download or GOTOOLCHAIN setting can make a present binary fail to run. flock
// is on the list because the install Legion renders for an installing launch serialises on the
// issue's shared bun install cache with it (installBlock,
// packages/daemon/internal/runtime/sandbox/plugins.go), so a role whose image lacks it
// fails every installing launch. psql is on it because `bun run e2e`, the Dispatch browser suite a
// reader-facing Dispatch change must pass before it merges, reaches psql through
// packages/dispatch/e2e/psql.ts, which reset.ts calls for every spec's database reset, and the
// local stack `bun run dispatch:local` (packages/dispatch/e2e/local-instance.ts) refuses to start
// without psql on PATH, so a role whose image lacks psql cannot run the suite its own change owes.
// redis-cli, sqlite3, nc and dig are the clients a role's own work needs and an unprivileged
// container cannot apt-install for itself: a repository's own SQLite fixture or database (and Oh
// My Pi's own profile databases, which are SQLite where a role's session is not), a reachability
// check, a name that does not resolve. gcc is on it, beside go, for cgo: Go refuses -race without
// cgo, and cgo needs a C compiler, so a role runs the race detector as `CGO_ENABLED=1 go test -race
// …` (the worker image keeps cgo off by default, with ENV CGO_ENABLED=0).
// A missing tool fails the publish naming the tool; a deployment that layers its own image on the
// published one inherits the five clients (psql, redis-cli, sqlite3, nc and dig) and gcc; a
// deployment still pinning an older digest keeps the old list,
// because the probe runs that image's own `legion`.
func toolchain(ctx context.Context, img Image) (string, bool) {
	paths, detail, ok := onPath(img, "go", "gcc", "curl", "wget", "python3", "node", "bun", "uv", "kubectl", "jq", "ssh-keygen", "flock", "psql", "redis-cli", "sqlite3", "nc", "dig")
	if !ok {
		return detail, false
	}
	// paths are in the names' order, so the first is go's.
	r := img.run(ctx, paths[0], "version")
	if r.err != nil || r.exit != 0 {
		return fmt.Sprintf("%s; go version: %s", detail, r.failure()), false
	}
	return fmt.Sprintf("%s; %s", detail, r.output()), true
}

// onPath is the verdict on every name being on img's PATH: where each found one is, in names'
// order, and the detail — where each is, or which are not.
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

// envValue is name's value in env, the last assignment winning as it does for the process env
// starts, and "" when env holds none.
func envValue(env []string, name string) string {
	prefix := name + "="
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], prefix); ok {
			return v
		}
	}
	return ""
}

// envMap is env as a process reads it: each NAME=value pair by name, the last assignment winning.
func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, pair := range env {
		if name, value, ok := strings.Cut(pair, "="); ok {
			m[name] = value
		}
	}
	return m
}

// ran is one command's run: its exit code, what it printed, the error when it could not run to an
// exit of its own — it never started, its budget killed it, or a signal ended it — and whether the
// end of the caller's context stopped it or kept it from starting (cut), which leaves the run no
// answer of the command's own.
type ran struct {
	exit           int
	stdout, stderr string
	err            error
	cut            bool
}

// output is what the command printed, stderr then stdout, as one line.
func (r ran) output() string { return oneLine(r.stderr + "\n" + r.stdout) }

// failure is why a command did not succeed: the run's own error, or its exit and its output.
func (r ran) failure() string {
	if r.err != nil {
		return r.err.Error()
	}
	if out := r.output(); out != "" {
		return fmt.Sprintf("exited %d: %s", r.exit, out)
	}
	return fmt.Sprintf("exited %d with no output", r.exit)
}

// launch runs `exec <Launch> <args>` under `sh -c`, so the shell parses the launch as a pod's shim
// has it parsed, and exec replaces the shell with Oh My Pi, so a kill reaches it.
func (img Image) launch(ctx context.Context, args string) ran {
	return img.run(ctx, "sh", "-c", "exec "+img.Launch+" "+args)
}

// shown is the launch as a refusal names it (Image.Shown).
func (img Image) shown() string {
	if img.Shown != "" {
		return img.Shown
	}
	return img.Launch
}

// answer is the launch's run of args when it exited 0, and otherwise an error naming the command
// — the launch as a refusal names it (shown) and args — and the run's own error, or its exit and
// its output.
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

// run runs one command within commandTimeout, under img's environment, in its directory, in a
// process group of its own, so a timeout kills what is actually running rather than a shell that
// leaves it holding the pipes (procgroup). Its stdin is empty: nothing a check runs may wait on
// a terminal.
func (img Image) run(ctx context.Context, name string, args ...string) ran {
	return img.runWithin(ctx, commandTimeout, name, args...)
}

// runWithin is run with budget in place of commandTimeout. Under a pane user (img.PaneUser) the
// command runs as that user, in a helper of its own, and the two paths answer alike
// (runAsThePaneUser). What ended the command is read from the run itself: whether the end of its
// attempt's context signalled its process group (killed), and
// which end that context recorded as its cause when the end fired, errCommandTimeout for budget or
// the cause of ctx's own end. The cause is read, and not ctx.Err() once the command is gone,
// because a stop can take up to procgroup.StopGrace and procgroup.WaitDelay after the end that
// sent it: a deadline of ctx that passes in that time does not make a command its budget stopped
// one the caller stopped. A command its budget stopped timed out. One the end of ctx stopped, or
// kept from starting, is cut (ran.cut, counted on img.cuts), whatever it answered the stop with.
// One that exited before either end stopped it is its exit, whenever ctx ended.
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
	// Read before the deferred cancel, which ends a context nothing else ended with a cause of its
	// own, context.Canceled.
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

// counted records a cut command on img.cuts, which CheckImage reads, and answers the run.
func (img Image) counted(r ran) ran {
	if r.cut && img.cuts != nil {
		img.cuts.Add(1)
	}
	return r
}

// runAsThePaneUser is one command of a check run as the pane user, in a `legion worker-shim host
// run` of its own: the helper runs it in a process group of its own, under the helper's own
// environment with img's over it — the gate environment, which is what a pane's Oh My Pi starts
// with — in img's working directory, which under a pane user is the one directory below the
// state directory that user writes. attempt is the run's own budget over the caller's context,
// as the command run here has, and the switch holds the helper to it or to the run op's own bound
// (paneuser.Bounds), whichever ends first; that end rides in the request as the helper's deadline,
// so a helper whose daemon is gone ends the command's group itself, and a helper that does not
// stop at it is ended by the switch.
//
// The helper's own words for a command that never reached an exit of its own are the run's error,
// as procgroup's are for a command this process ran, except where the budget passed: that is this
// run's own end and reads as it does here, so a caller tells its timeout from the caller's stop
// whichever user ran the command. A helper that could not be started at all, or that answered
// nothing, is such a run too: nothing of the command was learned.
//
// The helper is the pane user's, which writes its answer as long as it likes: its words, and the
// decode's error of a line that is no answer, which quotes a number the helper wrote whole, are
// cut to paneuser.LineKept with the bytes cut named where the answer is read (paneuser.HostOne).
// What the command printed reaches the run whole, since the checks parse it, and a check quotes it
// only through oneLine, which keeps maxDetail bytes of it.
func (img Image) runAsThePaneUser(attempt context.Context, budget time.Duration, name string, args []string) ran {
	asked := paneuser.RunRequest{Argv: append([]string{name}, args...), Dir: img.WorkDir, Env: envMap(img.Env)}
	answer, unfinished := paneuser.HostOne[paneuser.RunAnswer](attempt, img.PaneUser.Switch(), paneuser.OpRun, asked)
	// Read before the caller's deferred cancel, as the run in this process reads it.
	cause := context.Cause(attempt)
	timedOut := errors.Is(cause, errCommandTimeout)
	r := ran{stdout: omplaunch.PrefixMasked(answer.Stdout, img.Prefix), stderr: omplaunch.PrefixMasked(answer.Stderr, img.Prefix)}
	switch {
	case unfinished == nil:
		// A command that reached an exit of its own keeps it, whenever either end fired.
		r.exit = answer.Exit
	case timedOut:
		r.err = fmt.Errorf("timed out after %s", budget)
	default:
		r.err, r.cut = unfinished, cause != nil
	}
	return r
}

// oneLine is text as one printed line: its whitespace runs collapsed, and cut at maxDetail on a
// rune boundary with an ellipsis after the cut. The text is a command's output, which can quote a
// URL with a token in its userinfo or its query, so redact.Bytes reads the whole line through the
// URL rule before the cut: a cut made first could end inside that userinfo, before its "@", and
// leave the start of the token where the rule no longer finds it.
func oneLine(text string) string {
	line, cut := redact.Bytes(strings.Join(strings.Fields(text), " "), maxDetail)
	if cut {
		line += "…"
	}
	return line
}
