package downloaderconfig_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The repository's pinned Bazel fetches modules of a fixture registry with the ~/.bazelrc and the
// downloader config that home-rc.sh writes, in a fixture repository's checkout and in a detached
// worktree of its older commit, as .github/scripts/ci-targets/impacted.sh hashes the base. Each
// case has a repository cache and an output base of its own, so every byte is downloaded in that
// case.
//
// The fixture uses HTTP URLs for the module archives and the Zig toolchain downloads. Bazel sends
// them, including rewrites, to the stand-in proxy that http_proxy names. The proxy answers for
// mirror.bazel.build, github.com, and ziglang.org and records each URL asked. The rewrites keep
// the original scheme. The rest of the module graph comes from the declared registry snapshot,
// with its archive URLs replaced by local file URLs.
//
// Each archive's path is written once, and both its addresses are composed from it as the
// rewrites compose them: .github/scripts/check-ci-tools.sh reads a whole release-asset address
// under .github/ as an install, and these are addresses the stand-in answers, not fetches.
const (
	archivePath = "bazelbuild/rules_jvm_external/releases/download/6.3/rules_jvm_external-6.3.tar.gz"
	olderPath   = "bazelbuild/rules_jvm_external/releases/download/6.2/rules_jvm_external-6.2.tar.gz"
	otherPath   = "bazelbuild/rules_go/releases/download/v0.50.1/rules_go-v0.50.1.tar.gz"
	zigPath     = "download/0.15.2/zig-x86_64-linux-0.15.2.tar.xz"
	zigNextPath = "download/0.17.1/zig-x86_64-linux-0.17.1.tar.xz"

	githubPrefix = "http://github.com/"
	zigPrefix    = "http://ziglang.org/"
	mirrorPrefix = "http://mirror.bazel.build/"

	archiveURL    = githubPrefix + archivePath
	mirrorURL     = mirrorPrefix + "github.com/" + archivePath
	olderURL      = githubPrefix + olderPath
	olderMirror   = mirrorPrefix + "github.com/" + olderPath
	otherURL      = githubPrefix + otherPath
	otherMirror   = mirrorPrefix + "github.com/" + otherPath
	zigURL        = zigPrefix + zigPath
	zigMirror     = mirrorPrefix + "ziglang.org/" + zigPath
	zigNextURL    = zigPrefix + zigNextPath
	zigNextMirror = mirrorPrefix + "ziglang.org/" + zigNextPath
)

type archive struct {
	body   []byte
	sha256 string
}

func archiveFromBytes(body []byte) archive {
	sum := sha256.Sum256(body)
	return archive{body: body, sha256: hex.EncodeToString(sum[:])}
}

// makeArchive is a module's source archive: a BUILD file and marker.txt under prefix.
func makeArchive(t *testing.T, prefix, marker string) archive {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, file := range []struct{ name, body string }{
		{"BUILD.bazel", "exports_files([\"marker.txt\"])\n"},
		{"marker.txt", marker},
	} {
		header := &tar.Header{Name: prefix + "/" + file.name, Mode: 0o644, Size: int64(len(file.body)), ModTime: time.Unix(0, 0), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(file.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return archiveFromBytes(buf.Bytes())
}

// integrity is the archive's digest as a registry's source.json and Bazel's messages write it.
func (a archive) integrity() string {
	raw, _ := hex.DecodeString(a.sha256)
	return "sha256-" + base64.StdEncoding.EncodeToString(raw)
}

type answer func(http.ResponseWriter, *http.Request)

func serve(a archive) answer {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(a.body)))
		_, _ = w.Write(a.body)
	}
}

func missing(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }

// refused is GitHub's answer to the archive's release asset: status 618 with the reason phrase
// Bazel printed in CI (`GET returned 618 jwt:jwt-not-provided`). net/http writes no reason phrase
// of a caller's own, so the stand-in writes the response line itself.
func refused(w http.ResponseWriter, _ *http.Request) {
	conn, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	const body = "jwt:jwt-not-provided"
	fmt.Fprintf(rw, "HTTP/1.1 618 jwt:jwt-not-provided\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
	_ = rw.Flush()
}

// standIn is the proxy: it answers each absolute URL from routes, 404 for any other, and records
// every URL asked, retries included.
type standIn struct {
	mu     sync.Mutex
	routes map[string]answer
	asked  []string
}

func (s *standIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	url := r.URL.String()
	s.mu.Lock()
	s.asked = append(s.asked, url)
	route := s.routes[url]
	s.mu.Unlock()
	if route == nil {
		http.Error(w, "the stand-in serves no "+url, http.StatusNotFound)
		return
	}
	route(w, r)
}

func (s *standIn) reset(routes map[string]answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes, s.asked = routes, nil
}

// firstAsked is each URL asked, in the order it was first asked: a retry repeats a URL.
func (s *standIn) firstAsked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var first []string
	for _, url := range s.asked {
		if !slices.Contains(first, url) {
			first = append(first, url)
		}
	}
	return first
}

