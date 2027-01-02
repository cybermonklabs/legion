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
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/httpoutage"
	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
)

var isolatedGitConfig = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}

var isolatedGit = func() []string {
	argv := []string{"git"}
	for _, pair := range packWindowConfig {
		argv = append(argv, "-c", pair[0]+"="+pair[1])
	}
	return slices.Clip(argv)
}()

type FetchRequest struct {
	Repo          ghrepo.Repository
	Origin        GitOrigin
	Token         func() (string, error)
	CredentialDir string
	Root          string
	Log           func(line string)
	Clock         Clock
	Bound         time.Duration
	Resumed       func(tip string)
}

type CacheStream struct {
	Repo        ghrepo.Repository
	URL         string
	Token       string
	Log         func(string)
	Clock       Clock
	Bound       time.Duration
	Tip         string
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
		err = withoutToken{err, stream.Token}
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
	r.Source, r.TarReason = SourceTar, scrubToken(failure.Error(), stream.Token)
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
			r.VouchMissed = scrubToken(vouched+" vouched for, the clone holds "+r.VouchMissed, stream.Token)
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

const CacheFetchTimeout = 2 * time.Hour

const CacheRepositoryHeader = "Legion-Repository"

const InitExitUsage = 2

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

type withoutToken struct {
	err   error
	token string
}

func (e withoutToken) Error() string { return scrubToken(e.err.Error(), e.token) }
func (e withoutToken) Unwrap() error { return e.err }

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
	var listing *remoteListing
	if present {
		deadline := request.Clock.Now().Add(request.bound())
		listed, err := remoteRefs(ctx, run, request, cache, held, deadline)
		if err != nil {
			return err
		}
		listing = &listed
		if present, err = cacheInListedFormat(ctx, run, request, cache, listed); err != nil {
			return err
		}
		if present {
			if err := refreshCache(ctx, run, request, cache, listed, held, deadline); err != nil {
				return err
			}
			return credential.remove()
		}
	}

	staging, err := stageBeside(cache, request.Log)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if keep {
			if err := keepDownload(staging, cache, request.Log); err != nil {
				request.Log(fmt.Sprintf("could not keep the download in %s: %s", staging, flatLine(err)))
			}
		}
		_ = rolefile.RemoveTree(staging)
	}()
	deadline := request.Clock.Now().Add(request.bound())
	if listing == nil {
		listed, err := remoteRefs(ctx, run, request, staging, held, deadline)
		if err != nil {
			return err
		}
		listing = &listed
	}
	if _, err := RunChecked(ctx, run, slices.Concat(isolatedGit, []string{"init", "--bare", "--quiet"}, listing.objectFormatArgs(), []string{staging}), isolatedGitConfig, filepath.Dir(staging)); err != nil {
		return err
	}
	if err := cacheConfiguration(ctx, run, staging); err != nil {
		return err
	}
	resumed, err := fillFromKeptDownload(ctx, run, request, staging, cache, *listing)
	if err != nil {
		keep = errors.Is(err, errCutByBound) || ctx.Err() != nil
		return err
	}
	if resumed != "" {
		if err := landClone(staging, cache); err != nil {
			return err
		}
		if request.Resumed != nil {
			request.Resumed(resumed)
		}
		if err := refreshCache(ctx, run, request, cache, *listing, held, request.Clock.Now().Add(request.bound())); err != nil {
			return err
		}
		return credential.remove()
	}
	if err := recordDownloadTip(staging, listing.Head, listing.HeadID); err != nil {
		return err
	}
	target, err := fetchDefaultBranch(ctx, run, request, staging, *listing, held, deadline, true)
	if err != nil {
		keep = errors.Is(err, errCutByBound) || ctx.Err() != nil
		return err
	}
	if _, err := CacheGit(ctx, run, staging, "symbolic-ref", "HEAD", target); err != nil {
		return err
	}
	if err := landClone(staging, cache); err != nil {
		return err
	}
	return credential.remove()
}

func refreshCache(ctx context.Context, run Runner, request FetchRequest, cache string, listed remoteListing, held *fetchCredential, deadline time.Time) error {
	if _, err := fetchDefaultBranch(ctx, run, request, cache, listed, held, deadline, false); err != nil {
		return err
	}
	fetched, err := repositoryRefs(ctx, run, cache)
	if err != nil {
		return err
	}
	return followHead(ctx, run, request, cache, fetched, held, deadline)
}

