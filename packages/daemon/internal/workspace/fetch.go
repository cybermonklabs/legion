package workspace

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

var isolatedGitConfig = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}

var isolatedGit = func() []string {
	argv := []string{"git"}
	for _, pair := range packWindowConfig {
		argv = append(argv, "-c", pair[0]+"="+pair[1])
	}
	return slices.Clip(argv)
}()

// FetchRequest is a fetch from GitHub: the repository cache's (Fetch), or an issue pod's fill's
// (fetchIssuePod). It names the repository and, for Fetch alone, how to read the provisioning
// token, the directory its one-shot credential goes under, and Root, the cache's volume. Bound is
// the one deadline all of one fetch's transfers from GitHub share, counted from its first; zero is
// FetchTimeout, and the repository cache gives its first fill CacheFetchTimeout.
type FetchRequest struct {
	Repo          ghrepo.Repository
	Origin        GitOrigin
	Token         func() (string, error)
	CredentialDir string
	Root          string
	Log           func(line string)
	Clock         Clock
	Bound         time.Duration
}

// CacheStream is the repository-cache input to one issue clone. The cache's bearer token is used
// only for /packs and /tar; /healthz remains public. Bound limits the verification of what /tar
// streamed, counted from the stream's end; zero takes FetchTimeout. The attempt on the cache's
// bucket holds BucketFetchTimeout of its own. Steps, when set, is the step clock of the provision
// the fill is part of (remote.steps), on which StreamCache begins cache-wait, bucket-attempt,
// cache-transfer, and each verification's pack-check and history-check; a stream that names none,
// as the repository cache's own tests leave it, is timed by nobody. Start starts the curl of the
// record a download from the bucket writes when it meets a TLS handshake timeout
// (bucketFillClient): workspace-init's is procgroup.NoReaper (ForIssuePod), and nil runs no curl.
type CacheStream struct {
	Repo        ghrepo.Repository
	URL         string
	Token       string
	Log         func(string)
	Clock       Clock
	Bound       time.Duration
	Steps       Steps
	Start       procgroup.Starter
	tlsTimeouts tlstimeout.Recorder
}

func (s CacheStream) bound() time.Duration {
	if s.Bound > 0 {
		return s.Bound
	}
	return FetchTimeout
}

// StreamReport is where StreamCache filled a clone's history from and what that source brought:
// Source, the cache's bucket (SourceBucket) or its /tar (SourceTar), with why the bucket was not
// used (TarReason); from the bucket, each pack and index it downloaded and verified (Objects),
// their bytes and how long the manifest and the downloads took; from /tar, its length and how long
// it streamed (Bytes, Duration); how long the history from either took to verify; and, where /tar
// vouched for the history it streamed and the clone held exactly that history, the digest it
// vouched for (VouchedHistory, VerifiedHistoryHeader), so no `git fsck` ran in the pod, or, where
// the clone held another, both (VouchMissed), so the log says why `git fsck` ran.
//
// On a failure StreamCache answers the zero report until it has chosen where the history comes
// from, and the report as it stood once it has (Source), so its caller can say which and why,
// whatever failed after.
type StreamReport struct {
	Source         string
	TarReason      string
	Objects        []BucketObject
	BucketBytes    int64
	BucketDuration time.Duration
	Bytes          int64
	Duration       time.Duration
	VerifyDuration time.Duration
	VouchedHistory string
	VouchMissed    string
}

func (r FetchRequest) bound() time.Duration {
	if r.Bound > 0 {
		return r.Bound
	}
	return FetchTimeout
}

// StreamCache waits for the narrowed repository cache (waitForCache), then fills gitDir with the
// cache's history and refs and verifies them, before the caller fetches its issue refs from
// GitHub: from the cache's bucket where the cache serves GET /packs and everything the bucket gave
// verifies (fromBucket), and otherwise from the cache's /tar, once whatever the bucket's attempt
// wrote is gone (fromCache). gitDir may already be the .git directory of the normal clone being
// made; when it is absent this function initializes the bare repository a cache test or caller
// needs. Either source leaves gitDir as /tar does: the cache's refs and its packs, each with its
// index, and nothing else of the cache's.
//
// A cache that is not ready within CacheWaitTimeout, that refuses the pod's token or names another
// repository (its /packs or its /tar), fails with ErrOutsideVolume, and so does a /tar the cache
// does not answer. No failure of the bucket's is StreamCache's: each is the reason /tar fills the
// clone instead.
func StreamCache(ctx context.Context, run Runner, stream CacheStream, gitDir string) (StreamReport, error) {
	if stream.Repo.IsZero() {
		return StreamReport{}, errors.New("workspace repository is required")
	}
	if stream.URL == "" {
		return StreamReport{}, OutsideVolume(errors.New("workspace repository cache URL is required"))
	}
	if stream.Token == "" {
		return StreamReport{}, OutsideVolume(errors.New("workspace repository cache token is required"))
	}
	if stream.Log == nil {
		return StreamReport{}, errors.New("workspace repository cache log is required")
	}
	if stream.Clock == nil {
		return StreamReport{}, errors.New("workspace repository cache clock is required")
	}
	stream.Steps = StepsOf(stream.Steps)
	stream.Steps.Begin("cache-wait")
	if err := waitForCache(ctx, stream); err != nil {
		return StreamReport{}, OutsideVolume(err)
	}
	exists, err := pathExists(gitDir)
	if err != nil {
		return StreamReport{}, err
	}
	if !exists {
		if _, err := RunChecked(ctx, run, slices.Concat(isolatedGit, []string{"init", "--bare", "--quiet", gitDir}), isolatedGitConfig, filepath.Dir(gitDir)); err != nil {
			return StreamReport{}, err
		}
	}
	var report StreamReport
	if err := report.fromCache(ctx, run, stream, gitDir); err != nil {
		if report.Source == "" {
			return StreamReport{}, err
		}
		return report, err
	}
	return report, nil
}

