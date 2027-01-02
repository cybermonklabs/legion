package workspace

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

const CommandTimeout = 5 * time.Minute

const FetchTimeout = 30 * time.Minute

const (
	CacheStreamLowSpeedBytes = 1 << 20
	CacheStreamLowSpeedTime  = 5 * time.Minute
)

const CloneTimeout = 30 * time.Minute

const CheckoutTimeout = time.Hour

// ProvisionBound is the longest workspace-init's provision of an issue may take: its fetch's
// clocked budget (FetchBudget), its Jujutsu setup (CloneTimeout) and its checkout
// (CheckoutTimeout). The daemon counts it in a launch's bound (sandbox.Runtime.ProvisionBound), and
// a warm pod's launcher stops the provision it runs at adoption once it is spent.
const ProvisionBound = FetchBudget + CloneTimeout + CheckoutTimeout

type Command struct {
	Argv        []string
	Env         []string
	Dir         string
	Stdin       string
	Timeout     time.Duration
	stdoutLimit int64
	readStdout  func(io.Reader) error
	Clone       string
}

var exitedHook atomic.Pointer[func(Command, *os.ProcessState)]

type Result struct {
	Stdout      string
	Stderr      string
	ExitCode    int
	TimedOut    bool
	stdoutBytes []byte
	trace       *gitTrace
}

var errCommandStdoutTooLarge = errors.New("workspace command stdout limit exceeded")

type boundedStdout struct {
	buffer   bytes.Buffer
	limit    int64
	cancel   context.CancelFunc
	tooLarge bool
}

func (b *boundedStdout) Write(p []byte) (int, error) {
	if int64(len(p)) > b.limit-int64(b.buffer.Len()) {
		b.tooLarge = true
		b.cancel()
		return 0, errCommandStdoutTooLarge
	}
	return b.buffer.Write(p)
}

type Runner interface {
	Timeout() time.Duration
	Run(context.Context, Command) (Result, error)
}

type Request struct {
	StateDir         string
	Repo             ghrepo.Repository
	Issue            string
	DefaultBranch    string
	CredentialHelper string
	Source           Source
	Origin           GitOrigin
	Log              func(line string)
	StoreLock        sync.Locker
	CheckoutSlot     func(ctx context.Context) (release func(), err error)
	CheckoutBound    time.Duration
	Steps            Steps
	WorkspaceRoot    string
	Listing          vwsv1.Listing
}

func (r Request) checkoutPlace(ctx context.Context) (func(), error) {
	if r.CheckoutSlot == nil {
		return func() {}, nil
	}
	return r.CheckoutSlot(ctx)
}

func (r Request) checkoutBound() time.Duration {
	if r.CheckoutBound > 0 {
		return r.CheckoutBound
	}
	return CheckoutTimeout
}

type storeLock struct {
	locker sync.Locker
	held   bool
}

func (l *storeLock) lock() {
	if l.locker != nil && !l.held {
		l.locker.Lock()
		l.held = true
	}
}

func (l *storeLock) unlock() {
	if l.locker != nil && l.held {
		l.locker.Unlock()
		l.held = false
	}
}

type Workspace struct {
	Dir           string
	Bookmark      string
	Clone         string
	Repo          ghrepo.Repository
	DefaultBranch string
	TaskCopy      bool
}

var pinnedGitConfig = slices.Concat([][2]string{{"core.hooksPath", "/dev/null"}}, noAutoMaintenance)

var noAutoMaintenance = [][2]string{{"gc.auto", "0"}, {"maintenance.auto", "false"}}

var transportEnvironment = []string{"GIT_ALLOW_PROTOCOL=https"}

type execRunner struct {
	start        procgroup.Starter
	timeout      time.Duration
	tools        map[string]string
	environ      []string
	podGitConfig bool
	enter        func(*syscall.SysProcAttr)
	graceNow     func() time.Time
	log          func(line string)
}

func NewRunner(start procgroup.Starter, timeout time.Duration, tools map[string]string) Runner {
	return execRunner{start: start, timeout: timeout, tools: tools}
}

func NewRunnerIn(start procgroup.Starter, environ []string, timeout time.Duration, tools map[string]string) Runner {
	return execRunner{start: start, timeout: timeout, tools: tools, environ: slices.Clone(environ)}
}

func NewPodRunner(start procgroup.Starter, environ []string, timeout time.Duration, tools map[string]string) Runner {
	return execRunner{start: start, timeout: timeout, tools: tools, environ: slices.Clone(environ), podGitConfig: true}
}

func NewPodRunnerEntering(start procgroup.Starter, timeout time.Duration, tools map[string]string, enter func(*syscall.SysProcAttr)) Runner {
	return execRunner{start: start, timeout: timeout, tools: tools, enter: enter, podGitConfig: true}
}

func (r execRunner) Timeout() time.Duration {
	return r.timeout
}

func (r execRunner) Run(ctx context.Context, command Command) (Result, error) {
	env, err := r.env(command)
	if err != nil {
		return Result{}, err
	}
	if r.podGitConfig {
		env = inGitsOwnWords(command.Argv, env)
	}
	deadline := time.Now().Add(command.Timeout)
	result, err := r.runOnce(ctx, command, env)
	if err != nil || !r.podGitConfig || ctx.Err() != nil {
		return result, err
	}
	bounded, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	line, direct, past := pastUnreachedRoute(command.Argv, result, env, func(args ...string) (string, error) {
		probe, err := r.runOnce(bounded, Command{Argv: slices.Concat([]string{"git"}, args), Dir: command.Dir, Timeout: time.Until(deadline)}, env)
		if err == nil && (probe.TimedOut || probe.ExitCode != 0) {
			err = fmt.Errorf("git config exited %d", probe.ExitCode)
		}
		return probe.Stdout, err
	})
	if command.Timeout = time.Until(deadline); !past || command.Timeout <= 0 {
		return result, nil
	}
	log := r.log
	if log == nil {
		log = func(line string) { fmt.Fprintln(os.Stderr, "workspace: "+line) }
	}
	log(line)
	return r.runOnce(bounded, command, direct)
}

