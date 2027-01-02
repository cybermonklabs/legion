package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	imageClaudeRoot    = "/opt/legion/claude-envoy"
	imageClaudeCodePin = "/opt/legion/claude-code"
)

var digits = regexp.MustCompile(`^[0-9]+$`)

var workingCopyOption = regexp.MustCompile(`(?m)(^|\s)--working-copy(\s|=|$)`)

func checkVirtualWorkingCopy(ctx context.Context, run workspace.Runner, dir string) error {
	help, err := workspace.RunChecked(ctx, run, []string{"jj", "workspace", "add", "--help"}, nil, dir)
	if err != nil {
		return fmt.Errorf("--virtual-workspace: %w", err)
	}
	if !workingCopyOption.MatchString(help.Stdout) {
		return errors.New("--virtual-workspace: this image's jj lists no --working-copy in `jj workspace add --help`, so workspace-init cannot register a virtual workspace with it; a virtual-mode pod runs lattice's jj, which registers the vws working copy")
	}
	return nil
}

func checkVwsd(ctx context.Context, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("--virtual-workspace: cannot inspect vwsd: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("--virtual-workspace: %s is not a regular file", path)
	}

	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, path, "git-credential", "--token-file=unused", "erase")
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if stat, ok := info.Sys().(*syscall.Stat_t); ok && errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("--virtual-workspace: %s is not executable by the probe user (uid %d, mode %04o, owner %d:%d): %w",
				path, os.Geteuid(), stat.Mode&0o7777, stat.Uid, stat.Gid, err)
		}
		return fmt.Errorf("--virtual-workspace: cannot run %s git-credential: %w", path, err)
	}
	return nil
}

func virtualSessionRefusal(mark bootprobe.OmpFlagState) error {
	if mark == "" || mark == bootprobe.OmpFlagTaken {
		return nil
	}
	return fmt.Errorf("--virtual-workspace: this image's Oh My Pi takes no --session-id (omp-session-id=%s), with which the worker shim names each fresh session of a virtual-mode pod", mark)
}

func newProbeImageCommand(stdout, stderr io.Writer, vwsdPath, agentPreload string) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "probe-image --plugin-root <dir> --envoy-plugin-root <dir>",
		Short:  "run the worker image's checks: the image build's launch probes, or the daemon's boot run (LEGION_IMAGE_PROBE_RUN=boot)",
		Hidden: true,
	}
	flags := cmd.Flags()
	f := &probeImageFlags{vwsdPath: vwsdPath, agentPreload: agentPreload}
	flags.StringVar(&f.omp, "omp", "", "the OMP executable to probe (default: $LEGION_OMP_PATH)")
	flags.StringVar(&f.contract, "daemon-api-version", strconv.Itoa(api.DaemonAPIVersion()),
		"the daemon API contract the image's pi-legion must declare (the daemon's probe Sandbox passes its own)")
	flags.StringVar(&f.pluginRoot, "plugin-root", "", "the Legion plugin directory a pod loads as an explicit extension, which the load probe loads the same way (required)")
	flags.StringVar(&f.envoyPluginRoot, "envoy-plugin-root", "", "the Envoy plugin directory a pod loads as its other explicit extension, which the load probe loads the same way (required)")
	flags.StringVar(&f.claudeRoot, "claude-root", imageClaudeRoot, "the claude-envoy package root a worker on the `claude` backend loads, which the image build's Claude lane and the `claude-code` row check")
	flags.StringVar(&f.claudeCodePin, "claude-code-pin", imageClaudeCodePin, "the directory of the package.json and package-lock.json a pod installs Claude Code from at launch, which the image build's Claude lane and the `claude-code` row check")
	flags.BoolVar(&f.podSafety, "pod-safety", false, "run the probes on a pod's baseline (internal/podsafety), as a pod's shim starts Oh My Pi")
	flags.StringVar(&f.providerEnvDir, "provider-env-dir", "", "a directory whose files NAME=contents the probes' Oh My Pi gets, as a worker's shim exports them")
	flags.DurationVar(&f.probeBudget, "probe-budget", 0, "the duration the daemon's probe pod reserves for this command")
	flags.BoolVar(&f.skipAgentModels, "skip-agent-models", false, "leave the prompt-named task agents' models unresolved (the image build's probe)")
	flags.BoolVar(&f.skipBrowser, "skip-browser", false, "leave the browser row unchecked: the build of an image for a deployment that turns Oh My Pi's browser off (browser.enabled: false), which carries no Chromium")
	flags.StringVar(&f.roleReferences, "role-references", "", "the task agents and skills the daemon's own role prompts name, resolved in place of the role prompts this binary embeds")
	flags.StringVar(&f.roleNamespaces, "role-namespaces", "", "run one role generation's namespaces (legion launcher role-init) over a layout of its own in this directory, on a volume of its own, and refuse when it fails; its home is an empty directory there, not the image's (the probe Sandbox passes it)")
	flags.StringVar(&f.testPostgres, "test-postgres", "", "prove the pod's own test database in this directory — the image's legion-testpg checked and started, a database made and dropped through LEGION_TEST_PG_DSN, and the server stopped — and refuse when it fails (the probe Sandbox passes it for a deployment that sets runtime.kubernetes.test_postgres; the image build does not)")
	flags.BoolVar(&f.virtualWorkspace, "virtual-workspace", false, "require the virtual sidecar executable, jj's --working-copy option, and Oh My Pi's --session-id (the probe Sandbox passes this flag for deployments that set runtime.kubernetes.sandbox.virtual)")
	flags.Var(&f.roleOverlays, strings.TrimPrefix(bootprobe.RoleConfigFilesFlag, "--"), "<role>=<file>[:<file>…]: one whole PI_CONFIG_FILES tail of a role (role_config_files, and the overlays of one arm of one declared experiment), read after the environment's PI_CONFIG_FILES as that role's Oh My Pi starts on it; repeatable, once per role per arm, and each occurrence is read on its own (the probe Sandbox passes it)")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, args []string) int { return runProbeImage(ctx, f, args, stdout, stderr) })
	return cmd
}