func (r *StreamReport) fromCache(ctx context.Context, run Runner, stream CacheStream, gitDir string) error {
	held, err := holdGitDir(gitDir)
	if err != nil {
		return err
	}
	err = r.fromBucket(ctx, run, stream, gitDir)
	var failure *bucketFailure
	if !errors.As(err, &failure) {
		return err
	}
	if ctx.Err() != nil {
		return fmt.Errorf("the fill ended as it filled the clone from the repository cache %s's bucket (%s): %w", stream.URL, failure.Error(), ctx.Err())
	}
	r.Source, r.TarReason = SourceTar, failure.Error()
	stream.Steps.Begin("cache-transfer")
	if err := held.restore(); err != nil {
		return fmt.Errorf("remove what the repository cache's bucket filled %s with: %w", gitDir, err)
	}
	started := stream.Clock.Now()
	streamed, vouched, err := unpackCacheInto(ctx, run, stream, gitDir)
	verifying := stream.Clock.Now()
	if err == nil {
		r.VouchedHistory, r.VouchMissed, err = verifyCache(ctx, run, stream.Clock, stream.Steps, gitDir, verifying.Add(stream.bound()), "cache stream's", stream.bound(), true, vouched)
		if r.VouchMissed != "" {
			r.VouchMissed = vouched + " vouched for, the clone holds " + r.VouchMissed
		}
	}
	if err != nil {
		return fmt.Errorf("fill the clone from the repository cache %s: %w", stream.URL, err)
	}
	r.Bytes, r.Duration, r.VerifyDuration = streamed, verifying.Sub(started), stream.Clock.Now().Sub(verifying)
	return nil
}

type heldGitDir struct {
	gitDir string
	head   []byte
	paths  map[string]bool
}

func holdGitDir(gitDir string) (heldGitDir, error) {
	head, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return heldGitDir{}, err
	}
	held := heldGitDir{gitDir: gitDir, head: head, paths: map[string]bool{}}
	err = held.walk(func(path string, _ fs.DirEntry) error {
		held.paths[path] = true
		return nil
	})
	return held, err
}

func (h heldGitDir) restore() error {
	var added []string
	if err := h.walk(func(path string, entry fs.DirEntry) error {
		if h.paths[path] {
			return nil
		}
		added = append(added, path)
		if entry.IsDir() {
			return filepath.SkipDir
		}
		return nil
	}); err != nil {
		return err
	}
	for _, path := range added {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(h.gitDir, "HEAD"), h.head, 0o644)
}