func (r execRunner) runOnce(ctx context.Context, command Command, env []string) (Result, error) {
	if command.Timeout <= 0 {
		return Result{}, fmt.Errorf("workspace command has no timeout: %s", strings.Join(command.Argv, " "))
	}
	bounded, cancelDeadline := context.WithTimeout(ctx, command.Timeout)
	defer cancelDeadline()
	child, killed, err := r.child(bounded, command, env)
	if err != nil {
		return Result{}, err
	}
	traced := traceTransfer(child, command.Argv)
	defer traced.close()
	if command.Stdin != "" {
		child.Stdin = strings.NewReader(command.Stdin)
	}
	var stdout, stderr bytes.Buffer
	var limited *boundedStdout
	var pipe *io.PipeWriter
	var readDone chan error
	switch {
	case command.readStdout != nil:
		reader, writer := io.Pipe()
		pipe, child.Stdout = writer, writer
		readDone = make(chan error, 1)
		go func() {
			err := command.readStdout(reader)
			if err != nil {
				cancelDeadline()
			}
			_ = reader.CloseWithError(err)
			readDone <- err
		}()
	case command.stdoutLimit > 0:
		limited = &boundedStdout{limit: command.stdoutLimit, cancel: cancelDeadline}
		child.Stdout = limited
	default:
		child.Stdout = &stdout
	}
	child.Stderr = &stderr
	err = procgroup.Run(child, r.start)
	if hook := exitedHook.Load(); hook != nil && child.ProcessState != nil {
		(*hook)(command, child.ProcessState)
	}
	result := Result{Stderr: stderr.String(), trace: traced.trace()}
	if pipe != nil {
		_ = pipe.Close()
		if err := <-readDone; err != nil {
			return result, err
		}
	}
	if limited != nil {
		if limited.tooLarge {
			return result, errCommandStdoutTooLarge
		}
		result.stdoutBytes = limited.buffer.Bytes()
	} else {
		result.Stdout = stdout.String()
	}
	result.TimedOut = killed() && errors.Is(bounded.Err(), context.DeadlineExceeded)
	if runErr := procgroup.Err(err); runErr != nil && !result.TimedOut {
		return result, runErr
	}
	result.ExitCode = child.ProcessState.ExitCode()
	return result, nil
}

func (r execRunner) child(ctx context.Context, command Command, env []string) (*exec.Cmd, func() bool, error) {
	if !filepath.IsAbs(command.Dir) {
		return nil, nil, fmt.Errorf("workspace command names no absolute working directory of its own (%q): %s", command.Dir, strings.Join(command.Argv, " "))
	}
	executable, ok := r.tools[command.Argv[0]]
	if !ok {
		return nil, nil, fmt.Errorf("workspace command %s is not a tool the daemon resolved at boot", command.Argv[0])
	}
	args := command.Argv[1:]
	if command.Argv[0] == "jj" {
		root := jjWorkspaceRoot(command)
		if root == "" {
			if err := refuseEnclosingWorkspace(command.Dir); err != nil {
				return nil, nil, err
			}
		}
		guarded, err := guardWorkspace(root, command.Clone, true)
		if err != nil {
			return nil, nil, err
		}
		if err := disarmLegacyConfig(guarded.jjDir, guarded.repo); err != nil {
			return nil, nil, err
		}
		git, ok := r.tools["git"]
		if !ok {
			return nil, nil, errors.New("workspace command jj needs the git the daemon resolved at boot")
		}
		args = append([]string{"--config=git.executable-path=" + TOMLString(git)}, args...)
	}
	child := exec.CommandContext(ctx, executable, args...)
	child.Dir = command.Dir
	child.Env = env
	graceNow := r.graceNow
	if graceNow == nil {
		graceNow = time.Now
	}
	killed := procgroup.ConfigureOn(child, graceNow)
	if r.enter != nil {
		r.enter(child.SysProcAttr)
	}
	return child, killed, nil
}

func (r execRunner) env(command Command) ([]string, error) {
	environ := r.environ
	if environ == nil {
		environ = os.Environ()
	}
	base := merge(runtime.WithoutNATSSeeds(environ), transportEnvironment)
	if !r.podGitConfig {
		base = slices.DeleteFunc(base, isGitConfigPair)
	}
	env, err := mergeGitConfigEnvironment(base, command.Env)
	if err != nil {
		return nil, err
	}
	return pinGitConfig(without(env, "GIT_CONFIG_PARAMETERS"))
}

type guardedWorkspace struct {
	jjDir string
	repo  string
}

type workspaceLayoutError struct{ error }

func (e workspaceLayoutError) Unwrap() error { return e.error }

func guardWorkspace(root, clone string, requireJJ bool) (guardedWorkspace, error) {
	if root == "" {
		return guardedWorkspace{}, nil
	}
	for _, dir := range []string{root, clone} {
		if err := refuseSymlinkedLayout(root, dir); err != nil {
			return guardedWorkspace{}, workspaceLayoutError{err}
		}
	}
	if !requireJJ {
		return guardedWorkspace{}, nil
	}
	jjDir := filepath.Join(root, ".jj")
	info, err := os.Lstat(jjDir)
	if errors.Is(err, fs.ErrNotExist) && clone == "" {
		return guardedWorkspace{}, nil
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return guardedWorkspace{}, workspaceLayoutError{fmt.Errorf("refusing to run jj in %s: it has no .jj of its own, which a workspace of the shared clone %s always has", root, clone)}
	case err != nil || !info.IsDir():
		return guardedWorkspace{}, workspaceLayoutError{fmt.Errorf("refusing to run jj in %s: its .jj is not a real directory (%v)", root, describeEntry(info, err))}
	}
	repo, err := sharedRepository(jjDir, clone)
	if err != nil {
		return guardedWorkspace{}, workspaceLayoutError{err}
	}
	return guardedWorkspace{jjDir: jjDir, repo: repo}, nil
}

func disarmLegacyConfig(jjDir, repo string) error {
	if jjDir == "" {
		return nil
	}
	legacy := map[string][2]string{
		jjDir: {"workspace-config-id", "workspace-config.toml"},
		repo:  {"config-id", "config.toml"},
	}
	for dir, names := range legacy {
		if _, err := os.Stat(filepath.Join(dir, names[0])); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		file := filepath.Join(dir, names[1])
		if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s, which jj would migrate into the configuration it reads: %w", file, err)
		}
	}
	return nil
}

func GuardJJ(dir string) error {
	located, err := layoutWorkspace(dir)
	if err != nil {
		return fmt.Errorf("refusing to run jj in %s: %w", dir, err)
	}
	guarded, err := guardWorkspace(located.Dir, located.Clone, true)
	if err != nil {
		return err
	}
	return disarmLegacyConfig(guarded.jjDir, guarded.repo)
}