func cacheInListedFormat(ctx context.Context, run Runner, request FetchRequest, gitDir string, listing remoteListing) (bool, error) {
	format, ok := listing.Format()
	if !ok {
		return true, nil
	}
	named, err := CacheGit(ctx, run, gitDir, "rev-parse", "--show-object-format")
	if err != nil {
		return false, err
	}
	current := strings.TrimSpace(named.Stdout)
	if current == format {
		return true, nil
	}
	return false, removeForeignCache(gitDir, request.Repo.String(), fmt.Sprintf("its object format is %s, and GitHub's is %s", current, format), request.Log)
}

func fetchDefaultBranch(ctx context.Context, run Runner, request FetchRequest, gitDir string, listing remoteListing, held *fetchCredential, deadline time.Time, sweep bool) (string, error) {
	target := listing.Head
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

func remoteRefs(ctx context.Context, run Runner, request FetchRequest, gitDir string, held *fetchCredential, deadline time.Time, patterns ...string) (remoteListing, error) {
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir, "ls-remote", "--symref", request.Origin.URL(request.Repo), "HEAD"}, patterns)
	result, err := transferWithRetries(ctx, run, request, gitHubTransfer{verb: "ls-remote", argv: argv, dir: gitDir}, held, deadline)
	if err != nil {
		return remoteListing{}, fmt.Errorf("read GitHub's default branch of %s: %w", request.Repo, err)
	}
	listing, err := parseRemoteListing(result.Stdout)
	if err != nil {
		return remoteListing{}, fmt.Errorf("read GitHub's default branch of %s: %w", request.Repo, err)
	}
	if listing.Head != "" && !strings.HasPrefix(listing.Head, "refs/heads/") {
		return remoteListing{}, fmt.Errorf("GitHub's HEAD of %s names %q, not a branch", request.Repo, listing.Head)
	}
	return listing, nil
}

type remoteListing struct {
	Head   string
	HeadID string
	Refs   map[string]string
}

func parseRemoteListing(stdout string) (remoteListing, error) {
	listing := remoteListing{Refs: map[string]string{}}
	for _, line := range strings.Split(stdout, "\n") {
		if target, symbolic := strings.CutPrefix(line, "ref: "); symbolic {
			if ref, name, ok := strings.Cut(target, "\t"); ok && name == "HEAD" {
				listing.Head = ref
			}
			continue
		}
		id, ref, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		if !commitid.Valid(id) {
			return remoteListing{}, fmt.Errorf("git ls-remote listed %s at %q, which is no whole commit id", ref, id)
		}
		if ref == "HEAD" {
			listing.HeadID = id
		} else {
			listing.Refs[ref] = id
		}
	}
	return listing, nil
}

func (l remoteListing) Format() (string, bool) {
	id := l.HeadID
	for _, ref := range l.Refs {
		if id != "" {
			break
		}
		id = ref
	}
	format := commitid.FormatName(id)
	return format, format != ""
}

func (l remoteListing) objectFormatArgs() []string {
	format, ok := l.Format()
	if !ok {
		return nil
	}
	return []string{"--object-format=" + format}
}

