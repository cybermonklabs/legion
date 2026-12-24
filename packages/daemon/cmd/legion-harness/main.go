// Command legion-harness runs the Legion agent harness.
package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/cli"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// The worker image and release archive stamp the same revision and release as legion.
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	stderr = redact.Writer(stderr)
	root := newHarnessRoot(stdout, stderr)
	root.SetIn(stdin)
	return cli.Execute(ctx, root, args)
}
