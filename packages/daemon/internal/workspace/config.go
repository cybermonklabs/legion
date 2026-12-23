// Package workspace provisions the one Jujutsu working copy for a Legion issue.
package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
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

// CommandTimeout is the slow-command budget both runtimes' provisioning gives every command it
// runs — a fetch, a jj operation, or a git configuration edit — each bounded independently. The
// exceptions are the fetch's checks of what the repository cache streamed and its transfers from
// GitHub, under FetchTimeout (the repository cache's own first fill under CacheFetchTimeout
// instead), the stream from the repository cache, under the low-speed bound and no clock at all
// (CacheStreamLowSpeedBytes), the shared clone's own clone, under CloneTimeout, the issue's
// checkout, under CheckoutTimeout (all below), and the cache's repack (repocache.repackTimeout, through CacheGitWithin).
const CommandTimeout = 5 * time.Minute

// FetchTimeout bounds each clocked size-following transfer stage. For an issue-pod fill,
// StreamCache verifies its cache tar within one FetchTimeout and the subsequent GitHub delta gets
// another. The repository cache's refresh uses one; its first fill uses CacheFetchTimeout. The
// cache tar itself is held by its low-speed rule, not a clock.
const FetchTimeout = 30 * time.Minute

// CacheStreamLowSpeedBytes and CacheStreamLowSpeedTime bound the repository-cache tar stream into
// an issue clone. The stream ends once a whole CacheStreamLowSpeedTime has passed in which fewer
// than CacheStreamLowSpeedBytes arrived, and one that keeps receiving more runs for as long as the
// repository needs (countingReader.watchStall). The rule is git's own for transfers it makes,
// http.lowSpeedLimit over http.lowSpeedTime, here 1 MiB in 5 minutes: about 3.5 KiB/s, far under
// the share of a cache's sending rate a pod gets even when every stream the cache allows at once
// is running (repocache.maxStreams), so only a transfer that has stopped falls below it.
const (
	CacheStreamLowSpeedBytes = 1 << 20
	CacheStreamLowSpeedTime  = 5 * time.Minute
)

// CloneTimeout is the one bound ensureRepoClone gives the shared clone's size-following steps
// (cloneSteps): on the tmux runtime its whole `jj git clone` from GitHub; in a Kubernetes issue pod
// its `git init`, and then afresh, once the fill's transfers are done, the Jujutsu setup after
// them: `jj git init --colocate`, the sparse clear and abandon, and default bookmark tracking.
// FetchBudget separately bounds the cache wait and data transfers between those steps.
const CloneTimeout = 30 * time.Minute

// CheckoutTimeout is the bound of a command that writes a whole working copy — every file of the
// repository's tree into a workspace that holds none — which is the issue's checkout (`jj sparse
// reset`, Provision) and a task's (ProvisionTask), so the next such command takes this constant
// rather than one of its own. One write of the largest repository a project then worked in,
// a private proofs repository of 282,134 files and 11.56 GiB, took 548.8 s and 554.9 s
// in an issue pod: this is 6.5 times that measured run, and three times it at the worst rate
// measured over a 60-second window of it (10.0 MiB/s, which writes the 11.56 GiB in 19.7
// minutes).
const CheckoutTimeout = time.Hour

// Command is one process the provisioner runs, each bounded independently of every other: most
// hold the runner's own slow-command budget (RunChecked), each of the fetch's transfers and checks
// holds what remains of its request's bound instead (Fetch, FetchRequest.Bound), a command run with
// CacheGitWithin holds the timeout it is given, each size-following step of the shared
// clone's clone holds what remains of CloneTimeout (ensureRepoClone), and the issue's checkout
// holds CheckoutTimeout (Provision, Request.CheckoutBound) — never a budget shared
// across the whole provisioning sequence. Stdin is the whole of what the process reads on its
// standard input (CacheGitStdin); "" leaves it the null device's empty input.
type Command struct {
	Argv        []string
	Env         []string
	Dir         string
	Stdin       string
	Timeout     time.Duration
	stdoutLimit int64
	Clone       string
}

var exitedHook atomic.Pointer[func(Command, *os.ProcessState)]