func followHead(ctx context.Context, run Runner, request FetchRequest, gitDir string, fetched map[string]string, held *fetchCredential, deadline time.Time) error {
	listing, err := remoteRefs(ctx, run, request, gitDir, held, deadline)
	if err != nil {
		return err
	}
	target := listing.Head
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

const CachePoll = 10 * time.Second

const CacheStartTimeout = 10 * time.Minute

const CacheWaitTimeout = CacheFetchTimeout + CacheStartTimeout

// CacheFetchWait bounds how long a fill waits while the repository cache fetches the
// CacheStream's Tip, the default branch's tip GitHub listed, within CacheWaitTimeout. Past
// it the fill takes the clone as it is and fetches the rest from GitHub itself, as it does
// for any tip the cache lacks.
const CacheFetchWait = 5 * time.Minute

const FetchBudget = CacheWaitTimeout + BucketFetchTimeout + FetchTimeout + FetchTimeout

func waitForCache(ctx context.Context, request CacheStream) error {
	deadline := request.Clock.Now().Add(CacheWaitTimeout)
	var logged string
	var loggedAt, fetchingSince time.Time
	for {
		now := request.Clock.Now()
		// The wait for the cache's fetch counts from the ask that first found it fetching, and
		// no ask or pause runs past CacheFetchWait from then.
		gaveUp := fetchingSince.Add(CacheFetchWait)
		if request.Tip != "" && !fetchingSince.IsZero() && !now.Before(gaveUp) {
			request.Log(fmt.Sprintf("the repository cache %s fetched %s for over %s: this pod takes the clone as it is and fetches the rest from GitHub", request.URL, request.Tip, CacheFetchWait))
			request.Tip = ""
		}
		timeout := min(cacheAsk, deadline.Sub(now))
		if request.Tip != "" && !fetchingSince.IsZero() {
			timeout = min(timeout, gaveUp.Sub(now))
		}
		why, fetching, err := cacheNotReady(ctx, request, timeout)
		if err != nil {
			return err
		}
		if why == "" {
			return nil
		}
		if fetching && fetchingSince.IsZero() {
			fetchingSince, gaveUp = now, now.Add(CacheFetchWait)
		}
		now = request.Clock.Now()
		if !now.Add(CachePoll).Before(deadline) {
			return fmt.Errorf("the repository cache %s was not ready within %s: %s", request.URL, CacheWaitTimeout, why)
		}
		if why != logged || now.Sub(loggedAt) >= time.Minute {
			request.Log(fmt.Sprintf("waiting for the repository cache %s to be ready: %s", request.URL, why))
			logged, loggedAt = why, now
		}
		pause := CachePoll
		if request.Tip != "" && !fetchingSince.IsZero() {
			if pause = min(pause, gaveUp.Sub(now)); pause <= 0 {
				continue
			}
		}
		if err := request.Clock.Sleep(ctx, pause); err != nil {
			return fmt.Errorf("the wait for the repository cache %s ended: %w", request.URL, err)
		}
	}
}

const cacheAsk = 30 * time.Second

// cacheNotReady says why the cache cannot serve yet. With a tip, the cache holds the ask
// while it fetches a tip its default branch lacks, and answers 503 naming the tip: then
// fetching is true.
func cacheNotReady(ctx context.Context, request CacheStream, timeout time.Duration) (why string, fetching bool, err error) {
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	path := "/healthz"
	if request.Tip != "" {
		path += "?tip=" + url.QueryEscape(request.Tip)
	}
	response, err := askCache(bounded, request, path, false)
	if response == nil {
		return err.Error(), false, nil
	}
	defer response.Body.Close()
	if err != nil {
		return "", false, err
	}
	cache := strings.TrimSuffix(request.URL, "/")
	var health struct {
		Ready             bool   `json:"ready"`
		DefaultBranchOnly bool   `json:"defaultBranchOnly"`
		Fetching          string `json:"fetching"`
	}
	decoded := json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&health)
	if response.StatusCode != http.StatusOK {
		if decoded == nil && health.Ready && request.Tip != "" && health.Fetching == request.Tip {
			return "it fetches " + request.Tip + ", the tip GitHub named", true, nil
		}
		return fmt.Sprintf("GET %s/healthz answered %s", cache, response.Status), false, nil
	}
	if decoded != nil {
		return fmt.Sprintf("GET %s/healthz answered a body that is not the cache's health: %v", cache, decoded), false, nil
	}
	if !health.Ready {
		return fmt.Sprintf("GET %s/healthz answered not ready", cache), false, nil
	}
	if !health.DefaultBranchOnly {
		return fmt.Sprintf("GET %s/healthz answered ready without defaultBranchOnly", cache), false, nil
	}
	return "", false, nil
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
		if err := keepDownload(left, destination, log); err != nil {
			log(fmt.Sprintf("could not keep the download in %s: %s", left, flatLine(err)))
		}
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

func CacheGit(ctx context.Context, run Runner, gitDir string, args ...string) (Result, error) {
	return RunChecked(ctx, run, slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir}, args), isolatedGitConfig, gitDir)
}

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
		result.Stdout, result.Stderr = held.scrub(result.Stdout), held.scrub(result.Stderr)
		_, failed := checkedResult(transfer.argv, result, runErr)
		if failed == nil {
			return result, nil
		}
		if runErr == nil && outsideVolumeFailure(result) {
			failed = OutsideVolume(failed)
		}
		if runErr != nil || !transientCloneFailure(result) {
			if runErr == nil && result.TimedOut {
				return Result{}, cutByBound{failed}
			}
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

type transientRetries struct {
	verb     string
	clock    Clock
	log      func(string)
	deadline time.Time
}

func (r transientRetries) run(ctx context.Context, attempt func() (Result, error)) error {
	for n := 1; ; n++ {
		result, failed := attempt()
		if failed == nil || !transientCloneFailure(result) {
			return failed
		}
		if n > len(fetchBackoff) {
			return fmt.Errorf("%w\n%s attempt %d failed, and a %s is retried at most %d times", failed, r.verb, n, r.verb, len(fetchBackoff))
		}
		wait := fetchBackoff[n-1]
		if !r.clock.Now().Add(wait).Before(r.deadline) {
			return fmt.Errorf("%w\n%s attempt %d failed, and a retry in %s would start past its deadline, %s", failed, r.verb, n, wait, r.deadline.Format(time.RFC3339))
		}
		r.log(fmt.Sprintf("%s attempt %d failed; retrying in %s: %s", r.verb, n, wait,
			strings.ReplaceAll(strings.TrimSpace(result.Stderr), "\n", " | ")))
		if err := r.clock.Sleep(ctx, wait); err != nil {
			return fmt.Errorf("%w\nthe wait before %s attempt %d ended: %w", failed, r.verb, n+1, err)
		}
		if !r.clock.Now().Before(r.deadline) {
			return fmt.Errorf("%w\n%s attempt %d failed, and its retry after the %s wait would start past its deadline, %s", failed, r.verb, n, wait, r.deadline.Format(time.RFC3339))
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
		text = scrubToken(text, token)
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
	rpcFailure    = regexp.MustCompile(`^error: RPC failed; (.*)`)
	httpRefusal   = regexp.MustCompile(`^fatal: (?:repository '.*' not found|Authentication failed for '.*')$`)
	streamCut     = regexp.MustCompile(`^(?:fatal: (?:early EOF|the remote end hung up unexpectedly|protocol error: bad pack header)|[a-z-]+: unexpected disconnect while reading sideband packet)$`)
	statusFailure = regexp.MustCompile(`(?:^HTTP |The requested URL returned error: )(\d+)`)
)

func gitsOwnParts(stderr string) (own []string, fatal string) {
	for line := range strings.SplitSeq(stderr, "\n") {
		afterServer := false
		for part := range strings.SplitSeq(line, "\r") {
			if strings.HasPrefix(part, "remote:") {
				afterServer = true
				continue
			}
			if own = append(own, part); !afterServer && strings.HasPrefix(part, "fatal: ") {
				return own, part
			}
		}
	}
	return own, ""
}

type gitReport struct {
	cause                          string
	caused, accessed, refused, cut bool
}

func readGitsReport(result Result) gitReport {
	if result.trace != nil {
		return result.trace.report(result.Stderr)
	}
	report := gitReport{refused: containsAny(result.Stderr, gitHubRefusals)}
	own, fatal := gitsOwnParts(result.Stderr)
	if httpRefusal.MatchString(fatal) {
		return report
	}
	report.cut = slices.ContainsFunc(own, streamCut.MatchString)
	if access := accessReport.FindStringSubmatch(fatal); access != nil {
		report.cause, report.caused, report.accessed = access[1], true, true
		return report
	}
	for _, part := range own {
		if rpc := rpcFailure.FindStringSubmatch(part); rpc != nil {
			report.cause, report.caused = rpc[1], true
			return report
		}
	}
	return report
}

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

func transientCloneFailure(result Result) bool {
	if result.TimedOut || result.ExitCode != gitFatalExit {
		return false
	}
	report := readGitsReport(result)
	if !report.caused {
		return report.cut
	}
	if status := statusFailure.FindStringSubmatch(report.cause); status != nil {
		return transientStatus(status[1])
	}
	return containsAny(report.cause, curlNetworkFailures)
}

func transientStatus(status string) bool {
	code, err := strconv.Atoi(status)
	return err == nil && code <= 599 && httpoutage.Is(code)
}

const gitHubNotFound = "Repository not found"

var gitHubRefusals = []string{"Authentication failed", gitHubNotFound}

func outsideVolumeFailure(result Result) bool {
	return result.TimedOut || result.ExitCode == gitFatalExit && gitOriginFailure(result)
}

func gitOriginFailure(result Result) bool {
	report := readGitsReport(result)
	if report.refused {
		return true
	}
	if !report.caused {
		return report.cut
	}
	return statusFailure.MatchString(report.cause) || containsAny(report.cause, curlNetworkFailures)
}

func containsAny(text string, needles []string) bool {
	return slices.ContainsFunc(needles, func(needle string) bool { return strings.Contains(text, needle) })
}