func refuseSymlinkedLayout(root, dir string) error {
	for range layoutDepth {
		if dir == "" || dir == filepath.Dir(dir) {
			return nil
		}
		info, err := os.Lstat(dir)
		switch {
		case err == nil && info.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("refusing workspace operation in %s: %s is a symlink, and no directory of the workspace layout below the state directory is one", root, dir)
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("refusing workspace operation in %s: %w", root, err)
		}
		dir = filepath.Dir(dir)
	}
	return nil
}

func refuseEnclosingWorkspace(dir string) error {
	resolved, err := resolvedPath(dir)
	if err != nil {
		return fmt.Errorf("refusing to run jj in %s: resolve it as the child would stand in it: %w", dir, err)
	}
	named := dir
	if resolved != dir {
		named = dir + ", which resolves to " + resolved
	}
	for above := resolved; ; {
		enclosing := filepath.Join(above, ".jj")
		switch info, err := os.Stat(enclosing); {
		case err == nil && info.IsDir():
			return fmt.Errorf("refusing to run jj in %s: %s is a Jujutsu repository, and this jj command creates a repository of its own and reads that one's configuration as well, and when it still holds a legacy .jj/repo/config.toml, migrates it, moving the file into the config home and writing a config-id beside where it was, so the run writes that repository too; the directory the daemon provisions under must sit inside no Jujutsu repository — under `runtime: tmux` it is legion.yaml's state_dir, which a relative value resolves against the configuration file's own directory, so a legion.yaml kept inside a checkout puts the shared clone under that checkout's .jj", named, enclosing)
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("refusing to run jj in %s: read %s: %w", dir, enclosing, err)
		}
		parent := filepath.Dir(above)
		if parent == above {
			return nil
		}
		above = parent
	}
}

func sharedRepository(jjDir, clone string) (string, error) {
	own := filepath.Join(jjDir, "repo")
	if clone != "" {
		cloneJJ := filepath.Join(clone, ".jj")
		if info, err := os.Lstat(cloneJJ); err != nil || !info.IsDir() {
			return "", fmt.Errorf("refusing to run jj in %s: %s is not the shared clone's own .jj directory (%v)", filepath.Dir(jjDir), cloneJJ, describeEntry(info, err))
		}
		own = filepath.Join(cloneJJ, "repo")
	}
	ownInfo, err := os.Lstat(own)
	if err != nil || !ownInfo.IsDir() {
		return "", fmt.Errorf("refusing to run jj in %s: %s is not the shared clone's own repository directory (%v)", filepath.Dir(jjDir), own, describeEntry(ownInfo, err))
	}
	if clone == "" {
		return own, nil
	}
	expected, err := filepath.EvalSymlinks(own)
	if err != nil {
		return "", fmt.Errorf("refusing to run jj in %s: resolve the shared clone's %s: %w", filepath.Dir(jjDir), own, err)
	}
	target, err := workspaceRepository(jjDir)
	if err != nil {
		return "", fmt.Errorf("refusing to run jj in %s: read its .jj/repo: %w", filepath.Dir(jjDir), err)
	}
	if opened, err := os.Stat(target); err != nil || !os.SameFile(opened, ownInfo) {
		named := target
		if resolved, err := filepath.EvalSymlinks(target); err == nil {
			named = resolved
		}
		return "", fmt.Errorf("refusing to run jj in %s: its .jj/repo names %q, not the shared clone's %s", filepath.Dir(jjDir), named, expected)
	}
	return expected, nil
}

func workspaceRepository(jjDir string) (string, error) {
	repo := filepath.Join(jjDir, "repo")
	info, err := os.Stat(repo)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return repo, nil
	}
	pointer, err := readGitdir(repo)
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(pointer) {
		return pointer, nil
	}
	return jjDir + string(filepath.Separator) + pointer, nil
}

func describeEntry(info fs.FileInfo, err error) string {
	switch {
	case err != nil:
		return err.Error()
	case info.Mode()&fs.ModeSymlink != 0:
		return "a symlink"
	default:
		return "not a directory"
	}
}

func jjWorkspaceRoot(command Command) string {
	root := ""
	for i, arg := range command.Argv {
		switch {
		case (arg == "-R" || arg == "--repository") && i+1 < len(command.Argv):
			root = command.Argv[i+1]
		case strings.HasPrefix(arg, "--repository="):
			root = strings.TrimPrefix(arg, "--repository=")
		}
	}
	return root
}

func merge(base, overrides []string) []string {
	environment := append([]string(nil), base...)
	positions := make(map[string]int, len(environment))
	for index, entry := range environment {
		positions[environmentKey(entry)] = index
	}
	for _, entry := range overrides {
		key := environmentKey(entry)
		if index, found := positions[key]; found {
			environment[index] = entry
			continue
		}
		positions[key] = len(environment)
		environment = append(environment, entry)
	}
	return environment
}

func without(environment []string, key string) []string {
	return slices.DeleteFunc(environment, func(entry string) bool { return environmentKey(entry) == key })
}

const PodGitIncludesEnv = "LEGION_POD_GIT_INCLUDES"

func RoleGitEnvironment(container, launch []string) ([]string, error) {
	count, err := gitConfigCount(container)
	if err != nil {
		return nil, err
	}
	pairs, err := readGitConfigPairs(container, count)
	if err != nil {
		return nil, err
	}
	env, err := mergeGitConfigEnvironment(container, launch)
	if err != nil {
		return nil, err
	}
	env = without(env, PodGitIncludesEnv)
	var includes []string
	for _, pair := range pairs {
		if strings.EqualFold(pair[0], "include.path") {
			includes = append(includes, pair[1])
		}
	}
	if len(includes) != 0 {
		marker, err := json.Marshal(includes)
		if err != nil {
			return nil, err
		}
		env = append(env, PodGitIncludesEnv+"="+string(marker))
	}
	return env, nil
}

// GitPushEnvironment is env without the git includes that the pod's container named
// (PodGitIncludesEnv) and without that list. It does not change env.
func GitPushEnvironment(env []string) ([]string, error) {
	var marker string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, PodGitIncludesEnv+"="); ok {
			marker = value
		}
	}
	if marker == "" {
		return env, nil
	}
	var includes []string
	if err := json.Unmarshal([]byte(marker), &includes); err != nil {
		return nil, errors.New("invalid pod Git include list")
	}
	direct, _, err := withoutIncludes(env, includes)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(direct, func(entry string) bool { return strings.HasPrefix(entry, PodGitIncludesEnv+"=") }), nil
}

