package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

var provenanceFixtureDirectory string

func TestMain(m *testing.M) {
	code := testwait.Run(m)
	if provenanceFixtureDirectory != "" {
		_ = os.RemoveAll(provenanceFixtureDirectory)
	}
	os.Exit(code)
}

var fixtureProvenance = sync.OnceValues(func() (string, error) {
	if executable := os.Getenv(provenanceProgramEnv); executable != "" {
		if !filepath.IsAbs(executable) {
			executable = filepath.Join(os.Getenv("TEST_SRCDIR"), executable)
		}
		return executable, nil
	}
	directory, err := os.MkdirTemp("", "crossing-provenance-test-")
	if err != nil {
		return "", err
	}
	provenanceFixtureDirectory = directory
	executable := filepath.Join(directory, "crossing-provenance")
	root, err := filepath.Abs("../../../..")
	if err != nil {
		return "", err
	}
	cmd := exec.Command("go", "-C", filepath.Join(root, "tools"), "build", "-buildvcs=false", "-o", executable, "./moves/cmd/crossing-provenance")
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build crossing-provenance: %w\n%s", err, output)
	}
	if err := os.Setenv(provenanceProgramEnv, executable); err != nil {
		return "", err
	}
	return executable, nil
})

func ensureProvenanceFixture(t *testing.T) {
	t.Helper()
	_, err := fixtureProvenance()
	if err != nil {
		t.Fatal(err)
	}
}
