// Command legion-harness runs the Legion agent harness.
package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/pprof"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/cli"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

var revision, release string

var driverBuildRevision = sync.OnceValues(func() (string, error) {
	if revision != "" {
		return revision, nil
	}
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate executable for the driver build identity: %w", err)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open executable for the driver build identity: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("read executable for the driver build identity: %w", err)
	}
	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
})

func dispatchRelease() string {
	if release != "" {
		return release
	}
	return revision
}

func main() {
	diagProfile()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// diagProfile profiles this process's CPU between two marker files that the e2e test writes.
// DIAGNOSTIC ONLY, never merge.
func diagProfile() {
	dir := os.Getenv("LEGION_DIAG_PROFILE_DIR")
	if dir == "" {
		return
	}
	role := "harness"
	if len(os.Args) > 1 {
		role = os.Args[1]
	}
	go func() {
		wait := func(name string) {
			for {
				if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
		wait("diag-profile.start")
		path := filepath.Join(dir, fmt.Sprintf("cpu-%s-%d.pprof", role, os.Getpid()))
		f, err := os.Create(path)
		if err != nil {
			return
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			_ = f.Close()
			return
		}
		wait("diag-profile.stop")
		pprof.StopCPUProfile()
		_ = f.Close()
		_ = os.WriteFile(path+".done", nil, 0o600)
	}()
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	stderr = redact.Writer(stderr)
	root := newHarnessRoot(stdout, stderr)
	root.SetIn(stdin)
	return cli.Execute(ctx, root, args)
}
