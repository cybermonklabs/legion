package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func postgresLogOf(t *testing.T, database *store.Store) (string, int) {
	t.Helper()
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		t.Fatal("TEST_UNDECLARED_OUTPUTS_DIR is unset: the row reads the test server's Postgres log there (bazel/postgres/pg_server.sh), so it runs under dispatch_test")
	}
	path := filepath.Join(outputs, "postgres-"+strconv.Itoa(int(database.Pool.Config().ConnConfig.Port))+".log")
	lines := linesOfLog(t, path)
	return path, len(lines)
}

func linesOfLog(t *testing.T, path string) []string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("read the test server's Postgres log %s: %v", path, err)
	}
	defer file.Close()
	var lines []string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	return lines
}
