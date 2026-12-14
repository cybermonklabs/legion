//go:build twobuild

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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

// Inputs identify the consumer's original build-directory input, not an inferred role. An earlier
// build's COMMIT checks that directory against the measured stamp, and that build's own spawn and
// receipt are its build link. This checkout's server and CLI are built inside this test spawn, so
// their link is the current-build receipt the same spawn writes as it builds each one
// (twoBuildCurrentBuild), read against the GITHUB_SHA Bazel records in that spawn's environment.
// Neither link shows which sources the compiler read. Controls describe their different inputs
// rather than claiming an ordinary build.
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
	dir := testcheckout.Dir(t)
	path := cmdtest.BuildStamped(t, "envoy-dispatch", commit)
	keepTwoBuildCurrentBuild(t, "envoy-dispatch", path, "cmdtest.BuildStamped", dir, commit)
	return twoBuildExecutable{path: path, stamp: commit,
		input: twoBuildInput{Directory: dir, CheckoutCommit: commit}}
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
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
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

func waitTwoBuildHealthy(t *testing.T, process *dispatchProcess) {
	t.Helper()
	process.waitHealthy(t)
	recordTwoBuildServer(t, process)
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

func recordTwoBuildServer(t *testing.T, process *dispatchProcess) {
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
}

// Subcommands consume the same native binary but make no healthy-server identity claim.
func runTwoBuildCommand(t *testing.T, binary twoBuildExecutable, command *exec.Cmd) ([]byte, error) {
	t.Helper()
	file := openTwoBuildCommand(t, binary, command)
	output, runErr := command.CombinedOutput()
	recordTwoBuildCommand(t, binary, file, command)
	return output, runErr
}

// openTwoBuildCommand measures command's executable at its path before it runs. A command that
// runs asynchronously, such as a lane's migrate step, keeps the file for recordTwoBuildCommand.
func openTwoBuildCommand(t *testing.T, binary twoBuildExecutable, command *exec.Cmd) *twoBuildFile {
	t.Helper()
	file, err := twoBuildDigests.open(binary.path)
	if err != nil {
		t.Fatalf("measure command executable: %v", err)
	}
	file.requirePath(t, command.Path)
	return file
}

// recordTwoBuildCommand checks, once command has ended, that its executable kept its identity at
// its path, and records the run with its exit code when it started.
func recordTwoBuildCommand(t *testing.T, binary twoBuildExecutable, file *twoBuildFile, command *exec.Cmd) {
	t.Helper()
	file.requirePath(t, command.Path)
	if command.ProcessState == nil {
		return
	}
	code := command.ProcessState.ExitCode()
	path, err := filepath.Abs(command.Path)
	if err != nil {
		t.Fatal(err)
	}
	keepTwoBuildConsumption(t, twoBuildConsumption{Kind: "command", Input: binary.input,
		Component: "envoy-dispatch", Path: path, SHA256: file.sha256, Measurement: "pre-post-path-identity",
		PID: command.Process.Pid, ExitCode: &code})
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
	root, err := twoBuildEvidenceRoot()
	if err != nil {
		t.Fatal(err)
	}
	name := "twobuild-consumption-" + record.InvocationID + ".json"
	path := ""
	if root != "" {
		path = filepath.Join(root, name)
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
		t.Log(twoBuildEvidenceLine(name, data, path != ""))
	})
}

// twoBuildCurrentBuild is the receipt of one component this checkout builds inside the test spawn,
// which no earlier build spawn produces: the envoy-dispatch binary (cmdtest.BuildStamped, or
// cmdtest.Build for the same-source control newTwoBuildsOf runs) and the dispatch.js bundle
// (build-dispatch-cli.sh). The spawn writes it as it builds the component, beside the consumption
// records. A reader joins each ordinary current record to the receipt of the same run_id,
// component, path and sha256, and compares commit with the GITHUB_SHA Bazel records in the same
// spawn's environment. Commit and the tree status are what the checkout showed, not a requirement:
// a changed checkout still builds and runs, its receipt records a non-empty status, and the reader
// refuses that receipt.
type twoBuildCurrentBuild struct {
	Schema           int    `json:"schema"`
	Kind             string `json:"kind"`
	RunID            string `json:"run_id"`
	ReceiptID        string `json:"receipt_id"`
	Component        string `json:"component"`
	Path             string `json:"path"`
	SHA256           string `json:"sha256"`
	Bytes            int64  `json:"bytes"`
	Builder          string `json:"builder"`
	BuilderDirectory string `json:"builder_directory"`
	Commit           string `json:"commit"`
	TreeStatusSHA256 string `json:"tree_status_sha256"`
	TreeStatusBytes  int    `json:"tree_status_bytes"`
}

