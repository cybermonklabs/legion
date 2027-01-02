package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache"
	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache/fakegcs"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const cmdCacheToken = "cache-token-of-acme-widgets"

func writeCacheToken(t *testing.T, body string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "cache-token")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func (v *issueVolume) cacheArgs() []string {
	return []string{"cache", "--repo", winitRepo, "--root", v.root, "--listen", "127.0.0.1:0"}
}

func waitForCacheAddress(t *testing.T, stdout, stderr *lockedBuffer) string {
	t.Helper()
	var address netip.AddrPort
	if !testwait.Holds(testwait.Remaining(t), 10*time.Millisecond, func() bool {
		lines := strings.Split(stdout.String(), "\n")
		for _, line := range lines[:len(lines)-1] {
			candidate, err := netip.ParseAddrPort(line[strings.LastIndexByte(line, ' ')+1:])
			if err == nil && candidate.Addr().IsLoopback() && candidate.Port() != 0 {
				address = candidate
				return true
			}
		}
		return false
	}) {
		t.Fatalf("cache did not report a loopback address: stdout %q, stderr %q", stdout.String(), stderr.String())
	}
	return address.String()
}

func TestWorkspaceInitCacheRefusesBeforeServing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args func(v *issueVolume) []string
		env  func(t *testing.T, v *issueVolume)
		code int
		says func(v *issueVolume) string
	}{
		{
			name: "no --repo",
			args: func(v *issueVolume) []string { return []string{"cache", "--root", v.root} },
			code: 1,
			says: func(*issueVolume) string { return `--repo must be "owner/name" (got "")` },
		},
		{
			name: "a --repo with a .. segment",
			args: func(v *issueVolume) []string { return []string{"cache", "--repo", "../x", "--root", v.root} },
			code: 1,
			says: func(*issueVolume) string { return `--repo "../x" has a ".." segment` },
		},
		{
			name: "a bad --repo, before every other input",
			args: func(*issueVolume) []string { return []string{"cache", "--repo", "acme", "--root", "cache"} },
			env:  func(t *testing.T, v *issueVolume) { delete(v.env, "LEGION_PROVISION_TOKEN_FILE") },
			code: 1,
			says: func(*issueVolume) string { return `--repo must be "owner/name" (got "acme")` },
		},
		{
			name: "a relative --root",
			args: func(*issueVolume) []string { return []string{"cache", "--repo", winitRepo, "--root", "cache"} },
			code: 1,
			says: func(*issueVolume) string { return `--root must be an absolute path (got "cache")` },
		},
		{
			name: "a --refresh that is not positive",
			args: func(v *issueVolume) []string { return append(v.cacheArgs(), "--refresh", "0s") },
			code: 1,
			says: func(*issueVolume) string { return "--refresh must be positive (got 0s)" },
		},
		{
			name: "a --backstop that is not positive",
			args: func(v *issueVolume) []string { return append(v.cacheArgs(), "--backstop", "0s") },
			code: 1,
			says: func(*issueVolume) string { return "--backstop must be positive (got 0s)" },
		},
		{
			name: "LEGION_REPOSITORY_CACHE_TOKEN_FILE unset",
			env:  func(t *testing.T, v *issueVolume) { delete(v.env, "LEGION_REPOSITORY_CACHE_TOKEN_FILE") },
			code: 1,
			says: func(*issueVolume) string { return "LEGION_REPOSITORY_CACHE_TOKEN_FILE is not set" },
		},
		{
			name: "a bearer token file that is blank",
			env: func(t *testing.T, v *issueVolume) {
				v.env["LEGION_REPOSITORY_CACHE_TOKEN_FILE"] = writeCacheToken(t, " \n")
			},
			code: 1,
			says: func(*issueVolume) string { return "LEGION_REPOSITORY_CACHE_TOKEN_FILE names " },
		},
		{
			name: "LEGION_PROVISION_TOKEN_FILE unset",
			env:  func(t *testing.T, v *issueVolume) { delete(v.env, "LEGION_PROVISION_TOKEN_FILE") },
			code: 1,
			says: func(*issueVolume) string { return "LEGION_PROVISION_TOKEN_FILE is not set" },
		},
		{
			name: "a provisioning token file that is absent",
			env:  func(t *testing.T, v *issueVolume) { v.env["LEGION_PROVISION_TOKEN_FILE"] = v.token + ".absent" },
			code: 1,
			says: func(*issueVolume) string {
				return "LEGION_PROVISION_TOKEN_FILE names a file that could not be read: it does not exist"
			},
		},
		{
			name: "a provisioning token file that is blank",
			env: func(t *testing.T, v *issueVolume) {
				if err := os.WriteFile(v.token, []byte(" \n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			code: 1,
			says: func(v *issueVolume) string {
				return "LEGION_PROVISION_TOKEN_FILE names " + v.token + ", which is empty"
			},
		},
		{
			name: "no git on PATH",
			env:  func(t *testing.T, v *issueVolume) { v.env["PATH"] = t.TempDir() },
			code: 1,
			says: func(*issueVolume) string { return "git is not on PATH" },
		},
		{
			name: "an unknown flag",
			args: func(v *issueVolume) []string { return append(v.cacheArgs(), "--unused-option", v.root) },
			code: 2,
			says: func(*issueVolume) string { return "-unused-option" },
		},
		{
			name: "a positional argument",
			args: func(v *issueVolume) []string { return append(v.cacheArgs(), "extra") },
			code: 2,
			says: func(*issueVolume) string { return `unexpected argument "extra"` },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := newIssueVolume(t).withRemote(t, "main")
			v.env["LEGION_PROVISION_TOKEN_FILE"] = v.token
			v.env["LEGION_REPOSITORY_CACHE_TOKEN_FILE"] = writeCacheToken(t, cmdCacheToken)
			if tc.env != nil {
				tc.env(t, v)
			}
			args := v.cacheArgs()
			if tc.args != nil {
				args = tc.args(v)
			}
			code, stdout, stderr := v.run(args)
			if code != tc.code || !strings.Contains(stderr, tc.says(v)) {
				t.Fatalf("exit %d, stderr %q; want %d naming %q", code, stderr, tc.code, tc.says(v))
			}
			if stdout != "" {
				t.Fatalf("stdout %q, want nothing", stdout)
			}
			if entries, err := os.ReadDir(v.root); err != nil || len(entries) != 0 {
				t.Fatalf("the root holds %v (%v), want it as it was", entries, err)
			}
			if entries, err := os.ReadDir(v.tmp); err != nil || len(entries) != 0 {
				t.Fatalf("TMPDIR holds %v (%v), want no credential left behind", entries, err)
			}
			if _, err := os.Stat(v.credentialLog); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("git ran a clone before the refusal (%v)", err)
			}
		})
	}
}

