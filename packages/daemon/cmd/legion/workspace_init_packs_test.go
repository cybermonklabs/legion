package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/repocache"
	"github.com/sjawhar/legion/daemon/internal/repocache/fakegcs"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const notServedLine = "workspace-init: source=/tar reason=/packs is not served\n"

const vouchedLine = `(?:workspace-init: history=sha256:[0-9a-f]{64} checked whole by the repository cache\n)?`

func tarSummaryLine(cache string) string {
	return `workspace-init: ([0-9,]+) bytes from the repository cache ` + regexp.QuoteMeta(cache) +
		` in [0-9.]+(?:µs|ms|s), its history verified in [0-9.]+(?:µs|ms|s); ([0-9,]+) bytes from GitHub for the delta \([0-9]+ refs?\)\n`
}

var bucketSummaryLine = regexp.MustCompile(`^workspace-init: ([0-9,]+) bytes from the repository cache http://[^ ]+ \(bucket\) in [0-9.]+(?:µs|ms|s), its history verified in [0-9.]+(?:µs|ms|s); ([0-9,]+) bytes from GitHub for the delta \([0-9]+ refs?\)$`)

type packsCacheRun struct {
	base           string
	double         *fakegcs.Server
	skew           atomic.Int64
	stdout, stderr *lockedBuffer
	stop           func() int
}

func (v *issueVolume) startPacksCache(t *testing.T, bucket bool) (*packsCacheRun, string) {
	t.Helper()
	remote := v.env["WINIT_REMOTE"]
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/main", "planted.txt", "planted\n")
	planted := v.git(t, "--git-dir="+remote, "rev-parse", "refs/heads/main")
	v.git(t, "--git-dir="+remote, "repack", "-a", "-d", "--quiet")
	cache := &packsCacheRun{stdout: &lockedBuffer{}, stderr: &lockedBuffer{}}
	double, err := fakegcs.New(fakegcs.Options{Root: t.TempDir(), Email: repocache.EmulatorEmail, Now: func() time.Time { return time.Now().Add(time.Duration(cache.skew.Load())) }})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the double: %v", err)
	}
	running := double.Serve(listener)
	t.Cleanup(func() { _ = running.Close() })
	cache.double = double
	v.provisionEnv()
	v.env[repocache.CacheTokenFileEnv] = writeCacheToken(t, cmdCacheToken+"\n")
	if bucket {
		v.env[repocache.BucketEnv] = cmdTestBucket
	} else {
		delete(v.env, repocache.BucketEnv)
	}
	cmd := exec.CommandContext(testwait.Context(t), buildLegion(t), append([]string{"workspace-init"}, v.cacheArgs()...)...)
	cmd.Env = append(v.process().environ, "STORAGE_EMULATOR_HOST="+running.Addr())
	cmd.Stdout, cmd.Stderr = cache.stdout, cache.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the cache: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	stopped, code := false, 0
	cache.stop = func() int {
		if !stopped {
			stopped = true
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Errorf("stop the cache: %v", err)
				_ = cmd.Process.Kill()
			}
			if err := testwait.Receive(t, "the cache to stop after SIGTERM", exited); err != nil {
				t.Logf("the cache returned: %v", err)
				code = 1
			}
		}
		return code
	}
	t.Cleanup(func() {
		if stopped {
			return
		}
		if code := cache.stop(); code != 0 {
			t.Errorf("cache exited %d once stopped, stderr %q", code, cache.stderr.String())
		}
	})
	stdout, stderr := cache.stdout, cache.stderr
	wait := testwait.Remaining(t)
	bounded, boundedCancel := context.WithTimeout(context.Background(), wait)
	t.Cleanup(boundedCancel)
	address := ""
	if !testwait.Holds(wait, 10*time.Millisecond, func() bool {
		for _, line := range strings.Split(stdout.String(), "\n") {
			if found, ok := strings.CutPrefix(line, "workspace-init cache: serving acme/widgets on "); ok {
				address = found
			}
		}
		return address != ""
	}) {
		t.Fatalf("cache never said where it serves: stdout %q, stderr %q", stdout.String(), stderr.String())
	}
	cache.base = "http://" + address
	path, bearer := "/healthz", ""
	if bucket {
		path, bearer = "/packs", cmdCacheToken
	}
	var status int
	var body []byte
	if !testwait.Holds(wait, 20*time.Millisecond, func() bool {
		status, _, body = cacheGet(t, bounded, cache.base+path, bearer)
		return status == http.StatusOK && (bucket || bytes.Contains(body, []byte(`"ready":true`)))
	}) {
		t.Fatalf("%s never answered 200: last %d %s; stdout %q, stderr %q", path, status, body, stdout.String(), stderr.String())
	}
	return cache, planted
}