func withoutIncludes(env, files []string) (direct, leftOut []string, err error) {
	count, err := gitConfigCount(env)
	if err != nil {
		return nil, nil, err
	}
	pairs, err := readGitConfigPairs(env, count)
	if err != nil {
		return nil, nil, err
	}
	home := environValue(env, "HOME")
	kept := slices.DeleteFunc(slices.Clone(pairs), func(pair [2]string) bool {
		if !strings.EqualFold(pair[0], "include.path") || !slices.ContainsFunc(files, func(file string) bool { return sameConfigFile(pair[1], file, home) }) {
			return false
		}
		if !slices.Contains(leftOut, pair[1]) {
			leftOut = append(leftOut, pair[1])
		}
		return true
	})
	base := slices.DeleteFunc(slices.Clone(env), isGitConfigPair)
	return appendGitConfig(base, 0, kept), leftOut, nil
}

func sameConfigFile(include, file, home string) bool {
	if include == file {
		return true
	}
	include, file = expandHome(include, home), expandHome(file, home)
	if include == file {
		return true
	}
	included, err := os.Stat(include)
	if err != nil {
		return false
	}
	named, err := os.Stat(file)
	return err == nil && os.SameFile(included, named)
}

func expandHome(path, home string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok && home != "" {
		return home + "/" + rest
	}
	return path
}

func environValue(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], key+"="); ok {
			return value
		}
	}
	return ""
}

var rewriteProbe = []string{"config", "--show-origin", "-z", "--get-regexp", `^url\..*\.insteadof$`}

func rewritesTo(out string, hosts []string) []string {
	var files []string
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		file, fromFile := strings.CutPrefix(fields[i], "file:")
		key, _, _ := strings.Cut(fields[i+1], "\n")
		base, rewrite := strings.CutPrefix(key, "url.")
		base, insteadOf := strings.CutSuffix(base, ".insteadof")
		to, err := url.Parse(base)
		if !fromFile || !rewrite || !insteadOf || err != nil || to.Hostname() == "" || slices.Contains(files, file) {
			continue
		}
		if slices.ContainsFunc(hosts, func(host string) bool { return strings.EqualFold(host, to.Hostname()) }) {
			files = append(files, file)
		}
	}
	return files
}

type unreachedEndpoint struct{ host, port string }

var (
	accessReport    = regexp.MustCompile(`^fatal: unable to access '.*?': (.*)`)
	unreachedReport = regexp.MustCompile(`^(?:Failed to connect to (\S+) port (\d+) after \d+ ms: |Could not resolve host: (\S+))`)
)

func gitsAccessReport(stderr string) (curl string, ok bool) {
	for line := range strings.SplitSeq(stderr, "\n") {
		for part := range strings.SplitSeq(line, "\r") {
			if strings.HasPrefix(part, "remote:") {
				return "", false
			}
			if strings.HasPrefix(part, "fatal: ") {
				report := accessReport.FindStringSubmatch(part)
				if report == nil {
					return "", false
				}
				return report[1], true
			}
		}
	}
	return "", false
}

func gitsAccess(result Result) (curl string, ok bool) {
	if result.trace != nil {
		report := result.trace.report(result.Stderr)
		return report.cause, report.accessed
	}
	return gitsAccessReport(result.Stderr)
}

func unreachedEndpointIn(result Result) (unreachedEndpoint, bool) {
	curl, ok := gitsAccess(result)
	match := unreachedReport.FindStringSubmatch(curl)
	if !ok || match == nil {
		return unreachedEndpoint{}, false
	}
	return unreachedEndpoint{host: match[1] + match[3], port: match[2]}, true
}

var transferValueOptions = map[string][]string{
	"git fetch": {"--depth", "--deepen", "--shallow-since", "--shallow-exclude", "--negotiation-tip", "--upload-pack", "-o", "--server-option",
		"--refmap", "--recurse-submodules-default", "--submodule-prefix", "-j", "--jobs", "--filter"},
	"git ls-remote": {"--upload-pack", "--exec", "--sort", "-o", "--server-option"},
	"git clone": {"-o", "--origin", "-b", "--branch", "--revision", "-u", "--upload-pack", "--reference", "--reference-if-able", "--separate-git-dir",
		"--depth", "--shallow-since", "--shallow-exclude", "-c", "--config", "--filter", "--template", "--server-option", "-j", "--jobs",
		"--bundle-uri", "--ref-format"},
	"jj git clone": {"--remote", "--depth", "-b", "--branch", "-t", "--tag", "--object-hash", "--fetch-tags", "-R", "--repository", "--at-operation",
		"--at-op", "--color", "--config", "--config-toml", "--config-file"},
}

func sourceOperand(transfer string, args []string) string {
	takesValue, ok := transferValueOptions[transfer]
	for at := 0; ok && at < len(args); at++ {
		arg := args[at]
		switch {
		case arg == "--":
			if at+1 < len(args) {
				return args[at+1]
			}
			return ""
		case strings.HasPrefix(arg, "--"):
			if strings.Contains(arg, "=") {
				continue
			}
			if slices.Contains(takesValue, arg) {
				at++
				continue
			}
			if slices.ContainsFunc(takesValue, func(option string) bool { return strings.HasPrefix(option, arg) }) {
				return ""
			}
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			for short := 1; short < len(arg); short++ {
				if slices.Contains(takesValue, "-"+arg[short:short+1]) {
					if short == len(arg)-1 {
						at++
					}
					break
				}
			}
		default:
			return arg
		}
	}
	return ""
}

func namesUnreached(source string, unreached unreachedEndpoint) bool {
	to, err := url.Parse(source)
	if err != nil || to.Scheme != "https" && to.Scheme != "http" || !strings.EqualFold(to.Hostname(), unreached.host) {
		return false
	}
	return unreached.port == "" || unreached.port == cmp.Or(to.Port(), map[string]string{"https": "443", "http": "80"}[to.Scheme])
}

func inGitsOwnWords(argv, env []string) []string {
	if _, _, ok := gitTransfer(argv); ok {
		return merge(env, []string{"LC_ALL=C"})
	}
	return env
}

func pastUnreachedRoute(argv []string, result Result, env []string, ask func(args ...string) (string, error)) (line string, direct []string, ok bool) {
	transfer, args, isTransfer := gitTransfer(argv)
	if !isTransfer || result.TimedOut || result.ExitCode == 0 {
		return "", nil, false
	}
	unreached, found := unreachedEndpointIn(result)
	if !found || namesUnreached(sourceOperand(transfer, args), unreached) {
		return "", nil, false
	}
	rewrites, err := ask(rewriteProbe...)
	if err != nil {
		return "", nil, false
	}
	hosts := []string{unreached.host}
	direct, routes, err := withoutIncludes(env, rewritesTo(rewrites, hosts))
	if err != nil || len(routes) == 0 {
		return "", nil, false
	}
	return pastRouteLine(transfer, hosts), direct, true
}

