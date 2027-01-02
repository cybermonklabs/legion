//go:build basebuild

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/internal/testwait"
)

const evidenceVariable = "EVIDENCE_DIR"

func couldNotRun(t *testing.T, problems ...string) {
	t.Helper()
	if len(problems) == 0 {
		return
	}
	for _, problem := range problems {
		t.Errorf("could not run: %s", problem)
	}
	t.FailNow()
}

func evidenceDirectory(t *testing.T) string {
	t.Helper()
	root := os.Getenv(evidenceVariable)
	if root == "" {
		return ""
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		couldNotRun(t, fmt.Sprintf("%s=%s cannot be made: %v", evidenceVariable, root, err))
	}
	dir, err := os.MkdirTemp(root, strings.ReplaceAll(t.Name(), "/", "_")+"-")
	if err == nil {
		err = os.Mkdir(filepath.Join(dir, "answers"), 0o755)
	}
	if err != nil {
		couldNotRun(t, fmt.Sprintf("%s=%s takes no directory of this test's own: %v", evidenceVariable, root, err))
	}
	t.Logf("the run keeps its evidence under %s", dir)
	return dir
}

func rawAnswer(answer httpAnswer) []byte {
	var raw bytes.Buffer
	fmt.Fprintf(&raw, "HTTP/1.1 %d %s\r\n", answer.status, http.StatusText(answer.status))
	_ = answer.header.Write(&raw)
	raw.WriteString("\r\n")
	raw.Write(answer.body)
	return raw.Bytes()
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func baseRelease(t *testing.T) string {
	t.Helper()
	binary, err := releaseBinary("base release", "base-dispatch", testbaseline.Variable)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

func endTableCopiesAt(t *testing.T, databaseURL string) {
	t.Helper()
	database, err := store.Open(testwait.Context(t), databaseURL)
	if err != nil {
		t.Fatalf("open the base release's database: %v", err)
	}
	defer database.Pool.Close()
	endTableCopies(t, database)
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