func TestWorkspaceInitCacheExitsOneWhenGitHubRefusesItsFirstClone(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	attempts := v.failFetches(t, 128, "remote: Write access to repository not granted.\nfatal: unable to access 'https://github.com/acme/widgets/': The requested URL returned error: 403\n")
	v.env["LEGION_PROVISION_TOKEN_FILE"] = v.token
	v.env["LEGION_REPOSITORY_CACHE_TOKEN_FILE"] = writeCacheToken(t, cmdCacheToken)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr lockedBuffer
	exited := make(chan int, 1)
	go func() {
		exited <- v.runContext(ctx, v.cacheArgs(), &stdout, &stderr)
	}()

	select {
	case code := <-exited:
		if says := "The requested URL returned error: 403"; code != 1 || !strings.Contains(stderr.String(), says) {
			t.Fatalf("cache exited %d, stderr %q; want 1 naming %q", code, stderr.String(), says)
		}
	case <-time.After(testwait.Remaining(t)):
		t.Fatalf("cache did not end after GitHub refused its first clone, before its testwait bound expired: stdout %q, stderr %q", stdout.String(), stderr.String())
	}
	if got := fetchAttempts(t, attempts); got != 1 {
		t.Fatalf("git fetched %d times, want 1", got)
	}
}

func TestWorkspaceInitCacheServesTheRepositoryUntilStopped(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	v.env["LEGION_PROVISION_TOKEN_FILE"] = v.token
	v.env["LEGION_REPOSITORY_CACHE_TOKEN_FILE"] = writeCacheToken(t, cmdCacheToken+"\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr lockedBuffer
	exited := make(chan int, 1)
	go func() {
		exited <- v.runContext(ctx, v.cacheArgs(), &stdout, &stderr)
	}()

	address := waitForCacheAddress(t, &stdout, &stderr)
	var health repocache.Health
	wait := testwait.Remaining(t)
	readyCtx, readyCancel := context.WithTimeout(context.Background(), wait)
	defer readyCancel()
	if !testwait.Holds(wait, 20*time.Millisecond, func() bool {
		request, err := http.NewRequestWithContext(readyCtx, http.MethodGet, "http://"+address+"/healthz", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("GET /healthz: %v (each read's bound is %s); stdout %q, stderr %q", err, wait.Round(time.Millisecond), stdout.String(), stderr.String())
		}
		err = json.NewDecoder(response.Body).Decode(&health)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return health.Ready
	}) {
		t.Fatalf("the cache never became ready: %+v; stdout %q, stderr %q", health, stdout.String(), stderr.String())
	}
	if want := v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "rev-parse", "main"); health.Head != want || health.Repo != winitRepo {
		t.Fatalf("/healthz = %+v, want acme/widgets at the remote's main %s", health, want)
	}
	if main := v.git(t, "--git-dir="+filepath.Join(v.root, "acme", "widgets.git"), "log", "-1", "--format=%s", "refs/heads/main"); main != "seed" {
		t.Fatalf("the cache's main is %q, want the remote's", main)
	}
	credential := logLines(t, v.credentialLog)
	if len(credential) < 2 {
		t.Fatalf("GitHub was reached with %q, want at least the first fill's read of GitHub's HEAD and its fetch", credential)
	}
	for _, line := range credential {
		tokenFile, held := line, ""
		if i := strings.LastIndexByte(line, ' '); i >= 0 {
			tokenFile, held = line[:i], line[i+1:]
		}
		if held != provisionToken || !strings.HasPrefix(tokenFile, v.tmp+string(filepath.Separator)) {
			t.Fatalf("the first fill was handed %s holding %q, want the provisioning token under TMPDIR %s", tokenFile, held, v.tmp)
		}
	}
	v.holdsNoToken(t, "while the cache serves")

	cancel()
	if code := testwait.Receive(t, "the cache to stop with its context", exited); code != 0 {
		t.Fatalf("cache exited %d once stopped, stderr %q", code, stderr.String())
	}
	if entries, err := os.ReadDir(v.tmp); err != nil || len(entries) != 0 {
		t.Fatalf("TMPDIR holds %v (%v) once the cache stopped, want its credential gone", entries, err)
	}
}

