package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	Clone       string
	// leaveOut is the include files a pod runner leaves out of the command's git configuration:
	// the routes to the git cache's front it runs the command again past (pastGitCache).
	leaveOut []string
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
	// log takes the line a pod runner writes when it runs a git transfer again past the git cache
	// (pastGitCache); nil writes it to the process's standard error.
	log func(line string)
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

// Run runs command. When a pod runner's git transfer could not reach the git cache's front
// (pastGitCache), Run runs it once more at once, without the includes of its git configuration
// that send a URL to the front (gitCacheRoutes), and within the deadline the command's own time
// limit set at its start. The caller gets the second run's result.
func (r execRunner) Run(ctx context.Context, command Command) (Result, error) {
	deadline := time.Now().Add(command.Timeout)
	result, err := r.runOnce(ctx, command)
	if err != nil || !r.podGitConfig || len(command.leaveOut) != 0 || ctx.Err() != nil {
		return result, err
	}
	transfer, past := pastGitCache(command.Argv, result)
	if !past {
		return result, err
	}
	bounded, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	command.leaveOut = r.gitCacheRoutes(bounded, command, deadline)
	if command.Timeout = time.Until(deadline); len(command.leaveOut) == 0 || command.Timeout <= 0 {
		return result, err
	}
	log := r.log
	if log == nil {
		log = func(line string) { fmt.Fprintln(os.Stderr, "workspace: "+line) }
	}
	log(pastGitCacheLine(transfer))
	return r.runOnce(bounded, command)
}

// gitCacheRoutes is the includes among command's git pairs whose files send a URL to the git
// cache's front, as git reads them (gitCacheRouteProbe, gitCacheRouteFiles). It is empty when git
// cannot say before deadline, or when no such include is a pair the command's configuration holds.
func (r execRunner) gitCacheRoutes(ctx context.Context, command Command, deadline time.Time) []string {
	left := time.Until(deadline)
	if left <= 0 {
		return nil
	}
	probe, err := r.runOnce(ctx, Command{Argv: gitCacheRouteProbe, Env: command.Env, Dir: command.Dir, Timeout: left})
	if err != nil || probe.TimedOut || probe.ExitCode != 0 {
		return nil
	}
	routed, err := r.env(command)
	if err != nil {
		return nil
	}
	_, routes, err := withoutIncludes(routed, gitCacheRouteFiles(probe.Stdout))
	if err != nil {
		return nil
	}
	return routes
}

