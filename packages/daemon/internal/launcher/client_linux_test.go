//go:build linux

package launcher

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestPreparedVersionRunsWithoutSiblingCredentials(t *testing.T) {
	t.Parallel()
	root := namespaceScratch(t, "")
	layout, err := LayOutRole(root, "worker")
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{
		filepath.Join(layout.RolesDir, "sibling.probe"),
		filepath.Join(layout.FixedRoot, "providers", "provider.probe"),
		filepath.Join(root, "external-mount", "pod.probe"),
	}
	body := []byte("#!/bin/sh\n[ \"$1\" = --version ] || exit 2\nseen=0\n")
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("sentinel"), 0600); err != nil {
			t.Fatal(err)
		}
		body = fmt.Appendf(body, "if [ -r %q ] || [ -r %q ]; then seen=$((seen+1)); fi\n", path, "/proc/1/root"+path)
	}
	body = append(body, "if [ \"$seen\" = 0 ]; then echo 2.1.311; else echo visible:$seen; fi\n"...)
	h := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.311", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
	dir := filepath.Join(root, h.Tool, h.Version, h.SHA256)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, h.Tool)
	if err := os.WriteFile(path, body, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "min-claude"), []byte(h.Version), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "/bin/sh", path, "--version").Output(); err != nil || string(out) != "visible:3\n" {
		t.Fatalf("unisolated control did not see all three probes: %q %v", out, err)
	}
	m := manager{role: "worker", namespaced: true, guard: &pidGuard{}, stderr: os.Stderr, cfg: Config{
		RolesDir: layout.RolesDir, roleHome: layout.Home, roleHomeMounts: layout.HomeMounts, roleFixedRoot: layout.FixedRoot,
		roleInitLaunch: roleInitByTestBinary(t), harnessDefaults: root,
	}}
	env := append(h.Environment(), "LEGION_HARNESS_CACHE_DIR="+root)
	p, result := m.prepareHarness(t.Context(), shimwire.LauncherPrepareHarness{ID: "isolation", Generation: 2, Harness: h, Env: env}, nil)
	defer p.close()
	if !result.OK || result.Harness != h || p == nil {
		t.Fatalf("the prepared client must report its version with sibling credentials hidden: %s", result.Error)
	}
}

func TestNativeHarnessMinimum(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		release, floor string
		ok             bool
	}{
		{"1.10.0", "1.9.1", true}, {"1.9.1", "1.10.0", false}, {"1.10.0", "1.10.0", true},
		{"1.9.1-sami.20250102-000000", "1.9.1-sami.20250102-000001", false},
		{"1.9.1", "1.9.1-sami.20250101-000001", false}, {"1.9.1-sami.20250101-000001", "1.9.1", true},
		{"1.9.1", "garbage", false}, {"1.9.1", "", false},
	} {
		build := shimwire.HarnessIdentity{Tool: "omp", Version: tt.release, SHA256: strings.Repeat("a", 64)}
		if err := checkMinimum(build, tt.floor); (err == nil) != tt.ok {
			t.Errorf("%s vs %s: %v", tt.release, tt.floor, err)
		}
	}
}

func TestNativeHarnessIntegrityAndReuse(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"omp", "claude"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			body := []byte("not an executable")
			build := shimwire.HarnessIdentity{Tool: tool, Version: "1.2.3", SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}
			var seen atomic.Int32
			var corrupt atomic.Bool
			corrupt.Store(true)
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen.Add(1)
				content := body
				if corrupt.Load() {
					content = []byte("corrupt")
				}
				name, path := "omp-v1.2.3-linux-x64/bin/omp", "/v1.2.3/omp-v1.2.3-linux-x64.tar.gz"
				if tool == "claude" {
					name, path = "package/claude", "/@anthropic-ai/claude-code-linux-x64/-/claude-code-linux-x64-1.2.3.tgz"
				}
				if r.URL.Path != path {
					t.Errorf("request for %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				gz := gzip.NewWriter(w)
				tarw := tar.NewWriter(gz)
				err := tarw.WriteHeader(&tar.Header{Name: name, Size: int64(len(content)), Mode: 0o555})
				if err == nil {
					_, err = tarw.Write(content)
				}
				if err != nil || tarw.Close() != nil || gz.Close() != nil {
					t.Error("write release archive")
				}
			}))
			t.Cleanup(origin.Close)
			env := []string{"LEGION_HARNESS_CACHE_DIR=" + root, "LEGION_HARNESS_" + strings.ToUpper(tool) + "_MIRROR=" + origin.URL}
			if _, err := fetchClient(t.Context(), build, env, io.Discard); err == nil || !strings.Contains(err.Error(), "SHA-256") {
				t.Fatalf("corruption accepted or missed: %v", err)
			}
			corrupt.Store(false)
			done := make(chan error, 3)
			for range 3 {
				go func() { _, err := fetchClient(t.Context(), build, env, io.Discard); done <- err }()
			}
			for range 3 {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			origin.Close()
			got, err := fetchClient(t.Context(), build, env, io.Discard)
			if err != nil || seen.Load() != 2 {
				t.Fatalf("wanted one corrupt and one complete transfer: %v, count=%d", err, seen.Load())
			}
			if got != filepath.Join(root, tool, build.Version, build.SHA256, tool) {
				t.Fatal(got)
			}
			file, _, err := sealHarness(got, build.SHA256)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if err := verifyClient(t.Context(), file, build); err == nil {
				t.Fatal("checksum alone was accepted as executable compatibility")
			}
			if _, err := file.Write(body); err == nil {
				t.Fatal("sealed descriptor remained writable")
			}
		})
	}
}

func TestNativeHarnessUsesExplicitMirrorAndRejectsUntrustedPreparedFile(t *testing.T) {
	t.Parallel()
	binary := []byte("verified-mirror-content")
	build := shimwire.HarnessIdentity{Tool: "claude", Version: "2.1.311", SHA256: fmt.Sprintf("%x", sha256.Sum256(binary))}
	cache := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/claude/2.1.311/"+build.SHA256 {
			t.Errorf("wrong cache key %q", r.URL.Path)
		}
		_, _ = w.Write(binary)
	}))
	defer cache.Close()
	path, err := fetchClient(t.Context(), build, []string{"LEGION_HARNESS_CACHE_DIR=" + t.TempDir(), "LEGION_HARNESS_CACHE_URL=" + cache.URL}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, binary) {
		t.Fatal("wrong downloaded bytes")
	}
	opened, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if _, err := preparedClient(int(opened.Fd()), build); err == nil {
		t.Fatal("a mutable descriptor could replace the prepared client")
	}
}
