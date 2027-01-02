package daemon

import (
	"bufio"
	"bytes"
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

const (
	readbackPinsPath            = "packages/envoy/scripts/dispatch-build-pins.txt"
	readbackReleaseOneListener  = "RELEASE_ONE_LISTENER_COMMIT"
	readbackReleaseOneBase      = "RELEASE_ONE_BASE_COMMIT"
	readbackReleaseOneBuildEnv  = "DISPATCH_RELEASE_ONE_LISTENER_BUILD"
	readbackListenerPackagePath = "github.com/sjawhar/envoy/cmd/listener"
	readbackClientPackagePath   = "github.com/sjawhar/envoy/cmd/readbackpublish"
)

var readbackFullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

type readbackExecutable struct {
	kind     string
	path     string
	dir      string
	revision string
}

type readbackBuilds struct {
	mu   sync.Mutex
	made map[string]readbackExecutable
	root string
	work string
}

func newReadbackBuilds(t *testing.T) *readbackBuilds {
	t.Helper()
	work, err := os.MkdirTemp("", "readback-release-builds")
	if err != nil {
		t.Fatalf("make the directory the release builds go in: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(work) })
	return &readbackBuilds{made: map[string]readbackExecutable{}, root: readbackRepoRoot(t), work: work}
}

func readbackRepoRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("read the checkout this test runs in: %v", err)
	}
	root := strings.TrimSpace(string(out))
	if _, err := os.Stat(filepath.Join(root, readbackPinsPath)); err != nil {
		t.Fatalf("the checkout %s holds no %s, so no pinned release can be built: %v", root, readbackPinsPath, err)
	}
	return root
}

func (b *readbackBuilds) headCommit(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "-C", b.root, "rev-parse", "--verify", "HEAD").Output()
	if err != nil {
		t.Fatalf("read the checkout's own revision: %v", err)
	}
	head := strings.TrimSpace(string(out))
	if !readbackFullCommit.MatchString(head) {
		t.Fatalf("the checkout's revision %q is not a full commit", head)
	}
	return head
}

func (b *readbackBuilds) pin(t *testing.T, key string) string {
	t.Helper()
	path := filepath.Join(b.root, readbackPinsPath)
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		value, found := strings.CutPrefix(strings.TrimSpace(lines.Text()), key+"=")
		if !found {
			continue
		}
		if !readbackFullCommit.MatchString(value) {
			t.Fatalf("%s sets %s to %q, which is not a full commit", path, key, value)
		}
		return value
	}
	if err := lines.Err(); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	t.Fatalf("%s names no %s, so the pinned release cannot be built", path, key)
	return ""
}

