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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
// case has a repository cache, a repo contents cache and an output base of its own, so every byte
// is downloaded in that case.
//
// The registry names each archive by an http URL, so Bazel sends that URL, and each rewrite of it,
// to the stand-in proxy that http_proxy names (Bazel's ProxyHelper), which plays mirror.bazel.build
// and github.com and records each URL asked. The rewrites keep the URL's scheme, so the lines that
// reach Bazel here are the job's own. The rest of the module graph, bazel_tools' dependencies,
// resolves from stubs in the same registry (stubBazelTools), so no case reaches the Bazel Central
// Registry and the test needs no network beyond its own loopback.
//
// Each archive's path is written once, and both its addresses are composed from it as the
// rewrites compose them: .github/scripts/check-ci-tools.sh reads a whole release-asset address
// under .github/ as an install, and these are addresses the stand-in answers, not fetches.
const (
	archivePath = "bazelbuild/rules_jvm_external/releases/download/6.3/rules_jvm_external-6.3.tar.gz"
	olderPath   = "bazelbuild/rules_jvm_external/releases/download/6.2/rules_jvm_external-6.2.tar.gz"
	otherPath   = "bazelbuild/rules_go/releases/download/v0.50.1/rules_go-v0.50.1.tar.gz"

	githubPrefix = "http://github.com/"
	mirrorPrefix = "http://mirror.bazel.build/github.com/"

	archiveURL  = githubPrefix + archivePath
	mirrorURL   = mirrorPrefix + archivePath
	olderURL    = githubPrefix + olderPath
	olderMirror = mirrorPrefix + olderPath
	otherURL    = githubPrefix + otherPath
	otherMirror = mirrorPrefix + otherPath
)

type archive struct {
	body   []byte
	sha256 string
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
	sum := sha256.Sum256(buf.Bytes())
	return archive{body: buf.Bytes(), sha256: hex.EncodeToString(sum[:])}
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
	bazel, home, config, registry, proxy string
}

// env is the test's environment for Bazel, with the fixture home and no proxy but the stand-in.
// The bazel it runs is the release .bazelversion pins (the target's declared bazel tool), or
// bazelisk, which keeps BAZELISK_HOME and BAZELISK_VERIFY_SHA256, as setup-bazel exports them, and
// reads the version from the workspace's .bazelversion.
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

// fetch runs `bazel fetch` of repos with the case's own output base, repository cache and repo
// contents cache, the fixture registry the only one; every other option comes from the fixture
// home's ~/.bazelrc, which --announce_rc prints. The case names its own repo contents cache so that
// no case's repository comes from an earlier case's fetch without a download, whether or not the
// home rc names one.
func (f *fixture) fetch(workspace, caseDir string, repos ...string) (string, error) {
	args := []string{
		"--batch", "--output_base=" + filepath.Join(caseDir, "output-base"),
		"fetch", "--announce_rc", "--lockfile_mode=off",
		"--repository_cache=" + filepath.Join(caseDir, "repository-cache"),
		"--repo_contents_cache=" + filepath.Join(caseDir, "repository-cache", "contents"),
		"--registry=" + f.registry,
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
	dir := addStub(t, registry, name, version)
	source, err := json.Marshal(map[string]string{"url": url, "integrity": a.integrity(), "strip_prefix": prefix})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "source.json"), string(source))
}

// addStub writes one module version of the fixture registry: a MODULE.bazel that declares it at
// version and depends on nothing, a source.json whose source is that version's own directory
// (local_path), since Bazel reads a repository spec for every module of the graph, and the version
// in the module's metadata.json. It returns the directory of that version, where addModule writes
// an archive's source.json in place of the stub's.
func addStub(t *testing.T, registry, name, version string) string {
	t.Helper()
	dir := filepath.Join(registry, "modules", name)
	metadata := struct {
		Versions       []string          `json:"versions"`
		YankedVersions map[string]string `json:"yanked_versions"`
	}{YankedVersions: map[string]string{}}
	if body, ok := readFile(filepath.Join(dir, "metadata.json")); ok {
		if err := json.Unmarshal([]byte(body), &metadata); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Contains(metadata.Versions, version) {
		metadata.Versions = append(metadata.Versions, version)
	}
	body, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "metadata.json"), string(body))
	versionDir := filepath.Join(dir, version)
	write(t, filepath.Join(versionDir, "MODULE.bazel"), fmt.Sprintf("module(name = %q, version = %q)\n", name, version))
	source, err := json.Marshal(map[string]string{"type": "local_path", "path": versionDir})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(versionDir, "source.json"), string(source))
	return versionDir
}

