//go:build e2e

package daemon

import (
	"debug/buildinfo"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

const w4Lease = 90 * time.Second

const w4CipherBinaryEnv = "LEGION_E2E_W4_CIPHER_BINARY"

type w4Broker struct {
	url      string
	mu       sync.Mutex
	renewals []w4Renewal
	stopped  chan struct{}
}

func newW4Broker(t *testing.T) *w4Broker {
	t.Helper()
	b := &w4Broker{stopped: make(chan struct{})}
	server := httptest.NewServer(b)
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(b.stopped) })
	b.url = server.URL
	return b
}

func (b *w4Broker) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	// Reading the body lets the server detect when the silent renewal's caller closes its connection.
	_, _ = io.Copy(io.Discard, req.Body)
	req.Body.Close()
	rest, prefixed := strings.CutPrefix(req.URL.Path, "/v1/enrollments/")
	enrollment, renewal := strings.CutSuffix(rest, "/renew")
	if req.Method != http.MethodPost || !prefixed || !renewal || enrollment == "" {
		http.NotFound(w, req)
		return
	}
	b.mu.Lock()
	held := len(b.renewals) == 0
	b.renewals = append(b.renewals, w4Renewal{at: time.Now(), enrollment: enrollment, held: held})
	index := len(b.renewals) - 1
	b.mu.Unlock()
	if held {
		select {
		case <-req.Context().Done():
		case <-b.stopped:
		}
		b.ended(index, false)
		closeUnanswered(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	err := json.NewEncoder(w).Encode(map[string]any{"lease_expires_at": time.Now().Add(w4Lease).UTC().Format(time.RFC3339Nano)})
	b.ended(index, err == nil)
}

func (b *w4Broker) ended(index int, answered bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.renewals[index].ended = time.Now()
	b.renewals[index].answered = answered
}

func (b *w4Broker) received() []w4Renewal {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.renewals)
}

type w4PodEnrollment struct{ keyDir, tokenFile, binary string }

func newW4PodEnrollment(t *testing.T, root string) w4PodEnrollment {
	t.Helper()
	dir := t.TempDir()
	e := w4PodEnrollment{keyDir: filepath.Join(dir, "keys"), tokenFile: filepath.Join(dir, "token"), binary: filepath.Join(dir, "agent-secrets")}
	if err := os.Mkdir(e.keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, e.tokenFile, "eyJhbGciOiJSUzI1NiJ9.e30.sig\n")
	if supplied := os.Getenv(w4CipherBinaryEnv); supplied != "" {
		binary, err := filepath.Abs(supplied)
		if err != nil {
			t.Fatalf("%s names %s, which cannot be made absolute: %v", w4CipherBinaryEnv, supplied, err)
		}
		if _, err := exec.LookPath(binary); err != nil {
			t.Fatalf("%s must name an executable file: %s: %v", w4CipherBinaryEnv, binary, err)
		}
		info, err := buildinfo.ReadFile(binary)
		if err != nil {
			t.Fatalf("%s cannot read Go build information from %s: %v", w4CipherBinaryEnv, binary, err)
		}
		if info.Path != "github.com/sjawhar/envoy/cmd/cipher" {
			t.Fatalf("%s names %s, built from %q, not github.com/sjawhar/envoy/cmd/cipher", w4CipherBinaryEnv, binary, info.Path)
		}
		revision := fixturegit.Isolated(t, dir).Run(root, "git", "rev-parse", "--verify", "HEAD^{commit}")
		var builtRevision, modified string
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				builtRevision = setting.Value
			case "vcs.modified":
				modified = setting.Value
			}
		}
		if builtRevision != revision || modified != "false" {
			t.Fatalf("%s names %s with vcs.revision=%q vcs.modified=%q, want head checkout %s and false", w4CipherBinaryEnv, binary, builtRevision, modified, revision)
		}
		e.binary = binary
		t.Logf("%s: %s, cmd/cipher at %s with vcs.modified=false", w4CipherBinaryEnv, binary, revision)
		return e
	}
	build := exec.Command("go", "build", "-o", e.binary, "./cmd/cipher")
	build.Dir = filepath.Join(root, "packages", "envoy")
	build.Env = append(os.Environ(), "GOFLAGS=")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build local agent-secrets from %s: %v\n%s", build.Dir, err, output)
	}
	return e
}

func (e w4PodEnrollment) env(brokerURL string) []string {
	return []string{"AGENT_SECRETS_URL=" + brokerURL, "AGENT_SECRETS_KEY_DIR=" + e.keyDir}
}

func (e w4PodEnrollment) args() []string {
	return []string{"--agent-secrets-key-dir", e.keyDir, "--pod-token-file", e.tokenFile, "--agent-secrets-bin", e.binary}
}
