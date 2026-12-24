//go:build basebuild


package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/testbaseline"
)

func baseRelease(t *testing.T) string {
	t.Helper()
	binary, err := releaseBinary("base release", "base-dispatch", testbaseline.Variable)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

func releaseBinary(what, file, variable string) (string, error) {
	dir := os.Getenv("TMPDIR")
	if dir == "" {
		return "", fmt.Errorf("TMPDIR is unset, so the %s at $TMPDIR/%s cannot be found; build it as the Verification document's preamble does", what, file)
	}
	binary := filepath.Join(dir, file)
	info, err := os.Stat(binary)
	if err != nil {
		return "", fmt.Errorf("the %s %s cannot be read: %v; build it from %s as the Verification document's preamble does", what, binary, err, variable)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("the %s %s is no executable file", what, binary)
	}
	return binary, nil
}

const previousBuildSigningKey = "previous-build-answer-signing-key"

const headBuildStamp = "1150115011501150115011501150115011501150"