// Result is the process result. A non-zero ExitCode, or TimedOut, is a process failure; a
// non-nil Run error means the process could not be started or observed, or a signal other than
// its timeout's ended it, which leaves it no exit code of its own.
type Result struct {
	Stdout      string
	Stderr      string
	ExitCode    int
	TimedOut    bool
	stdoutBytes []byte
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

// Runner is injected so provisioning's exact argv, environment, directory, and timeout are
// testable without a network. Its Timeout is the daemon's slow-command budget.
type Runner interface {
	Timeout() time.Duration
	Run(context.Context, Command) (Result, error)
}

// Request contains the credential and identity of the repository to provision. Repo is the
// configured GitHub owner/repository name, for example "sjawhar/legion-smoke". DefaultBranch is
// the repository's default branch as GitHub names it, a branch name used verbatim
// (release/v7.1): the base an issue with no branch starts at, and the branch an issue pod's clone
// fetches beside the issue's own.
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

// Workspace is the durable location and branch bookmark for one issue. Dir has the shape
// <state>/workspaces/<owner>/<repo>/<lowercase issue>; Clone, the clone the workspace is a jj
// workspace of, <state>/repos/github.com/<owner>/<repo> — under tmux the one every issue workspace
// of the repository shares, under Kubernetes the issue pod's own on its own volume. Repo is the
// repository, and DefaultBranch its default branch, which Provision sets from its request (Location
// leaves it empty: no path depends on it). TaskCopy reports whether this Workspace is a task's own
// working copy beside its issue's (taskLocation, ProvisionTask), which has no default branch to
// start at and whose bookmark refusals offer only ways out that keep the task's branch.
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
}

// NewRunner returns the production process runner, which starts each command with start
// (execRunner.start). The supplied timeout is applied to every command separately, rather than
// bounding the whole provisioning sequence. Each child's environment is built from this process's
// own.
func NewRunner(start procgroup.Starter, timeout time.Duration, tools map[string]string) Runner {
	return execRunner{start: start, timeout: timeout, tools: tools}
}

// NewRunnerIn lets a host caller choose the child's environment without handing provisioning
// any of its ambient Git configuration.
func NewRunnerIn(start procgroup.Starter, environ []string, timeout time.Duration, tools map[string]string) Runner {
	return execRunner{start: start, timeout: timeout, tools: tools, environ: slices.Clone(environ)}
}

// NewPodRunner keeps numbered Git pairs supplied by the operator to a Kubernetes container.
func NewPodRunner(start procgroup.Starter, environ []string, timeout time.Duration, tools map[string]string) Runner {
	return execRunner{start: start, timeout: timeout, tools: tools, environ: slices.Clone(environ), podGitConfig: true}
}

// NewPodRunnerEntering prepares review commits as the role's unprivileged user without
// permission to change the launcher mounts.
func NewPodRunnerEntering(start procgroup.Starter, timeout time.Duration, tools map[string]string, enter func(*syscall.SysProcAttr)) Runner {
	return execRunner{start: start, timeout: timeout, tools: tools, enter: enter, podGitConfig: true}
}

func (r execRunner) Timeout() time.Duration {
	return r.timeout
}