func pastRouteLine(transfer string, hosts []string) string {
	return transfer + " could not reach " + strings.Join(hosts, ", ") + "; running it again at once without the include that routes to it"
}

// RunPastUnreachedRoutes is runIn(env), except that a git transfer runs with LC_ALL=C, so that git
// reports a failure in its own words, and a transfer that could not reach a host that an include of
// env sends a URL to runs once more at once, through runIn, in env without that include, as a pod
// runner runs it. git is the git that names the include, and log takes the line written before the
// second run.
func RunPastUnreachedRoutes(log func(string), git string, env []string, runIn func(env []string) func(args ...string) (string, error)) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		env := inGitsOwnWords(args, env)
		run := runIn(env)
		out, err := run(args...)
		if err == nil {
			return out, nil
		}
		line, direct, past := pastUnreachedRoute(args, exitOf(err), env, func(probe ...string) (string, error) {
			return run(slices.Concat([]string{git}, probe)...)
		})
		if !past {
			return out, err
		}
		log(line)
		return runIn(direct)(args...)
	}
}

func gitTransfer(argv []string) (transfer string, rest []string, ok bool) {
	if len(argv) == 0 {
		return "", nil, false
	}
	args := argv[1:]
	switch filepath.Base(argv[0]) {
	case "git":
		if at := GitSubcommand(args); at >= 0 && slices.Contains([]string{"fetch", "clone", "ls-remote"}, args[at]) {
			return "git " + args[at], args[at+1:], true
		}
	case "jj":
		if at := JJCommandWord(args); at >= 0 && args[at] == "git" {
			words := args[at+1:]
			if sub := JJCommandWord(words); sub >= 0 && slices.Contains([]string{"fetch", "clone"}, words[sub]) {
				return "jj git " + words[sub], words[sub+1:], true
			}
		}
	}
	return "", nil, false
}

// GitSubcommand is the index in args, git's arguments, of its subcommand, past git's own options
// and their values, or -1 where git runs none: for help, its version or one of its paths.
func GitSubcommand(args []string) int {
	value := false
	for i, arg := range args {
		switch {
		case value:
			value = false
		case slices.Contains([]string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--attr-source", "--shallow-file"}, arg):
			value = true
		case slices.Contains([]string{"--help", "-h", "--version", "-v", "--html-path", "--man-path", "--info-path"}, arg),
			strings.HasPrefix(arg, "--exec-path") && !strings.HasPrefix(arg, "--exec-path="):
			return -1
		case !strings.HasPrefix(arg, "-"):
			return i
		}
	}
	return -1
}

// JJWordValues are jj's global options that take a value, as the next argument or after = or, for
// a short one, joined to it.
var JJWordValues = []string{"-R", "--repository", "--at-operation", "--at-op", "--color", "--config", "--config-file"}

var jjWordFlags = []string{"--ignore-working-copy", "--no-integrate-operation", "--ignore-immutable", "--debug", "--quiet", "--no-pager"}

// JJCommandWord is the index in args, jj's arguments, of its first command word, past jj's global
// options and their values, or -1 where an option jj takes no further word for comes first.
func JJCommandWord(args []string) int {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if _, offset, ok := JJOption(arg, JJWordValues); ok {
			if offset < 0 {
				i++
			}
			continue
		}
		switch {
		case slices.Contains(jjWordFlags, arg), arg == "--", JJHelpWord(arg):
		case len(arg) > 1 && arg[0] == '-':
			return -1
		default:
			return i
		}
	}
	return -1
}

// JJHelpWord says whether arg asks jj for its help or its version.
func JJHelpWord(arg string) bool {
	return arg == "--help" || arg == "--version" || strings.HasPrefix(arg, "-h") || strings.HasPrefix(arg, "-V")
}

// JJOption is the option of values that arg is, and where its value starts in arg: -1 where the
// value is the next argument.
func JJOption(arg string, values []string) (name string, offset int, ok bool) {
	for _, value := range values {
		switch {
		case arg == value:
			return value, -1, true
		case strings.HasPrefix(value, "--"):
			if strings.HasPrefix(arg, value+"=") {
				return value, len(value) + 1, true
			}
		case strings.HasPrefix(arg, value):
			if arg[len(value)] == '=' {
				return value, len(value) + 1, true
			}
			return value, len(value), true
		}
	}
	return "", 0, false
}

func mergeGitConfigEnvironment(base, command []string) ([]string, error) {
	count, err := gitConfigCount(command)
	if err != nil {
		return nil, err
	}
	if count == 0 {
		if slices.ContainsFunc(command, isGitConfigPair) {
			command = slices.DeleteFunc(slices.Clone(command), isGitConfigPair)
		}
		return merge(base, command), nil
	}
	inheritedCount, err := gitConfigCount(base)
	if err != nil {
		return nil, err
	}
	own, err := readGitConfigPairs(command, count)
	if err != nil {
		return nil, err
	}
	inherited, err := readGitConfigPairs(base, inheritedCount)
	if err != nil {
		return nil, err
	}
	pairs := make([][2]string, 0, inheritedCount+count)
	if own[0] == [2]string{"credential.helper", ""} {
		pairs = append(pairs, own[0])
		own = own[1:]
	}
	pairs = append(pairs, inherited...)
	pairs = append(pairs, own...)
	env := slices.DeleteFunc(merge(base, command), isGitConfigPair)
	return appendGitConfig(env, 0, pairs), nil
}

func isGitConfigPair(entry string) bool {
	return strings.HasPrefix(entry, "GIT_CONFIG_COUNT=") || strings.HasPrefix(entry, "GIT_CONFIG_KEY_") || strings.HasPrefix(entry, "GIT_CONFIG_VALUE_")
}

