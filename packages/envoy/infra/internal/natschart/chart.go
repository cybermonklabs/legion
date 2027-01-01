package natschart

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Archive is the name of the bundled chart's file, which holds its version.
const Archive = "nats-2.15.1.tgz"

//go:embed nats-2.15.1.tgz
var archive []byte

var (
	mu   sync.Mutex
	path string
)

func Path() (string, error) {
	mu.Lock()
	defer mu.Unlock()
	if path != "" {
		return path, nil
	}
	root, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", fmt.Errorf("resolve NATS chart temporary directory: %w", err)
	}
	dir, err := os.MkdirTemp(root, "envoy-nats-chart-")
	if err != nil {
		return "", fmt.Errorf("create NATS chart directory: %w", err)
	}
	candidate := filepath.Join(dir, Archive)
	if err := os.WriteFile(candidate, archive, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("write bundled NATS chart: %w", err)
	}
	path = candidate
	return path, nil
}

func Close() error {
	mu.Lock()
	defer mu.Unlock()
	if path == "" {
		return nil
	}
	if err := os.RemoveAll(filepath.Dir(path)); err != nil {
		return fmt.Errorf("remove NATS chart directory: %w", err)
	}
	path = ""
	return nil
}
