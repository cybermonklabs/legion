package daemon

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

const (
	readbackPinsPath            = "../../../envoy/scripts/dispatch-build-pins.txt"
	readbackReleaseOneListener  = "RELEASE_ONE_LISTENER_COMMIT"
	readbackReleaseOneBase      = "RELEASE_ONE_BASE_COMMIT"
	readbackListenerBuildEnv    = "DISPATCH_RELEASE_ONE_LISTENER_BUILD"
	readbackBaseClientEnv       = "READBACK_RELEASE_ONE_BASE_CLIENT"
	readbackTreeClientEnv       = "READBACK_TREE_CLIENT"
	readbackListenerPackagePath = "github.com/sjawhar/envoy/cmd/listener"
	readbackLabels              = "//packages/envoy/scripts:dispatch_release_one_listener_release, //packages/envoy-client:readback_publish_release_one_base and //packages/envoy-client:readback_publish_tree"
)

var readbackFullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

type readbackExecutable struct {
	kind     string
	path     string
	dir      string
	revision string
	earlier  *readbackExecutable
}

type readbackPairing struct {
	name     string
	client   readbackExecutable
	listener readbackExecutable
}

func readbackPin(t *testing.T, key string) string {
	t.Helper()
	file, err := os.Open(readbackPinsPath)
	if err != nil {
		t.Fatalf("read the pins %s: %v", readbackPinsPath, err)
	}
	defer file.Close()
	var values []string
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		if value, found := strings.CutPrefix(strings.TrimSpace(lines.Text()), key+"="); found {
			values = append(values, value)
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatalf("read the pins %s: %v", readbackPinsPath, err)
	}
	if len(values) != 1 || !readbackFullCommit.MatchString(values[0]) {
		t.Fatalf("%s gives %s %q, want one full commit", readbackPinsPath, key, values)
	}
	return values[0]
}

func readbackRunfile(t *testing.T, variable string) string {
	t.Helper()
	root, relative := os.Getenv("TEST_SRCDIR"), os.Getenv(variable)
	if root == "" || relative == "" {
		t.Fatalf("%s names no build in TEST_SRCDIR (%q, %q): run the readback role-wake parts in Bazel, which declare %s", variable, root, relative, readbackLabels)
	}
	path := filepath.Join(root, filepath.FromSlash(relative))
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Fatalf("%s names %s, which is no build directory: %v", variable, path, err)
	}
	return path
}

func readbackEarlierListener(t *testing.T) readbackExecutable {
	t.Helper()
	dir := readbackRunfile(t, readbackListenerBuildEnv)
	return readbackExecutable{kind: "earlier listener", dir: dir, path: filepath.Join(dir, "listener"), revision: readbackPin(t, readbackReleaseOneListener)}
}

func readbackCurrentListener(t *testing.T, earlier readbackExecutable) readbackExecutable {
	t.Helper()
	path := testbuild.EnvoyBinary(t, "./cmd/listener")
	return readbackExecutable{kind: "current listener", dir: filepath.Dir(path), path: path, revision: "the checkout's own //packages/envoy/cmd/listener", earlier: &earlier}
}

func readbackEarlierClient(t *testing.T) readbackExecutable {
	t.Helper()
	dir := readbackRunfile(t, readbackBaseClientEnv)
	return readbackExecutable{kind: "earlier client", dir: dir, path: filepath.Join(dir, "readbackpublish"), revision: readbackPin(t, readbackReleaseOneBase)}
}

func readbackCurrentClient(t *testing.T) readbackExecutable {
	t.Helper()
	dir := readbackRunfile(t, readbackTreeClientEnv)
	inputs, err := os.ReadFile(filepath.Join(dir, "INPUTS"))
	if err != nil || len(inputs) == 0 {
		t.Fatalf("the current client %s lists no inputs: %v", dir, err)
	}
	sum := sha256.Sum256(inputs)
	return readbackExecutable{kind: "current client", dir: dir, path: filepath.Join(dir, "readbackpublish"), revision: "tree-" + hex.EncodeToString(sum[:])}
}

func readbackPairings(t *testing.T, name string) readbackPairing {
	t.Helper()
	switch name {
	case "earlier client x earlier listener":
		return readbackPairing{name: name, client: readbackEarlierClient(t), listener: readbackEarlierListener(t)}
	case "earlier client x current listener":
		return readbackPairing{name: name, client: readbackEarlierClient(t), listener: readbackCurrentListener(t, readbackEarlierListener(t))}
	case "current client x current listener":
		return readbackPairing{name: name, client: readbackCurrentClient(t), listener: readbackCurrentListener(t, readbackEarlierListener(t))}
	}
	t.Fatalf("%q is no supported pairing: the current client against the earlier listener is not one, since v-two-releases runs the candidate cases on its own server and listener", name)
	return readbackPairing{}
}