type probeImageFlags struct {
	omp, contract, pluginRoot, envoyPluginRoot, claudeRoot, claudeCodePin, providerEnvDir string
	roleReferences, roleNamespaces, testPostgres                                          string
	vwsdPath, agentPreload                                                                string
	podSafety, skipAgentModels, skipBrowser, virtualWorkspace                             bool
	probeBudget                                                                           time.Duration
	roleOverlays                                                                          roleConfigFilesFlag
}

func runProbeImage(ctx context.Context, f *probeImageFlags, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintf(stderr, "legion probe-image: unexpected argument %q\n", args[0])
		return 2
	}
	if f.pluginRoot == "" {
		fmt.Fprintln(stderr, "legion probe-image: --plugin-root is required: the Legion plugin directory a pod loads as an explicit extension, which the load probe loads the same way")
		return 2
	}
	if f.envoyPluginRoot == "" {
		fmt.Fprintln(stderr, "legion probe-image: --envoy-plugin-root is required: the Envoy plugin directory a pod loads as its other explicit extension, which the load probe loads the same way")
		return 2
	}
	if f.claudeRoot == "" || f.claudeCodePin == "" {
		fmt.Fprintln(stderr, "legion probe-image: --claude-root and --claude-code-pin each name a directory: the claude-envoy plugin and the Claude Code pin a worker on the `claude` backend needs, which the image build's Claude lane and the `claude-code` row check")
		return 2
	}
	bootRun := false
	switch run := os.Getenv(bootprobe.ImageProbeRunVariable); run {
	case "":
	case bootprobe.ImageProbeRunBoot:
		bootRun = true
	default:
		fmt.Fprintf(stderr, "legion probe-image: %s is %q: it takes only %s, which the daemon's probe Sandbox sets, or no value\n",
			bootprobe.ImageProbeRunVariable, run, bootprobe.ImageProbeRunBoot)
		return 2
	}

	if f.probeBudget < 0 {
		fmt.Fprintln(stderr, "legion probe-image: --probe-budget must not be negative")
		return 1
	}
	if f.probeBudget > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, f.probeBudget)
		defer cancel()
	}
	if f.roleNamespaces != "" {
		self, err := os.Executable()
		if err == nil {
			err = errors.Join(launcher.CheckRoleNamespaces(f.roleNamespaces, self, "version"), launcher.CheckAgentPreload(f.agentPreload))
		}
		if err != nil {
			fmt.Fprintf(stderr, "legion probe-image: %v\n", err)
			return 1
		}
	}
	if f.testPostgres != "" {
		if err := launcher.CheckTestPostgres(f.testPostgres); err != nil {
			fmt.Fprintf(stderr, "legion probe-image: %v\n", err)
			return 1
		}
	}
	var references promptrefs.Names
	if f.roleReferences == "" {
		references = prompts.RoleReferences()
	} else {
		decoded, err := promptrefs.Decode(f.roleReferences)
		if err != nil {
			fmt.Fprintf(stderr, "legion probe-image: --role-references: %v\n", err)
			return 1
		}
		references = decoded
	}
	omp := f.omp
	if omp == "" {
		omp = os.Getenv("LEGION_OMP_PATH")
	}
	if omp == "" {
		fmt.Fprintln(stderr, "legion probe-image: set LEGION_OMP_PATH (or pass --omp) to the OMP executable to probe")
		return 1
	}
	selected, err := shimwire.HarnessSelections(os.Environ())
	if err != nil {
		fmt.Fprintf(stderr, "legion probe-image: %v\n", err)
		return 1
	}
	for _, h := range selected {
		if h.Tool != "omp" {
			continue
		}
		if f.omp != "" {
			fmt.Fprintln(stderr, "legion probe-image: --omp cannot override the selected Oh My Pi release")
			return 1
		}
		omp = "/proc/self/fd/3"
	}
	invocation := shellprefix.Word(omp)
	expected, err := strconv.Atoi(f.contract)
	if !digits.MatchString(f.contract) || err != nil || expected < 1 {
		fmt.Fprintf(stderr, "legion probe-image: --daemon-api-version must be a positive integer (got %q)\n", f.contract)
		return 1
	}
	workDir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "legion probe-image: %v\n", err)
		return 1
	}
	natsUser := ""
	if seed, err := natsauth.Seed("", os.LookupEnv); err != nil {
		fmt.Fprintf(stderr, "legion probe-image: %v\n", err)
		return 1
	} else if seed != "" {
		if natsUser, err = natsauth.PublicKey(seed); err != nil {
			fmt.Fprintf(stderr, "legion probe-image: %v\n", err)
			return 1
		}
	}
	environ := shimwire.WithoutEnv(os.Environ(), shimwire.PreparedHarnessFDVariable)
	if f.podSafety {
		environ = podsafety.Apply(environ)
	}
	if f.providerEnvDir != "" {
		providerEnv, err := shim.ReadProviderEnv(f.providerEnvDir, os.LookupEnv)
		if err != nil {
			fmt.Fprintf(stderr, "legion probe-image: %v\n", err)
			return 1
		}
		for _, pair := range providerEnv {
			name, _, _ := strings.Cut(pair, "=")
			if !shimwire.HarnessLaunchVariable(name) {
				environ = append(environ, pair)
			}
		}
	}
	env := map[string]string{}
	for _, pair := range environ {
		if name, value, ok := strings.Cut(pair, "="); ok {
			env[name] = value
		}
	}
	var ompFile, claudeFile *os.File
	var checkedClients []string
	for _, h := range selected {
		file, err := launcher.OpenProbeClient(ctx, h, environ, stderr)
		if err != nil {
			if ctx.Err() != nil {
				fmt.Fprintln(stderr, bootprobe.NoVerdictLine([]string{"selected client " + h.Tool + ": " + ctx.Err().Error()}))
				return bootprobe.NoVerdictExit
			}
			fmt.Fprintf(stderr, "legion probe-image: check selected client %s: %v\n", h.Tool, err)
			return 1
		}
		defer file.Close()
		switch h.Tool {
		case "omp":
			ompFile = file
		case "claude":
			claudeFile = file
		}
		checkedClients = append(checkedClients, bootprobe.CheckedClient(h.Tool, h.Version, h.SHA256))
	}
	var noVerdict []string
	err = daemon.ProbeImage(ctx, daemon.ImageProbe{
		Omp: invocation, OmpFile: ompFile, Contract: expected, Env: env, WorkDir: workDir, PluginRoot: f.pluginRoot, EnvoyPluginRoot: f.envoyPluginRoot,
		ClaudeRoot: f.claudeRoot, ClaudeCodePin: f.claudeCodePin,
		RoleReferences: references, SkipAgentModels: f.skipAgentModels, BootRun: bootRun,
		Log: slog.New(slog.NewTextHandler(stderr, redact.HandlerOptions(&slog.HandlerOptions{Level: slog.LevelWarn}))),
	})
	switch {
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && errors.Is(err, context.DeadlineExceeded):
		noVerdict = append(noVerdict, "launch probes: "+err.Error())
	case err != nil:
		fmt.Fprintf(stderr, "legion probe-image: %v\n", err)
		return 1
	}
	if f.virtualWorkspace {
		jj := workspaceProcess{environ: environ, newRunner: noReaperRunner}
		tools, err := jj.tools("jj", "git")
		if err != nil {
			err = fmt.Errorf("--virtual-workspace: %w", err)
		} else {
			err = checkVirtualWorkingCopy(ctx, jj.runner(workspace.CommandTimeout, tools), workDir)
		}
		if err == nil {
			err = checkVwsd(ctx, f.vwsdPath)
		}
		switch {
		case err != nil && ctx.Err() != nil:
			noVerdict = append(noVerdict, "virtual workspace: "+err.Error())
			_, _ = fmt.Fprintln(stderr, bootprobe.NoVerdictLine(noVerdict))
			return bootprobe.NoVerdictExit
		case err != nil:
			fmt.Fprintf(stderr, "legion probe-image: %v\n", err)
			return 1
		}
	}
	img := capabilities.Image{
		Launch:        invocation,
		OmpFile:       ompFile,
		ClaudeFile:    claudeFile,
		Env:           environ,
		WorkDir:       workDir,
		ClaudeRoot:    f.claudeRoot,
		ClaudeCodePin: f.claudeCodePin,
		SkipBrowser:   f.skipBrowser,
	}
	lines, err := capabilities.CheckImage(ctx, img)
	for _, line := range lines {
		fmt.Fprintln(stdout, line)
	}
	if err != nil {
		fmt.Fprintf(stderr, "legion probe-image: %v\n", err)
		return 1
	}
	claudeChecked := claudeFile == nil
	for _, line := range lines {
		if line.Name == capabilities.ClaudeCode && line.Status == capabilities.StatusPresent {
			claudeChecked = true
		}
		if line.Status == capabilities.StatusUnanswered {
			noVerdict = append(noVerdict, "capability "+string(line.Name)+": not checked")
		}
	}
	if !claudeChecked && len(noVerdict) == 0 {
		fmt.Fprintln(stderr, "the selected Claude wrapper did not complete its isolated check")
		return 1
	}
	modelFallback, err := capabilities.ReadModelFallback(ctx, img)
	if err != nil {
		fmt.Fprintf(stderr, "legion probe-image: model-fallback not read; the deployment's capability report shows the row open: %v\n", err)
		modelFallback = bootprobe.ModelFallbackUnread
	}
	ompVersion, err := capabilities.ReadOmpVersion(ctx, img)
	switch {
	case err != nil && ctx.Err() != nil:
		noVerdict = append(noVerdict, "omp-version: "+err.Error())
	case err != nil:
		fmt.Fprintf(stderr, "legion probe-image: Oh My Pi's version not read; the OK line says omp-version=%s: %v\n", bootprobe.OmpVersionUnread, err)
		ompVersion = bootprobe.OmpVersionUnread
	}
	for _, h := range selected {
		if h.Tool == "omp" && ctx.Err() == nil {
			if fields := strings.Fields(ompVersion); len(fields) == 0 || fields[0] != h.VersionToken() {
				fmt.Fprintln(stderr, "legion probe-image: the running Oh My Pi version differs from the selected client")
				return 1
			}
		}
	}
	sessionFlags, err := capabilities.ReadOmpSessionFlags(ctx, img)
	switch {
	case err != nil && ctx.Err() != nil:
		noVerdict = append(noVerdict, "omp-session-id: "+err.Error(), "omp-resume-in-cwd: "+err.Error())
	case err != nil:
		sessionFlags = capabilities.OmpSessionFlags{SessionID: bootprobe.OmpFlagUnread, ResumeInCWD: bootprobe.OmpFlagUnread}
		fmt.Fprintf(stderr, "legion probe-image: whether Oh My Pi takes --session-id not read; the OK line says omp-session-id=%s, which a daemon that sets runtime.kubernetes.agent_secrets.exchange_audience refuses: %v\n",
			sessionFlags.SessionID, err)
		fmt.Fprintf(stderr, "legion probe-image: whether Oh My Pi takes --resume-in-cwd not read; the OK line says omp-resume-in-cwd=%s, which a daemon with an Oh My Pi role refuses: %v\n",
			sessionFlags.ResumeInCWD, err)
	}
	if f.virtualWorkspace {
		if err := virtualSessionRefusal(sessionFlags.SessionID); err != nil {
			fmt.Fprintf(stderr, "legion probe-image: %v\n", err)
			return 1
		}
	}
	roleImage := capabilities.Image{Launch: invocation, OmpFile: ompFile, Env: environ, WorkDir: workDir}
	code, overlaysNoVerdict := checkRoleOverlays(ctx, f.roleOverlays, func(value, alone []string) (string, error) {
		overlays := append(capabilities.OverlayEntries(envValue(environ, "PI_CONFIG_FILES")), value...)
		return capabilities.CheckOverlays(ctx, roleImage, overlays, alone)
	}, stderr)
	if code != 0 {
		return code
	}
	noVerdict = append(noVerdict, overlaysNoVerdict...)
	if len(noVerdict) > 0 {
		fmt.Fprintln(stderr, bootprobe.NoVerdictLine(noVerdict))
		return bootprobe.NoVerdictExit
	}
	agentModels := bootprobe.AgentModelsResolved
	if f.skipAgentModels {
		agentModels = bootprobe.AgentModelsSkipped
	}
	checked := bootprobe.CapabilitiesAll
	if f.skipBrowser {
		checked = bootprobe.CapabilitiesBrowserSkipped
	}
	sessionStorage := bootprobe.SessionStorageProbed
	if bootRun {
		sessionStorage = bootprobe.SessionStorageSkipped
	}
	if natsUser != "" {
		fmt.Fprintln(stdout, bootprobe.NATSUserLine(natsUser))
	}
	var marks []string
	if f.virtualWorkspace {
		marks = append(marks, bootprobe.VwsdRunnableMark)
	}
	if len(checkedClients) > 0 {
		marks = append(marks, bootprobe.ClientMark(checkedClients))
	}
	_, _ = fmt.Fprintln(stdout, bootprobe.OKLine(omp, expected, sessionStorage, agentModels, checked, modelFallback, ompVersion, sessionFlags.SessionID, sessionFlags.ResumeInCWD, marks...))
	return 0
}