func (r execRunner) runOnce(ctx context.Context, command Command) (Result, error) {
	if command.Timeout <= 0 {
		return Result{}, fmt.Errorf("workspace command has no timeout: %s", strings.Join(command.Argv, " "))
	}
	bounded, cancelDeadline := context.WithTimeout(ctx, command.Timeout)
	defer cancelDeadline()
	child, killed, err := r.child(bounded, command)
	if err != nil {
		return Result{}, err
	}
	if command.Stdin != "" {
		child.Stdin = strings.NewReader(command.Stdin)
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

func (r execRunner) child(ctx context.Context, command Command) (*exec.Cmd, func() bool, error) {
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
	env, err := r.env(command)
	if err != nil {
		return nil, nil, err
	}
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

// env is the environment command runs in.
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
	env, err = pinGitConfig(without(env, "GIT_CONFIG_PARAMETERS"))
	if err != nil {
		return nil, err
	}
	if len(command.leaveOut) != 0 {
		env, _, err = withoutIncludes(env, command.leaveOut)
	}
	return env, err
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

// GitPushEnvironment is env without the git includes the pod's container named (PodGitIncludesEnv),
// so git reads GitHub without the git cache's route. A routed pod's admission adds that route as an
// include, /etc/git-cache/routes.gitconfig (agent-infra cluster-grants/internal/core/cachedefaults.go),
// and every section of the route names the cache's host alone: its insteadOf of https://github.com/,
// its certificate authority, its credential helper and its namespace header. The GIT_CONFIG pair
// itself goes: a further `-c include.path=/dev/null` adds an include and leaves the route's
// (TestOnlyLeavingThePairOutTakesTheRouteAway). env itself is not changed.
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

// withoutIncludes is env without the GIT_CONFIG pairs that include one of files, and the files it
// left out. env itself is not changed.
func withoutIncludes(env, files []string) (direct, leftOut []string, err error) {
	count, err := gitConfigCount(env)
	if err != nil {
		return nil, nil, err
	}
	pairs, err := readGitConfigPairs(env, count)
	if err != nil {
		return nil, nil, err
	}
	kept := slices.DeleteFunc(slices.Clone(pairs), func(pair [2]string) bool {
		if !strings.EqualFold(pair[0], "include.path") || !slices.Contains(files, pair[1]) {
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

// gitCacheFrontHost is the host of the git cache's front, where the route a routed pod includes
// sends every https://github.com/ URL (lattice gitcache/client/routes.on.gitconfig).
const gitCacheFrontHost = "git-cache.git-cache.svc.cluster.local"

// gitCacheRouteProbe lists, with the file each comes from, the URL rewrites git reads.
var gitCacheRouteProbe = []string{"git", "config", "--show-origin", "-z", "--get-regexp", `^url\..*\.insteadof$`}

// gitCacheRouteFiles is the files in out, gitCacheRouteProbe's output, that rewrite a URL to the
// git cache's front: the route a routed pod's admission includes, and nothing else it includes.
func gitCacheRouteFiles(out string) []string {
	var files []string
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		file, fromFile := strings.CutPrefix(fields[i], "file:")
		key, _, _ := strings.Cut(fields[i+1], "\n")
		base, rewrite := strings.CutPrefix(key, "url.")
		base, insteadOf := strings.CutSuffix(base, ".insteadof")
		to, err := url.Parse(base)
		if fromFile && rewrite && insteadOf && err == nil && strings.EqualFold(to.Hostname(), gitCacheFrontHost) && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	return files
}

// frontUnreached matches libcurl's report that it could not connect to the cache's front, or could
// not resolve its name. libcurl (7.80 and later) prints the first, with the time it tried, for a
// refused connection and for a connect that timed out alike, and translates neither.
var frontUnreached = regexp.MustCompile(`(?:Failed to connect to ` + regexp.QuoteMeta(gitCacheFrontHost) +
	` port \d+ after \d+ ms: |Could not resolve host: ` + regexp.QuoteMeta(gitCacheFrontHost) + `(?:\s|$))`)

// gitCacheFrontUnreached says whether a line of stderr reports that git could not reach the cache's
// front (frontUnreached). A line the remote sent does not count: one that begins remote:, or git's
// remote error: of a server that answered. jj passes git's report on after a line of its own and
// exits 1, where git exits 128.
func gitCacheFrontUnreached(stderr string) bool {
	for _, line := range strings.FieldsFunc(stderr, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if !strings.HasPrefix(line, "remote:") && !strings.Contains(line, "remote error:") && frontUnreached.MatchString(line) {
			return true
		}
	}
	return false
}

// pastGitCache says whether argv, which finished as result, runs again at once without the
// includes that route to the git cache's front (execRunner.Run, runPastGitCache): it is a git
// transfer (gitTransfer), and git could not connect to the front or resolve its name. The second
// run reads GitHub directly, and a caller's retries back off only on its failure, or on a failure
// of the route other than an unreached front: a timeout, a cut stream or a 5xx. It names the
// transfer for the log line.
func pastGitCache(argv []string, result Result) (string, bool) {
	transfer, ok := gitTransfer(argv)
	return transfer, ok && !result.TimedOut && result.ExitCode != 0 && gitCacheFrontUnreached(result.Stderr)
}

// pastGitCacheLine is the line logged when transfer runs again past the git cache. It holds no
// output of git's: the caller scrubs the second run's output of credentials, and this line goes
// out before that.
func pastGitCacheLine(transfer string) string {
	return transfer + " could not reach the git cache's front at " + gitCacheFrontHost + "; running it again at once without the route to it"
}

// gitTransfer names the transfer argv runs when it reads a remote through git's HTTP transport: git
// fetch, clone or ls-remote, or jj git fetch or clone. A push is none of them: the image's git
// already pushes without the pod's includes (docker/git).
func gitTransfer(argv []string) (string, bool) {
	if len(argv) == 0 {
		return "", false
	}
	switch filepath.Base(argv[0]) {
	case "git":
		sub := subcommands(argv[1:], gitValueOptions, 1)
		if len(sub) == 1 && (sub[0] == "fetch" || sub[0] == "clone" || sub[0] == "ls-remote") {
			return "git " + sub[0], true
		}
	case "jj":
		sub := subcommands(argv[1:], jjValueOptions, 2)
		if len(sub) == 2 && sub[0] == "git" && (sub[1] == "fetch" || sub[1] == "clone") {
			return "jj git " + sub[1], true
		}
	}
	return "", false
}

// gitValueOptions are git's global options that take their value as the next argument (docker/git).
var gitValueOptions = []string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--attr-source", "--shallow-file"}

// jjValueOptions are jj's options that take their value as the next argument and may come before
// its subcommand.
var jjValueOptions = []string{"-R", "--repository", "--at-op", "--at-operation", "--color", "--config", "--config-toml", "--config-file"}

// subcommands is the first n arguments of args that are not options or the values of options.
func subcommands(args, valueOptions []string, n int) []string {
	var found []string
	for i := 0; i < len(args) && len(found) < n; i++ {
		switch arg := args[i]; {
		case slices.Contains(valueOptions, arg):
			i++
		case arg == "--":
			return found
		case strings.HasPrefix(arg, "-"):
		default:
			found = append(found, arg)
		}
	}
	return found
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
