// Package natschart supplies the bundled NATS chart to the Kubernetes provider.
package natschart

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const archiveName = "nats-2.15.1.tgz"

// clusteredHubChartValues follows the values.yaml and templates in this version.
// When replacing the archive, check those inputs and update its source in
// scripts/go-third-party-notices.sh.
//
//go:embed nats-2.15.1.tgz
var archive []byte

var (
	mu   sync.Mutex
	path string
)

// Path writes the archive once and returns its absolute path. The Kubernetes provider opens it
// in a separate process, after the component may have returned from registering the chart.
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
	candidate := filepath.Join(dir, archiveName)
	if err := os.WriteFile(candidate, archive, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("write bundled NATS chart: %w", err)
	}
	path = candidate
	return path, nil
}

// Close removes the archive after the provider stops serving chart registrations.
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