const cmdTestBucket = "example-legion-packs"

func cacheGet(t *testing.T, ctx context.Context, url, bearer string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", request.URL.Path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read GET %s: %v", request.URL.Path, err)
	}
	return response.StatusCode, response.Header, body
}

func TestWorkspaceInitCacheUsesTheBucketWhenSet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		bucket bool
	}{
		{"with the bucket set it uploads the clone's packs and serves /packs", true},
		{"with the bucket unset it sends the double nothing and /packs is 404", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := newIssueVolume(t).withRemote(t, "main")
			cache, planted := v.startPacksCache(t, tc.bucket)
			ctx := testwait.Context(t)
			var addresses []string
			if tc.bucket {
				status, _, body := cacheGet(t, ctx, cache.base+"/packs", cmdCacheToken)
				if status != http.StatusOK {
					t.Fatalf("/packs answered %d, not 200: %s; stdout %q, stderr %q", status, body, cache.stdout.String(), cache.stderr.String())
				}
				objects := requireBucketManifest(t, v, body, planted)
				if got := cache.double.Count(fakegcs.RouteUpload).Requests; got < len(objects) {
					t.Errorf("the double received %d uploads for the %d objects /packs lists", got, len(objects))
				}
				for _, object := range objects {
					addresses = append(addresses, object.URL)
					status, _, got := cacheGet(t, ctx, object.URL, "")
					sum := sha256.Sum256(got)
					if status != http.StatusOK || int64(len(got)) != object.Size || hex.EncodeToString(sum[:]) != object.SHA256 {
						t.Errorf("the signed download of %s answered %d and %d bytes, not 200 and the %d bytes of SHA-256 %s", object.Name, status, len(got), object.Size, object.SHA256)
					}
				}
			} else {
				status, header, body := cacheGet(t, ctx, cache.base+"/packs", cmdCacheToken)
				if status != http.StatusNotFound || header.Get(workspace.CacheRepositoryHeader) != "" {
					t.Errorf("/packs with no bucket answered %d naming %q: %s; want the mux's 404 naming nothing", status, header.Get(workspace.CacheRepositoryHeader), body)
				}
				if requests := cache.double.Requests(); len(requests) != 0 {
					t.Errorf("a cache with no bucket sent the double %d requests: %v", len(requests), requests)
				}
			}

			if code := cache.stop(); code != 0 {
				t.Fatalf("cache exited %d once stopped, stderr %q", code, cache.stderr.String())
			}
			stdout, stderr := cache.stdout.String(), cache.stderr.String()
			for _, secret := range append([]string{"X-Goog-", cmdCacheToken, planted}, addresses...) {
				if strings.Contains(stdout+stderr, secret) {
					t.Errorf("the cache printed %q: stdout %q, stderr %q", secret, stdout, stderr)
				}
			}
			if tc.bucket && !strings.Contains(stdout, "workspace-init cache: listed ") {
				t.Errorf("the cache did not say it listed its packs: stdout %q", stdout)
			}
		})
	}
}

