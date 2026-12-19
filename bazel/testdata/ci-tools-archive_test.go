package citoolsarchive_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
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
	"strings"
	"sync"
	"testing"
	"time"
)

// The repository's pinned Bazel fetches repositories of bazel/ci_tools.bzl's rules in a fixture
// workspace whose .github/ci-tools.yaml rows and no_second_source entry name a loopback server,
// which serves their bytes and records each path asked. Each case has an output base of its own and
// a repository cache of its own, but the two cases that read a cache an earlier case left, so every
// byte a case does not say it holds is downloaded in that case. The module graph resolves from a
// fixture registry of stubs (stubBazelTools), so no case reaches the Bazel Central Registry and the
// test needs no network beyond its own loopback.

// The members of the uv-like release tarball: the row's digest is of the one, and `member` asks for
// the other.
const (
	uvMember  = "uv-x86_64-unknown-linux-gnu/uv"
	uvxMember = "uv-x86_64-unknown-linux-gnu/uvx"
)

type blob struct {
	body   []byte
	sha256 string
}

func digestOf(body []byte) blob {
	sum := sha256.Sum256(body)
	return blob{body: body, sha256: hex.EncodeToString(sum[:])}
}

// tarball is a .tar.gz of files, each regular and executable, in the order given.
func tarball(t *testing.T, files ...[2]string) blob {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, file := range files {
		header := &tar.Header{Name: file[0], Mode: 0o755, Size: int64(len(file[1])), ModTime: time.Unix(0, 0), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(file[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return digestOf(buf.Bytes())
}

// origin serves each path it holds and 404 for every other, and records every path asked.
type origin struct {
	mu    sync.Mutex
	files map[string][]byte
	asked []string
}

func (o *origin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	o.asked = append(o.asked, r.URL.Path)
	body, ok := o.files[r.URL.Path]
	o.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(body)
}

// reset serves files from now on, and forgets every path asked so far.
func (o *origin) reset(files map[string][]byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.files, o.asked = files, nil
}

func (o *origin) askedFor() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.asked)
}

type fixture struct {
	bazel, home, registry, workspace string
}

// env is the test's environment for Bazel: the fixture home, and no proxy, so each address of the
// loopback server is asked of that server.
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
	return append(env, "HOME="+f.home)
}

// fetch runs `bazel fetch` of one repository with the case's own output base, the repository
// cache cache (and its repo contents cache beside it), and the fixture registry the only one.
func (f *fixture) fetch(caseDir, cache, repo string) (string, error) {
	cmd := exec.Command(f.bazel,
		"--batch", "--ignore_all_rc_files", "--output_base="+filepath.Join(caseDir, "output-base"),
		"fetch", "--lockfile_mode=off",
		"--repository_cache="+cache,
		"--repo_contents_cache="+filepath.Join(cache, "contents"),
		"--registry="+f.registry,
		"--repo=@"+repo)
	cmd.Dir = f.workspace
	cmd.Env = f.env()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// laidOut is the file a fetched repository holds at path.
func laidOut(t *testing.T, caseDir, repo, path string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(caseDir, "output-base", "external", "*"+repo, path))
	if err != nil || len(matches) != 1 {
		t.Fatalf("the output base holds %d repositories named %s with %s: %v", len(matches), repo, path, err)
	}
	body, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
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

func readFile(path string) (string, bool) {
	body, err := os.ReadFile(path)
	return string(body), err == nil
}

// addStub writes one module version of the fixture registry: a MODULE.bazel that declares it at
// version and depends on nothing, a source.json whose source is that version's own directory
// (local_path), since Bazel reads a repository spec for every module of the graph, and the version
// in the module's metadata.json.
func addStub(t *testing.T, registry, name, version string) {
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
}

// bazelDep is one bazel_dep call of a module file, whose arguments depName and depVersion read;
// missingModule is Bazel's error for a module version that no registry holds.
var (
	bazelDep      = regexp.MustCompile(`(?ms)^bazel_dep\((.*?)\)`)
	depName       = regexp.MustCompile(`\bname\s*=\s*"([^"]*)"`)
	depVersion    = regexp.MustCompile(`\bversion\s*=\s*"([^"]*)"`)
	missingModule = regexp.MustCompile(`module (\S+)@(\S+) not found in registries`)
)

// stubBazelTools writes into the fixture registry a stub (addStub) of each module version that the
// pinned Bazel's built-in modules depend on, so the module graph resolves with no Bazel Central
// Registry, as //.github/actions/setup-bazel:downloader_config_test resolves it: bazel_tools' own
// bazel_deps, read from the install base the pinned Bazel extracts, and each module version a fetch
// of bazel_tools in a workspace that depends on nothing finds in no registry, until it passes.
func stubBazelTools(t *testing.T, f *fixture, work, pinned string) []string {
	t.Helper()
	installBase := filepath.Join(work, "install-base")
	outside := filepath.Join(work, "outside-any-workspace")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(f.bazel, "--batch", "--ignore_all_rc_files", "--install_base="+installBase,
		"--output_base="+filepath.Join(work, "install-base-output"), "version")
	cmd.Dir = outside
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
	registry := strings.TrimPrefix(f.registry, "file://")
	var stubs []string
	for _, call := range bazelDep.FindAllStringSubmatch(string(body), -1) {
		name, version := depName.FindStringSubmatch(call[1]), depVersion.FindStringSubmatch(call[1])
		if name == nil || version == nil || name[1] == "" || version[1] == "" {
			t.Fatalf("%s holds a bazel_dep without a name and a version, which no stub can stand in for: %s", moduleFile, call[0])
		}
		addStub(t, registry, name[1], version[1])
		stubs = append(stubs, name[1]+"@"+version[1])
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

// fixtureModule names one repository of each case. The rows are .github/ci-tools.yaml's (the
// manifest below), and ci_tools.bzl is the repository's own, copied into the workspace.
const fixtureModule = `module(name = "fixture")

ci_tools_archive = use_repo_rule("//bazel:ci_tools.bzl", "ci_tools_archive")

ci_tools_archive(
    name = "uv_like",
    build_file_content = 'exports_files(["uv"])',
    ci_tools = "//:.github/ci-tools.yaml",
    executable = "uv",
    row = "uv",
)

ci_tools_archive(
    name = "uvx_like",
    build_file_content = 'exports_files(["uvx"])',
    ci_tools = "//:.github/ci-tools.yaml",
    executable = "uvx",
    member = "` + uvxMember + `",
    row = "uv",
)

ci_tools_archive(
    name = "absent_member",
    build_file_content = 'exports_files(["uvw"])',
    ci_tools = "//:.github/ci-tools.yaml",
    executable = "uvw",
    member = "uv-x86_64-unknown-linux-gnu/uvw",
    row = "uv",
)

ci_tools_archive(
    name = "unpinned_member",
    build_file_content = 'exports_files(["tool"])',
    ci_tools = "//:.github/ci-tools.yaml",
    executable = "tool",
    member = "tool",
    row = "unpinned",
)

ci_tools_archive(
    name = "versioned",
    build_file_content = 'exports_files(["tool"])',
    ci_tools = "//:.github/ci-tools.yaml",
    executable = "tool",
    row = "versioned",
)

pinned_release_archive = use_repo_rule("//bazel:ci_tools.bzl", "pinned_release_archive")

pinned_release_archive(
    name = "pinned",
    build_file_content = 'exports_files(["bin/tool"])',
    ci_tools = "//:.github/ci-tools.yaml",
    pin = "//:.tool-pin",
    strip_prefix = "tool-v{version}",
)
`

// manifest is the fixture's .github/ci-tools.yaml: a uv-like row whose digest is of one member of
// the tarball its primary serves and whose second source serves that member alone, a row with no
// primary_digest, a row that takes its version from VERSION_PIN, and the entry of the pin file
// .tool-pin, whose digest is entryDigest.
func manifest(base string, uv, uvTarball, versioned blob, entryDigest string) string {
	return fmt.Sprintf(`registry: ghcr.example/fixture/ci

tools:
  - name: uv
    version: 0.1.0
    digest: %[2]s
    digest_of: the uv binary, the %[6]s member of the release tarball
    primary_source: github-release
    primary: %[1]s/github/uv/0.1.0/uv-x86_64-unknown-linux-gnu.tar.gz
    primary_digest: %[3]s
    primary_digest_of: the release tarball, whole
    primary_member: %[6]s
    second_source: pypi
    max_time: 60
    second_url: %[1]s/pypi/uv-0.1.0.tar.gz
    second_member: %[6]s

  - name: unpinned
    version: 0.1.0
    digest: %[2]s
    digest_of: the release tarball, whole
    primary_source: github-release
    primary: %[1]s/github/unpinned/0.1.0/unpinned.tar.gz
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: pypi
    max_time: 60
    second_url: %[1]s/pypi/unpinned-0.1.0.tar.gz
    second_member: ""

  - name: versioned
    version_file: VERSION_PIN
    digest: %[4]s
    digest_of: the release binary tool-{version}, whole
    primary_source: github-release
    primary: %[1]s/github/versioned/v{version}/tool-{version}
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: pypi
    max_time: 60
    second_url: %[1]s/pypi/tool-{version}
    second_member: ""

no_second_source:
  - url: %[1]s/${owner}/${repo}/releases/download/${tag}/tool-${tag}.tar.gz
    digest: %[5]s
    pin: .tool-pin
    why: >-
      The one publisher of these bytes is its release: a line of this folded text: holds a colon.
`, base, uv.sha256, uvTarball.sha256, versioned.sha256, entryDigest, uvMember)
}

// elapsed logs how long one fetch took, which sizes the target's deadline.
func elapsed(t *testing.T, what string, started time.Time) {
	t.Logf("%s took %s", what, time.Since(started).Round(time.Millisecond))
}

func TestTheRulesOfCIToolsBzl(t *testing.T) {
	pinned, err := os.ReadFile(os.Getenv("BAZEL_VERSION_FILE"))
	if err != nil {
		t.Fatalf("BAZEL_VERSION_FILE: %v", err)
	}
	version := strings.TrimSpace(string(pinned))
	rules, err := os.ReadFile(os.Getenv("CI_TOOLS_BZL"))
	if err != nil {
		t.Fatalf("CI_TOOLS_BZL: %v", err)
	}
	bazel, err := exec.LookPath("bazel")
	if err != nil {
		t.Fatalf("no bazel on PATH: the target's declared bazel tool is the release .bazelversion pins: %v", err)
	}
	work := t.TempDir()
	f := &fixture{bazel: bazel, home: filepath.Join(work, "home"), registry: "file://" + filepath.Join(work, "registry"), workspace: filepath.Join(work, "workspace")}
	if err := os.MkdirAll(f.home, 0o755); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	stubs := stubBazelTools(t, f, work, version)
	elapsed(t, "resolving the stubs "+strings.Join(stubs, ", "), started)

	uv := digestOf([]byte("the uv binary\n"))
	uvx := digestOf([]byte("the uvx binary, which is not uv\n"))
	uvTarball := tarball(t, [2]string{uvMember, string(uv.body)}, [2]string{uvxMember, string(uvx.body)})
	versioned := digestOf([]byte("the release 1.2.3 of the tool\n"))
	tool := digestOf([]byte("the pinned tool\n"))
	toolTarball := tarball(t, [2]string{"tool-v4.5.6/bin/tool", string(tool.body)})

	o := &origin{}
	server := httptest.NewServer(o)
	defer server.Close()
	files := map[string][]byte{
		"/github/uv/0.1.0/uv-x86_64-unknown-linux-gnu.tar.gz":     uvTarball.body,
		"/pypi/uv-0.1.0.tar.gz":                                   uvTarball.body,
		"/github/versioned/v1.2.3/tool-1.2.3":                     versioned.body,
		"/owner/tool/releases/download/v4.5.6/tool-v4.5.6.tar.gz": toolTarball.body,
	}
	write(t, filepath.Join(f.workspace, ".bazelversion"), version+"\n")
	write(t, filepath.Join(f.workspace, "MODULE.bazel"), fixtureModule)
	write(t, filepath.Join(f.workspace, "BUILD.bazel"), "")
	write(t, filepath.Join(f.workspace, "bazel", "BUILD.bazel"), "")
	write(t, filepath.Join(f.workspace, "bazel", "ci_tools.bzl"), string(rules))
	write(t, filepath.Join(f.workspace, "VERSION_PIN"), "1.2.3\n")
	write(t, filepath.Join(f.workspace, ".tool-pin"), "github:owner/tool@4.5.6\n")
	manifestPath := filepath.Join(f.workspace, ".github", "ci-tools.yaml")
	write(t, manifestPath, manifest(server.URL, uv, uvTarball, versioned, toolTarball.sha256))
	cases := filepath.Join(work, "cases")
	shared := filepath.Join(work, "shared-repository-cache")

	fetch := func(t *testing.T, caseName, cache, repo string) (string, string, error) {
		t.Helper()
		caseDir := filepath.Join(cases, caseName)
		if cache == "" {
			cache = filepath.Join(caseDir, "repository-cache")
		}
		started := time.Now()
		out, err := f.fetch(caseDir, cache, repo)
		elapsed(t, caseName+"'s fetch of @"+repo, started)
		return caseDir, out, err
	}

	// The uv-like row's own fetch leaves the uv binary in the repository cache under the row's
	// digest, as @uv_linux_amd64 leaves it; `member` reads no cache entry under that digest, so
	// uvx is still the archive's uvx and never uv's bytes under its name.
	t.Run("with member, the row's digest already in the repository cache", func(t *testing.T) {
		o.reset(files)
		caseDir, out, err := fetch(t, "uv", shared, "uv_like")
		if err != nil {
			t.Fatalf("bazel fetch of the row's own member: %v\n%s", err, out)
		}
		if got := laidOut(t, caseDir, "uv_like", "uv"); got != string(uv.body) {
			t.Fatalf("@uv_like's uv is %q, want the row's member %q", got, uv.body)
		}
		if _, ok := readFile(filepath.Join(shared, "content_addressable", "sha256", uv.sha256, "file")); !ok {
			t.Fatalf("the repository cache holds no entry under the row's digest %s after the row's fetch", uv.sha256)
		}
		caseDir, out, err = fetch(t, "uvx", shared, "uvx_like")
		if err != nil {
			t.Fatalf("bazel fetch of the member: %v\n%s", err, out)
		}
		if got := laidOut(t, caseDir, "uvx_like", "uvx"); got != string(uvx.body) {
			t.Fatalf("@uvx_like's uvx is %q, want the archive's uvx %q", got, uvx.body)
		}
		if row := laidOut(t, caseDir, "uvx_like", "ci_tools_row.txt"); row != fmt.Sprintf("uv 0.1.0 %s %s\n", uvTarball.sha256, uvxMember) {
			t.Errorf("@uvx_like's ci_tools_row.txt is %q, want the row, its version, the archive's digest and the member", row)
		}
	})

	// The member's fetch above kept the archive under the row's primary_digest; with every source
	// refusing, a fetch in a new output base reads it from there and asks no source.
	t.Run("the archive in the repository cache, every source unreachable", func(t *testing.T) {
		o.reset(map[string][]byte{})
		caseDir, out, err := fetch(t, "uvx-offline", shared, "uvx_like")
		if err != nil {
			t.Fatalf("bazel fetch of the member with the archive cached and no source serving: %v\n%s", err, out)
		}
		if got := laidOut(t, caseDir, "uvx_like", "uvx"); got != string(uvx.body) {
			t.Fatalf("@uvx_like's uvx is %q, want the archive's uvx %q", got, uvx.body)
		}
		if asked := o.askedFor(); len(asked) != 0 {
			t.Errorf("the fetch asked the origin for %q, want nothing: the archive was in the repository cache", asked)
		}
	})

	// The row's second source serves the member its digest is of, and nothing that holds uvx: it
	// is never asked for a member, and the refusal names the primary.
	t.Run("the row's second source is not tried for a member", func(t *testing.T) {
		served := map[string][]byte{}
		for path, body := range files {
			if !strings.HasPrefix(path, "/github/uv/") {
				served[path] = body
			}
		}
		o.reset(served)
		_, out, err := fetch(t, "uvx-no-primary", "", "uvx_like")
		if err == nil {
			t.Fatalf("bazel fetch of the member passed with its primary refusing:\n%s", out)
		}
		if want := "did not download with the sha256 " + uvTarball.sha256; !strings.Contains(out, want) || !strings.Contains(out, uvxMember) {
			t.Errorf("the refusal names no %q and member %s:\n%s", want, uvxMember, out)
		}
		for _, path := range o.askedFor() {
			if strings.HasPrefix(path, "/pypi/") {
				t.Errorf("the fetch asked the second source for %s", path)
			}
		}
	})

	t.Run("a row with no primary_digest is refused for member", func(t *testing.T) {
		o.reset(files)
		_, out, err := fetch(t, "unpinned", "", "unpinned_member")
		if err == nil || !strings.Contains(out, "the row unpinned of .github/ci-tools.yaml pins no primary and primary_digest") {
			t.Fatalf("bazel fetch = %v, want a refusal naming the row unpinned:\n%s", err, out)
		}
	})

	t.Run("a member the archive does not hold is refused", func(t *testing.T) {
		o.reset(files)
		_, out, err := fetch(t, "absent", "", "absent_member")
		if err == nil || !strings.Contains(out, "holds no member uv-x86_64-unknown-linux-gnu/uvw") {
			t.Fatalf("bazel fetch = %v, want a refusal naming the member:\n%s", err, out)
		}
	})

	t.Run("a row that takes its version from a file fetches the release it names", func(t *testing.T) {
		o.reset(files)
		caseDir, out, err := fetch(t, "versioned", "", "versioned")
		if err != nil {
			t.Fatalf("bazel fetch of the versioned row: %v\n%s", err, out)
		}
		if row := laidOut(t, caseDir, "versioned", "ci_tools_row.txt"); row != "versioned 1.2.3 "+versioned.sha256+"\n" {
			t.Errorf("@versioned's ci_tools_row.txt is %q, want the version VERSION_PIN names", row)
		}
		if !slices.Contains(o.askedFor(), "/github/versioned/v1.2.3/tool-1.2.3") {
			t.Errorf("the fetch asked %q, not the release VERSION_PIN names", o.askedFor())
		}
	})

	t.Run("pinned_release_archive reads the address and digest of its pin's entry", func(t *testing.T) {
		o.reset(files)
		caseDir, out, err := fetch(t, "pinned", "", "pinned")
		if err != nil {
			t.Fatalf("bazel fetch of the pinned archive: %v\n%s", err, out)
		}
		if got := laidOut(t, caseDir, "pinned", "bin/tool"); got != string(tool.body) {
			t.Errorf("@pinned's bin/tool is %q, want %q", got, tool.body)
		}
	})

	t.Run("pinned_release_archive refuses an entry with no digest of 64 hex", func(t *testing.T) {
		write(t, manifestPath, manifest(server.URL, uv, uvTarball, versioned, "not-a-digest"))
		o.reset(files)
		_, out, err := fetch(t, "pinned-undigested", "", "pinned")
		if err == nil || !strings.Contains(out, "the no_second_source entry of .github/ci-tools.yaml whose pin is .tool-pin holds \"not-a-digest\" as its digest") {
			t.Fatalf("bazel fetch = %v, want a refusal naming the entry:\n%s", err, out)
		}
	})
}