func readGitConfigPairs(environment []string, count int) ([][2]string, error) {
	if count == 0 {
		return nil, nil
	}
	if count > len(environment)/2 {
		return nil, errors.New("GIT_CONFIG_COUNT names more pairs than the environment holds")
	}
	values := make(map[string]string, 2*count)
	for _, entry := range environment {
		if isGitConfigPair(entry) {
			key, value, _ := strings.Cut(entry, "=")
			values[key] = value
		}
	}
	pairs := make([][2]string, count)
	for i := range pairs {
		index := strconv.Itoa(i)
		key, hasKey := values["GIT_CONFIG_KEY_"+index]
		value, hasValue := values["GIT_CONFIG_VALUE_"+index]
		if !hasKey || !hasValue {
			return nil, fmt.Errorf("git configuration pair %d is incomplete", i)
		}
		pairs[i] = [2]string{key, value}
	}
	return pairs, nil
}

func pinGitConfig(environment []string) ([]string, error) {
	count, err := gitConfigCount(environment)
	if err != nil {
		return nil, err
	}
	return appendGitConfig(environment, count, pinnedGitConfig), nil
}

func gitConfigCount(environment []string) (int, error) {
	count := 0
	for _, entry := range environment {
		if value, ok := strings.CutPrefix(entry, "GIT_CONFIG_COUNT="); ok {
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 0 || parsed > len(environment)/2 {
				return 0, errors.New("GIT_CONFIG_COUNT does not name a valid number of configuration pairs")
			}
			count = parsed
		}
	}
	return count, nil
}

func appendGitConfig(environment []string, count int, pairs [][2]string) []string {
	overrides := make([]string, 1, 1+2*len(pairs))
	overrides[0] = "GIT_CONFIG_COUNT=" + strconv.Itoa(count+len(pairs))
	for offset, pair := range pairs {
		index := strconv.Itoa(count + offset)
		overrides = append(overrides, "GIT_CONFIG_KEY_"+index+"="+pair[0], "GIT_CONFIG_VALUE_"+index+"="+pair[1])
	}
	return merge(environment, overrides)
}

func environmentKey(entry string) string {
	key, _, _ := strings.Cut(entry, "=")
	return key
}

func TOMLString(value string) string {
	var quoted strings.Builder
	quoted.Grow(len(value) + 2)
	quoted.WriteByte('"')
	for i := range len(value) {
		switch b := value[i]; {
		case b == '"' || b == '\\':
			quoted.WriteByte('\\')
			quoted.WriteByte(b)
		case b < 0x20 || b == 0x7f:
			fmt.Fprintf(&quoted, `\u%04X`, b)
		default:
			quoted.WriteByte(b)
		}
	}
	quoted.WriteByte('"')
	return quoted.String()
}

func jjString(name string) string { return TOMLString(name) }

func runCommand(ctx context.Context, run Runner, argv []string, env []string, dir string) (Result, error) {
	if run == nil {
		return Result{}, errors.New("workspace runner is required")
	}
	return runCommandTimeout(ctx, run, argv, env, dir, run.Timeout())
}

func runCommandTimeout(ctx context.Context, run Runner, argv []string, env []string, dir string, timeout time.Duration) (Result, error) {
	if run == nil {
		return Result{}, errors.New("workspace runner is required")
	}
	if timeout <= 0 {
		return Result{}, errors.New("workspace runner timeout must be positive")
	}
	return run.Run(ctx, Command{Argv: argv, Env: env, Dir: dir, Timeout: timeout})
}

func RunChecked(ctx context.Context, run Runner, argv []string, env []string, dir string) (Result, error) {
	result, err := runCommand(ctx, run, argv, env, dir)
	return checkedResult(argv, result, err)
}

func RunCheckedIn(ctx context.Context, run Runner, ws Workspace, argv []string) (Result, error) {
	if run == nil {
		return Result{}, errors.New("workspace runner is required")
	}
	return runCheckedInWithin(ctx, run, ws, run.Timeout(), argv)
}

func runCheckedInWithin(ctx context.Context, run Runner, ws Workspace, timeout time.Duration, argv []string) (Result, error) {
	if run == nil {
		return Result{}, errors.New("workspace runner is required")
	}
	if ws.Dir == "" {
		return Result{}, errors.New("workspace directory is required")
	}
	if ws.Clone == "" {
		return Result{}, errors.New("workspace clone directory is required")
	}
	argv = append(slices.Clip(argv), "-R", ws.Dir)
	result, err := run.Run(ctx, Command{Argv: argv, Dir: ws.Dir, Clone: ws.Clone, Timeout: timeout})
	return checkedResult(argv, result, err)
}

func checkedResult(argv []string, result Result, err error) (Result, error) {
	if err := answered(argv, result, err); err != nil {
		return Result{}, err
	}
	if result.ExitCode != 0 {
		return Result{}, commandFailure(argv, result)
	}
	return result, nil
}

func answered(argv []string, result Result, err error) error {
	if err != nil {
		return runFailure(argv, result, err)
	}
	if result.TimedOut {
		return commandFailure(argv, result)
	}
	return nil
}

func runFailure(argv []string, result Result, err error) error {
	return fmt.Errorf("run %s: %w", strings.Join(argv, " "), procgroup.Said(err, result.Stderr))
}

type workspaceCommandExit struct{ error }

func (e workspaceCommandExit) Unwrap() error { return e.error }

func commandFailure(argv []string, result Result) error {
	command := strings.Join(argv, " ")
	if result.TimedOut {
		return fmt.Errorf("command timed out: %s\n%s", command, strings.TrimSpace(result.Stderr))
	}
	return workspaceCommandExit{fmt.Errorf("command failed (exit %d): %s\n%s", result.ExitCode, command, strings.TrimSpace(result.Stderr))}
}

func onClone(cloneDir string, args ...string) ([]string, error) {
	if cloneDir == "" {
		return nil, errors.New("workspace clone directory is required")
	}
	return append(append([]string{"jj"}, args...), "--ignore-working-copy", "--color=never", "-R", cloneDir), nil
}

func runCheckedOnClone(ctx context.Context, run Runner, cloneDir string, args ...string) (Result, error) {
	argv, err := onClone(cloneDir, args...)
	if err != nil {
		return Result{}, err
	}
	return RunChecked(ctx, run, argv, nil, cloneDir)
}