func (b *readbackBuilds) tree(t *testing.T, sha string) string {
	t.Helper()
	dir := filepath.Join(b.work, "src-"+sha)
	if _, err := os.Stat(filepath.Join(dir, "packages", "envoy", "go.mod")); err == nil {
		return dir
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("make the directory the tree of %s goes in: %v", sha, err)
	}
	archive := exec.Command("git", "-C", b.root, "archive", sha, "packages/envoy")
	extract := exec.Command("tar", "-x", "-C", dir)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	extract.Stdin = pipe
	var trouble bytes.Buffer
	archive.Stderr, extract.Stderr = &trouble, &trouble
	if err := extract.Start(); err != nil {
		t.Fatalf("extract the tree of %s: %v", sha, err)
	}
	if err := archive.Run(); err != nil {
		t.Fatalf("git archive %s packages/envoy: %v: %s", sha, err, trouble.String())
	}
	_ = pipe.Close()
	if err := extract.Wait(); err != nil {
		t.Fatalf("extract the tree of %s: %v: %s", sha, err, trouble.String())
	}
	if err := os.WriteFile(filepath.Join(dir, "COMMIT"), []byte(sha+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func (b *readbackBuilds) goBuild(t *testing.T, tree, sha, command, binary string, flags ...string) {
	t.Helper()
	args := append([]string{"build"}, flags...)
	args = append(args, "-o", binary, command)
	build := exec.Command("go", args...)
	build.Dir = filepath.Join(tree, "packages", "envoy")
	build.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s of %s: %v\n%s", command, sha, err, out)
	}
}

func (b *readbackBuilds) listener(t *testing.T, sha, name string) readbackExecutable {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if made, held := b.made["listener-"+sha]; held {
		return made
	}
	made := readbackExecutable{kind: name + " listener", revision: sha}
	if supplied := os.Getenv(readbackReleaseOneBuildEnv); supplied != "" && sha == b.pin(t, readbackReleaseOneListener) {
		made.dir, made.path = supplied, filepath.Join(supplied, "listener")
		b.requireCommitFile(t, made, sha)
	} else {
		out := filepath.Join(b.work, "listener-"+sha)
		if err := os.MkdirAll(out, 0o755); err != nil {
			t.Fatal(err)
		}
		tree := b.tree(t, sha)
		made.dir, made.path = out, filepath.Join(out, "listener")
		b.goBuild(t, tree, sha, "./cmd/listener", made.path,
			"-ldflags", "-X github.com/sjawhar/envoy/internal/buildversion.commit="+sha)
		if err := os.WriteFile(filepath.Join(out, "COMMIT"), []byte(sha+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b.requirePackage(t, made, readbackListenerPackagePath)
	b.made["listener-"+sha] = made
	return made
}

func (b *readbackBuilds) client(t *testing.T, sha, name string) readbackExecutable {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if made, held := b.made["client-"+sha]; held {
		return made
	}
	tree := b.tree(t, sha)
	source := filepath.Join(tree, "packages", "envoy", "cmd", "readbackpublish")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "main.go"), []byte(readbackPublishSource), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(b.work, "client-"+sha)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	made := readbackExecutable{kind: name + " client", revision: sha, dir: out, path: filepath.Join(out, "readbackpublish")}
	b.goBuild(t, tree, sha, "./cmd/readbackpublish", made.path, "-ldflags", "-X main.builtFrom="+sha)
	if err := os.WriteFile(filepath.Join(out, "COMMIT"), []byte(sha+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.requirePackage(t, made, readbackClientPackagePath)
	b.made["client-"+sha] = made
	return made
}

func (b *readbackBuilds) requireCommitFile(t *testing.T, made readbackExecutable, sha string) {
	t.Helper()
	held, err := os.ReadFile(filepath.Join(made.dir, "COMMIT"))
	if err != nil {
		t.Fatalf("%s names %s, which is no build of %s: %v", readbackReleaseOneBuildEnv, made.dir, sha, err)
	}
	if strings.TrimSpace(string(held)) != sha {
		t.Fatalf("%s names %s, a build of %q, not of %s", readbackReleaseOneBuildEnv, made.dir, strings.TrimSpace(string(held)), sha)
	}
	info, err := os.Stat(made.path)
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("%s names %s, which holds no executable listener", readbackReleaseOneBuildEnv, made.dir)
	}
}

func (b *readbackBuilds) requirePackage(t *testing.T, made readbackExecutable, want string) {
	t.Helper()
	info, err := buildinfo.ReadFile(made.path)
	if err != nil {
		t.Fatalf("read the build information of the %s %s: %v", made.kind, made.path, err)
	}
	if info.Path != want {
		t.Fatalf("the %s %s is %s, not %s", made.kind, made.path, info.Path, want)
	}
}

func readbackRevisionChecked(t *testing.T, made readbackExecutable, offer string) {
	t.Helper()
	held, err := os.ReadFile(filepath.Join(made.dir, "COMMIT"))
	if err != nil {
		t.Fatalf("before %s: read the revision of the %s %s: %v", offer, made.kind, made.path, err)
	}
	if got := strings.TrimSpace(string(held)); got != made.revision {
		t.Fatalf("before %s: the %s %s is a build of %s, not of its pin %s", offer, made.kind, made.path, got, made.revision)
	}
	if info, err := os.Stat(made.path); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("before %s: the %s %s is no executable", offer, made.kind, made.path)
	}
	if !strings.Contains(made.kind, "client") {
		return
	}
	out, err := exec.Command(made.path, "--revision").Output()
	if err != nil {
		t.Fatalf("before %s: ask the %s %s its revision: %v", offer, made.kind, made.path, err)
	}
	if got := strings.TrimSpace(string(out)); got != made.revision {
		t.Fatalf("before %s: the %s %s names revision %s, not its pin %s", offer, made.kind, made.path, got, made.revision)
	}
}

func readbackPublishArgs(listener, token, topic, message, key, session string, keep *bool) []string {
	args := []string{"--listener", listener, "--token", token, "--topic", topic, "--message", message,
		"--idempotency-key", key, "--source-session", session}
	if keep != nil {
		args = append(args, "--keep", fmt.Sprint(*keep))
	}
	return args
}

const readbackPublishSource = `package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

var builtFrom string

func main() {
	revision := flag.Bool("revision", false, "print the commit this client was built from and exit")
	listener := flag.String("listener", "", "the listener's base address")
	token := flag.String("token", "", "the bearer token of the publish")
	topic := flag.String("topic", "", "the topic to publish on")
	message := flag.String("message", "", "the message to publish")
	key := flag.String("idempotency-key", "", "the publish's idempotency key")
	session := flag.String("source-session", "", "the session the publish comes from")
	keep := flag.String("keep", "", "true or false: whether the listener keeps the message for a role without a live holder")
	flag.Parse()
	if *revision {
		fmt.Println(builtFrom)
		return
	}
	request := listenerwire.PublishRequest{Topic: *topic}
	request.MessageBody = listenerwire.MessageBody{Source: "agent", SourceSession: *session, Message: *message, IdempotencyKey: *key}
	switch *keep {
	case "true":
		kept := true
		request.Keep = &kept
	case "false":
		kept := false
		request.Keep = &kept
	case "":
	default:
		fmt.Fprintln(os.Stderr, "--keep takes true or false")
		os.Exit(2)
	}
	body, err := json.Marshal(request)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	call, err := http.NewRequest(http.MethodPost, *listener+"/v1/messages/publish", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	call.Header.Set("Content-Type", "application/json")
	if *token != "" {
		call.Header.Set("Authorization", "Bearer "+*token)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	answer, err := client.Do(call)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer answer.Body.Close()
	read, err := io.ReadAll(answer.Body)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("%d\n%s\n", answer.StatusCode, read)
}
`
