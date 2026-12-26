package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testcheckout"
)

type twoBuildInput struct {
	Variable        string `json:"build_env_variable,omitempty"`
	Directory       string `json:"build_directory"`
	DirectoryCommit string `json:"directory_commit,omitempty"`
	CheckoutCommit  string `json:"checkout_commit,omitempty"`
	Control         string `json:"control,omitempty"`
}

type twoBuildExecutable struct {
	path    string
	input   twoBuildInput
	stamp   string
	earlier bool
}

func (b previousBuild) executable() twoBuildExecutable {
	return twoBuildExecutable{path: b.path("envoy-dispatch"), stamp: b.commit, earlier: true, input: twoBuildInput{
		Variable: b.variable, Directory: b.dir, DirectoryCommit: b.commit,
	}}
}

func currentTwoBuildExecutable(t *testing.T) twoBuildExecutable {
	t.Helper()
	dir, commit := twoBuildCurrentSource(t)
	path := cmdtest.BuildStamped(t, "envoy-dispatch", commit, serverTag)
	keepTwoBuildCurrentBuild(t, "envoy-dispatch", path, twoBuildServerBuilder("cmdtest.BuildStamped"), dir, commit)
	return twoBuildExecutable{path: path, stamp: commit,
		input: twoBuildInput{Directory: dir, CheckoutCommit: commit}}
}

func unstampedTwoBuildExecutable(t *testing.T, control string) twoBuildExecutable {
	t.Helper()
	dir, commit := twoBuildCurrentSource(t)
	return twoBuildExecutable{path: cmdtest.Build(t, "envoy-dispatch", serverTag), input: twoBuildInput{
		Directory: dir, CheckoutCommit: commit, Control: control,
	}}
}

const (
	currentCommitVariable = "DISPATCH_CURRENT_COMMIT"
	currentCLIVariable    = "DISPATCH_CURRENT_CLI"
	currentBrokerVariable = "DISPATCH_CURRENT_BROKER"
)

const bazelBuilder = "bazel"

var currentCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

func twoBuildCurrentSource(t *testing.T) (directory, commit string) {
	t.Helper()
	if declared, set := os.LookupEnv(currentCommitVariable); set {
		if !currentCommitPattern.MatchString(declared) {
			t.Fatalf("%s=%q is no commit of 40 lower-case hex", currentCommitVariable, declared)
		}
		commit = declared
	} else {
		commit = defectsCheckoutCommit(t)
	}
	if twoBuildServersDeclared() {
		return os.Getenv("TEST_SRCDIR"), commit
	}
	return testcheckout.Dir(t), commit
}

func twoBuildServersDeclared() bool {
	_, set := os.LookupEnv("ENVOY_TEST_BINARIES")
	return set
}

func twoBuildServerBuilder(native string) string {
	if twoBuildServersDeclared() {
		return bazelBuilder
	}
	return native
}

func declaredCurrentFile(t *testing.T, variable string) (string, bool) {
	t.Helper()
	path, set := os.LookupEnv(variable)
	if !set {
		return "", false
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("%s=%q is not an absolute path", variable, path)
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s=%s names no regular file: %v", variable, path, err)
	}
	return path, true
}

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

var twoBuildLaunches sync.Map