func (r execRunner) Run(ctx context.Context, command Command) (Result, error) {
	if command.Timeout <= 0 {
		return Result{}, fmt.Errorf("workspace command has no timeout: %s", strings.Join(command.Argv, " "))
	}
	if !filepath.IsAbs(command.Dir) {
		return Result{}, fmt.Errorf("workspace command names no absolute working directory of its own (%q): %s", command.Dir, strings.Join(command.Argv, " "))
	}
	bounded, cancelDeadline := context.WithTimeout(ctx, command.Timeout)
	defer cancelDeadline()

	executable, ok := r.tools[command.Argv[0]]
	if !ok {
		return Result{}, fmt.Errorf("workspace command %s is not a tool the daemon resolved at boot", command.Argv[0])
	}
	args := command.Argv[1:]
	if command.Argv[0] == "jj" {
		root := jjWorkspaceRoot(command)
		if root == "" {
			if err := refuseEnclosingWorkspace(command.Dir); err != nil {
				return Result{}, err
			}
		}
		guarded, err := guardWorkspace(root, command.Clone, true)
		if err != nil {
			return Result{}, err
		}
		if err := disarmLegacyConfig(guarded.jjDir, guarded.repo); err != nil {
			return Result{}, err
		}
		git, ok := r.tools["git"]
		if !ok {
			return Result{}, errors.New("workspace command jj needs the git the daemon resolved at boot")
		}
		args = append([]string{"--config=git.executable-path=" + TOMLString(git)}, args...)
	}
	child := exec.CommandContext(bounded, executable, args...)
	child.Dir = command.Dir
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
		return Result{}, err
	}
	env, err = pinGitConfig(without(env, "GIT_CONFIG_PARAMETERS"))
	if err != nil {
		return Result{}, err
	}
	child.Env = env
	if command.Stdin != "" {
		child.Stdin = strings.NewReader(command.Stdin)
	}
	graceNow := r.graceNow
	if graceNow == nil {
		graceNow = time.Now
	}
	killed := procgroup.ConfigureOn(child, graceNow)
	if r.enter != nil {
		r.enter(child.SysProcAttr)
	}
	var stdout, stderr bytes.Buffer
	var limited *boundedStdout
	if command.stdoutLimit > 0 {
		limited = &boundedStdout{limit: command.stdoutLimit, cancel: cancelDeadline}
		child.Stdout = limited
	} else {
		child.Stdout = &stdout
	}
	child.Stderr = &stderr
	err = procgroup.Run(child, r.start)
	if hook := exitedHook.Load(); hook != nil && child.ProcessState != nil {
		(*hook)(command, child.ProcessState)
	}
	result := Result{Stderr: stderr.String()}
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

type guardedWorkspace struct {
	jjDir string
	repo  string
}