func (h heldGitDir) walk(visit func(path string, entry fs.DirEntry) error) error {
	for _, part := range []string{filepath.Join("objects", "pack"), "refs", "packed-refs"} {
		err := filepath.WalkDir(filepath.Join(h.gitDir, part), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return visit(path, entry)
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// CacheFetchTimeout is the repository cache's own Bound: its first fill takes the default branch's
// whole history from GitHub and indexes every object of it, which on 2026-10-26 took one
// deployment's cache pod (one CPU, gVisor) past FetchTimeout 289 times over 30 hours, each attempt
// killed at 30 minutes and begun again from nothing, so the cache was never ready
// (sjawhar/legion#2240).
const CacheFetchTimeout = 2 * time.Hour

// CacheRepositoryHeader names, on every answer the repository cache gives a request its token
// authorizes, the repository it caches (owner/name), which Fetch checks is its own before it takes
// anything the answer carries.
const CacheRepositoryHeader = "Legion-Repository"

// InitExitUsage is the exit status of `legion workspace-init provision` for a usage error, a flag
// or an argument it does not know. It is the usage exit of every legion command.
const InitExitUsage = 2

// InitExitOutsideVolume is the exit status of `legion workspace-init provision` for a failure whose
// cause is outside the issue's volume (ErrOutsideVolume). A new volume does not cure such a failure,
// so the runtime keeps a kept volume for it. Every other failure exits 1.
const InitExitOutsideVolume = 3

const InitExitCheckoutMismatch = 4

// ErrOutsideVolume is the cause of a failure outside the issue's volume. These failures wrap it
// (OutsideVolume):
//   - a refusal of `provision` before it touches the volume,
//   - a failed read of the provisioning token,
//   - the wait for the repository cache, and a request that the cache refuses or does not answer,
//   - a transfer or a ref listing from GitHub that failed as outsideVolumeFailure reads it.
var ErrOutsideVolume = errors.New("the cause is outside the issue's volume")

// OutsideVolume is err with ErrOutsideVolume as a cause too. Its text is err's own text, so a log
// or a test that reads the text reads no change. OutsideVolume(nil) is nil.
func OutsideVolume(err error) error {
	if err == nil {
		return nil
	}
	return outsideVolume{err}
}

type outsideVolume struct{ err error }

func (e outsideVolume) Error() string   { return e.err.Error() }
func (e outsideVolume) Unwrap() []error { return []error{e.err, ErrOutsideVolume} }

// Fetch fills the repository cache's bare clone with the provisioning token and no configuration
// but the one-shot credential's and the pins. The cache process (repocache) owns its volume and
// reaches GitHub as the tmux runtime's Source does, so the token's holders share one credential
// rule.
//
// A cache clone that already holds the repository has the delta fetched into it from GitHub, once
// the locks and partial packs a killed fetch left are gone (RemoveStaleCacheLocks). A cache clone
// in a shape Fetch does not write is removed and filled afresh. An absent cache clone is filled in a
// temporary sibling, its own configuration written first (cacheConfiguration: no garbage collection,
// and the fetch's objects kept as the pack they arrive in, which a fetch of fewer objects than git's
// default unpack limit would otherwise explode into loose objects the cache's pack-only stream
// leaves out), and renamed into place once everything that fills it succeeded, so the repository is
// whole and current, or absent. Both fetch GitHub's default branch alone, as GitHub's HEAD names
// it, with --no-tags: the first fill is that fetch into an empty bare repository, never a
// `git clone`, which asks GitHub for every annotated tag that points into the branch it brings
// (include-tag) even with --no-tags, so the cache would hold, and stream to every pod, tag objects
// no ref names.
//
// Each GitHub transfer gets FetchTimeout unless the request sets Bound (the repository cache's own
// first fill), and none starts past the one it is in. The repository cache's first fill may take
// the whole CacheFetchTimeout. The few local git commands around each transfer (reading refs and
// writing the cache's configuration) keep CommandTimeout and take moments. Every attempt reads the
// provisioning token anew as it starts (FetchRequest.Token, fetchCredential.renew), so it presents
// the token as its file stands then, not as it stood when the fetch began. A transfer from GitHub
// that fails transiently (transientCloneFailure) is run again after the next of fetchBackoff's
// waits, once per wait, its failure logged and, in the first fill, whatever a failed attempt left in
// the temporary sibling removed first, and no retry starts past the bound. A transfer still failing
// after the last wait, and every other failure, is the answer at once. Each attempt's stderr has
// every token the fetch has read replaced by *** as soon as the attempt returns, so nothing Fetch
// logs or returns carries one, wherever git echoed it.
//
// A failure whose cause is outside the issue's volume wraps ErrOutsideVolume, and keeps its text: a
// read of the provisioning token that failed, or a transfer or ref listing from GitHub that
// outsideVolumeFailure reads so, retried or not. Every other failure is the answer unchanged.
func Fetch(ctx context.Context, run Runner, request FetchRequest) error {
	cache, err := CacheRepository(request.Root, request.Repo)
	if err != nil {
		return err
	}
	if request.Token == nil {
		return errors.New("workspace fetch token is required")
	}
	token, err := request.Token()
	if err != nil {
		return OutsideVolume(err)
	}
	github := gitHubSource{token: func() (string, error) { return token, nil }, credentialDir: request.CredentialDir}
	if err := github.check(request.Repo); err != nil {
		return err
	}
	if request.Log == nil {
		return errors.New("workspace fetch log is required")
	}
	if request.Clock == nil {
		return errors.New("workspace fetch clock is required")
	}
	credential, err := github.open(request.Repo, "", "")
	if err != nil {
		return OutsideVolume(err)
	}
	credential.env = request.Origin.trust(credential.env)
	defer func() {
		_ = credential.remove()
	}()
	present, err := OwnCacheRepository(cache, request.Repo, request.Clock.Now(), request.Log)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(cache), 0o700); err != nil {
		return fmt.Errorf("create cache parent: %w", err)
	}
	held := newFetchCredential(credential, request.Token)
	if present {
		deadline := request.Clock.Now().Add(request.bound())
		if _, err := fetchDefaultBranch(ctx, run, request, cache, held, deadline, false); err != nil {
			return err
		}
		fetched, err := repositoryRefs(ctx, run, cache)
		if err != nil {
			return err
		}
		if err := followHead(ctx, run, request, cache, fetched, held, deadline); err != nil {
			return err
		}
		return credential.remove()
	}

	staging, err := stageBeside(cache, request.Log)
	if err != nil {
		return err
	}
	defer func() {
		_ = rolefile.RemoveTree(staging)
	}()
	if _, err := RunChecked(ctx, run, slices.Concat(isolatedGit, []string{"init", "--bare", "--quiet", staging}), isolatedGitConfig, filepath.Dir(staging)); err != nil {
		return err
	}
	if err := cacheConfiguration(ctx, run, staging); err != nil {
		return err
	}
	target, err := fetchDefaultBranch(ctx, run, request, staging, held, request.Clock.Now().Add(request.bound()), true)
	if err != nil {
		return err
	}
	if _, err := CacheGit(ctx, run, staging, "symbolic-ref", "HEAD", target); err != nil {
		return err
	}
	if err := os.Rename(staging, cache); err != nil {
		return fmt.Errorf("move the fetched repository into the cache at %s: %w", cache, err)
	}
	return credential.remove()
}

func fetchDefaultBranch(ctx context.Context, run Runner, request FetchRequest, gitDir string, held *fetchCredential, deadline time.Time, sweep bool) (string, error) {
	target, err := remoteHead(ctx, run, request, gitDir, held, deadline)
	if err != nil {
		return "", err
	}
	if target == "" {
		return "", fmt.Errorf("GitHub names no default branch for %s", request.Repo)
	}
	transfer := cacheFetchInto(gitDir, request.Origin.URL(request.Repo), target)
	if sweep {
		transfer.sweep = gitDir
	}
	if _, err := transferWithRetries(ctx, run, request, transfer, held, deadline); err != nil {
		return "", err
	}
	return target, nil
}

func cacheFetchInto(gitDir, url, target string) gitHubTransfer {
	return gitHubTransfer{
		verb: "fetch",
		argv: slices.Concat(isolatedGit, []string{
			"-c", "gc.auto=0", "-c", "maintenance.auto=false",
			"--git-dir=" + gitDir, "fetch", "--no-tags", "--prune", "--quiet", url,
			"+" + target + ":" + target,
		}),
		dir: gitDir,
	}
}

func remoteHead(ctx context.Context, run Runner, request FetchRequest, gitDir string, held *fetchCredential, deadline time.Time) (string, error) {
	target, _, err := remoteRefs(ctx, run, request, gitDir, held, deadline)
	return target, err
}

func remoteRefs(ctx context.Context, run Runner, request FetchRequest, gitDir string, held *fetchCredential, deadline time.Time, patterns ...string) (string, map[string]string, error) {
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir, "ls-remote", "--symref", request.Origin.URL(request.Repo), "HEAD"}, patterns)
	result, err := transferWithRetries(ctx, run, request, gitHubTransfer{verb: "ls-remote", argv: argv, dir: gitDir}, held, deadline)
	if err != nil {
		return "", nil, fmt.Errorf("read GitHub's default branch of %s: %w", request.Repo, err)
	}
	target := ""
	listed := map[string]string{}
	for _, line := range strings.Split(result.Stdout, "\n") {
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

func followHead(ctx context.Context, run Runner, request FetchRequest, gitDir string, fetched map[string]string, held *fetchCredential, deadline time.Time) error {
	target, err := remoteHead(ctx, run, request, gitDir, held, deadline)
	if err != nil {
		return err
	}
	if target == "" {
		return nil
	}
	symbolicRef := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir, "symbolic-ref", "--quiet", "HEAD"})
	current, err := runCommandTimeout(ctx, run, symbolicRef, isolatedGitConfig, gitDir, run.Timeout())
	if err := answered(symbolicRef, current, err); err != nil {
		return err
	}
	was := strings.TrimSpace(current.Stdout)
	if was == target {
		return nil
	}
	if _, ok := fetched[target]; !ok {
		request.Log(fmt.Sprintf("GitHub's default branch of %s is now %s, which this fetch did not bring: HEAD stays at %s until a fetch brings it", request.Repo, strings.TrimPrefix(target, "refs/heads/"), cmp.Or(was, "nothing")))
		return nil
	}
	if _, err := CacheGit(ctx, run, gitDir, "symbolic-ref", "HEAD", target); err != nil {
		return err
	}
	request.Log(fmt.Sprintf("the default branch of %s is now %s (HEAD named %s)", request.Repo, strings.TrimPrefix(target, "refs/heads/"), cmp.Or(was, "nothing")))
	return nil
}

