//go:build twobuild

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testcheckout"
)

// Inputs identify the consumer's original build-directory input, not an inferred role. COMMIT
// checks that directory against the measured stamp; the build spawn and receipt establish source
// identity. Controls describe their different inputs rather than claiming an ordinary build.
type twoBuildInput struct {
	Variable        string `json:"build_env_variable,omitempty"`
	Directory       string `json:"build_directory"`
	DirectoryCommit string `json:"directory_commit,omitempty"`
	CheckoutCommit  string `json:"checkout_commit,omitempty"`
	Control         string `json:"control,omitempty"`
}

type twoBuildExecutable struct {
	path  string
	input twoBuildInput
	stamp string
}

func (b previousBuild) executable() twoBuildExecutable {
	return twoBuildExecutable{path: b.path("envoy-dispatch"), stamp: b.commit, input: twoBuildInput{
		Variable: b.variable, Directory: b.dir, DirectoryCommit: b.commit,
	}}
}

func currentTwoBuildExecutable(t *testing.T) twoBuildExecutable {
	t.Helper()
	commit := defectsCheckoutCommit(t)
	return twoBuildExecutable{path: cmdtest.BuildStamped(t, "envoy-dispatch", commit), stamp: commit,
		input: twoBuildInput{Directory: testcheckout.Dir(t), CheckoutCommit: commit}}
}

func unstampedTwoBuildExecutable(t *testing.T, control string) twoBuildExecutable {
	t.Helper()
	return twoBuildExecutable{path: cmdtest.Build(t, "envoy-dispatch"), input: twoBuildInput{
		Directory: testcheckout.Dir(t), CheckoutCommit: defectsCheckoutCommit(t), Control: control,
	}}
}

// A retained descriptor prevents inode reuse from turning replacement at the same path into a
// cache hit. Size and modification time also invalidate an entry changed in place. Each open
// descriptor lasts only until the test binary exits, like cmdtest's memoised binary builds.
// fileSHA256 and standaloneReaderProof are basebuild-only; this tag needs descriptor-bound hashing.
type twoBuildFile struct {
	file   *os.File
	info   os.FileInfo
	sha256 string
}

type twoBuildDigestCache struct {
	sync.Mutex
	files []*twoBuildFile
}

var twoBuildDigests twoBuildDigestCache

func (cache *twoBuildDigestCache) open(path string) (*twoBuildFile, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = file.Close()
		}
	}()
	before, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular component file", path)
	}
	cache.Lock()
	defer cache.Unlock()
	for _, known := range cache.files {
		if sameTwoBuildFile(known.info, before) {
			return known, nil
		}
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !sameTwoBuildFile(before, after) {
		return nil, fmt.Errorf("component changed while hashing %s", path)
	}
	measured := &twoBuildFile{file: file, info: after, sha256: hex.EncodeToString(digest.Sum(nil))}
	cache.files = append(cache.files, measured)
	keep = true
	return measured, nil
}

func sameTwoBuildFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime() == b.ModTime()
}

func (file *twoBuildFile) requirePath(t *testing.T, path string) {
	t.Helper()
	now, err := os.Stat(path)
	if err != nil || !sameTwoBuildFile(file.info, now) {
		t.Fatalf("consumed component %s changed identity during the run: %v", path, err)
	}
}

type twoBuildLaunch struct {
	executable twoBuildExecutable
	file       *twoBuildFile
}

var twoBuildLaunches sync.Map // *dispatchProcess -> twoBuildLaunch

// start retains the executable identity before exec. Recording waits until the row has actually
// reached health, so an intentional boot refusal never becomes healthy-server evidence.
func (binary twoBuildExecutable) start(t *testing.T, databaseURL string, options dispatchOptions) *dispatchProcess {
	t.Helper()
	file, err := twoBuildDigests.open(binary.path)
	if err != nil {
		t.Fatalf("measure launch executable: %v", err)
	}
	options.Binary = binary.path
	process := startDispatchProcessWith(t, databaseURL, options)
	twoBuildLaunches.Store(process, twoBuildLaunch{executable: binary, file: file})
	t.Cleanup(func() { twoBuildLaunches.Delete(process) })
	return process
}

func waitTwoBuildHealthy(t *testing.T, process *dispatchProcess) string {
	t.Helper()
	process.waitHealthy(t)
	return recordTwoBuildServer(t, process)
}

type twoBuildConsumption struct {
	Schema         int           `json:"schema"`
	Test           string        `json:"test"`
	RunID          string        `json:"run_id"`
	InvocationID   string        `json:"invocation_id"`
	Kind           string        `json:"kind"`
	Input          twoBuildInput `json:"input"`
	Component      string        `json:"component"`
	Path           string        `json:"path"`
	ExecutablePath string        `json:"executable_path,omitempty"`
	SHA256         string        `json:"sha256"`
	Measurement    string        `json:"measurement"`
	PID            int           `json:"pid"`
	Address        string        `json:"address,omitempty"`
	HealthCommit   *string       `json:"health_commit,omitempty"`
	ServerPID      int           `json:"server_pid,omitempty"`
	ExitCode       *int          `json:"exit_code,omitempty"`
}

var twoBuildConsumptionRun = uuid.NewString()