func requireBucketManifest(t *testing.T, v *issueVolume, body []byte, planted string) []workspace.PackObject {
	t.Helper()
	var manifest workspace.PackManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatalf("/packs answered no manifest: %v", err)
	}
	if manifest.Bucket != cmdTestBucket {
		t.Errorf("the manifest names bucket %q, not %s", manifest.Bucket, cmdTestBucket)
	}
	plantedListed := false
	for _, ref := range manifest.Refs {
		switch {
		case ref.Path == "refs/heads/main":
			plantedListed = plantedListed || string(ref.Bytes) == planted+"\n"
		case ref.Path == "packed-refs":
			for _, line := range strings.Split(strings.TrimSpace(string(ref.Bytes)), "\n") {
				if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "^") {
					continue
				}
				if !strings.HasSuffix(line, " refs/heads/main") {
					t.Errorf("the manifest's packed-refs holds %q, which the narrowed clone does not", line)
				}
				plantedListed = plantedListed || line == planted+" refs/heads/main"
			}
		case strings.HasPrefix(ref.Path, "refs/"):
			t.Errorf("the manifest lists the ref %s, which the narrowed clone does not hold", ref.Path)
		}
	}
	if !plantedListed {
		t.Errorf("the manifest's refs hold no refs/heads/main at %s", planted)
	}
	want := v.cachePacks(t)
	got := map[string]string{}
	for _, object := range manifest.Objects {
		if local, held := want[object.Name]; !held || local.size != object.Size {
			t.Errorf("the manifest lists %s of %d bytes, which the clone holds as %+v (held: %t)", object.Name, object.Size, local, held)
		}
		got[object.Name] = object.SHA256
	}
	if len(want) < 2 || len(got) != len(want) {
		t.Errorf("the manifest lists %v, not the clone's packs and indexes %v", got, want)
	}
	for name, local := range want {
		if got[name] != local.sha256 {
			t.Errorf("the manifest lists %s with SHA-256 %q, not the clone's file's %s", name, got[name], local.sha256)
		}
		if stem, pack := strings.CutSuffix(name, ".pack"); pack {
			if _, indexed := got[stem+".idx"]; !indexed {
				t.Errorf("the manifest lists %s without its index", name)
			}
		}
	}
	return manifest.Objects
}