// twoBuildCurrentBuilds holds one receipt per built path, as cmdtest holds one build per command:
// the first caller writes it, and every later caller of that path takes its result, a failure
// included.
var twoBuildCurrentBuilds sync.Map // path -> *twoBuildCurrentBuildReceipt

type twoBuildCurrentBuildReceipt struct {
	once sync.Once
	err  error
}

// keepTwoBuildCurrentBuild records the receipt of the component at path once per test process.
// Unlike a consumption record, it stays when the row that first asked for the build skips: later
// rows consume the same memoised build. Nothing inside the Once fails the test, so a row that ends
// there cannot leave the Once done with no error.
func keepTwoBuildCurrentBuild(t *testing.T, component, path, builder, directory, commit string) {
	t.Helper()
	entry, _ := twoBuildCurrentBuilds.LoadOrStore(path, &twoBuildCurrentBuildReceipt{})
	receipt := entry.(*twoBuildCurrentBuildReceipt)
	receipt.once.Do(func() {
		var line string
		line, receipt.err = writeTwoBuildCurrentBuild(component, path, builder, directory, commit)
		if receipt.err == nil {
			t.Log(line)
		}
	})
	if receipt.err != nil {
		t.Fatalf("record the current %s build: %v", component, receipt.err)
	}
}

func writeTwoBuildCurrentBuild(component, path, builder, directory, commit string) (string, error) {
	file, err := twoBuildDigests.open(path)
	if err != nil {
		return "", fmt.Errorf("measure %s: %w", path, err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	status := exec.Command("git", "--no-optional-locks", "status", "--porcelain=v1", "-z")
	status.Dir = directory
	tree, err := status.Output()
	if err != nil {
		return "", fmt.Errorf("read the tree status: git status --porcelain=v1 -z in %q: %w", directory, err)
	}
	treeSHA256 := sha256.Sum256(tree)
	receipt := twoBuildCurrentBuild{Schema: 1, Kind: "current-build", RunID: twoBuildConsumptionRun,
		ReceiptID: uuid.NewString(), Component: component, Path: absolute, SHA256: file.sha256,
		Bytes: file.info.Size(), Builder: builder, BuilderDirectory: directory, Commit: commit,
		TreeStatusSHA256: hex.EncodeToString(treeSHA256[:]), TreeStatusBytes: len(tree)}
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	root, err := twoBuildEvidenceRoot()
	if err != nil {
		return "", err
	}
	name := "twobuild-current-build-" + receipt.ReceiptID + ".json"
	if root != "" {
		if err := writeTwoBuildEvidenceFile(filepath.Join(root, name), data); err != nil {
			return "", err
		}
	}
	return twoBuildEvidenceLine(name, data, root != ""), nil
}

func twoBuildEvidenceRoot() (string, error) {
	root, bazel := os.LookupEnv("TEST_UNDECLARED_OUTPUTS_DIR")
	if bazel && root == "" {
		return "", errors.New("TEST_UNDECLARED_OUTPUTS_DIR is set but empty")
	}
	if !bazel {
		root = os.Getenv("EVIDENCE_DIR")
	}
	if root != "" {
		if err := os.MkdirAll(root, 0o755); err != nil {
			return "", err
		}
	}
	return root, nil
}

func twoBuildEvidenceLine(name string, data []byte, written bool) string {
	digest := sha256.Sum256(data)
	if written {
		return fmt.Sprintf("evidence %s sha256=%x bytes=%d", name, digest, len(data))
	}
	return fmt.Sprintf("evidence %s sha256=%x bytes=%d base64=%s", name, digest, len(data), base64.StdEncoding.EncodeToString(data))
}

// Every two-build evidence producer publishes complete JSON by the same atomic-write convention.
func writeTwoBuildEvidence(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := writeTwoBuildEvidenceFile(path, body); err != nil {
		t.Fatal(err)
	}
}

func writeTwoBuildEvidenceFile(path string, body []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".twobuild-evidence-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(body); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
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