func repositoryRefs(ctx context.Context, run Runner, gitDir string) (map[string]string, error) {
	listed, err := CacheGit(ctx, run, gitDir, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(listed.Stdout), "\n") {
		if ref, id, ok := strings.Cut(line, " "); ok {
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

var cacheClient = &http.Client{Transport: &http.Transport{Proxy: nil, ForceAttemptHTTP2: false}}

// CachePoll is how long Fetch waits between two asks of a repository cache that is not ready.
const CachePoll = 10 * time.Second

// CacheStartTimeout is the share of CacheWaitTimeout a repository cache's pod has to be scheduled
// and its volume bound before its first fill begins.
const CacheStartTimeout = 10 * time.Minute

// CacheWaitTimeout bounds Fetch's wait on a repository cache that is not ready: the cache's own
// first fill, which may take up to CacheFetchTimeout, and CacheStartTimeout for its pod to be
// scheduled and its volume bound. A pod launched while a large repository's first fill runs waits
// it out rather than failing its fetch, which the daemon would count as one of its claim's launch
// failures (launch_failure_limit, 3 by default), so a first fill that finishes within
// CacheFetchTimeout never ends a claim failed. The cost is that a waiting pod holds its node
// reservation, and its launch the issue's lifecycle lane, for up to the whole wait. That happens
// while a first fill runs, and also whenever the cache never becomes ready. The daemon's wait for
// the pod's launcher (sandbox's awaitRoleLauncher) ends sooner where the pod's disk is new, so its
// fill can only come from the cache, and the cache has not been ready at any moment of the fill's
// attempt: once it sees the cache's container failing (a crash loop, on a repository whose object
// format the cache cannot fetch, say) or its pod failed, or the cache still starting past
// CacheStartTimeout (its pod not scheduled, or its volume not bound), it gives the pod no more time
// and gives up at worker_boot_timeout_seconds. Nothing cuts the wait short for a first fill that
// runs past CacheFetchTimeout and starts again from nothing, so each such launch spends 130 minutes
// rather than 40 before its fetch fails, and a claim takes about three times as long to reach its
// launch_failure_limit.
const CacheWaitTimeout = CacheFetchTimeout + CacheStartTimeout

// FetchBudget is the issue-pod fill's clocked budget: CacheWaitTimeout for a narrowed cache to
// become ready, then BucketFetchTimeout for the attempt on the cache's bucket (its /packs, its
// downloads and their verification), then FetchTimeout to verify the tar StreamCache unpacked when
// that attempt failed, and FetchTimeout for the GitHub delta, which has a bound of its own so that
// a slow verification cannot leave the delta minutes to run in (sjawhar/legion#2235): 205 minutes.
// A bucket attempt that runs its whole bound and fails leaves /tar's verification and the delta
// theirs. The tar stream itself holds its low-speed bound instead of a clock, so a stream that keeps
// progressing may run longer. CloneTimeout separately bounds the Jujutsu setup after these stages,
// and CheckoutTimeout bounds the workspace checkout (sandbox.Runtime.ProvisionBound sums the three).
const FetchBudget = CacheWaitTimeout + BucketFetchTimeout + FetchTimeout + FetchTimeout

func waitForCache(ctx context.Context, request CacheStream) error {
	deadline := request.Clock.Now().Add(CacheWaitTimeout)
	var logged string
	var loggedAt time.Time
	for {
		why, err := cacheNotReady(ctx, request, min(cacheAsk, deadline.Sub(request.Clock.Now())))
		if err != nil {
			return err
		}
		if why == "" {
			return nil
		}
		now := request.Clock.Now()
		if !now.Add(CachePoll).Before(deadline) {
			return fmt.Errorf("the repository cache %s was not ready within %s: %s", request.URL, CacheWaitTimeout, why)
		}
		if why != logged || now.Sub(loggedAt) >= time.Minute {
			request.Log(fmt.Sprintf("waiting for the repository cache %s to be ready: %s", request.URL, why))
			logged, loggedAt = why, now
		}
		if err := request.Clock.Sleep(ctx, CachePoll); err != nil {
			return fmt.Errorf("the wait for the repository cache %s ended: %w", request.URL, err)
		}
	}
}

const cacheAsk = 30 * time.Second

func cacheNotReady(ctx context.Context, request CacheStream, timeout time.Duration) (string, error) {
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	response, err := askCache(bounded, request, "/healthz", false)
	if response == nil {
		return err.Error(), nil
	}
	defer response.Body.Close()
	if err != nil {
		return "", err
	}
	cache := strings.TrimSuffix(request.URL, "/")
	if response.StatusCode != http.StatusOK {
		return fmt.Sprintf("GET %s/healthz answered %s", cache, response.Status), nil
	}
	var health struct {
		Ready             bool `json:"ready"`
		DefaultBranchOnly bool `json:"defaultBranchOnly"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&health); err != nil {
		return fmt.Sprintf("GET %s/healthz answered a body that is not the cache's health: %v", cache, err), nil
	}
	if !health.Ready {
		return fmt.Sprintf("GET %s/healthz answered not ready", cache), nil
	}
	if !health.DefaultBranchOnly {
		return fmt.Sprintf("GET %s/healthz answered ready without defaultBranchOnly", cache), nil
	}
	return "", nil
}

func askCache(ctx context.Context, request CacheStream, path string, withToken bool) (*http.Response, error) {
	cache := strings.TrimSuffix(request.URL, "/")
	ask, err := http.NewRequestWithContext(ctx, http.MethodGet, cache+path, nil)
	if err != nil {
		return nil, err
	}
	if withToken {
		ask.Header.Set("Authorization", "Bearer "+request.Token)
	}
	response, err := cacheClient.Do(ask)
	if err != nil {
		return nil, err
	}
	if withToken && response.StatusCode == http.StatusUnauthorized {
		return response, fmt.Errorf("ask the repository cache %s: GET %s%s answered %s: it is not the cache whose token this pod holds", request.URL, cache, path, response.Status)
	}
	if named := strings.TrimSpace(response.Header.Get(CacheRepositoryHeader)); !strings.EqualFold(named, request.Repo.String()) {
		shown := named
		if shown == "" {
			shown = `""`
		}
		return response, fmt.Errorf("the repository cache %s is the repository cache of %s, not of %s", request.URL, shown, request.Repo)
	}
	return response, nil
}

func unpackCacheInto(ctx context.Context, run Runner, request CacheStream, gitDir string) (int64, string, error) {
	bounded, cancel := context.WithCancel(ctx)
	defer cancel()
	stream := &countingReader{window: time.After}
	stream.watchStall(bounded, cancel)
	response, err := askCache(bounded, request, "/tar", true)
	if response != nil {
		defer response.Body.Close()
	}
	if err != nil {
		return 0, "", OutsideVolume(stream.stalledBy(err))
	}
	if response.StatusCode != http.StatusOK {
		return 0, "", OutsideVolume(fmt.Errorf("GET %s answered %s", response.Request.URL, response.Status))
	}
	stream.reader = response.Body
	archive := tar.NewReader(stream)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, "", fmt.Errorf("read the repository cache's tar: %w", err)
		}
		if err := unpackEntry(gitDir, header, archive); err != nil {
			return 0, "", err
		}
	}
	if _, err := io.Copy(io.Discard, stream); err != nil {
		return 0, "", fmt.Errorf("read the repository cache's tar: %w", err)
	}
	return stream.read.Load(), strings.TrimSpace(response.Header.Get(VerifiedHistoryHeader)), nil
}

func verifyCache(ctx context.Context, run Runner, clock Clock, steps Steps, gitDir string, deadline time.Time, whose string, bound time.Duration, indexHere bool, vouched string) (taken, missed string, err error) {
	steps.Begin("pack-check")
	packDir := filepath.Join(gitDir, "objects", "pack")
	entries, _ := os.ReadDir(packDir)
	hash, err := ObjectHash(ctx, run, gitDir)
	if err != nil {
		return "", "", err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "pack-") || !strings.HasSuffix(name, ".pack") {
			continue
		}
		pack := filepath.Join(packDir, name)
		index := strings.TrimSuffix(pack, ".pack") + ".idx"
		indexed, err := pathExists(index)
		if err != nil {
			return "", "", err
		}
		if indexed {
			if err := packChecksums(pack, index, hash); err != nil {
				return "", "", fmt.Errorf("the repository cache's pack %s, which does not verify: %w", name, err)
			}
			continue
		}
		if !indexHere {
			return "", "", fmt.Errorf("the repository cache's pack %s came without its index, which this fill does not write", name)
		}
		left, err := remaining(clock, deadline, whose, bound, "indexing the repository cache's pack "+name)
		if err != nil {
			return "", "", err
		}
		if _, err := CacheGitWithin(ctx, run, gitDir, left, "index-pack", pack); err != nil {
			return "", "", fmt.Errorf("the repository cache's pack %s, which does not verify: %w", name, err)
		}
	}
	steps.Begin("history-check")
	left, err := remaining(clock, deadline, whose, bound, "checking the repository cache's history is whole")
	if err != nil {
		return "", "", err
	}
	if vouched != "" {
		files, err := HistoryOf(gitDir, hash().Size())
		unlisted, unlistedErr := UnlistedRefs(gitDir)
		switch held := HistoryDigest(files); {
		case err != nil:
			missed = "a history it could not read: " + err.Error()
		case unlistedErr != nil:
			missed = "refs it could not read: " + unlistedErr.Error()
		case len(unlisted) > 0:
			missed = "refs no digest names: " + strings.Join(unlisted, " ")
		case held != vouched:
			missed = held
		default:
			if err := ctx.Err(); err != nil {
				return "", "", err
			}
			if _, err := remaining(clock, deadline, whose, bound, "checking the repository cache's history is whole"); err != nil {
				return "", "", err
			}
			return vouched, "", nil
		}
	}
	fsck := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir, "fsck", "--connectivity-only", "--no-dangling", "--no-progress"})
	result, err := runCommandTimeout(ctx, run, fsck, isolatedGitConfig, gitDir, left)
	if err == nil && result.TimedOut {
		return "", missed, fmt.Errorf("the %s %s bound %w", whose, bound, errHistoryCheckRanOut)
	}
	if _, err := checkedResult(fsck, result, err); err != nil {
		return "", missed, fmt.Errorf("%w: %w", errHistoryNotWhole, err)
	}
	return "", missed, nil
}

var errHistoryNotWhole = errors.New("the repository cache's history is not whole")

var errHistoryCheckRanOut = errors.New("ran out while checking the repository cache's history is whole")

// ObjectHash is the hash function the repository at gitDir names its objects with, as git reports
// it (`git rev-parse --show-object-format`). Every checksum a pack and its index carry is that
// hash's, so its size is how those files end. Today it is always sha1: the fill streams into the
// .git of a clone it makes with `git init`, StreamCache makes a bare repository with `git init
// --bare` under no configuration only where its caller names none, and the repository cache
// refuses any object format but sha1 (cacheConfigKeys), so a SHA-256 cache is refused at its pack's
// checksum. The sha256 case is for a git whose default format has changed, and reads the same file
// layout with 32-byte hashes.
func ObjectHash(ctx context.Context, run Runner, gitDir string) (func() hash.Hash, error) {
	named, err := CacheGit(ctx, run, gitDir, "rev-parse", "--show-object-format")
	if err != nil {
		return nil, err
	}
	switch format := strings.TrimSpace(named.Stdout); format {
	case "sha1":
		return sha1.New, nil
	case "sha256":
		return sha256.New, nil
	default:
		return nil, fmt.Errorf("the repository at %s names its objects with %q, which this fetch does not know", gitDir, format)
	}
}

func packChecksums(pack, index string, hash func() hash.Hash) error {
	packHash, err := trailingHash(pack, hash)
	if err != nil {
		return err
	}
	if _, err := trailingHash(index, hash); err != nil {
		return err
	}
	size := hash().Size()
	indexed := make([]byte, size)
	file, err := os.Open(index)
	if err != nil {
		return err
	}
	defer func() {
		_ = file.Close()
	}()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() < int64(2*size) {
		return fmt.Errorf("its index %s is %d bytes, too short to hold the checksums git writes", filepath.Base(index), info.Size())
	}
	if _, err := file.ReadAt(indexed, info.Size()-int64(2*size)); err != nil {
		return fmt.Errorf("read the pack checksum its index %s records: %w", filepath.Base(index), err)
	}
	if !bytes.Equal(indexed, packHash) {
		return fmt.Errorf("its index %s indexes the pack %x, not this one", filepath.Base(index), indexed)
	}
	return nil
}

func trailingHash(path string, hash func() hash.Hash) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = file.Close()
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	sum := hash()
	size := int64(sum.Size())
	if info.Size() < size {
		return nil, fmt.Errorf("%s is %d bytes, too short to hold the checksum git writes", filepath.Base(path), info.Size())
	}
	if _, err := io.Copy(sum, io.LimitReader(file, info.Size()-size)); err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	written := make([]byte, size)
	if _, err := file.ReadAt(written, info.Size()-size); err != nil {
		return nil, fmt.Errorf("read the checksum of %s: %w", filepath.Base(path), err)
	}
	if computed := sum.Sum(nil); !bytes.Equal(computed, written) {
		return nil, fmt.Errorf("%s carries the checksum %x over bytes that hash to %x", filepath.Base(path), written, computed)
	}
	return written, nil
}

func remaining(clock Clock, deadline time.Time, whose string, bound time.Duration, what string) (time.Duration, error) {
	left := deadline.Sub(clock.Now())
	if left <= 0 {
		return 0, fmt.Errorf("the %s %s bound ran out before %s", whose, bound, what)
	}
	return left, nil
}

func unpackEntry(gitDir string, header *tar.Header, body io.Reader) error {
	name := strings.TrimSuffix(header.Name, "/")
	if !filepath.IsLocal(filepath.FromSlash(name)) || path.Clean(name) != name {
		return fmt.Errorf("the repository cache's tar holds %q, which is not a path inside the clone's git directory", name)
	}
	dir := header.Typeflag == tar.TypeDir
	if !dir && header.Typeflag != tar.TypeReg {
		return fmt.Errorf("the repository cache's tar holds %q, which is neither a regular file nor a directory", name)
	}
	if !CacheEntry(name, dir) {
		return fmt.Errorf("the repository cache's tar holds %q, which is not one of a repository's refs or packs", name)
	}
	target := filepath.Join(gitDir, filepath.FromSlash(name))
	if dir {
		return os.MkdirAll(target, 0o755)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, body); err != nil {
		_ = file.Close()
		return fmt.Errorf("read %s from the repository cache's tar: %w", name, err)
	}
	return file.Close()
}

type countingReader struct {
	reader  io.Reader
	window  func(d time.Duration) <-chan time.Time
	read    atomic.Int64
	stalled atomic.Bool
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.read.Add(int64(n))
	return n, r.stalledBy(err)
}

func (r *countingReader) watchStall(ctx context.Context, stop context.CancelFunc) {
	window, at := r.window(CacheStreamLowSpeedTime), r.read.Load()
	go r.judgeWindows(ctx, stop, window, at)
}

func (r *countingReader) judgeWindows(ctx context.Context, stop context.CancelFunc, window <-chan time.Time, at int64) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-window:
		}
		read := r.read.Load()
		if read-at < CacheStreamLowSpeedBytes {
			r.stalled.Store(true)
			stop()
			return
		}
		at = read
		window = r.window(CacheStreamLowSpeedTime)
	}
}

func (r *countingReader) stalledBy(err error) error {
	if err == nil || !r.stalled.Load() {
		return err
	}
	return fmt.Errorf("%w: %w", errStreamStalled, err)
}

var errStreamStalled = fmt.Errorf("the repository cache delivered less than %d bytes in %s, the low-speed bound below which its stream is ended", CacheStreamLowSpeedBytes, CacheStreamLowSpeedTime)

type gitHubTransfer struct {
	verb  string
	argv  []string
	dir   string
	sweep string
}

func stageBeside(destination string, log func(string)) (string, error) {
	parent := filepath.Dir(destination)
	prefix := filepath.Base(destination) + cloneSuffix
	entries, _ := os.ReadDir(parent)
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
	staging, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return "", fmt.Errorf("create the clone's temporary directory beside %s: %w", destination, err)
	}
	return staging, nil
}