func ensureFetchConfiguration(ctx context.Context, run Runner, cloneDir string, source remote) error {
	source.steps().Begin("jj-configuration")
	setting, err := runCheckedOnClone(ctx, run, cloneDir, "config", "get", "git.abandon-unreachable-commits")
	if err != nil {
		return err
	}
	if strings.TrimSpace(setting.Stdout) != "false" {
		if _, err := runCheckedOnClone(ctx, run, cloneDir, "config", "set", "--repo", "git.abandon-unreachable-commits", "false"); err != nil {
			return err
		}
	}
	if source.issue != nil {
		if _, err := runCheckedOnClone(ctx, run, cloneDir, "config", "set", "--repo", "remotes.origin.fetch-tags", "~*"); err != nil {
			return err
		}
		if source.issue.fetched {
			return nil
		}
		bytes, refs, defaults, err := fetchIssuePod(ctx, run, cloneDir, source, false, 0)
		if err != nil {
			return err
		}
		source.steps().Begin("jj-import")
		if _, err := runCheckedOnClone(ctx, run, cloneDir, "git", "import"); err != nil {
			return err
		}
		source.steps().Begin("jj-track")
		for _, branch := range defaults {
			if _, err := runCheckedOnClone(ctx, run, cloneDir, "bookmark", "track", originRow(branch)); err != nil {
				return err
			}
		}
		source.issue.log(fmt.Sprintf("the clone holds %s already: %s bytes from GitHub for the delta (%s)",
			source.issue.repository, groupedBytes(bytes), refCount(refs)))
		return nil
	}
	fetch := []string{"git", "fetch"}
	for _, branch := range source.branches {
		fetch = append(fetch, "--branch", exactName(branch))
	}
	argv, err := onClone(cloneDir, fetch...)
	if err != nil {
		return err
	}
	result, runErr := runCommand(ctx, run, argv, source.env, cloneDir)
	result.Stderr = source.scrub(result.Stderr)
	_, err = checkedResult(argv, result, runErr)
	return err
}

const GitHubCredentialHelper = "!legion git-credential"

var gitHubCredentialPairs = [][2]string{
	{"credential.https://github.com.helper", ""},
	{"credential.https://github.com.helper", GitHubCredentialHelper},
	{"credential.https://github.com.useHttpPath", "true"},
}

func GitHubCredentialPairs() [][2]string { return slices.Clone(gitHubCredentialPairs) }

func ConfigureRepositoryCredential(ctx context.Context, run Runner, cloneDir string) (bool, error) {
	gitDir := cloneDir + "/.git"
	current := true
	for _, check := range []struct{ key, want string }{
		{"credential.helper", GitHubCredentialHelper},
		{"credential.https://github.com.helper", GitHubCredentialHelper},
		{"credential.useHttpPath", "true"},
	} {
		argv := []string{"git", "--git-dir=" + gitDir, "config", "--get-all", check.key}
		result, err := runCommand(ctx, run, argv, nil, cloneDir)
		if err := answered(argv, result, err); err != nil {
			return false, fmt.Errorf("read the shared clone's %s: %w", check.key, err)
		}
		values := strings.Split(strings.TrimRight(result.Stdout, "\n"), "\n")
		if result.ExitCode != 0 || values[len(values)-1] != check.want {
			current = false
		}
	}
	if current {
		return false, nil
	}
	return true, configureRepositoryCredential(ctx, run, cloneDir, GitHubCredentialHelper)
}

func configureRepositoryCredential(ctx context.Context, run Runner, cloneDir, credentialHelper string) error {
	gitDir := cloneDir + "/.git"
	for _, argv := range [][]string{
		{"git", "--git-dir=" + gitDir, "config", "--replace-all", "credential.helper", ""},
		{"git", "--git-dir=" + gitDir, "config", "--add", "credential.helper", credentialHelper},
		{"git", "--git-dir=" + gitDir, "config", "--replace-all", "credential.https://github.com.helper", ""},
		{"git", "--git-dir=" + gitDir, "config", "--add", "credential.https://github.com.helper", credentialHelper},
		{"git", "--git-dir=" + gitDir, "config", "credential.interactive", "false"},
		{"git", "--git-dir=" + gitDir, "config", "credential.useHttpPath", "true"},
	} {
		if _, err := RunChecked(ctx, run, argv, nil, cloneDir); err != nil {
			return err
		}
	}
	return nil
}

func configureCloneReads(ctx context.Context, run Runner, cloneDir string) error {
	argv := []string{"git", "--git-dir=" + cloneDir + "/.git", "config", "core.warnAmbiguousRefs", "false"}
	_, err := RunChecked(ctx, run, argv, nil, cloneDir)
	return err
}

const agentMaintenanceMigration = "legion.agentMaintenanceMigration"

var ErrAgentMaintenanceMigration = errors.New("agent Git maintenance migration did not finish")