func readbackRevisionChecked(t *testing.T, made readbackExecutable, offer string) {
	t.Helper()
	info, err := os.Stat(made.path)
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("before %s: the %s %s is no executable: %v", offer, made.kind, made.path, err)
	}
	switch made.kind {
	case "earlier listener":
		readbackCommitFile(t, made, offer)
		readbackListenerPackage(t, made, offer)
	case "current listener":
		if held := testbuild.EnvoyBinary(t, "./cmd/listener"); held != made.path {
			t.Fatalf("before %s: the current listener %s is not the checkout's own build %s", offer, made.path, held)
		}
		readbackListenerPackage(t, made, offer)
		if made.earlier == nil || readbackDigest(t, made.path) == readbackDigest(t, made.earlier.path) {
			t.Fatalf("before %s: the current listener %s is the earlier listener's build", offer, made.path)
		}
	case "earlier client":
		readbackCommitFile(t, made, offer)
		readbackAnswersRevision(t, made, offer)
	case "current client":
		readbackCommitFile(t, made, offer)
		readbackAnswersRevision(t, made, offer)
		readbackTreeInputs(t, made, offer)
	default:
		t.Fatalf("before %s: %q is no kind of executable", offer, made.kind)
	}
}

func readbackCommitFile(t *testing.T, made readbackExecutable, offer string) {
	t.Helper()
	held, err := os.ReadFile(filepath.Join(made.dir, "COMMIT"))
	if err != nil {
		t.Fatalf("before %s: read the revision of the %s %s: %v", offer, made.kind, made.dir, err)
	}
	if got := strings.TrimSpace(string(held)); got != made.revision {
		t.Fatalf("before %s: the %s %s is a build of %s, not of its pin %s", offer, made.kind, made.dir, got, made.revision)
	}
}

func readbackListenerPackage(t *testing.T, made readbackExecutable, offer string) {
	t.Helper()
	info, err := buildinfo.ReadFile(made.path)
	if err != nil {
		t.Fatalf("before %s: read the build information of the %s %s: %v", offer, made.kind, made.path, err)
	}
	if info.Path != readbackListenerPackagePath {
		t.Fatalf("before %s: the %s %s is %s, not %s", offer, made.kind, made.path, info.Path, readbackListenerPackagePath)
	}
}

func readbackAnswersRevision(t *testing.T, made readbackExecutable, offer string) {
	t.Helper()
	out, err := exec.Command(made.path, "--revision").Output()
	if err != nil {
		t.Fatalf("before %s: ask the %s %s its revision: %v", offer, made.kind, made.path, err)
	}
	if got := strings.TrimSpace(string(out)); got != made.revision {
		t.Fatalf("before %s: the %s %s names revision %s, not its pin %s", offer, made.kind, made.path, got, made.revision)
	}
}

func readbackTreeInputs(t *testing.T, made readbackExecutable, offer string) {
	t.Helper()
	inputs, err := os.ReadFile(filepath.Join(made.dir, "INPUTS"))
	if err != nil {
		t.Fatalf("before %s: read the inputs of the %s: %v", offer, made.kind, err)
	}
	checkout := filepath.Join(os.Getenv("TEST_SRCDIR"), "_main")
	for line := range strings.Lines(string(inputs)) {
		path, want, found := strings.Cut(strings.TrimSpace(line), "\t")
		if !found {
			t.Fatalf("before %s: the %s lists the input %q, not a path and its digest", offer, made.kind, line)
		}
		if got := readbackDigest(t, filepath.Join(checkout, filepath.FromSlash(path))); got != want {
			t.Fatalf("before %s: the %s bundled %s with digest %s, but the checkout holds digest %s", offer, made.kind, path, want, got)
		}
	}
}

func readbackDigest(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

type readbackPublished struct {
	Revision string `json:"revision"`
	Status   int    `json:"status"`
	Body     string `json:"body"`
	raw      string
}

func readbackPublish(t *testing.T, made readbackExecutable, listener, topic, message, key, session string, keep bool) readbackPublished {
	t.Helper()
	args := []string{"--listener", listener, "--topic", topic, "--message", message, "--idempotency-key", key,
		"--source-session", session, "--keep", fmt.Sprint(keep)}
	command := exec.Command(made.path, args...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("the %s publish of %q to %s: %v: %s", made.kind, message, topic, err, stderr.String())
	}
	var published readbackPublished
	if err := json.Unmarshal(bytes.TrimSpace(out), &published); err != nil {
		t.Fatalf("the %s printed %q for the publish of %q, not its answer: %v", made.kind, out, message, err)
	}
	published.raw = strings.TrimSpace(string(out))
	if published.Revision != made.revision {
		t.Fatalf("the %s answered the publish as revision %s, not %s", made.kind, published.Revision, made.revision)
	}
	return published
}