func recordTwoBuildServer(t *testing.T, process *dispatchProcess) string {
	t.Helper()
	value, ok := twoBuildLaunches.Load(process)
	if !ok {
		t.Fatal("healthy two-build process has no measured launch input")
	}
	launch := value.(twoBuildLaunch)
	binary := launch.executable
	actual := launch.file
	measurement := "pre-post-path-identity"
	executablePath := binary.path
	if runtime.GOOS == "linux" {
		var err error
		actual, err = twoBuildDigests.open(fmt.Sprintf("/proc/%d/exe", process.Cmd.Process.Pid))
		if err != nil {
			t.Fatalf("measure running executable: %v", err)
		}
		if !sameTwoBuildFile(launch.file.info, actual.info) {
			t.Fatal("running executable differs from the measured launch input")
		}
		executablePath, err = os.Readlink(fmt.Sprintf("/proc/%d/exe", process.Cmd.Process.Pid))
		if err != nil {
			t.Fatalf("read running executable path: %v", err)
		}
		measurement = "proc-exe"
	} else {
		launch.file.requirePath(t, binary.path)
	}
	stamp := defectsServerCommit(t, process)
	if stamp != binary.stamp || (stamp == "" && binary.input.Control == "") {
		t.Fatalf("running executable %s reports commit %q, want %q (control %q)", binary.path, stamp, binary.stamp, binary.input.Control)
	}
	select {
	case <-process.Exited:
		t.Fatal("two-build process exited during its identity measurement")
	default:
	}
	path, err := filepath.Abs(binary.path)
	if err != nil {
		t.Fatal(err)
	}
	keepTwoBuildConsumption(t, twoBuildConsumption{Kind: "server", Input: binary.input,
		Component: "envoy-dispatch", Path: path, ExecutablePath: executablePath, SHA256: actual.sha256, Measurement: measurement,
		PID: process.Cmd.Process.Pid, Address: process.url(""), HealthCommit: &stamp})
	return stamp
}

// Subcommands consume the same native binary but make no healthy-server identity claim.
func runTwoBuildCommand(t *testing.T, binary twoBuildExecutable, command *exec.Cmd) ([]byte, error) {
	t.Helper()
	file, err := twoBuildDigests.open(binary.path)
	if err != nil {
		t.Fatalf("measure command executable: %v", err)
	}
	file.requirePath(t, command.Path)
	output, runErr := command.CombinedOutput()
	file.requirePath(t, command.Path)
	if command.ProcessState != nil {
		code := command.ProcessState.ExitCode()
		path, err := filepath.Abs(command.Path)
		if err != nil {
			t.Fatal(err)
		}
		keepTwoBuildConsumption(t, twoBuildConsumption{Kind: "command", Input: binary.input,
			Component: "envoy-dispatch", Path: path, SHA256: file.sha256, Measurement: "pre-post-path-identity",
			PID: command.Process.Pid, ExitCode: &code})
	}
	return output, runErr
}

// The Bazel output is mandatory when its variable is set. Native local runs follow the existing
// EVIDENCE_DIR / base64-log convention, without creating evidence in the checkout by default.
func keepTwoBuildConsumption(t *testing.T, record twoBuildConsumption) {
	t.Helper()
	if raw, err := hex.DecodeString(record.SHA256); err != nil || len(raw) != sha256.Size {
		t.Fatal("consumed component has no SHA-256 measurement")
	}
	record.Schema, record.Test = 1, t.Name()
	record.RunID, record.InvocationID = twoBuildConsumptionRun, uuid.NewString()
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	root, bazel := os.LookupEnv("TEST_UNDECLARED_OUTPUTS_DIR")
	if bazel && root == "" {
		t.Fatal("TEST_UNDECLARED_OUTPUTS_DIR is set but empty")
	}
	if !bazel {
		root = os.Getenv("EVIDENCE_DIR")
	}
	path := ""
	if root != "" {
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		path = filepath.Join(root, "twobuild-consumption-"+record.InvocationID+".json")
		writeTwoBuildEvidence(t, path, data)
	}
	t.Cleanup(func() {
		if t.Skipped() {
			if path != "" {
				if err := os.Remove(path); err != nil {
					t.Errorf("remove skipped row's consumption record: %v", err)
				}
			}
			return
		}
		digest := sha256.Sum256(data)
		if path != "" {
			t.Logf("evidence %s sha256=%x bytes=%d", filepath.Base(path), digest, len(data))
		} else {
			t.Logf("evidence twobuild-consumption-%s.json sha256=%x bytes=%d base64=%s", record.InvocationID, digest, len(data), base64.StdEncoding.EncodeToString(data))
		}
	})
}

// Both two-build evidence producers publish complete JSON by the same atomic-write convention.
func writeTwoBuildEvidence(t *testing.T, path string, body []byte) {
	t.Helper()
	file, err := os.CreateTemp(filepath.Dir(path), ".twobuild-evidence-*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(body); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file.Name(), path); err != nil {
		t.Fatal(err)
	}
}

func TestTwoBuildDigestDoesNotReuseAReplacedPath(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "component")
	if err := os.WriteFile(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	var cache twoBuildDigestCache
	t.Cleanup(func() {
		for _, file := range cache.files {
			_ = file.file.Close()
		}
	})
	first, err := cache.open(path)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(filepath.Dir(path), "replacement")
	if err := os.WriteFile(replacement, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, first.info.ModTime(), first.info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	second, err := cache.open(path)
	if err != nil {
		t.Fatal(err)
	}
	if second == first || second.sha256 == first.sha256 {
		t.Fatal("reused a digest after same-size, same-time replacement of its path")
	}
	again, err := cache.open(path)
	if err != nil || again != second {
		t.Fatalf("unchanged file did not reuse its measured identity: %v", err)
	}
}