func TestWorkspaceInitFillsFromS3WithoutReadingTar(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/main", "planted.txt", "from the cached history\n")
	head := v.git(t, "--git-dir="+remote, "rev-parse", "refs/heads/main")
	v.git(t, "--git-dir="+remote, "repack", "-a", "-d", "--quiet")

	var damagedPack atomic.Bool
	var damagedReads atomic.Int32
	s3 := newWorkspaceS3StandIn(t, &damagedPack, &damagedReads)
	v.provisionEnv()
	v.env[repocache.CacheTokenFileEnv] = writeCacheToken(t, cmdCacheToken)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cmd := exec.CommandContext(ctx, buildLegion(t), append([]string{"workspace-init"}, v.cacheArgs()...)...)
	cmd.Env = append(v.process().environ,
		repocache.BucketEnv+"=s3://"+cmdTestBucket,
		"AWS_REGION=us-west-2",
		"AWS_ACCESS_KEY_ID=cache-writer",
		"AWS_SECRET_ACCESS_KEY=stand-in-key",
		"AWS_SESSION_TOKEN=",
		"AWS_ENDPOINT_URL_S3="+s3.URL,
	)
	var cacheOut, cacheErr lockedBuffer
	cmd.Stdout, cmd.Stderr = &cacheOut, &cacheErr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	address := waitForCacheAddress(t, &cacheOut, &cacheErr)
	target, err := url.Parse("http://" + address)
	if err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(testwait.Remaining(t), 20*time.Millisecond, func() bool {
		status, _, _ := cacheGet(t, ctx, target.JoinPath("packs").String(), cmdCacheToken)
		return status == http.StatusOK
	}) {
		t.Fatalf("cache never served an authenticated pack manifest: stdout %q, stderr %q", cacheOut.String(), cacheErr.String())
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	var tarReads atomic.Int32
	var allowTar atomic.Bool
	cache := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tar" {
			tarReads.Add(1)
			if !allowTar.Load() {
				http.Error(w, "/tar is unavailable", http.StatusBadGateway)
				return
			}
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(cache.Close)
	v.env[cacheURLEnv] = cache.URL
	code, stdout, stderr := v.answered(t, "workspace-init provision from S3", v.args("LEGION-42"))
	if code != 0 || tarReads.Load() != 0 || !strings.Contains(stdout, "source=bucket") {
		t.Fatalf("workspace fill did not use S3: exit %d, /tar requests %d, stdout %q, stderr %q; cache stdout %q, stderr %q",
			code, tarReads.Load(), stdout, stderr, cacheOut.String(), cacheErr.String())
	}
	got := v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "rev-parse", "refs/remotes/origin/main")
	if got != head {
		t.Errorf("origin/main = %s, want %s from the cached history", got, head)
	}
	body, err := os.ReadFile(filepath.Join(v.workspace("LEGION-42"), "planted.txt"))
	if err != nil || string(body) != "from the cached history\n" {
		t.Errorf("checked-out planted.txt = %q, %v", body, err)
	}

	t.Run("a damaged S3 pack falls back to tar", func(t *testing.T) {
		allowTar.Store(true)
		damagedPack.Store(true)
		fresh := newIssueVolume(t)
		fresh.provisionEnv()
		fresh.env["WINIT_REMOTE"] = remote
		fresh.env[repocache.CacheTokenFileEnv] = v.env[repocache.CacheTokenFileEnv]
		fresh.env[cacheURLEnv] = cache.URL
		code, stdout, stderr := fresh.answered(t, "workspace-init provision after damaged S3 download", fresh.args("LEGION-43"))
		if code != 0 || damagedReads.Load() == 0 || tarReads.Load() != 1 || !strings.Contains(stdout, "source=/tar") {
			t.Fatalf("workspace did not recover from a damaged S3 download: exit %d, damaged reads %d, /tar requests %d, stdout %q, stderr %q",
				code, damagedReads.Load(), tarReads.Load(), stdout, stderr)
		}
	})
}