func restoreAgentMaintenance(ctx context.Context, run Runner, workspace Workspace, previousDirs ...string) error {
	cloneDir := workspace.Clone
	gitDir := filepath.Join(cloneDir, ".git")
	config := func(location []string, absent int, args ...string) (string, error) {
		command := slices.Concat([]string{"git", "--git-dir=" + gitDir, "config", "--no-includes"}, location, args)
		result, err := runCommand(ctx, run, command, nil, cloneDir)
		if err := answered(command, result, err); err != nil {
			return "", err
		}
		switch result.ExitCode {
		case 0:
			return result.Stdout, nil
		case absent:
			return "", nil
		default:
			return "", commandFailure(command, result)
		}
	}
	state, err := config([]string{"--local"}, 1, "--null", "--get-all", agentMaintenanceMigration)
	if err != nil || state != "" {
		return err
	}

	path := filepath.Join(gitDir, "config")
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("cannot record agent maintenance decision in non-regular config %s", path)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	staged, err := os.CreateTemp(gitDir, "config-agent-maintenance-")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	_, writeErr := staged.Write(original)
	if err := errors.Join(writeErr, staged.Close()); err != nil {
		return err
	}
	location := []string{"--file", staged.Name()}
	read := func(key string) (string, error) {
		return config(location, 1, "--null", "--get-all", key)
	}
	if state, err := read(agentMaintenanceMigration); err != nil || state != "" {
		return err
	}

	legacy := workspace.Bookmark != ""
	for _, setting := range noAutoMaintenance {
		if !legacy {
			break
		}
		value, err := read(setting[0])
		if err != nil {
			return err
		}
		legacy = value == setting[1]+"\x00"
	}
	// Both provisioners install this issue's narrow refspec in the clone before the
	// old writer ran. The clone retains it when a workspace is reset or falls back.
	if legacy {
		fetch, err := read("remote.origin.fetch")
		if err != nil {
			return err
		}
		defaultRef, issueRefs, _ := strings.Cut(fetch, "\x00")
		defaultBranch, _, _ := strings.Cut(strings.TrimPrefix(defaultRef, "+refs/heads/"), ":")
		tagOpt, err := read("remote.origin.tagOpt")
		if err != nil {
			return err
		}
		configured, err := read("core.warnAmbiguousRefs")
		if err != nil {
			return err
		}
		refspecs := strings.Join(issuePodRefspecs(defaultBranch, workspace.Bookmark), "\x00") + "\x00"
		beforeKept := strings.Join(issuePodRefspecsBeforeKept(defaultBranch, workspace.Bookmark), "\x00") + "\x00"
		configuredByLegion := defaultBranch != "" && !strings.Contains(defaultBranch, "*") &&
			tagOpt == "--no-tags\x00" && configured == "false\x00"
		legacy = configuredByLegion && (fetch == refspecs || fetch == beforeKept)
		partial := configuredByLegion && !legacy && strings.HasPrefix(refspecs, fetch)
		if partial && issueRefs == "" {
			imports, err := runCheckedOnClone(ctx, run, cloneDir, "op", "log", "--no-graph", "-T", initialGitImportTemplate)
			if err != nil {
				return err
			}
			operations := OutputLines(imports.Stdout)
			partial = len(operations) == 1 && operationID.MatchString(operations[0])
		}
		if partial {
			created, err := maintenanceCreationRecorded(cloneDir, append([]string{workspace.Dir}, previousDirs...))
			if err != nil {
				return err
			}
			if created {
				tags, err := runCheckedOnClone(ctx, run, cloneDir, "config", "list", "--repo", "--include-overridden",
					"-T", `value ++ "\n"`, "remotes.origin.fetch-tags")
				if err != nil {
					return err
				}
				legacy = strings.TrimSpace(tags.Stdout) == `"~*"`
			}
		}
	}
	decision := "preserved"
	if legacy {
		for _, setting := range noAutoMaintenance {
			if _, err := config(location, -1, "--fixed-value", "--unset", setting[0], setting[1]); err != nil {
				return err
			}
		}
		decision = "complete"
	}
	if _, err := config(location, -1, agentMaintenanceMigration, decision); err != nil {
		return err
	}
	if err := os.Chmod(staged.Name(), info.Mode().Perm()); err != nil {
		return err
	}

	// Hold Git's config lock only for the compare and rename. The config and marker
	// become visible together, and an intervening Git write invalidates the staged edit.
	lock := path + ".lock"
	if err := os.Link(staged.Name(), lock); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(lock)
		}
	}()
	currentInfo, err := os.Lstat(path)
	if err != nil {
		return err
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, currentInfo) || info.Mode() != currentInfo.Mode() || !bytes.Equal(original, current) {
		return errors.New("repository config changed during agent maintenance migration")
	}
	if err := os.Rename(lock, path); err != nil {
		return err
	}
	committed = true
	return nil
}

func migrateIssueAgentMaintenance(ctx context.Context, run Runner, workspace Workspace, previousDirs ...string) error {
	if err := restoreAgentMaintenance(ctx, run, workspace, previousDirs...); err != nil {
		// Provisioning can install the same Git settings that identify an old clone.
		// Stop before doing that if the migration could not record its decision.
		return fmt.Errorf("%w for %s: %w", ErrAgentMaintenanceMigration, workspace.Clone, err)
	}
	return nil
}

func UseWatchman(ctx context.Context, run Runner, cloneDir string) error {
	_, err := runCheckedOnClone(ctx, run, cloneDir, "config", "set", "--repo", "fsmonitor.backend", "watchman")
	return err
}

func replaceCloneConfig(ctx context.Context, run Runner, cloneDir string, pairs [][2]string) error {
	for _, pair := range pairs {
		argv := []string{"git", "--git-dir=" + cloneDir + "/.git", "config", "--replace-all", pair[0], pair[1]}
		if _, err := RunChecked(ctx, run, argv, nil, cloneDir); err != nil {
			return err
		}
	}
	return nil
}

func unsetCloneConfig(ctx context.Context, run Runner, cloneDir, key string) error {
	argv := []string{"git", "--git-dir=" + filepath.Join(cloneDir, ".git"), "config", "--unset-all", key}
	result, err := runCommand(ctx, run, argv, nil, cloneDir)
	if err := answered(argv, result, err); err != nil {
		return err
	}
	if result.ExitCode != 0 && result.ExitCode != 5 {
		return commandFailure(argv, result)
	}
	return nil
}

var packWindowConfig = [][2]string{
	{"core.packedGitWindowSize", "32m"},
	{"core.packedGitLimit", "256m"},
	{"pack.windowMemory", "64m"},
	{"core.deltaBaseCacheLimit", "64m"},
}

func PackWindowConfig() [][2]string { return slices.Clone(packWindowConfig) }

func configurePackWindows(ctx context.Context, run Runner, cloneDir string) error {
	return replaceCloneConfig(ctx, run, cloneDir, packWindowConfig)
}

func configureCloneDefaultRepository(ctx context.Context, run Runner, cloneDir string) error {
	gitDir := cloneDir + "/.git"
	read := []string{"git", "--git-dir=" + gitDir, "config", "--local", "--get-regexp", `^remote\..*\.gh-resolved$`}
	markers, err := runCommand(ctx, run, read, nil, cloneDir)
	if err := answered(read, markers, err); err != nil {
		return err
	}
	switch markers.ExitCode {
	case 0:
		return nil
	case 1:
	default:
		return commandFailure(read, markers)
	}
	_, err = RunChecked(ctx, run, []string{"git", "--git-dir=" + gitDir, "config", "--local", "remote.origin.gh-resolved", "base"}, nil, cloneDir)
	return err
}

func removeRepositoryIdentity(ctx context.Context, run Runner, cloneDir string) error {
	for _, key := range []string{"user.name", "user.email"} {
		probe := []string{"config", "list", "--repo", "--include-overridden", key}
		present, err := runCheckedOnClone(ctx, run, cloneDir, probe...)
		if err != nil {
			return err
		}
		if strings.TrimSpace(present.Stdout) == "" {
			continue
		}
		unset, err := onClone(cloneDir, "config", "unset", "--repo", key)
		if err != nil {
			return err
		}
		removed, err := runCommand(ctx, run, unset, nil, cloneDir)
		if err != nil {
			return runFailure(unset, removed, err)
		}
		if removed.ExitCode == 0 {
			continue
		}
		rechecked, err := runCheckedOnClone(ctx, run, cloneDir, probe...)
		if err == nil && strings.TrimSpace(rechecked.Stdout) == "" {
			continue
		}
		return commandFailure(unset, removed)
	}
	return nil
}
