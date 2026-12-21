//go:build unix

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testtmp"
)

func TestGitHubSessionRequiresAPrivateRuntimeDirectory(t *testing.T) {
	bin := buildAgentSecrets(t)
	parent := githubSessionTestDir(t)
	private := filepath.Join(parent, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	unsafe := filepath.Join(parent, "unsafe")
	if err := os.Mkdir(unsafe, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(unsafe, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unsafe, 0777); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ name, path, want string }{
		{"symlink", filepath.Join(parent, "link"), "not a private directory"},
		{"occupied", private, "not empty"},
		{"missing", filepath.Join(parent, "missing"), "not a private directory"},
		{"unsafe ancestor", filepath.Join(unsafe, "child"), "an ancestor can be replaced"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.name == "symlink" {
				if err := os.Symlink(private, row.path); err != nil {
					t.Fatal(err)
				}
			}
			if row.name == "occupied" {
				if err := os.WriteFile(filepath.Join(private, "hosts.yml"), []byte("keep me"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), bin, "github-session", "--runtime-dir", row.path,
				"--profile", "PILOT_READ", "--target", "example-org/example-repo", "--ready-fd", "3")
			output, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(output), row.want) {
				t.Fatalf("got %v, %s; want refusal: %s", err, output, row.want)
			}
		})
	}
	if data, err := os.ReadFile(filepath.Join(private, "hosts.yml")); err != nil || string(data) != "keep me" {
		t.Fatalf("occupied config was changed: %q, %v", data, err)
	}
}

func TestGitHubSessionDoesNotStartWithoutAnAirlockGrant(t *testing.T) {
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/requests":
			writeJSON(w, map[string]any{"request_id": "pilot-request", "state": "granted", "grant_id": "pilot-grant"})
		case "/v1/grants/pilot-grant/values":
			writeJSON(w, map[string]any{"values": map[string]string{"PILOT_READ": "fixture-literal-not-an-airlock-credential"},
				"locations": []string{"https://github.com/example-org/example-repo"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer broker.Close()
	cmd, ready, stop, diagnostics := startGitHubSession(t, broker.URL, newKeyDir(t), githubSessionTestDir(t), "PILOT_READ")
	defer stop.Close()
	line, err := io.ReadAll(ready)
	if err != nil || len(line) != 0 {
		t.Fatalf("unusable release signalled readiness: %q (%v)", line, err)
	}
	if err := cmd.Wait(); err == nil || !strings.Contains(diagnostics.String(), "Airlock") {
		t.Fatalf("got %v, %s; want Airlock release refusal", err, diagnostics)
	}
}

func TestGitHubSessionFixtureRejectsUnsafeTempBase(t *testing.T) {
	unsafe, err := filepath.EvalSymlinks(testtmp.Dir(t, filepath.Join(strings.Repeat("x", 24), githubSessionSocket)))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unsafe, 0775); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", unsafe)
	rejected := testtmp.Dir(t, githubSessionSocket)
	if filepath.Dir(rejected) != unsafe {
		t.Fatal("control: the short-socket directory helper did not select the unsafe base")
	}
	logGitHubSessionFixtureModes(t, "rejected candidate", rejected)
	if root, err := openGitHubSessionDir(rejected); err == nil {
		root.Close()
		t.Fatal("control: the relay accepted a group-writable non-sticky ancestor")
	} else if !strings.Contains(err.Error(), "an ancestor can be replaced by another user") {
		t.Fatalf("control: the relay refused for a different reason: %v", err)
	}

	selected := githubSessionTestDir(t)
	logGitHubSessionFixtureModes(t, "selected fixture", selected)
	root, err := openGitHubSessionDir(selected)
	if err != nil {
		t.Fatalf("the selected fixture cannot start a relay: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
}

func logGitHubSessionFixtureModes(t *testing.T, label, dir string) {
	t.Helper()
	for depth := 0; ; depth++ {
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		uid, ok := fileOwner(info)
		if !ok {
			t.Fatal("the fixture path has no owner")
		}
		t.Logf("%s depth=%d mode=%s uid=%d euid=%d", label, depth, info.Mode(), uid, os.Geteuid())
		parent := filepath.Dir(dir)
		if parent == dir {
			return
		}
		dir = parent
	}
}

func githubSessionTestDir(t *testing.T) string {
	t.Helper()
	var canonical string
	testtmp.WithoutAccepting(t, githubSessionSocket, "", func(candidate string) error {
		dir, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return err
		}
		if size := len(filepath.Join(dir, githubSessionSocket)); size > testtmp.MaxSocketPath {
			return fmt.Errorf("canonical socket path is %d bytes (limit %d)", size, testtmp.MaxSocketPath)
		}
		root, err := openGitHubSessionDir(dir)
		if err != nil {
			return err
		}
		if err := root.Close(); err != nil {
			return err
		}
		canonical = dir
		return nil
	})
	return canonical
}

func startGitHubSession(t *testing.T, broker, keyDir, dir, profile string, extraEnv ...string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
	t.Helper()
	ready, readyWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readyWriter.Close()
	t.Cleanup(func() { _ = ready.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, buildAgentSecrets(t), "github-session", "--runtime-dir", dir,
		"--profile", profile, "--target", "example-org/example-repo", "--ready-fd", "3")
	cmd.Env = append(cmd.Environ(), "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_KEY_DIR="+keyDir, "OMP_SESSION_ID=receiver-test-session")
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.ExtraFiles = []*os.File{readyWriter}
	r, stop, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	t.Cleanup(func() { _ = stop.Close() })
	cmd.Stdin = r
	diagnostics := new(bytes.Buffer)
	cmd.Stderr = diagnostics
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd, ready, stop, diagnostics
}

func socketGitHubSessionClient(dir string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "github.sock"))
		},
	}}
}
