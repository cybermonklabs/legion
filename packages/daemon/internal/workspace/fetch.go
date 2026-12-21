package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/httpoutage"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

var isolatedGitConfig = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}

// Carry the pack limits even when Git's system configuration is disabled.
var isolatedGit = func() []string {
	argv := []string{"git"}
	for _, pair := range packWindowConfig {
		argv = append(argv, "-c", pair[0]+"="+pair[1])
	}
	return argv
}()

type githubFetch struct {
	Repo   ghrepo.Repository
	Origin GitOrigin
	Log    func(string)
	Clock  Clock
	Bound  time.Duration
}

func (r githubFetch) bound() time.Duration {
	if r.Bound > 0 {
		return r.Bound
	}
	return FetchTimeout
}

const InitExitUsage = 2

// A replacement disk does not help when initialization fails outside the volume.
const InitExitOutsideVolume = 3

var ErrOutsideVolume = errors.New("the cause is outside the issue's volume")

func OutsideVolume(err error) error {
	if err == nil {
		return nil
	}
	return outsideVolume{err}
}

type outsideVolume struct{ err error }

func (e outsideVolume) Error() string   { return e.err.Error() }
func (e outsideVolume) Unwrap() []error { return []error{e.err, ErrOutsideVolume} }

func remoteRefs(ctx context.Context, run Runner, request githubFetch, gitDir string, held *fetchCredential, deadline time.Time) (string, map[string]string, error) {
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir, "ls-remote", "--symref", request.Origin.URL(request.Repo), "HEAD", "refs/heads/*"})
	result, err := transferWithRetries(ctx, run, request, gitHubTransfer{verb: "ls-remote", argv: argv, dir: gitDir}, held, deadline)
	if err != nil {
		return "", nil, fmt.Errorf("read GitHub's default branch of %s: %w", request.Repo, err)
	}
	target := ""
	listed := map[string]string{}
	for line := range strings.Lines(result.Stdout) {
		line = strings.TrimSuffix(line, "\n")
		if ref, rest, ok := strings.Cut(strings.TrimPrefix(line, "ref: "), "\t"); ok && strings.HasPrefix(line, "ref: ") && rest == "HEAD" {
			target = ref
			continue
		}
		if id, ref, ok := strings.Cut(line, "\t"); ok && ref != "HEAD" {
			listed[ref] = id
		}
	}
	if target != "" && !strings.HasPrefix(target, "refs/heads/") {
		return "", nil, fmt.Errorf("GitHub's HEAD of %s names %q, not a branch", request.Repo, target)
	}
	return target, listed, nil
}

func repositoryRefs(ctx context.Context, run Runner, gitDir string) (map[string]string, error) {
	listed, err := gitInDir(ctx, run, gitDir, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for line := range strings.Lines(listed.Stdout) {
		if ref, id, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " "); ok {
			refs[ref] = id
		}
	}
	return refs, nil
}

func objectsSize(gitDir string) (int64, error) {
	var size int64
	err := filepath.WalkDir(filepath.Join(gitDir, "objects"), func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		size += info.Size()
		return nil
	})
	return size, err
}

func remaining(clock Clock, deadline time.Time, whose string, bound time.Duration, what string) (time.Duration, error) {
	left := deadline.Sub(clock.Now())
	if left <= 0 {
		return 0, fmt.Errorf("the %s %s bound ran out before %s", whose, bound, what)
	}
	return left, nil
}

type gitHubTransfer struct {
	verb  string
	argv  []string
	dir   string
	stdin string
}

// A killed initialization can leave a clone-sized sibling on the fixed-size issue volume.
func stageBeside(destination string, log func(string)) (string, error) {
	parent := filepath.Dir(destination)
	prefix := filepath.Base(destination) + cloneSuffix
	entries, err := os.ReadDir(parent)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		left := filepath.Join(parent, name)
		if err := rolefile.RemoveTree(left); err != nil {
			return "", fmt.Errorf("remove the clone an earlier fetch left at %s: %w", left, err)
		}
		log("removed the clone an earlier fetch left at " + left)
	}
	return os.MkdirTemp(parent, prefix)
}

const cloneSuffix = ".clone-"

func gitInDir(ctx context.Context, run Runner, gitDir string, args ...string) (Result, error) {
	return RunChecked(ctx, run, slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir}, args), isolatedGitConfig, gitDir)
}