type roleOverlays struct {
	role  string
	files []string
}

type roleConfigFilesFlag []roleOverlays

func (f *roleConfigFilesFlag) String() string {
	values := make([]string, len(*f))
	for i, entry := range *f {
		values[i] = bootprobe.RoleConfigFilesValue(entry.role, entry.files)
	}
	return strings.Join(values, " ")
}

func (f *roleConfigFilesFlag) Type() string { return "role=files" }

func (f *roleConfigFilesFlag) Set(value string) error {
	role, files, err := bootprobe.ParseRoleConfigFiles(value)
	if err != nil {
		return err
	}
	if !legionclaim.IsRole(legionclaim.Role(role)) && legionclaim.Role(role) != legionclaim.RoleController {
		return fmt.Errorf("%q is not a role", role)
	}
	for _, file := range files {
		if !filepath.IsAbs(file) {
			return fmt.Errorf("%s's overlay %q is not an absolute path", role, file)
		}
	}
	*f = append(*f, roleOverlays{role: role, files: files})
	return nil
}

func envLookup(environ []string, name string) (string, bool) {
	for _, pair := range slices.Backward(environ) {
		if found, v, _ := strings.Cut(pair, "="); found == name {
			return v, true
		}
	}
	return "", false
}

func envValue(environ []string, name string) string {
	value, _ := envLookup(environ, name)
	return value
}

func checkRoleOverlays(ctx context.Context, entries []roleOverlays, check func(value, alone []string) (string, error), stderr io.Writer) (code int, noVerdict []string) {
	reads := capabilities.OverlayReads{}
	for _, entry := range entries {
		unread, first := reads.Unread(entry.files)
		if !first {
			continue
		}
		why, err := check(entry.files, unread)
		if ctx.Err() != nil {
			if why == "" && err != nil {
				why = err.Error()
			}
			if why != "" {
				noVerdict = append(noVerdict, "role overlays: "+entry.role+": "+why)
			}
			continue
		}
		if err != nil {
			fmt.Fprintf(stderr, "legion probe-image: role %s's overlays were read but Oh My Pi did not answer on some of them: %v\n", entry.role, err)
		}
		if why != "" {
			fmt.Fprintln(stderr, bootprobe.RoleOverlaysRefusedLine(entry.role, why))
			return 1, noVerdict
		}
	}
	return 0, noVerdict
}