func guardWorkspace(root, clone string, requireJJ bool) (guardedWorkspace, error) {
	if root == "" {
		return guardedWorkspace{}, nil
	}
	for _, dir := range []string{root, clone} {
		if err := refuseSymlinkedLayout(root, dir); err != nil {
			return guardedWorkspace{}, err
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
		return guardedWorkspace{}, fmt.Errorf("refusing to run jj in %s: it has no .jj of its own, which a workspace of the shared clone %s always has", root, clone)
	case err != nil || !info.IsDir():
		return guardedWorkspace{}, fmt.Errorf("refusing to run jj in %s: its .jj is not a real directory (%v)", root, describeEntry(info, err))
	}
	repo, err := sharedRepository(jjDir, clone)
	if err != nil {
		return guardedWorkspace{}, err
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

// GuardJJ holds the workspace at dir to the layout before a jj command that a process other than
// the daemon's own runner starts there, with the guards that runner runs before each of its own
// (execRunner.Run): the layout's components and the workspace's .jj, its .jj/repo naming the shared
// clone that Location puts beside it (guardWorkspace), and no legacy configuration file that jj
// would migrate into the configuration it reads (disarmLegacyConfig, which removes each). The clone
// is derived from dir's place in the layout and from nothing inside dir, by the derivation
// WorkspaceOf makes (layoutWorkspace). The Kubernetes issue pod's launcher calls it before its
// workspace read (R6 of #5285). An error is a workspace in which no jj command is
// to run.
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

// RoleGitEnvironment records which includes came from the container, where the launcher can
// still distinguish them from Git settings a role adds.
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

// GitPushEnvironment keeps pushes out of the operator's fetch route. Removing the original
// include, rather than adding a competing rewrite, preserves explicit push URLs and user
// rewrites even when the operator switches the route on or off during the role's lifetime.
// It takes ownership of env.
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
	count, err := gitConfigCount(env)
	if err != nil {
		return nil, err
	}
	pairs, err := readGitConfigPairs(env, count)
	if err != nil {
		return nil, err
	}
	pairs = slices.DeleteFunc(pairs, func(pair [2]string) bool {
		return strings.EqualFold(pair[0], "include.path") && slices.Contains(includes, pair[1])
	})
	base := slices.DeleteFunc(env, func(entry string) bool {
		return isGitConfigPair(entry) || strings.HasPrefix(entry, PodGitIncludesEnv+"=")
	})
	return appendGitConfig(base, 0, pairs), nil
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

// TOMLString is value as one TOML basic string, the form jj reads a --config value in: jj
// refuses a bare value such as legion-implementer[bot]. A `"` and a `\` are escaped, and each
// control character, which a TOML basic string may not hold bare, is written as \uXXXX. Every
// other byte is value's own.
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

// RunChecked runs argv with the runner's budget, env over the process environment, in dir: a
// process that could not start, exited non-zero, or outlived the budget is an error naming the
// command.
func RunChecked(ctx context.Context, run Runner, argv []string, env []string, dir string) (Result, error) {
	result, err := runCommand(ctx, run, argv, env, dir)
	return checkedResult(argv, result, err)
}

// RunCheckedIn is RunChecked for a jj command run in ws's own workspace, under the runner's own
// slow-command budget: run is nil-checked before run.Timeout() is ever read, so a nil Runner
// always returns the error below rather than a panic.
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

func commandFailure(argv []string, result Result) error {
	command := strings.Join(argv, " ")
	if result.TimedOut {
		return fmt.Errorf("command timed out: %s\n%s", command, strings.TrimSpace(result.Stderr))
	}
	return fmt.Errorf("command failed (exit %d): %s\n%s", result.ExitCode, command, strings.TrimSpace(result.Stderr))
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
		bytes, refs, defaults, err := fetchIssuePod(ctx, run, cloneDir, source, false)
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

// GitHubCredentialHelper is the `credential.helper` every shared clone gets: `legion
// git-credential`, which answers git from the hosts.yml of the owner the repository's path names
// (the owner's directory of LEGION_GH_OWNERS_DIR; ghconfig.HostsFile), since every shared clone
// also sets credential.useHttpPath so git passes that path. For a repository of an owner with no
// such directory it reads the repository from GitHub with GH_CONFIG_DIR's token, and answers a
// fork with the token of its parent's owner, or else of its source's owner, where the bundle
// holds that directory (cmd/legion's forkUpstreamDir). The `legion` in it
// is resolved on PATH when git runs it, so the one it reaches is the process's own (a pane's
// launcher directory, the image's /opt/legion/bin), and the value names no path of this machine's
// that the clone would carry to another.
const GitHubCredentialHelper = "!legion git-credential"

var gitHubCredentialPairs = [][2]string{
	{"credential.https://github.com.helper", ""},
	{"credential.https://github.com.helper", GitHubCredentialHelper},
	{"credential.https://github.com.useHttpPath", "true"},
}

// GitHubCredentialPairs returns a copy of the settings that select the GitHub credential helper
// and make Git pass it the repository path. The sandbox puts the pairs in the role environment.
// The leak guard passes them on the command line when it reads a push's destination.
func GitHubCredentialPairs() [][2]string { return slices.Clone(gitHubCredentialPairs) }

// ConfigureRepositoryCredential brings the shared clone's helper to GitHubCredentialHelper and its
// credential.useHttpPath to true (configureRepositoryCredential) and reports whether it wrote
// anything: the daemon runs it at every boot over a clone an earlier daemon provisioned, whose
// helper may still name that daemon's (`legion credential`, or `gh auth git-credential`, which
// answers every repository from one owner's files), so a pane's git answers from the owner's gh
// files as a clone provisioned now does. A clone whose two helper keys already end in
// GitHubCredentialHelper and whose useHttpPath is true is left as it is, so the ordinary boot runs
// one read per key rather than six writes, and logs no rewrite.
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

func configureIssueCloneMaintenance(ctx context.Context, run Runner, cloneDir string) error {
	return replaceCloneConfig(ctx, run, cloneDir, noAutoMaintenance)
}

// UseWatchman makes watchman jj's file monitor for every workspace of an issue pod's shared clone
// (`fsmonitor.backend`, in the repository's configuration, which jj keeps in the config home every
// role's own is copied from), so a role's jj reads which files changed from the watchman the pod's
// launcher runs rather than the metadata of every file of the tree. It is the last jj command of the
// pod's provision: provisioning has no watchman to ask, and a jj of its own told the setting would
// start one or fail to. A role's jj that finds no watchman at the socket it is told walks the tree,
// as it does without the setting.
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

// PackWindowConfig is packWindowConfig, for the role environment's pairs (sandbox's
// gitConfigPairs), which carry it after their own.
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
