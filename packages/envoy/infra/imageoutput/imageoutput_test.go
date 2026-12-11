package imageoutput

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/testwait"
)

// dockerHelperEnv marks a copy of this test binary that stands in for the docker command.
const dockerHelperEnv = "IMAGE_OUTPUT_DOCKER_HELPER"

// plantedExit is the stand-in's exit code for a command IMAGE_OUTPUT_FAIL names.
const plantedExit = 37

// TestMain runs this binary as the docker stand-in where dockerHelperEnv is 1, and runs the tests
// otherwise. The stand-in records its arguments and never runs Docker or a container. Only TestMain
// makes a stand-in of a copy: in a build of these tests without it, a copy started as the stand-in
// runs the tests, each of which arranges copies that run them again. dockerCopy refuses to arrange
// a copy in such a process (dockerCopyRefusal), and
// TestACopyStartedAsTheDockerStandInRunsAsTheStandIn fails in such a build by name.
func TestMain(m *testing.M) {
	if os.Getenv(dockerHelperEnv) == "1" {
		os.Exit(dockerHelper())
	}
	os.Exit(m.Run())
}

func dockerHelper() int {
	args := os.Args[1:]
	log, err := os.OpenFile(os.Getenv("IMAGE_OUTPUT_COMMANDS"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = json.NewEncoder(log).Encode(args)
	_ = log.Close()
	if failure := os.Getenv("IMAGE_OUTPUT_FAIL"); failure != "" && strings.HasPrefix(strings.Join(args, " "), failure) {
		fmt.Fprintln(os.Stderr, "planted command failure")
		return plantedExit
	}
	if len(args) > 1 && args[0] == "image" && args[1] == "load" {
		if stdout := os.Getenv("IMAGE_OUTPUT_LOAD_STDOUT"); stdout != "" {
			fmt.Fprintln(os.Stdout, stdout)
		}
	}
	if len(args) > 1 && args[0] == "buildx" && args[1] == "build" {
		for _, arg := range args {
			if output, ok := strings.CutPrefix(arg, "type=docker,dest="); ok {
				b, err := os.ReadFile(os.Getenv("IMAGE_OUTPUT_FIXTURE"))
				if err == nil {
					err = os.WriteFile(output, b, 0o600)
				}
				if err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 1
				}
			}
		}
	}
	return 0
}

// dockerCopyRefusal is why this process may arrange no copy of this test binary, nil when it may.
// A process with dockerHelperEnv=1 was started as the docker stand-in, and TestMain runs such a
// process as the stand-in, so one that runs the tests runs in a build without TestMain, and a copy
// arranged there would run the tests again.
func dockerCopyRefusal() error {
	if os.Getenv(dockerHelperEnv) == "1" {
		return fmt.Errorf("this process has %s=1, so it was started as the docker stand-in, but it runs the tests: this build of the tests has no TestMain that runs the stand-in, and a copy started here would run the tests again", dockerHelperEnv)
	}
	return nil
}

// dockerCopy is the path of this test binary, which a test runs as the docker stand-in. It fails t
// where dockerCopyRefusal refuses, before the caller sets dockerHelperEnv or starts anything.
func dockerCopy(t *testing.T) string {
	t.Helper()
	if err := dockerCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

// dockerCopyRefusal, which dockerCopy asks before any copy is arranged, refuses a process that has
// dockerHelperEnv=1 and no other. While TestMain is in the build no copy reaches it, so this test
// is what holds the refusal.
func TestAProcessStartedAsTheDockerStandInStartsNoCopy(t *testing.T) {
	fixtureenv.Unset(t, dockerHelperEnv)
	if err := dockerCopyRefusal(); err != nil {
		t.Fatalf("with %s unset: %v, want no refusal", dockerHelperEnv, err)
	}
	t.Setenv(dockerHelperEnv, "1")
	if err := dockerCopyRefusal(); err == nil {
		t.Fatalf("with %s=1: no refusal", dockerHelperEnv)
	}
}

// A copy started as the docker stand-in runs as the stand-in: it records -h and exits with the
// planted failure IMAGE_OUTPUT_FAIL asks for. In a build without TestMain, the testing package
// reads -h before any test runs, prints its flag usage and exits 0, so this test fails there by
// name and its copy arranges no copy of its own.
func TestACopyStartedAsTheDockerStandInRunsAsTheStandIn(t *testing.T) {
	log := filepath.Join(t.TempDir(), "commands.jsonl")
	cmd := exec.CommandContext(testwait.Context(t), dockerCopy(t), "-h")
	cmd.Env = []string{dockerHelperEnv + "=1", "IMAGE_OUTPUT_COMMANDS=" + log, "IMAGE_OUTPUT_FAIL=-h", "GOMAXPROCS=1", "GOMEMLIMIT=512MiB"}
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != plantedExit {
		t.Fatalf("a copy started as the docker stand-in with -h: %v, want exit %d\n%s", err, plantedExit, out)
	}
	if calls := commands(t, log); len(calls) != 1 || !slices.Equal(calls[0], []string{"-h"}) {
		t.Fatalf("the stand-in recorded %q, want only [-h]", calls)
	}
}

func fixture(t *testing.T, change func(map[string][]byte, Identity)) (string, string, Identity) {
	t.Helper()
	config := []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":[]}}`)
	configDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(config))
	manifest := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.docker.distribution.manifest.v2+json","config":{"mediaType":"application/vnd.docker.container.image.v1+json","digest":%q,"size":%d},"layers":[]}`, configDigest, len(config)))
	id := Identity{Manifest: fmt.Sprintf("sha256:%x", sha256.Sum256(manifest)), Config: configDigest}
	files := map[string][]byte{
		"index.json":                      []byte(fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.docker.distribution.manifest.v2+json","digest":%q,"size":%d}]}`, id.Manifest, len(manifest))),
		"oci-layout":                      []byte(`{"imageLayoutVersion":"1.0.0"}`),
		"manifest.json":                   []byte(fmt.Sprintf(`[{"Config":%q,"RepoTags":null,"Layers":[]}]`, "blobs/sha256/"+id.Config[7:])),
		"blobs/sha256/" + id.Manifest[7:]: manifest,
		"blobs/sha256/" + id.Config[7:]:   config,
	}
	if change != nil {
		change(files, id)
	}
	dir := t.TempDir()
	archive, identity := filepath.Join(dir, "image.tar"), filepath.Join(dir, "image.identity.json")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	var names []string
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		b := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(identity, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return archive, identity, id
}

func TestVerifyImageArchive(t *testing.T) {
	archive, identity, want := fixture(t, nil)
	got, err := Verify(archive, identity)
	if err != nil || got != want {
		t.Fatalf("Verify = %+v, %v; want %+v", got, err, want)
	}
}

func TestVerifyRejectsWrongImageOutputs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(map[string][]byte, Identity)
	}{
		{"missing layout", func(f map[string][]byte, _ Identity) { delete(f, "oci-layout") }},
		{"layout version", func(f map[string][]byte, _ Identity) { f["oci-layout"] = []byte(`{"imageLayoutVersion":"2.0.0"}`) }},
		{"no manifest", func(f map[string][]byte, _ Identity) { f["index.json"] = []byte(`{"manifests":[]}`) }},
		{"multiple manifests", func(f map[string][]byte, id Identity) {
			f["index.json"] = []byte(fmt.Sprintf(`{"manifests":[{"digest":%q},{"digest":%q}]}`, id.Manifest, id.Manifest))
		}},
		{"manifest hash", func(f map[string][]byte, id Identity) { f["blobs/sha256/"+id.Manifest[7:]] = []byte(`{}`) }},
		{"config hash", func(f map[string][]byte, id Identity) { f["blobs/sha256/"+id.Config[7:]] = []byte(`{}`) }},
		{"different docker image", func(f map[string][]byte, _ Identity) { f["manifest.json"] = []byte(`[{"Config":"wrong"}]`) }},
		{"mutable tag", func(f map[string][]byte, id Identity) {
			f["manifest.json"] = []byte(fmt.Sprintf(`[{"Config":%q,"RepoTags":["smoke:ci"]}]`, "blobs/sha256/"+id.Config[7:]))
		}},
		{"missing docker format", func(f map[string][]byte, _ Identity) { delete(f, "manifest.json") }},
		{"malformed index", func(f map[string][]byte, _ Identity) { f["index.json"] = []byte(`{`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive, identity, _ := fixture(t, tc.change)
			if _, err := Verify(archive, identity); err == nil {
				t.Fatal("Verify accepted malformed archive")
			}
		})
	}
	archive, identity, id := fixture(t, nil)
	other, err := json.Marshal(Identity{Manifest: "sha256:" + strings.Repeat("a", 64), Config: id.Config})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(identity, other, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(archive, identity); err == nil {
		t.Fatal("Verify accepted a different identity")
	}
	archive, identity, _ = fixture(t, nil)
	if err := os.WriteFile(identity, []byte(`{"manifest":"sha256:bad","config":"sha256:bad"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(archive, identity); err == nil {
		t.Fatal("Verify accepted malformed digests")
	}
}

func TestExtractImageLayout(t *testing.T) {
	archive, _, id := fixture(t, nil)
	layout := filepath.Join(t.TempDir(), "layout")
	if err := extractLayout(archive, layout); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(layout, "blobs/sha256", id.Manifest[7:])); err != nil {
		t.Fatal(err)
	}
	archive, _, _ = fixture(t, func(files map[string][]byte, _ Identity) { files["../escape"] = []byte("escape") })
	if err := extractLayout(archive, filepath.Join(t.TempDir(), "layout")); err == nil {
		t.Fatal("extraction accepted an escaping member")
	}
}

// fakeDocker puts a docker stand-in first on PATH and marks this process so the copies that code
// under test starts, which inherit the marker, run as the stand-in. It asks dockerCopy, and so the
// refusal, before it sets the marker.
func fakeDocker(t *testing.T) string {
	t.Helper()
	binary := dockerCopy(t)
	dir := t.TempDir()
	if err := os.Symlink(binary, filepath.Join(dir, "docker")); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "commands.jsonl")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(dockerHelperEnv, "1")
	t.Setenv("IMAGE_OUTPUT_COMMANDS", log)
	t.Setenv("IMAGE_OUTPUT_FAIL", "")
	t.Setenv("IMAGE_OUTPUT_LOAD_STDOUT", "")
	return log
}

func commands(t *testing.T, path string) [][]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var result [][]string
	decoder := json.NewDecoder(f)
	for {
		var args []string
		if err := decoder.Decode(&args); err == io.EOF {
			return result
		} else if err != nil {
			t.Fatal(err)
		}
		result = append(result, args)
	}
}

func TestConsumerLoadsDeclaredArchive(t *testing.T) {
	log := fakeDocker(t)
	archive, _, id := fixture(t, nil)
	t.Setenv("TEST_IMAGE_OUTPUT", strings.TrimSuffix(archive, ".tar"))
	t.Setenv("TEST_IMAGE", "stale:ci")
	got, err := FromEnv("TEST_IMAGE")
	want := "legion-native-image:sha256-" + id.Config[7:]
	if err != nil || got != want {
		t.Fatalf("FromEnv = %q, %v; want %q", got, err, want)
	}
	calls := commands(t, log)
	if len(calls) != 2 || !slices.Equal(calls[0], []string{"image", "load", "--input", archive}) || !slices.Equal(calls[1], []string{"image", "tag", id.Config, want}) {
		t.Fatalf("consumer commands = %q", calls)
	}
}

func TestConsumerLoadsContainerdManifestIDAndRejectsMismatch(t *testing.T) {
	log := fakeDocker(t)
	archive, _, id := fixture(t, nil)
	t.Setenv("TEST_IMAGE_OUTPUT", strings.TrimSuffix(archive, ".tar"))
	t.Setenv("IMAGE_OUTPUT_LOAD_STDOUT", "Loaded image ID: "+id.Manifest)
	got, err := FromEnv("TEST_IMAGE")
	want := "legion-native-image:sha256-" + id.Config[7:]
	if err != nil || got != want {
		t.Fatalf("FromEnv (containerd manifest ID) = %q, %v; want %q", got, err, want)
	}
	calls := commands(t, log)
	if len(calls) != 2 || !slices.Equal(calls[1], []string{"image", "tag", id.Manifest, want}) {
		t.Fatalf("containerd consumer commands = %q", calls)
	}
	t.Setenv("IMAGE_OUTPUT_LOAD_STDOUT", "Loaded image ID: sha256:"+strings.Repeat("f", 64))
	if _, err := FromEnv("TEST_IMAGE"); err == nil {
		t.Fatalf("FromEnv accepted mismatched loaded ID: %v", err)
	}
	calls = commands(t, log)
	if len(calls) != 3 || !slices.Equal(calls[2], []string{"image", "load", "--input", archive}) {
		t.Fatalf("commands after mismatched loaded ID = %q", calls)
	}
}

func TestVerifyAcceptsNestedSingleManifestIndexAndRelativeArchiveNames(t *testing.T) {
	config := []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":[]}}`)
	configDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(config))
	inner := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d},"layers":[]}`, configDigest, len(config)))
	innerDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(inner))
	outer := []byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":%q,"size":%d}]}`, innerDigest, len(inner)))
	outerDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(outer))
	archive, identity, _ := fixture(t, func(files map[string][]byte, _ Identity) {
		clear(files)
		files["./oci-layout"] = []byte(`{"imageLayoutVersion":"1.0.0"}`)
		files["./index.json"] = []byte(fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.index.v1+json","digest":%q,"size":%d}]}`, outerDigest, len(outer)))
		files["./manifest.json"] = []byte(fmt.Sprintf(`[{"Config":%q,"RepoTags":[],"Layers":[]}]`, configDigest[7:]+".json"))
		files["./blobs/sha256/"+outerDigest[7:]] = outer
		files["./blobs/sha256/"+innerDigest[7:]] = inner
		files["./blobs/sha256/"+configDigest[7:]] = config
	})
	want := Identity{Manifest: outerDigest, Config: configDigest}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(identity, b, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Verify(archive, identity)
	if err != nil || got != want {
		t.Fatalf("Verify (nested index) = %+v, %v; want %+v", got, err, want)
	}
	layout := filepath.Join(t.TempDir(), "layout")
	if err := extractLayout(archive, layout); err != nil {
		t.Fatalf("extractLayout (./ names): %v", err)
	}
	if _, err := os.Stat(filepath.Join(layout, "blobs/sha256", innerDigest[7:])); err != nil {
		t.Fatal(err)
	}
}

func TestConsumerRefusesLoadFailure(t *testing.T) {
	log := fakeDocker(t)
	archive, _, _ := fixture(t, nil)
	t.Setenv("TEST_IMAGE_OUTPUT", strings.TrimSuffix(archive, ".tar"))
	t.Setenv("IMAGE_OUTPUT_FAIL", "image load")
	_, err := FromEnv("TEST_IMAGE")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != plantedExit {
		t.Fatalf("FromEnv = %v; want exit %d", err, plantedExit)
	}
	if calls := commands(t, log); len(calls) != 1 {
		t.Fatalf("commands after failed load = %q", calls)
	}
}

func TestConsumerPreservesExplicitLocalImage(t *testing.T) {
	t.Setenv("TEST_IMAGE_OUTPUT", "")
	t.Setenv("TEST_IMAGE", "sha256:"+strings.Repeat("1", 64))
	if got, err := FromEnv("TEST_IMAGE"); err != nil || got != os.Getenv("TEST_IMAGE") {
		t.Fatalf("FromEnv = %q, %v", got, err)
	}
	t.Setenv("TEST_IMAGE", "")
	if _, err := FromEnv("TEST_IMAGE"); err == nil {
		t.Fatal("FromEnv accepted no declared archive or explicit image")
	}
}

func TestBuildConsumesPinnedLayoutWithoutRebuildingBase(t *testing.T) {
	log := fakeDocker(t)
	base, identity, id := fixture(t, nil)
	t.Setenv("IMAGE_OUTPUT_FIXTURE", base)
	dir := t.TempDir()
	root := filepath.Join(dir, ".bazelrc")
	workflow := filepath.Join(dir, "workflow.yaml")
	if err := os.WriteFile(root, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workflow, []byte("  image=example.invalid/buildkit@sha256:"+strings.Repeat("a", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := BuildOptions{Root: root, File: "packages/envoy/infra/host/heldportwrapper/Dockerfile", Archive: filepath.Join(dir, "out.tar"), Identity: filepath.Join(dir, "out.identity.json"), BuildkitWorkflow: workflow, BaseArchive: base, BaseIdentity: identity}
	if err := Build(o); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(o.Archive, o.Identity); err != nil {
		t.Fatal(err)
	}
	calls := commands(t, log)
	if len(calls) != 3 || !slices.Equal(calls[0][:2], []string{"buildx", "create"}) || !slices.Equal(calls[1][:2], []string{"buildx", "build"}) || !slices.Equal(calls[2][:2], []string{"buildx", "rm"}) {
		t.Fatalf("producer commands = %q", calls)
	}
	build := strings.Join(calls[1], " ")
	if !strings.Contains(build, "--build-context smoke_base=oci-layout:///") || !strings.Contains(build, "@"+id.Manifest) || !strings.Contains(build, "--build-arg BASE=smoke_base") || strings.Contains(build, "--load") || strings.Contains(build, "--tag") {
		t.Fatalf("heldport build lacks the pinned layout contract: %s", build)
	}
	if !strings.Contains(build, "--file packages/envoy/infra/host/heldportwrapper/Dockerfile") {
		t.Fatalf("heldport build rewrote relative Dockerfile path: %s", build)
	}
	builder := calls[0][3]
	if calls[2][2] != builder {
		t.Fatalf("cleanup %q does not own builder %s", calls[2], builder)
	}
}
