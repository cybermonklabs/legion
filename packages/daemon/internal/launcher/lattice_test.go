package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestLatticeMaintenanceSavesAndFetches(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "workspaces/acme/widgets/demo-1")
	store := filepath.Join(dir, ".jj/repo/store")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "lattice.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	task := dir + ".part"
	if err := os.MkdirAll(filepath.Join(task, ".jj"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(task, ".jj/repo"), []byte(filepath.Join(dir, ".jj/repo")), 0o600); err != nil {
		t.Fatal(err)
	}
	const server = "https://lattice.example.test"
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var calls [][]string
		var log []string
		var mu sync.Mutex
		run := latticeLoopRunner(func(c workspace.Command) workspace.Result {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, c.Argv)
			if len(calls) == 1 {
				return workspace.Result{ExitCode: 1, Stdout: `{"state":"UNAVAILABLE"}`, Stderr: "save unavailable"}
			}
			return workspace.Result{Stdout: `{"state":"RECORDED"}`}
		})
		done := serveLattice(ctx, Config{Workspace: dir, containerInit: func() bool { return true }}, server, run, func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			log = append(log, fmt.Sprintf(format, args...))
		})
		check := func(saves, fetches int) {
			t.Helper()
			synctest.Wait()
			var foundSaves, foundFetches int
			for _, call := range calls {
				if slices.Equal(call, []string{"jj", "lattice", "fetch", "-R", dir}) {
					foundFetches++
					continue
				}
				name, path := "demo-1.part", task
				if foundSaves%2 == 1 {
					name, path = "demo-1", dir
				}
				state := filepath.Join(root, "lattice-saves/acme/widgets", name)
				want := []string{"/opt/lattice/bin/vwsd", "save", "--repo", "acme/widgets", "--workspace", name, "--workspace-path", path, "--lattice-server", server, "--lattice-ca-file", "/etc/lattice/ca.crt", "--lattice-token-file", "/var/run/secrets/lattice/token", "--scratch-dir", "", "--state-dir", state, "--wait", "30s"}
				if !slices.Equal(call, want) {
					t.Fatalf("command %q, want %q", call, want)
				}
				foundSaves++
			}
			if foundSaves != saves || foundFetches != fetches {
				t.Fatalf("got %d saves and %d fetches, want %d and %d", foundSaves, foundFetches, saves, fetches)
			}
		}
		time.Sleep(4 * time.Second)
		check(0, 0)
		time.Sleep(time.Second)
		check(2, 0)
		if len(log) != 1 || !strings.Contains(log[0], "demo-1.part") || !strings.Contains(log[0], "UNAVAILABLE") {
			t.Fatalf("save failure log = %q", log)
		}
		time.Sleep(54 * time.Second)
		check(22, 0)
		time.Sleep(time.Second)
		check(24, 1)
		cancel()
		<-done
	})
}

type latticeLoopRunner func(workspace.Command) workspace.Result

func (r latticeLoopRunner) Run(_ context.Context, c workspace.Command) (workspace.Result, error) {
	return r(c), nil
}
func (latticeLoopRunner) Timeout() time.Duration { return time.Minute }