type fixture struct {
	bazel, home, config, registry, builtinRegistry, proxy string
}

// env is the test's environment for Bazel, with the fixture home and no proxy but the stand-in.
// bazelisk keeps BAZELISK_HOME and BAZELISK_VERIFY_SHA256, as setup-bazel exports them, and reads
// the version from the workspace's .bazelversion.
func (f *fixture) env() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch strings.ToLower(name) {
		case "home", "http_proxy", "https_proxy", "no_proxy", "all_proxy", "use_bazel_version":
			continue
		}
		env = append(env, kv)
	}
	return append(env, "HOME="+f.home, "http_proxy="+f.proxy)
}

func (f *fixture) run(workspace string, args ...string) (string, error) {
	cmd := exec.Command(f.bazel, args...)
	cmd.Dir = workspace
	cmd.Env = f.env()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// fetch runs `bazel fetch` of repos with the case's own output base and repository cache; every
// other option comes from the fixture home's ~/.bazelrc, which --announce_rc prints.
func (f *fixture) fetch(workspace, caseDir string, repos ...string) (string, error) {
	args := []string{
		"--batch", "--nosystem_rc", "--noworkspace_rc", "--output_base=" + filepath.Join(caseDir, "output-base"),
		"fetch", "--announce_rc", "--lockfile_mode=off",
		"--repository_cache=" + filepath.Join(caseDir, "repository-cache"),
		"--registry=" + f.registry,
		"--registry=" + f.builtinRegistry,
	}
	for _, repo := range repos {
		args = append(args, "--repo=@"+repo)
	}
	return f.run(workspace, args...)
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeHomeRC(t *testing.T, home, runnerTemp string) string {
	t.Helper()
	for _, dir := range []string{home, runnerTemp} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rc := exec.Command("bash", os.Getenv("HOME_RC_SCRIPT"))
	rc.Dir = t.TempDir()
	rc.Env = append(os.Environ(), "HOME="+home, "RUNNER_TEMP="+runnerTemp)
	var rcErr bytes.Buffer
	rc.Stderr = &rcErr
	printed, err := rc.Output()
	if err != nil {
		t.Fatalf("home-rc.sh: %v\n%s", err, rcErr.String())
	}
	config := filepath.Join(runnerTemp, "bazel-downloader.cfg")
	if got := strings.TrimSpace(string(printed)); got != config {
		t.Fatalf("home-rc.sh printed %q, want %q", got, config)
	}
	if _, err := os.Stat(config); err != nil {
		t.Fatalf("home-rc.sh did not write %s: %v", config, err)
	}
	rcPath := filepath.Join(home, ".bazelrc")
	rcBody, err := os.ReadFile(rcPath)
	if err != nil {
		t.Fatalf("home-rc.sh did not write %s: %v", rcPath, err)
	}
	if !strings.Contains(string(rcBody), "common --downloader_config="+config+"\n") {
		t.Fatalf("%s does not name downloader config %s:\n%s", rcPath, config, rcBody)
	}
	return config
}

// git runs in dir; downloader-config.test.sh takes every GIT_* variable out of the environment
// first, since an inherited GIT_DIR would name another repository whatever the directory.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// addModule writes one module of the fixture registry, its source at url.
func addModule(t *testing.T, registry, name, version, url, prefix string, a archive) {
	t.Helper()
	dir := filepath.Join(registry, "modules", name)
	write(t, filepath.Join(dir, "metadata.json"), fmt.Sprintf(`{"versions": [%q], "yanked_versions": {}}`, version))
	write(t, filepath.Join(dir, version, "MODULE.bazel"), fmt.Sprintf("module(name = %q, version = %q)\n", name, version))
	source, err := json.Marshal(map[string]string{"url": url, "integrity": a.integrity(), "strip_prefix": prefix})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, version, "source.json"), string(source))
}

