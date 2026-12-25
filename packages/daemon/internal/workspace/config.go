package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	Clone       string
}

var exitedHook atomic.Pointer[func(Command, *os.ProcessState)]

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
	// refusals takes a receipt for each 429 GitHub answers a command's git: the container's log
	// of workspace-init, the pod's init process, or the receipts input of a role. Elsewhere standard
	// error is read by a person or an agent's tool, so a runner records none.
	refusals io.Writer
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

// RecordingGitRefusals is runner, where it is one of this package's runners, writing a receipt
// to receipts for each 429 GitHub answers a git or jj it runs.
func RecordingGitRefusals(runner Runner, receipts io.Writer) Runner {
	if r, ok := runner.(execRunner); ok {
		r.refusals = receipts
		return r
	}
	return runner
}

// NewPodRunnerEntering is a role-init's runner, which writes its receipts to receipts: a role's
// standard error is its processes' own, which no receipt counts from.
func NewPodRunnerEntering(start procgroup.Starter, timeout time.Duration, tools map[string]string, enter func(*syscall.SysProcAttr), receipts io.Writer) Runner {
	return execRunner{start: start, timeout: timeout, tools: tools, enter: enter, podGitConfig: true, refusals: receipts}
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
	if r.refusals != nil && (command.Argv[0] == "git" || command.Argv[0] == "jj") {
		env = append(env, GitCredentialMarkVariable+"=1")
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
	result := Result{Stderr: r.recordGitRefusals(command, stderr.String())}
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

func configureIssueCloneMaintenance(ctx context.Context, run Runner, cloneDir string) error {
	return replaceCloneConfig(ctx, run, cloneDir, noAutoMaintenance)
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