const cloneSuffix = ".clone-"

func cacheConfiguration(ctx context.Context, run Runner, gitDir string) error {
	for _, pair := range [][2]string{{"gc.auto", "0"}, {"maintenance.auto", "false"}, {"fetch.unpackLimit", "1"}} {
		if _, err := CacheGit(ctx, run, gitDir, "config", pair[0], pair[1]); err != nil {
			return err
		}
	}
	return nil
}

// CacheGit runs git on gitDir — the repository cache's bare repository or an issue pod clone's
// .git — under the runner's slow-command budget, holding no credential and reading no configuration
// but that repository's own and the pack settings isolatedGit names. It runs in gitDir itself,
// which is there whenever something reads or tends it, so no caller has to name a directory and no
// child of this package's takes the one the process happens to run in.
func CacheGit(ctx context.Context, run Runner, gitDir string, args ...string) (Result, error) {
	return RunChecked(ctx, run, slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir}, args), isolatedGitConfig, gitDir)
}

// CacheGitWithin is CacheGit bounded by timeout instead of the runner's slow-command budget: for a
// command on such a repository whose duration follows the repository's size, as the cache's repack
// does. A `-c` among args comes after isolatedGit's, so it wins over them for its key.
func CacheGitWithin(ctx context.Context, run Runner, gitDir string, timeout time.Duration, args ...string) (Result, error) {
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir}, args)
	result, err := runCommandTimeout(ctx, run, argv, isolatedGitConfig, gitDir, timeout)
	return checkedResult(argv, result, err)
}

