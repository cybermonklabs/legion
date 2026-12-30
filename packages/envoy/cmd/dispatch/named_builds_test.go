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
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testbaseline"
)

const (
	headVariable     = "HEAD_SHA"
	evidenceVariable = "EVIDENCE_DIR"
	shownDifferences = 20
)

var fullCommitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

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

type sourceCheckout struct {
	root, dir string
	env       []string
}

func openCheckout(t *testing.T) sourceCheckout {
	t.Helper()
	here, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the test's directory: %v", err)
	}
	dir := t.TempDir()
	checkout := sourceCheckout{root: here, dir: dir, env: sourceControlEnv(dir)}
	root, err := checkout.output(nil, "rev-parse", "--show-toplevel")
	if err != nil {
		couldNotRun(t, fmt.Sprintf("the test's directory %s is in no checkout git reads (%v): the run reads each commit, and the head's files against HEAD_SHA's tree, through git", here, err))
	}
	checkout.root = root
	return checkout
}

func sourceControlEnv(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
	}
}

func (c sourceCheckout) command(extra []string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", c.root}, args...)...)
	cmd.Dir = c.dir
	cmd.Env = append(slices.Clone(c.env), extra...)
	return cmd
}

func (c sourceCheckout) read(extra []string, args ...string) ([]byte, error) {
	var stderr strings.Builder
	cmd := c.command(extra, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (c sourceCheckout) output(extra []string, args ...string) (string, error) {
	out, err := c.read(extra, args...)
	return strings.TrimSpace(string(out)), err
}

func (c sourceCheckout) contains(path string) bool {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(c.root, absolute)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func (c sourceCheckout) holds(commit string) error {
	named, err := c.output(nil, "rev-parse", "--verify", "--quiet", commit+"^{commit}")
	if err != nil || named != commit {
		return fmt.Errorf("names no commit the checkout %s holds (%v): fetch it, which a shallow clone may lack", c.root, err)
	}
	return nil
}

func (c sourceCheckout) requireTree(t *testing.T, commit, when string) {
	t.Helper()
	differences, err := c.differences(commit)
	if err != nil {
		couldNotRun(t, fmt.Sprintf("compare the checkout %s with %s=%s's tree %s: %v", c.root, headVariable, commit, when, err))
	}
	if len(differences) > 0 {
		couldNotRun(t, fmt.Sprintf("the checkout %s is not %s=%s's tree %s, so its build would not be that commit's: %d file(s) differ, among them %s; "+
			"run from a checkout whose files are that commit's", c.root, headVariable, commit, when, len(differences),
			strings.Join(differences[:min(len(differences), shownDifferences)], "; ")))
	}
}

func (c sourceCheckout) differences(commit string) ([]string, error) {
	scratch, err := os.MkdirTemp(c.dir, "tree-")
	if err != nil {
		return nil, err
	}
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(scratch, "index")}
	if _, err := c.read(index, "read-tree", commit); err != nil {
		return nil, err
	}
	if _, err := c.read(index, "update-index", "-q", "--refresh"); err != nil {
		return nil, err
	}
	changed, err := c.read(index, "diff-files", "--name-only", "-z")
	if err != nil {
		return nil, err
	}
	untracked, err := c.read(index, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	var differences []string
	for path := range strings.SplitSeq(strings.TrimSuffix(string(changed), "\x00"), "\x00") {
		if path != "" {
			differences = append(differences, path+" differs from the tree")
		}
	}
	for path := range strings.SplitSeq(strings.TrimSuffix(string(untracked), "\x00"), "\x00") {
		if path != "" {
			differences = append(differences, path+" is no file of the tree")
		}
	}
	return differences, nil
}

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
