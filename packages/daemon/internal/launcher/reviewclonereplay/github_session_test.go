//go:build linux

package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/launcher"
)

func TestGitHubSessionIsReadyInsideRoleInit(t *testing.T) {
	t.Parallel()
	legion := os.Getenv("LEGION_GITHUB_SESSION_TEST_LEGION")
	helper := os.Getenv("LEGION_GITHUB_SESSION_TEST_HELPER")
	if legion == "" && helper == "" {
		t.Skip("set LEGION_GITHUB_SESSION_TEST_LEGION and LEGION_GITHUB_SESSION_TEST_HELPER to run the compiled binaries inside role namespaces")
	}
	if !filepath.IsAbs(legion) || !filepath.IsAbs(helper) {
		t.Fatal("LEGION_GITHUB_SESSION_TEST_LEGION and LEGION_GITHUB_SESSION_TEST_HELPER must both be absolute paths")
	}

	certSource := httptest.NewTLSServer(http.NotFoundHandler())
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certSource.Certificate().Raw})
	certSource.Close()
	const (
		name        = "WIDGETS_TEST_SESSION"
		grantID     = "11111111-1111-4111-8111-111111111111"
		placeholder = "agent-secrets-placeholder-aBcD1234aBcD1234aBcD1234aBcD1234"
	)
	var requests, releases atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Proof") == "" {
			http.Error(w, "expected a signed POST from the helper", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/requests":
			requests.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id": "fixture-request", "state": "granted", "grant_id": grantID,
				"secrets": []map[string]string{{"name": name, "decision": "automatic"}},
			})
		case "/v1/grants/" + grantID + "/values":
			releases.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"airlock": map[string]any{
					"proxy_url": "http://" + r.Host, "ca_certificate": string(certificate), "proxy_password": placeholder,
					"names": map[string]map[string]any{name: {
						"value": `{"installations":{"acme":{"token":"` + placeholder + `"}}}`,
						"slots": map[string]string{"github:acme": placeholder}, "hosts": []string{"api.github.com"},
					}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer broker.Close()

	argv, cover := replayArgv(t, "/bin/sh", "-eu", "-c", `
root_uid=$(stat -c %u /)
root_mode=$(stat -c %a /)
printf 'role uid=%s root uid=%s root mode=%s\n' "$(id -u)" "$root_uid" "$root_mode"
test "$(id -u)" = 1000
test "$root_uid" = 65534
test "$((0$root_mode & 022))" = 0
scratch=$(mktemp -d /tmp/gh-role.XXXXXX)
mkdir -m 700 "$scratch/runtime"
key_dir="$scratch/key"
"$1" keygen --out "$key_dir" >/dev/null
printf '%s\n' '22222222-2222-4222-8222-222222222222' > "$key_dir/enrollment"
mkfifo "$scratch/live" "$scratch/ready"
AGENT_SECRETS_KEY_DIR="$key_dir" "$1" github-session --runtime-dir "$scratch/runtime" --profile GITHUB_SESSION --ready-fd 3 <"$scratch/live" 3>"$scratch/ready" &
pid=$!
exec 4>"$scratch/live"
ready=
IFS= read -r ready <"$scratch/ready" || :
if [ "$ready" = ready ] && [ -S "$scratch/runtime/github.sock" ] && [ -s "$scratch/runtime/hosts.yml" ] && [ -s "$scratch/runtime/config.yml" ]; then
    echo 'github session ready'
fi
exec 4>&-
wait "$pid"
test "$ready" = ready
test ! -e "$scratch/runtime/github.sock"
test ! -e "$scratch/runtime/hosts.yml"
test ! -e "$scratch/runtime/config.yml"
`, "github-session-probe", helper)
	attr, err := launcher.RoleNamespaceAttr()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("LEGION_GITHUB_SESSION_TEST_MICROVM") == "1" {
		argv = slices.Insert(argv, 3, "--"+launcher.MicroVMFlag)
		attr.Cloneflags &^= syscall.CLONE_NEWPID
	}
	status, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer status.Close()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, legion, argv[1:]...)
	cmd.Env = []string{"HOME=" + cover.Home, "PATH=/usr/bin:/bin", "AGENT_SECRETS_URL=" + broker.URL, "ENVOY_SESSION_ID=github-session-fixture"}
	cmd.SysProcAttr = attr
	cmd.ExtraFiles = []*os.File{writer}
	cmd.WaitDelay = 5 * time.Second
	out, runErr := cmd.CombinedOutput()
	_ = writer.Close()
	reported, err := io.ReadAll(status)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("role-init output:\n%s", out)
	if runErr != nil || strings.TrimSpace(string(reported)) != "0" || !strings.Contains(string(out), "github session ready\n") || requests.Load() != 1 || releases.Load() != 1 {
		t.Fatalf("role-init error %v, shim wait status %q, %d broker requests, %d releases; expected the GitHub session to start and stop cleanly", runErr, reported, requests.Load(), releases.Load())
	}
}