func transferWithRetries(ctx context.Context, run Runner, request FetchRequest, transfer gitHubTransfer, held *fetchCredential, deadline time.Time) (Result, error) {
	now := request.Clock.Now()
	if _, err := remaining(request.Clock, deadline, "fetch's", request.bound(), "the "+transfer.verb+" from GitHub"); err != nil {
		return Result{}, err
	}
	for attempt := 1; ; attempt++ {
		if err := held.renew(); err != nil {
			return Result{}, fmt.Errorf("%s attempt %d: %w", transfer.verb, attempt, err)
		}
		result, runErr := runCommandTimeout(ctx, run, transfer.argv, held.env, transfer.dir, deadline.Sub(now))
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
		if transfer.sweep != "" {
			if err := RemoveStaleCacheLocks(transfer.sweep, request.Clock.Now(), request.Log); err != nil {
				return Result{}, fmt.Errorf("remove what %s attempt %d left in %s: %w", transfer.verb, attempt, transfer.sweep, err)
			}
		}
		if err := request.Clock.Sleep(ctx, wait); err != nil {
			return Result{}, fmt.Errorf("%w\nthe wait before %s attempt %d ended: %w", failed, transfer.verb, attempt+1, err)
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

func (c *fetchCredential) scrub(text string) string {
	for _, token := range c.held {
		text = strings.ReplaceAll(text, token, "***")
	}
	return text
}

// Clock is the time Fetch's retries read and wait on: clock.Real(), or a test's own. It is a
// narrowing of the module's clock.Clock to the two calls Fetch makes, so a test's fake needs only
// those.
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