type cachePack struct {
	size   int64
	sha256 string
}

func (v *issueVolume) cachePacks(t *testing.T) map[string]cachePack {
	t.Helper()
	packs := filepath.Join(v.root, "acme", "widgets.git", "objects", "pack")
	entries, err := os.ReadDir(packs)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]cachePack{}
	for _, entry := range entries {
		if !workspace.CacheEntry("objects/pack/"+entry.Name(), false) {
			continue
		}
		content, err := os.ReadFile(filepath.Join(packs, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		files["acme/widgets/objects/pack/"+entry.Name()] = cachePack{size: int64(len(content)), sha256: hex.EncodeToString(sum[:])}
	}
	return files
}

func (v *issueVolume) cacheObjectLines(t *testing.T) ([]string, int64) {
	t.Helper()
	var lines []string
	var size int64
	for name, file := range v.cachePacks(t) {
		lines = append(lines, fmt.Sprintf("workspace-init: bucket object=%s size=%d sha256=%s", name, file.size, file.sha256))
		size += file.size
	}
	if len(lines) != 2 {
		t.Fatalf("the cache's clone holds %q, not one pack and its index", lines)
	}
	slices.Sort(lines)
	return lines, size
}

func requirePrintsNoSecret(t *testing.T, cache *packsCacheRun, stdout, stderr string) {
	t.Helper()
	secrets := []string{cmdCacheToken, provisionToken, "X-Goog-"}
	for _, request := range cache.double.Requests() {
		if request.Route == fakegcs.RouteDownload {
			secrets = append(secrets, request.URL.RawQuery, request.URL.Query().Get("X-Goog-Signature"))
		}
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(stdout+stderr, secret) {
			t.Errorf("the provision printed %q: stdout %q, stderr %q", secret, stdout, stderr)
		}
	}
}

// `provision` says where a fresh clone's history came from, before its summary line, against the
// real cache command and a double of Cloud Storage. From a bucket whose every object holds it
// prints `source=bucket`, one `bucket object=` line for each pack and index with the object's
// name, exact size and the SHA-256 of the cache's own file, which it verified, and then the
// summary of the bucket's bytes and times, the cache named as `<url> (bucket)`, and the delta's;
// its downloads carry no Authorization; the clone's main is the remote's; and a provision onto the
// clone it filled prints the kept clone's line, and no source. A signed download the bucket refuses
// (an address past its expiry) has it print `source=/tar` with the failed download's reason, then
// /tar's summary; a cache with no bucket has it print that /packs is not served, then /tar's
// summary, and sends the double nothing. Between /tar's two lines it may print the cache's vouch
// for the history (vouchedLine). A provision with no cache named prints the line it
// did before the bucket and no source. No provision prints the cache's bearer, the provisioning
// token, or a signed address's query or signature.
func TestWorkspaceInitProvisionReportsPackSource(t *testing.T) {
	t.Parallel()
	t.Run("a bucket whose every object holds fills the clone", func(t *testing.T) {
		t.Parallel()
		v := newIssueVolume(t).withRemote(t, "main")
		cache, _ := v.startPacksCache(t, true)
		remote := v.env["WINIT_REMOTE"]
		v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/main", "advanced.txt", "advanced\n")
		head := v.git(t, "--git-dir="+remote, "rev-parse", "refs/heads/main")
		v.env[cacheURLEnv] = cache.base
		code, stdout, stderr := v.answered(t, "workspace-init provision from the bucket", v.args("LEGION-42"))
		t.Logf("the provision printed %q", stdout)
		if code != 0 {
			t.Fatalf("exit %d, stderr %q, stdout %q", code, stderr, stdout)
		}
		objects, size := v.cacheObjectLines(t)
		lines := strings.Split(strings.TrimSuffix(withoutStepLines(stdout), "\n"), "\n")
		first := slices.Index(lines, "workspace-init: source=bucket")
		if first < 0 || len(lines) < first+len(objects)+2 {
			t.Fatalf("stdout %q, want the bucket as the source, a line for each of its %d objects, and the summary", stdout, len(objects))
		}
		if got := slices.Sorted(slices.Values(lines[first+1 : first+1+len(objects)])); !slices.Equal(got, objects) {
			t.Errorf("the provision printed the objects %q, want %q", got, objects)
		}
		summary := lines[first+1+len(objects)]
		match := bucketSummaryLine.FindStringSubmatch(summary)
		if match == nil || !strings.Contains(summary, cache.base+" (bucket)") {
			t.Fatalf("the line after the objects %q is not the bucket's bytes and times and the delta's", summary)
		}
		if printed := printedBytes(t, match[1]); printed != size {
			t.Errorf("the line counts %d bytes from the bucket, want its objects' %d", printed, size)
		}
		if strings.Contains(stdout, "source=/tar") {
			t.Errorf("stdout %q names /tar as a source too", stdout)
		}
		if got := cache.double.Count(fakegcs.RouteDownload); got.Requests != len(objects) || got.WithAuthorization != 0 {
			t.Errorf("the double served %d downloads, %d with an Authorization header, want %d with none", got.Requests, got.WithAuthorization, len(objects))
		}
		if main := v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "rev-parse", "refs/remotes/origin/main"); main != head {
			t.Errorf("the clone's origin/main is %s, want the remote's %s, which GitHub's delta brought past the cache's", main, head)
		}
		requirePrintsNoSecret(t, cache, stdout, stderr)

		code, stdout, stderr = v.answered(t, "workspace-init provision onto the kept clone", v.args("LEGION-42"))
		if code != 0 || !regexp.MustCompile(`(?m)^workspace-init: the clone holds acme/widgets already: ([0-9,]+) bytes from GitHub for the delta \([0-9]+ refs?\)$`).MatchString(stdout) || strings.Contains(stdout, "source=") {
			t.Fatalf("relaunch: exit %d, stdout %q, stderr %q; want the kept clone's delta alone and no source", code, stdout, stderr)
		}
	})

	t.Run("a signed download the bucket refuses falls back to /tar", func(t *testing.T) {
		t.Parallel()
		v := newIssueVolume(t).withRemote(t, "main")
		cache, _ := v.startPacksCache(t, true)
		cache.skew.Store(int64(workspace.BucketFetchTimeout + time.Minute))
		v.env[cacheURLEnv] = cache.base
		code, stdout, stderr := v.answered(t, "workspace-init provision past the addresses' expiry", v.args("LEGION-42"))
		t.Logf("the provision printed %q", stdout)
		if code != 0 {
			t.Fatalf("exit %d, stderr %q, stdout %q", code, stderr, stdout)
		}
		reason := regexp.QuoteMeta("workspace-init: source=/tar reason=failed download: acme/widgets/objects/pack/") +
			`pack-[0-9a-f]{40}\.(?:pack|idx)` + regexp.QuoteMeta(": the bucket answered 403 Forbidden (ExpiredToken)\n")
		if !regexp.MustCompile(`(?m)^` + reason + vouchedLine + tarSummaryLine(cache.base)).MatchString(withoutStepLines(stdout)) {
			t.Fatalf("stdout %q, want /tar as the source for the refused download, then /tar's line", stdout)
		}
		if got := cache.double.Count(fakegcs.RouteDownload); got.Requests == 0 || got.WithAuthorization != 0 {
			t.Errorf("the double served %d downloads, %d with an Authorization header, want some with none", got.Requests, got.WithAuthorization)
		}
		requirePrintsNoSecret(t, cache, stdout, stderr)
	})

	t.Run("a cache with no bucket serves no /packs", func(t *testing.T) {
		t.Parallel()
		v := newIssueVolume(t).withRemote(t, "main")
		cache, _ := v.startPacksCache(t, false)
		v.env[cacheURLEnv] = cache.base
		code, stdout, stderr := v.answered(t, "workspace-init provision from a cache with no bucket", v.args("LEGION-42"))
		t.Logf("the provision printed %q", stdout)
		if code != 0 || !regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(notServedLine)+vouchedLine+tarSummaryLine(cache.base)).MatchString(withoutStepLines(stdout)) {
			t.Fatalf("exit %d, stdout %q, stderr %q; want /tar as the source, /packs not served, then /tar's line", code, stdout, stderr)
		}
		if requests := cache.double.Requests(); len(requests) != 0 {
			t.Errorf("a cache and a provision with no bucket sent the double %d requests", len(requests))
		}
		requirePrintsNoSecret(t, cache, stdout, stderr)
	})

	t.Run("a provision with no cache named fetches from GitHub", func(t *testing.T) {
		t.Parallel()
		v := newIssueVolume(t).withRemote(t, "main")
		v.provisionEnv()
		code, stdout, stderr := v.answered(t, "workspace-init provision with no cache", v.args("LEGION-42"))
		if code != 0 || !regexp.MustCompile(`(?m)^workspace-init: no repository cache named: fetched the default branch of acme/widgets from GitHub \(([0-9,]+) bytes\)$`).MatchString(stdout) || strings.Contains(stdout, "source=") {
			t.Fatalf("exit %d, stdout %q, stderr %q; want the fetch from GitHub's line and no source", code, stdout, stderr)
		}
	})
}