func transferWithRetries(ctx context.Context, run Runner, request githubFetch, transfer gitHubTransfer, held *fetchCredential, deadline time.Time) (Result, error) {
	now := request.Clock.Now()
	if _, err := remaining(request.Clock, deadline, "fetch's", request.bound(), "the "+transfer.verb+" from GitHub"); err != nil {
		return Result{}, err
	}
	for attempt := 1; ; attempt++ {
		if err := held.renew(); err != nil {
			return Result{}, fmt.Errorf("%s attempt %d: %w", transfer.verb, attempt, err)
		}
		result, runErr := runBoundedCommand(ctx, run, Command{Argv: transfer.argv, Env: held.env, Dir: transfer.dir, Stdin: transfer.stdin, Timeout: deadline.Sub(now)})
		result.Stderr = held.scrub(result.Stderr)
		_, failed := checkedResult(transfer.argv, result, runErr)
		if failed == nil {
			return result, nil
		}
		if runErr == nil && outsideVolumeFailure(result) {
			failed = OutsideVolume(failed)
		}
		if runErr != nil || !transientCloneFailure(result) {
			return Result{}, failed
		}
		if attempt > len(fetchBackoff) {
			return Result{}, fmt.Errorf("%w\n%s attempt %d failed, and the fetch retries a %s at most %d times", failed, transfer.verb, attempt, transfer.verb, len(fetchBackoff))
		}
		wait := fetchBackoff[attempt-1]
		if !request.Clock.Now().Add(wait).Before(deadline) {
			return Result{}, fmt.Errorf("%w\n%s attempt %d failed, and a retry in %s would start past the fetch's %s bound", failed, transfer.verb, attempt, wait, request.bound())
		}
		request.Log(fmt.Sprintf("%s attempt %d failed; retrying in %s: %s", transfer.verb, attempt, wait,
			strings.ReplaceAll(strings.TrimSpace(result.Stderr), "\n", " | ")))
		if err := request.Clock.Sleep(ctx, wait); err != nil {
			return Result{}, fmt.Errorf("%w\nthe wait before %s attempt %d ended: %w", failed, transfer.verb, attempt, err)
		}
		if now = request.Clock.Now(); !now.Before(deadline) {
			return Result{}, fmt.Errorf("%w\n%s attempt %d failed, and its retry after the %s wait would start past the fetch's %s bound", failed, transfer.verb, attempt, wait, request.bound())
		}
	}
}

type fetchCredential struct {
	remote remote
	env    []string
	read   func() (string, error)
	held   []string
}

func newFetchCredential(r remote, read func() (string, error)) *fetchCredential {
	return &fetchCredential{remote: r, env: merge(r.env, isolatedGitConfig), read: read, held: []string{r.token}}
}

func (c *fetchCredential) renew() error {
	token, err := c.read()
	if err != nil {
		return OutsideVolume(fmt.Errorf("read the provisioning token: %w", err))
	}
	if err := c.remote.setToken(token); err != nil {
		return err
	}
	if !slices.Contains(c.held, token) {
		c.held = append(c.held, token)
	}
	return nil
}

// Git's stderr can echo a token from an earlier attempt, including after renewal.
func (c *fetchCredential) scrub(text string) string {
	for _, token := range c.held {
		text = strings.ReplaceAll(text, token, "***")
	}
	return text
}

type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

var fetchBackoff = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute}

const gitFatalExit = 128

var (
	causeLine     = regexp.MustCompile(`(?:RPC failed; |unable to access '[^']*': )(.*)`)
	statusFailure = regexp.MustCompile(`(?:^HTTP |The requested URL returned error: )(\d+)`)
)

// Certificate failures and local write failures are not transient network errors.
var curlNetworkFailures = []string{
	"Failed to connect to",
	"Could not resolve host",
	"timed out",
	"Connection reset by peer",
	"Recv failure",
	"Send failure",
	"Empty reply from server",
	"transfer closed with outstanding read data remaining",
	"was not closed cleanly",
	"HTTP2 framing layer",
	"SSL_ERROR_SYSCALL",
	"unexpected eof while reading",
	"TLS connection was non-properly terminated",
	"GnuTLS recv error",
	"Error in the pull function",
	"Error in the push function",
}

var streamCuts = []string{
	"early EOF",
	"unexpected disconnect while reading sideband packet",
	"the remote end hung up unexpectedly",
}

// The cause line wins: a permanent HTTP refusal and a transient outage can leave the
// same truncated reply and the same follow-on line from Git.
func transientCloneFailure(result Result) bool {
	if result.TimedOut || result.ExitCode != gitFatalExit {
		return false
	}
	cause := causeLine.FindStringSubmatch(result.Stderr)
	if cause == nil {
		return containsAny(result.Stderr, streamCuts)
	}
	if status := statusFailure.FindStringSubmatch(cause[1]); status != nil {
		return transientStatus(status[1])
	}
	return containsAny(cause[1], curlNetworkFailures)
}

func transientStatus(status string) bool {
	code, err := strconv.Atoi(status)
	return err == nil && code <= 599 && httpoutage.Is(code)
}

var gitHubRefusals = []string{"Authentication failed", "Repository not found"}

func outsideVolumeFailure(result Result) bool {
	if result.TimedOut {
		return true
	}
	if result.ExitCode != gitFatalExit {
		return false
	}
	if containsAny(result.Stderr, gitHubRefusals) {
		return true
	}
	cause := causeLine.FindStringSubmatch(result.Stderr)
	if cause == nil {
		return containsAny(result.Stderr, streamCuts)
	}
	return statusFailure.MatchString(cause[1]) || containsAny(cause[1], curlNetworkFailures)
}

func containsAny(text string, needles []string) bool {
	return slices.ContainsFunc(needles, func(needle string) bool { return strings.Contains(text, needle) })
}