// bazelDep is one bazel_dep call of a module file, whose arguments depName and depVersion read;
// missingModule is Bazel's error for a module version that no registry holds.
var (
	bazelDep      = regexp.MustCompile(`(?ms)^bazel_dep\((.*?)\)`)
	depName       = regexp.MustCompile(`\bname\s*=\s*"([^"]*)"`)
	depVersion    = regexp.MustCompile(`\bversion\s*=\s*"([^"]*)"`)
	missingModule = regexp.MustCompile(`module (\S+)@(\S+) not found in registries`)
)

// stubBazelTools writes into registry a stub (addStub) of each module version that the pinned
// Bazel's built-in modules depend on. Bazel resolves the whole module graph, the built-ins'
// dependencies among it, before it fetches any repository, and no case fetches a stub's
// repository; with the stubs the fixture registry holds every module the graph reads, so no case
// reaches the Bazel Central Registry. Both lists come from the pinned Bazel when the test runs, so
// a Bazel whose built-ins name other modules gets their stubs:
//   - bazel_tools' bazel_deps, read from the MODULE.bazel at the root of the install base's
//     embedded_tools, which `bazel version` extracts into an install base of the test's own;
//   - those of local_config_platform, whose module file Bazel writes itself, so no file of the
//     install base holds it: in a probe workspace that depends on nothing, Bazel fetches
//     bazel_tools, as a case fetches a fixture module, after it resolves the module graph against
//     the fixture registry alone, and each module version it finds in no registry gets a stub,
//     until the fetch passes. A fetch, unlike `bazel mod graph`, evaluates no module extension,
//     so it fetches no stub's repository.
//
// It returns the stubs, each name@version.
func stubBazelTools(t *testing.T, f *fixture, work, registry, pinned string) []string {
	t.Helper()
	installBase := filepath.Join(work, "install-base")
	outside := filepath.Join(work, "outside-any-workspace")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(f.bazel, "--batch", "--ignore_all_rc_files", "--install_base="+installBase,
		"--output_base="+filepath.Join(work, "install-base-output"), "version")
	cmd.Dir = outside
	// Bazelisk finds no .bazelversion outside a workspace and takes the pinned version from
	// USE_BAZEL_VERSION; a Bazel release reads no such variable.
	cmd.Env = append(f.env(), "USE_BAZEL_VERSION="+pinned)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Build label: "+pinned+"\n") {
		t.Fatalf("bazel version, which extracts the pinned Bazel's install base: %v\n%s\nwant Build label: %s", err, out, pinned)
	}
	moduleFile := filepath.Join(installBase, "embedded_tools", "MODULE.bazel")
	body, err := os.ReadFile(moduleFile)
	if err != nil {
		t.Fatalf("the module file of the pinned Bazel's bazel_tools: %v", err)
	}
	var stubs []string
	for _, call := range bazelDep.FindAllStringSubmatch(string(body), -1) {
		name, version := depName.FindStringSubmatch(call[1]), depVersion.FindStringSubmatch(call[1])
		if name == nil || version == nil || name[1] == "" || version[1] == "" {
			t.Fatalf("%s holds a bazel_dep without a name and a version, which no stub can stand in for: %s", moduleFile, call[0])
		}
		addStub(t, registry, name[1], version[1])
		stubs = append(stubs, name[1]+"@"+version[1])
	}
	if len(stubs) == 0 {
		t.Fatalf("%s names no bazel_dep, so no stub stands in for the Bazel Central Registry; it reads:\n%s", moduleFile, body)
	}

	probe := filepath.Join(work, "probe")
	write(t, filepath.Join(probe, ".bazelversion"), pinned+"\n")
	write(t, filepath.Join(probe, "MODULE.bazel"), "module(name = \"probe\")\n")
	for {
		cmd := exec.Command(f.bazel, "--batch", "--ignore_all_rc_files", "--install_base="+installBase,
			"--output_base="+filepath.Join(work, "probe-output-base"), "fetch", "--lockfile_mode=off",
			"--registry="+f.registry, "--repo=@bazel_tools")
		cmd.Dir, cmd.Env = probe, f.env()
		out, err := cmd.CombinedOutput()
		if err == nil {
			return stubs
		}
		missing := missingModule.FindStringSubmatch(string(out))
		if missing == nil || slices.Contains(stubs, missing[1]+"@"+missing[2]) {
			t.Fatalf("in a workspace that depends on nothing, bazel fetch of bazel_tools fails with the fixture registry and the stubs %s: %v\n%s", strings.Join(stubs, ", "), err, out)
		}
		addStub(t, registry, missing[1], missing[2])
		stubs = append(stubs, missing[1]+"@"+missing[2])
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

	f := &fixture{home: filepath.Join(work, "home"), registry: "file://" + filepath.Join(work, "registry")}
	runnerTemp := filepath.Join(work, "runner-temp")
	for _, dir := range []string{f.home, runnerTemp} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rc := exec.Command("bash", os.Getenv("HOME_RC_SCRIPT"))
	rc.Env = append(os.Environ(), "HOME="+f.home, "RUNNER_TEMP="+runnerTemp)
	var rcErr bytes.Buffer
	rc.Stderr = &rcErr
	printed, err := rc.Output()
	if err != nil {
		t.Fatalf("home-rc.sh: %v\n%s", err, rcErr.String())
	}
	f.config = strings.TrimSpace(string(printed))
	if want := filepath.Join(runnerTemp, "bazel-downloader.cfg"); f.config != want {
		t.Fatalf("home-rc.sh printed %q, want %q", f.config, want)
	}
	// A job names the repo contents cache only when it asks for it (setup-bazel's repo-contents:
	// true, or name for the fill); any other job names an empty path, which turns it off.
	const contentsLine = "common --repo_contents_cache=/tmp/legion-bazel/repo-contents\n"
	const offLine = "common --repo_contents_cache=\n"
	if home, _ := readFile(filepath.Join(f.home, ".bazelrc")); strings.Contains(home, contentsLine) || !strings.Contains(home, offLine) {
		t.Errorf("home-rc.sh with no REPO_CONTENTS: want %q and not %q:\n%s", offLine, contentsLine, home)
	}
	for _, value := range []string{"true", "name"} {
		asking := exec.Command("bash", os.Getenv("HOME_RC_SCRIPT"))
		askingHome := t.TempDir()
		asking.Env = append(os.Environ(), "HOME="+askingHome, "RUNNER_TEMP="+runnerTemp, "REPO_CONTENTS="+value)
		if out, err := asking.CombinedOutput(); err != nil {
			t.Fatalf("home-rc.sh with REPO_CONTENTS=%s: %v\n%s", value, err, out)
		}
		if home, _ := readFile(filepath.Join(askingHome, ".bazelrc")); !strings.Contains(home, contentsLine) || strings.Contains(home, offLine) {
			t.Errorf("home-rc.sh with REPO_CONTENTS=%s: want %q and not %q:\n%s", value, contentsLine, offLine, home)
		}
	}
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

	// The writer's checks above need no Bazel; the fetches below do.
	bazel, err := exec.LookPath("bazel")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("no bazel on PATH: a CI job runs this harness after setup-bazel: %v", err)
		}
		t.Skipf("no bazel on PATH: %v", err)
	}
	f.bazel = bazel

	const goodMarker = "the archive the registry's integrity names\n"
	good := makeArchive(t, "rules_jvm_external-6.3", goodMarker)
	other := makeArchive(t, "rules_jvm_external-6.3", "other bytes under the same name\n")
	older := makeArchive(t, "rules_jvm_external-6.2", "rules_jvm_external 6.2\n")
	unrelated := makeArchive(t, "rules_go", "rules_go\n")
	registry := filepath.Join(work, "registry")
	addModule(t, registry, "fixture_rje", "6.3", archiveURL, "rules_jvm_external-6.3", good)
	addModule(t, registry, "fixture_rje_older", "6.2", olderURL, "rules_jvm_external-6.2", older)
	addModule(t, registry, "fixture_unrelated", "1.0", otherURL, "rules_go", unrelated)

	proxy := &standIn{}
	server := httptest.NewServer(proxy)
	defer server.Close()
	f.proxy = server.URL
	stubs := stubBazelTools(t, f, work, registry, version)
	t.Logf("the fixture registry stands in for the Bazel Central Registry with stubs of %s", strings.Join(stubs, ", "))

	// The fixture repository: an older commit with no downloader config of its own, as the real
	// base has none, and a newer one; the base is checked out as impacted.sh checks it out.
	head := filepath.Join(work, "repository")
	write(t, filepath.Join(head, ".bazelversion"), version+"\n")
	write(t, filepath.Join(head, "BUILD.bazel"), "")
	write(t, filepath.Join(head, "MODULE.bazel"), `module(name = "fixture")

bazel_dep(name = "fixture_rje", version = "6.3")
bazel_dep(name = "fixture_rje_older", version = "6.2")
bazel_dep(name = "fixture_unrelated", version = "1.0")
`)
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

	// Each case fetches fixture_rje, whose archive is the 6.3 URL the config rewrites.
	cases := []struct {
		name    string
		routes  map[string]answer
		fetched bool
		asked   []string
		output  []string
	}{
		{
			name:    "the mirror serves the archive, and GitHub is not asked",
			routes:  map[string]answer{mirrorURL: serve(good), archiveURL: refused},
			fetched: true,
			asked:   []string{mirrorURL},
		},
		{
			name:    "the mirror lacks the archive, and GitHub's URL serves it",
			routes:  map[string]answer{mirrorURL: missing, archiveURL: serve(good)},
			fetched: true,
			asked:   []string{mirrorURL, archiveURL},
			output:  []string{"Download from " + mirrorURL + " failed"},
		},
		{
			name:   "neither URL serves the archive, and the fetch fails naming both",
			routes: map[string]answer{mirrorURL: missing, archiveURL: refused},
			asked:  []string{mirrorURL, archiveURL},
			output: []string{"Error downloading [" + mirrorURL + ", " + archiveURL + "]", "GET returned 618 jwt:jwt-not-provided"},
		},
		{
			name:   "the mirror's other bytes fail the integrity, and GitHub serves nothing",
			routes: map[string]answer{mirrorURL: serve(other), archiveURL: refused},
			asked:  []string{mirrorURL, archiveURL},
			output: []string{"Checksum was " + other.integrity() + " but wanted " + good.integrity()},
		},
		{
			name:    "the mirror's other bytes fail the integrity, and GitHub's URL serves the archive",
			routes:  map[string]answer{mirrorURL: serve(other), archiveURL: serve(good)},
			fetched: true,
			asked:   []string{mirrorURL, archiveURL},
			output:  []string{"Checksum was " + other.integrity() + " but wanted " + good.integrity()},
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
			// Bazelisk writes its own progress, a download among it, to stderr.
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
					out, err := fetchIn(t, workspace.dir, caseDir, c.routes, "fixture_rje")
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
					marker, extracted := readFile(filepath.Join(caseDir, "output-base", "external", "fixture_rje+", "marker.txt"))
					cached, inCache := cachedBody(caseDir, good.sha256)
					if _, otherCached := cachedBody(caseDir, other.sha256); otherCached {
						t.Errorf("the repository cache holds the other bytes")
					}
					if c.fetched {
						if marker != goodMarker {
							t.Errorf("fixture_rje holds marker %q, not the archive's", marker)
						}
						if !inCache || cached != string(good.body) {
							t.Errorf("the repository cache holds no entry of the archive's bytes under its digest")
						}
					} else if extracted || inCache {
						t.Errorf("a failed fetch left the archive extracted (%t) or cached (%t)", extracted, inCache)
					}
				})
			}
			t.Run("every other URL keeps its own source, though the mirror could serve it", func(t *testing.T) {
				caseDir := filepath.Join(work, "cases", "other-"+filepath.Base(workspace.dir))
				out, err := fetchIn(t, workspace.dir, caseDir, map[string]answer{
					olderURL: serve(older), olderMirror: serve(older),
					otherURL: serve(unrelated), otherMirror: serve(unrelated),
				}, "fixture_rje_older", "fixture_unrelated")
				if err != nil {
					t.Fatalf("bazel fetch failed: %v\n%s", err, out)
				}
				// Bazel fetches the two repositories side by side, in no fixed order.
				asked, want := proxy.firstAsked(), []string{olderURL, otherURL}
				slices.Sort(asked)
				slices.Sort(want)
				if !slices.Equal(asked, want) {
					t.Errorf("the proxy was asked %q, want %q\n%s", asked, want, out)
				}
				for repo, a := range map[string]archive{"fixture_rje_older": older, "fixture_unrelated": unrelated} {
					if _, ok := cachedBody(caseDir, a.sha256); !ok {
						t.Errorf("the repository cache holds no entry for %s's archive", repo)
					}
				}
			})
		})
	}
}