// localRegistry copies the pinned metadata and redirects each pinned archive to its declared
// runfile. Keeping the original archive basename lets Bazel infer its archive type. Patches and
// overlays remain registry files, with their original integrity checks.
func localRegistry(t *testing.T, source, destination string) {
	t.Helper()
	manifestBody, err := os.ReadFile(filepath.Join(source, "registry.json"))
	if err != nil {
		t.Fatalf("read pinned registry manifest: %v", err)
	}
	var manifest struct {
		Files   map[string]string `json:"files"`
		Modules []string          `json:"modules"`
	}
	if err := json.Unmarshal(manifestBody, &manifest); err != nil || len(manifest.Files) == 0 || len(manifest.Modules) == 0 {
		t.Fatalf("invalid pinned registry manifest: %v", err)
	}
	write(t, filepath.Join(destination, "bazel_registry.json"), "{}")
	for _, name := range manifest.Modules {
		write(t, filepath.Join(destination, "modules", name, "metadata.json"), `{"yanked_versions":{}}`)
	}
	for path, digestName := range manifest.Files {
		body, err := os.ReadFile(filepath.Join(source, "files", digestName))
		if err != nil {
			t.Fatalf("read pinned registry file %s: %v", path, err)
		}
		if filepath.Base(path) == "source.json" {
			var metadata map[string]json.RawMessage
			if err := json.Unmarshal(body, &metadata); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			var integrity, original string
			if err := json.Unmarshal(metadata["integrity"], &integrity); err != nil {
				t.Fatalf("%s integrity: %v", path, err)
			}
			if err := json.Unmarshal(metadata["url"], &original); err != nil {
				t.Fatalf("%s url: %v", path, err)
			}
			if !strings.HasPrefix(integrity, "sha256-") {
				t.Fatalf("%s: unsupported integrity %q", path, integrity)
			}
			digest, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(integrity, "sha256-"))
			if err != nil || len(digest) != sha256.Size {
				t.Fatalf("%s: invalid integrity %q", path, integrity)
			}
			parsed, err := url.Parse(original)
			if err != nil || filepath.Base(parsed.Path) == "." || filepath.Base(parsed.Path) == "/" {
				t.Fatalf("%s: invalid archive URL %q", path, original)
			}
			archiveDigest := hex.EncodeToString(digest)
			archivePath := filepath.Join(source, "archives", archiveDigest)
			if _, err := os.Stat(archivePath); err != nil {
				t.Fatalf("%s: pinned archive %s: %v", path, archivePath, err)
			}
			localArchive := filepath.Join(destination, "archives", archiveDigest, filepath.Base(parsed.Path))
			if err := os.MkdirAll(filepath.Dir(localArchive), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(archivePath, localArchive); err != nil && !os.IsExist(err) {
				t.Fatal(err)
			}
			localURL := (&url.URL{Scheme: "file", Path: localArchive}).String()
			metadata["url"], err = json.Marshal(localURL)
			if err != nil {
				t.Fatal(err)
			}
			delete(metadata, "mirror_urls")
			body, err = json.Marshal(metadata)
			if err != nil {
				t.Fatal(err)
			}
		}
		dest := filepath.Join(destination, path)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func readFile(path string) (string, bool) {
	body, err := os.ReadFile(path)
	return string(body), err == nil
}

// cachedBody is the repository cache's entry for the archive whose SHA-256 is sha, if it holds one.
func cachedBody(caseDir, sha string) (string, bool) {
	return readFile(filepath.Join(caseDir, "repository-cache", "content_addressable", "sha256", sha, "file"))
}

func TestTheJobsDownloaderConfigInBothWorkspaces(t *testing.T) {
	versionFile := os.Getenv("BAZEL_VERSION_FILE")
	pinned, err := os.ReadFile(versionFile)
	if err != nil {
		t.Fatalf("BAZEL_VERSION_FILE: %v", err)
	}
	version := strings.TrimSpace(string(pinned))
	work := t.TempDir()

	builtinRegistry := filepath.Join(work, "builtin-registry")
	localRegistry(t, os.Getenv("DOWNLOADER_REGISTRY_ROOT"), builtinRegistry)
	f := &fixture{
		home:            filepath.Join(work, "home"),
		registry:        "file://" + filepath.Join(work, "registry"),
		builtinRegistry: "file://" + builtinRegistry,
	}
	f.config = writeHomeRC(t, f.home, filepath.Join(work, "runner-temp"))
	t.Run("the Job keeps both files in its fixture directory", func(t *testing.T) {
		jobDir := t.TempDir()
		writeHomeRC(t, jobDir, jobDir)
	})
	t.Run("unexpected arguments write nothing", func(t *testing.T) {
		dir := t.TempDir()
		cmd := exec.Command("bash", os.Getenv("HOME_RC_SCRIPT"), "--config-only")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "HOME="+dir, "RUNNER_TEMP="+dir)
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("home-rc.sh accepted an argument:\n%s", out)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("home-rc.sh wrote files after receiving an argument: %v", entries)
		}
	})
	// The relative directory exists, so only the absolute-path rule can refuse it.
	relative := exec.Command("bash", os.Getenv("HOME_RC_SCRIPT"))
	relativeHome := t.TempDir()
	relative.Env = append(os.Environ(), "HOME="+relativeHome, "RUNNER_TEMP=runner-temp")
	relative.Dir = t.TempDir()
	if err := os.Mkdir(filepath.Join(relative.Dir, "runner-temp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := relative.CombinedOutput(); err == nil {
		t.Errorf("home-rc.sh accepted a relative RUNNER_TEMP:\n%s", out)
	}
	if _, written := readFile(filepath.Join(relativeHome, ".bazelrc")); written {
		t.Errorf("home-rc.sh wrote ~/.bazelrc for a relative RUNNER_TEMP")
	}

	// The writer's checks above need no Bazel; the fetches below run the declared bazelisk as bazel.
	f.bazel = os.Getenv("BAZEL_BIN")
	if f.bazel == "" {
		t.Fatal("BAZEL_BIN does not name the declared bazelisk")
	}

	const goodMarker = "the archive the registry's integrity names\n"
	good := makeArchive(t, "rules_jvm_external-6.3", goodMarker)
	other := makeArchive(t, "rules_jvm_external-6.3", "other bytes under the same name\n")
	older := makeArchive(t, "rules_jvm_external-6.2", "rules_jvm_external 6.2\n")
	unrelated := makeArchive(t, "rules_go", "rules_go\n")
	zigGood := archiveFromBytes([]byte("the pinned Zig bytes\n"))
	zigWrong := archiveFromBytes([]byte("other bytes named Zig 0.15.2\n"))
	zigNext := archiveFromBytes([]byte("the Zig 0.17.1 bytes\n"))
	registry := filepath.Join(work, "registry")
	addModule(t, registry, "fixture_rje", "6.3", archiveURL, "rules_jvm_external-6.3", good)
	addModule(t, registry, "fixture_rje_older", "6.2", olderURL, "rules_jvm_external-6.2", older)
	addModule(t, registry, "fixture_unrelated", "1.0", otherURL, "rules_go", unrelated)

	proxy := &standIn{}
	server := httptest.NewServer(proxy)
	defer server.Close()
	f.proxy = server.URL

	// The fixture repository: an older commit with no downloader config of its own, as the real
	// base has none, and a newer one; the base is checked out as impacted.sh checks it out.
	head := filepath.Join(work, "repository")
	write(t, filepath.Join(head, ".bazelversion"), version+"\n")
	write(t, filepath.Join(head, "BUILD.bazel"), "")
	// Zig routing depends on the URL, not on extraction. A repository rule downloads the
	// fixture bytes with the same SHA-256 check as the toolchain, without needing a tar.xz.
	write(t, filepath.Join(head, "download.bzl"), `def _download(ctx):
    ctx.download(url = ctx.attr.url, sha256 = ctx.attr.sha256, output = "archive")
    ctx.file("BUILD.bazel", "")

download = repository_rule(
    implementation = _download,
    attrs = {"url": attr.string(), "sha256": attr.string()},
)
`)
	write(t, filepath.Join(head, "MODULE.bazel"), fmt.Sprintf(`module(name = "fixture")

bazel_dep(name = "fixture_rje", version = "6.3")
bazel_dep(name = "fixture_rje_older", version = "6.2")
bazel_dep(name = "fixture_unrelated", version = "1.0")

download = use_repo_rule("//:download.bzl", "download")
download(name = "fixture_zig", url = %q, sha256 = %q)
download(name = "fixture_zig_next", url = %q, sha256 = %q)
`, zigURL, zigGood.sha256, zigNextURL, zigNext.sha256))
	git(t, head, "init", "--quiet")
	git(t, head, "add", "-A")
	git(t, head, "commit", "--quiet", "-m", "base")
	base := git(t, head, "rev-parse", "HEAD")
	write(t, filepath.Join(head, "BUILD.bazel"), "# The head's change.\n")
	git(t, head, "commit", "--quiet", "-am", "head")
	worktree := filepath.Join(work, "scratch", "base")
	git(t, head, "worktree", "add", "--quiet", "--detach", worktree, base)
	if got := git(t, worktree, "rev-parse", "HEAD"); got != base {
		t.Fatalf("the base worktree is at %s, want %s", got, base)
	}

	type download struct {
		repo        string
		good, wrong archive
	}
	rje := download{repo: "fixture_rje", good: good, wrong: other}
	zig := download{repo: "fixture_zig", good: zigGood, wrong: zigWrong}
	cases := []struct {
		name    string
		source  download
		routes  map[string]answer
		fetched bool
		asked   []string
		output  []string
	}{
		{
			name:    "the mirror serves the archive, and GitHub is not asked",
			source:  rje,
			routes:  map[string]answer{mirrorURL: serve(good), archiveURL: refused},
			fetched: true,
			asked:   []string{mirrorURL},
		},
		{
			name:    "the mirror lacks the archive, and GitHub's URL serves it",
			source:  rje,
			routes:  map[string]answer{mirrorURL: missing, archiveURL: serve(good)},
			fetched: true,
			asked:   []string{mirrorURL, archiveURL},
			output:  []string{"Download from " + mirrorURL + " failed"},
		},
		{
			name:   "neither URL serves the archive, and the fetch fails naming both",
			source: rje,
			routes: map[string]answer{mirrorURL: missing, archiveURL: refused},
			asked:  []string{mirrorURL, archiveURL},
			output: []string{"Error downloading [" + mirrorURL + ", " + archiveURL + "]", "GET returned 618 jwt:jwt-not-provided"},
		},
		{
			name:   "the mirror's other bytes fail the integrity, and GitHub serves nothing",
			source: rje,
			routes: map[string]answer{mirrorURL: serve(other), archiveURL: refused},
			asked:  []string{mirrorURL, archiveURL},
			output: []string{"Checksum was " + other.integrity() + " but wanted " + good.integrity()},
		},
		{
			name:    "the mirror's other bytes fail the integrity, and GitHub's URL serves the archive",
			source:  rje,
			routes:  map[string]answer{mirrorURL: serve(other), archiveURL: serve(good)},
			fetched: true,
			asked:   []string{mirrorURL, archiveURL},
			output:  []string{"Checksum was " + other.integrity() + " but wanted " + good.integrity()},
		},
		{
			name:    "the mirror serves Zig 0.15.2, and ziglang.org is not asked",
			source:  zig,
			routes:  map[string]answer{zigMirror: serve(zigGood), zigURL: missing},
			fetched: true,
			asked:   []string{zigMirror},
		},
		{
			name:    "the mirror lacks Zig 0.15.2, and ziglang.org serves it",
			source:  zig,
			routes:  map[string]answer{zigMirror: missing, zigURL: serve(zigGood)},
			fetched: true,
			asked:   []string{zigMirror, zigURL},
			output:  []string{"Download from " + zigMirror + " failed"},
		},
		{
			name:   "the mirror serves wrong Zig 0.15.2 bytes, and ziglang.org serves nothing",
			source: zig,
			routes: map[string]answer{zigMirror: serve(zigWrong), zigURL: missing},
			asked:  []string{zigMirror, zigURL},
			output: []string{"Checksum was " + zigWrong.sha256 + " but wanted " + zigGood.sha256},
		},
	}

	// fetchIn fetches repos in workspace with the case's own caches, the proxy answering from
	// routes, and requires that the options reached Bazel from the fixture home's ~/.bazelrc as
	// home-rc.sh wrote it.
	fetchIn := func(t *testing.T, workspace, caseDir string, routes map[string]answer, repos ...string) (string, error) {
		t.Helper()
		proxy.reset(routes)
		out, err := f.fetch(workspace, caseDir, repos...)
		for _, want := range []string{
			"Reading rc options for 'fetch' from " + filepath.Join(f.home, ".bazelrc"),
			"--downloader_config=" + f.config,
		} {
			if !strings.Contains(out, want) {
				t.Errorf("bazel fetch printed no %q:\n%s", want, out)
			}
		}
		return out, err
	}

	for _, workspace := range []struct{ name, dir string }{{"the head checkout", head}, {"the detached base worktree", worktree}} {
		t.Run(workspace.name, func(t *testing.T) {
			versionCmd := exec.Command(f.bazel, "--version")
			versionCmd.Dir, versionCmd.Env = workspace.dir, f.env()
			var versionErr bytes.Buffer
			versionCmd.Stderr = &versionErr
			out, err := versionCmd.Output()
			if err != nil || strings.TrimSpace(string(out)) != "bazel "+version {
				t.Fatalf("bazel --version in %s: %v\n%s%s\nwant bazel %s, the repository's pin", workspace.dir, err, out, versionErr.String(), version)
			}
			for i, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					caseDir := filepath.Join(work, "cases", strconv.Itoa(i)+"-"+filepath.Base(workspace.dir))
					out, err := fetchIn(t, workspace.dir, caseDir, c.routes, c.source.repo)
					if c.fetched && err != nil {
						t.Fatalf("bazel fetch failed: %v\n%s", err, out)
					}
					if !c.fetched && err == nil {
						t.Fatalf("bazel fetch passed:\n%s", out)
					}
					if asked := proxy.firstAsked(); !slices.Equal(asked, c.asked) {
						t.Errorf("the proxy was asked %q, want %q\n%s", asked, c.asked, out)
					}
					for _, want := range c.output {
						if !strings.Contains(out, want) {
							t.Errorf("bazel fetch printed no %q:\n%s", want, out)
						}
					}
					cached, inCache := cachedBody(caseDir, c.source.good.sha256)
					if _, wrongCached := cachedBody(caseDir, c.source.wrong.sha256); wrongCached {
						t.Errorf("the repository cache holds the wrong bytes")
					}
					if c.source.repo == "fixture_rje" {
						marker, extracted := readFile(filepath.Join(caseDir, "output-base", "external", "fixture_rje+", "marker.txt"))
						if c.fetched && marker != goodMarker {
							t.Errorf("fixture_rje holds marker %q, not the archive's", marker)
						}
						if !c.fetched && extracted {
							t.Errorf("a failed fetch extracted the archive")
						}
					}
					if c.fetched {
						if !inCache || cached != string(c.source.good.body) {
							t.Errorf("the repository cache holds no entry of the archive's bytes under its digest")
						}
					} else if inCache {
						t.Errorf("a failed fetch left the archive cached")
					}
				})
			}
			t.Run("every other URL keeps its own source, though the mirror could serve it", func(t *testing.T) {
				caseDir := filepath.Join(work, "cases", "other-"+filepath.Base(workspace.dir))
				out, err := fetchIn(t, workspace.dir, caseDir, map[string]answer{
					olderURL: serve(older), olderMirror: serve(older),
					otherURL: serve(unrelated), otherMirror: serve(unrelated),
					zigNextURL: serve(zigNext), zigNextMirror: serve(zigNext),
				}, "fixture_rje_older", "fixture_unrelated", "fixture_zig_next")
				if err != nil {
					t.Fatalf("bazel fetch failed: %v\n%s", err, out)
				}
				// Bazel fetches these repositories side by side, in no fixed order.
				asked, want := proxy.firstAsked(), []string{olderURL, otherURL, zigNextURL}
				slices.Sort(asked)
				slices.Sort(want)
				if !slices.Equal(asked, want) {
					t.Errorf("the proxy was asked %q, want %q\n%s", asked, want, out)
				}
				for repo, a := range map[string]archive{"fixture_rje_older": older, "fixture_unrelated": unrelated, "fixture_zig_next": zigNext} {
					if _, ok := cachedBody(caseDir, a.sha256); !ok {
						t.Errorf("the repository cache holds no entry for %s's archive", repo)
					}
				}
			})
		})
	}
}