func (binary twoBuildExecutable) start(t *testing.T, databaseURL string, options dispatchOptions) *dispatchProcess {
	t.Helper()
	file, err := twoBuildDigests.open(binary.path)
	if err != nil {
		t.Fatalf("measure launch executable: %v", err)
	}
	options.Binary, options.EarlierBuild = binary.path, binary.earlier
	if _, set := options.Env["GOMAXPROCS"]; !set {
		env := make(map[string]string, len(options.Env)+1)
		maps.Copy(env, options.Env)
		env["GOMAXPROCS"] = "2"
		options.Env = env
	}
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

func runTwoBuildCommand(t *testing.T, binary twoBuildExecutable, command *exec.Cmd) ([]byte, error) {
	t.Helper()
	file := openTwoBuildCommand(t, binary, command)
	output, runErr := command.CombinedOutput()
	recordTwoBuildCommand(t, binary, file, command)
	return output, runErr
}

type twoBuildRebuildAdmission struct {
	context      context.Context
	origin       time.Time
	binary       twoBuildExecutable
	test         string
	invocationID string
	directory    string
	bindings     map[string]string
}

func newTwoBuildRebuildAdmission(t *testing.T, ctx context.Context, binary twoBuildExecutable) *twoBuildRebuildAdmission {
	t.Helper()
	if os.Getenv("I7396_REBUILD_ADMISSION") != "1" || t.Name() != "TestEachBuildAloneAnswersTheReferencesRoutesAlike" {
		return nil
	}
	admission := &twoBuildRebuildAdmission{
		context: ctx, origin: time.Now(), binary: binary, test: t.Name(),
		invocationID: uuid.NewString(), bindings: make(map[string]string),
	}
	entry := admission.snapshot("context-entry", nil, nil, nil)
	for _, name := range []string{
		"I7396_REBUILD_INTEGRATED_HEAD", "I7396_REBUILD_INTEGRATED_TREE",
		"I7396_REBUILD_TWIN_HEAD", "I7396_REBUILD_TWIN_TREE",
		"I7396_REBUILD_DIAGNOSTIC_HEAD", "I7396_REBUILD_DIAGNOSTIC_TREE",
		"I7396_REBUILD_WRITER_DELTA_SHA256", "I7396_REBUILD_DIAGNOSTIC_DELTA_SHA256",
		"I7396_REBUILD_SOURCE_MANIFEST_SHA256", "I7396_REBUILD_PREVIOUS_PIN",
	} {
		admission.bindings[name] = os.Getenv(name)
	}
	root := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if root == "" {
		t.Log("rebuild admission diagnostic incomplete: TEST_UNDECLARED_OUTPUTS_DIR is absent or empty")
		return nil
	}
	var err error
	admission.directory, err = os.MkdirTemp(root, "twobuild-rebuild-admission-")
	if err != nil {
		t.Logf("rebuild admission diagnostic incomplete: %v", err)
		return nil
	}
	admission.keepJSON(t, "context-entry.json", entry)
	return admission
}

func runTwoBuildRebuildCommand(t *testing.T, binary twoBuildExecutable, command *exec.Cmd, admission *twoBuildRebuildAdmission) ([]byte, error) {
	t.Helper()
	if admission == nil {
		return runTwoBuildCommand(t, binary, command)
	}
	admission.keepJSON(t, "before-openTwoBuildCommand.json", admission.snapshot("before-openTwoBuildCommand", nil, command, nil))
	file := openTwoBuildCommand(t, binary, command)
	admission.keepJSON(t, "after-openTwoBuildCommand.json", admission.snapshot("after-openTwoBuildCommand", file, command, nil))
	admission.keepJSON(t, "before-CombinedOutput.json", admission.snapshot("before-CombinedOutput", file, command, nil))
	output, runErr := command.CombinedOutput()
	admission.keepJSON(t, "after-CombinedOutput.json", admission.snapshot("after-CombinedOutput", file, command, runErr))
	digest := sha256.Sum256(output)
	outputRecord := map[string]any{
		"schema": 1, "test": admission.test, "run_id": twoBuildConsumptionRun,
		"invocation_id": admission.invocationID, "artifact": "combined-output.bin",
		"bytes": len(output), "sha256": fmt.Sprintf("%x", digest), "persisted": false,
	}
	outputRecord["persisted"] = admission.keep(t, "combined-output.bin", output, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	admission.keepJSON(t, "combined-output.json", outputRecord)
	recordTwoBuildCommand(t, binary, file, command)
	return output, runErr
}

func (admission *twoBuildRebuildAdmission) snapshot(boundary string, file *twoBuildFile, command *exec.Cmd, runErr error) map[string]any {
	now := time.Now()
	deadline, hasDeadline := admission.context.Deadline()
	var absoluteDeadline *time.Time
	var remaining *int64
	if hasDeadline {
		utc, nanos := deadline.UTC(), deadline.Sub(now).Nanoseconds()
		absoluteDeadline, remaining = &utc, &nanos
	}
	executable := map[string]any{
		"path": admission.binary.path, "stamp": admission.binary.stamp,
		"earlier": admission.binary.earlier, "input": admission.binary.input,
		"measurement": "unknown-before-openTwoBuildCommand", "sha256": nil,
		"bytes": nil, "mode": nil, "mod_time_utc": nil, "file_system_identity": nil,
	}
	if file != nil {
		executable["measurement"], executable["sha256"] = "openTwoBuildCommand-existing-measurement", file.sha256
		executable["bytes"], executable["mode"] = file.info.Size(), file.info.Mode().String()
		executable["mod_time_utc"] = file.info.ModTime().UTC()
		executable["file_system_identity"] = file.info.Sys()
	}
	record := map[string]any{
		"schema": 1, "test": admission.test, "run_id": twoBuildConsumptionRun,
		"invocation_id": admission.invocationID, "parent_pid": os.Getpid(),
		"parent_monotonic_origin_utc": admission.origin.UTC(), "elapsed_ns": now.Sub(admission.origin).Nanoseconds(),
		"observed_utc": now.UTC(), "boundary": boundary, "deadline_present": hasDeadline,
		"deadline_utc": absoluteDeadline, "signed_remaining_ns": remaining,
		"context_error": twoBuildRebuildError(admission.context.Err()),
		"executable":    executable, "test_binary_path": os.Args[0],
		"supplied_bindings_not_byte_proof": admission.bindings,
		"returned_error":                   twoBuildRebuildError(runErr), "returned": boundary == "after-CombinedOutput",
		"command_present": command != nil,
		"process_nil":     true, "pid": nil, "process_state_nil": true,
		"exit_code": nil, "exited": nil, "success": nil, "process_state": nil,
	}
	if command != nil {
		record["command_path"] = command.Path
		if command.Process != nil {
			record["process_nil"], record["pid"] = false, command.Process.Pid
		}
		if command.ProcessState != nil {
			state := command.ProcessState
			record["process_state_nil"], record["exit_code"] = false, state.ExitCode()
			record["exited"], record["success"], record["process_state"] = state.Exited(), state.Success(), state.String()
		}
	}
	return record
}

func twoBuildRebuildError(err error) any {
	if err == nil {
		return nil
	}
	return map[string]string{"type": fmt.Sprintf("%T", err), "text": err.Error()}
}

func (admission *twoBuildRebuildAdmission) keepJSON(t *testing.T, name string, record map[string]any) {
	t.Helper()
	body, err := json.Marshal(record)
	if err != nil {
		t.Logf("rebuild admission diagnostic incomplete: %v", err)
		return
	}
	admission.keep(t, name, append(body, '\n'), os.O_CREATE|os.O_EXCL|os.O_WRONLY)
}

func (admission *twoBuildRebuildAdmission) keep(t *testing.T, name string, body []byte, flags int) bool {
	t.Helper()
	path := filepath.Join(admission.directory, name)
	file, err := os.OpenFile(path, flags, 0o600)
	if err == nil {
		var n int
		n, err = file.Write(body)
		if err == nil && n != len(body) {
			err = io.ErrShortWrite
		}
		err = errors.Join(err, file.Sync(), file.Close())
	}
	for _, path := range []string{admission.directory, filepath.Dir(admission.directory)} {
		if err != nil {
			break
		}
		var directory *os.File
		directory, err = os.Open(path)
		if err == nil {
			err = errors.Join(directory.Sync(), directory.Close())
		}
	}
	if err != nil {
		t.Logf("rebuild admission diagnostic incomplete: %s: %v", name, err)
		return false
	}
	t.Log(twoBuildEvidenceLine(filepath.Join(filepath.Base(admission.directory), name), body, true))
	return true
}

func openTwoBuildCommand(t *testing.T, binary twoBuildExecutable, command *exec.Cmd) *twoBuildFile { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
	t.Helper()
	file, err := twoBuildDigests.open(binary.path)
	if err != nil {
		t.Fatalf("measure command executable: %v", err)
	}
	file.requirePath(t, command.Path)
	return file
}

func recordTwoBuildCommand(t *testing.T, binary twoBuildExecutable, file *twoBuildFile, command *exec.Cmd) { //nolint:unused,nolintlint // used by the twobuild and taskprogressroll rows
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
	Declared         bool   `json:"declared,omitempty"`
}

var twoBuildCurrentBuilds sync.Map

type twoBuildCurrentBuildReceipt struct {
	once sync.Once
	err  error
}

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
	receipt := twoBuildCurrentBuild{Schema: 1, Kind: "current-build", RunID: twoBuildConsumptionRun,
		ReceiptID: uuid.NewString(), Component: component, Path: absolute, SHA256: file.sha256,
		Bytes: file.info.Size(), Builder: builder, BuilderDirectory: directory, Commit: commit,
		Declared: builder == bazelBuilder}
	if !receipt.Declared {
		status := exec.Command("git", "--no-optional-locks", "status", "--porcelain=v1", "-z")
		status.Dir = directory
		tree, err := status.Output()
		if err != nil {
			return "", fmt.Errorf("read the tree status: git status --porcelain=v1 -z in %q: %w", directory, err)
		}
		treeSHA256 := sha256.Sum256(tree)
		receipt.TreeStatusSHA256, receipt.TreeStatusBytes = hex.EncodeToString(treeSHA256[:]), len(tree)
	}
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