func newWorkspaceS3StandIn(t *testing.T, damagedPack *atomic.Bool, damagedReads *atomic.Int32) *httptest.Server {
	t.Helper()
	const bucketPath = "/example-legion-packs"
	const prefix = "acme/widgets/objects/pack/"

	type storedPack struct {
		body   []byte
		digest string
		crc    string
	}
	var mu sync.Mutex
	objects := map[string]storedPack{}
	standIn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		query := r.URL.Query()
		if r.Method == http.MethodGet && strings.TrimSuffix(r.URL.Path, "/") == bucketPath &&
			query.Get("list-type") == "2" && query.Get("prefix") == prefix {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>example-legion-packs</Name><Prefix>acme/widgets/objects/pack/</Prefix><KeyCount>0</KeyCount><MaxKeys>1000</MaxKeys><IsTruncated>false</IsTruncated></ListBucketResult>`)
			return
		}
		name, inBucket := strings.CutPrefix(r.URL.Path, bucketPath+"/")
		if !inBucket || !strings.HasPrefix(name, prefix) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		object, present := objects[name]
		switch r.Method {
		case http.MethodPut:
			if r.Header.Get("If-None-Match") != "*" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=cache-writer/") {
				http.Error(w, "want an authenticated create-only request", http.StatusBadRequest)
				return
			}
			if present {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sum := sha256.Sum256(body)
			crc := crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli))
			checksum := base64.StdEncoding.EncodeToString([]byte{byte(crc >> 24), byte(crc >> 16), byte(crc >> 8), byte(crc)})
			digest := hex.EncodeToString(sum[:])
			if r.Header.Get("X-Amz-Meta-Sha256") != digest || r.Header.Get("X-Amz-Checksum-Crc32c") != checksum {
				http.Error(w, "wrong object's checksums", http.StatusBadRequest)
				return
			}
			objects[name] = storedPack{body, digest, checksum}
			if strings.HasSuffix(name, ".idx") {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusPreconditionFailed)
				_, _ = io.WriteString(w, `<Error><Code>PreconditionFailed</Code><Message>Another writer created the index first.</Message></Error>`)
				return
			}
			w.Header().Set("X-Amz-Checksum-Crc32c", checksum)
			w.Header().Set("ETag", `"`+digest[:32]+`"`)
		case http.MethodHead, http.MethodGet:
			if !present {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(object.body)))
			w.Header().Set("Content-Type", "application/octet-stream")
			if r.Header.Get("X-Amz-Checksum-Mode") == "ENABLED" {
				w.Header().Set("X-Amz-Checksum-Crc32c", object.crc)
			}
			w.Header().Set("X-Amz-Meta-Sha256", object.digest)
			w.Header().Set("ETag", `"`+object.digest[:32]+`"`)
			if r.Method == http.MethodGet {
				if r.Header.Get("Authorization") != "" || query.Get("X-Amz-Signature") == "" ||
					!strings.HasPrefix(query.Get("X-Amz-Credential"), "cache-writer/") {
					w.Header().Del("Content-Length")
					w.WriteHeader(http.StatusForbidden)
					_ = xml.NewEncoder(w).Encode(struct {
						XMLName xml.Name `xml:"Error"`
						Code    string
					}{Code: "SignatureDoesNotMatch"})
					return
				}
				body := object.body
				if damagedPack.Load() && strings.HasSuffix(name, ".pack") {
					damagedReads.Add(1)
					body = bytes.Clone(body)
					body[len(body)/2] ^= 1
				}
				_, _ = w.Write(body)
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(standIn.Close)
	return standIn
}
