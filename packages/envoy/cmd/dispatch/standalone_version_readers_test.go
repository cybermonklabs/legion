//go:build basebuild

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// This is a per-change real-server proof, not a browser acceptance driver. Each arm runs the
// same 23 cases. A control succeeds only on its exact lost-refusal distribution and the reader's
// corresponding wrong text or decoder error; an unrelated nonzero exit never kills a control.
//
//nolint:paralleltest // the LEGION_TEST_PG_DSN fallback sets storetest's process-wide input.
func TestStandaloneVersionReadersRefuseStoredFiles(t *testing.T) {
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("could not run: standalone readers require bun: %v", err)
	}
	python, err := hosttool.Path("python3")
	if err != nil {
		t.Fatalf("could not run: standalone readers require python3: %v", err)
	}
	for _, name := range []string{"bash", "curl", "jq", "git", "go"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Fatalf("could not run: standalone readers require %s: %v", name, err)
		}
	}
	databaseVariable := storetest.DatabaseURLEnv
	if name := os.Getenv(storetest.DatabaseURLFromEnv); name != "" && os.Getenv(name) != "" {
		databaseVariable = name
	}
	if os.Getenv(databaseVariable) == "" {
		dsn := os.Getenv("LEGION_TEST_PG_DSN")
		if dsn == "" {
			t.Fatalf("could not run: set %s or LEGION_TEST_PG_DSN to a disposable test Postgres server", storetest.DatabaseURLEnv)
		}
		t.Setenv(storetest.DatabaseURLEnv, dsn)
	}
	if os.Getenv("ENVOY_TEST_GO_OVERLAY") != "" {
		t.Fatal("could not run: unset ENVOY_TEST_GO_OVERLAY so the server is built from the checkout being named")
	}

	checkout := openCheckout(t)
	commit, err := checkout.output(nil, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || !fullCommitID.MatchString(commit) {
		t.Fatalf("could not run: read the checkout's actual commit: %q, %v", commit, err)
	}
	checkout.requireTree(t, commit, "before building the standalone readers' server")
	binary := cmdtest.BuildStamped(t, "standalone-envoy-dispatch", commit, serverTag)
	loadgen := cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "standalone-loadgen", Dir: filepath.Join(checkout.root, "packages/envoy"), Target: "./loadtest",
	})
	checkout.requireTree(t, commit, "after building the standalone readers' server and loadgen")

	proof := &standaloneReaderProof{root: checkout.root, work: t.TempDir(), evidence: evidenceDirectory(t), bun: bun, python: python}
	proof.keepJSON(t, "builds.json", map[string]any{
		"commit": commit, "go": runtime.Version(),
		"dispatch": proof.binary(t, binary), "loadgen": proof.binary(t, loadgen),
		"dispatch_build": "cmdtest.BuildStamped: -tags " + serverTag + " -X main.buildCommit=" + commit,
		"loadgen_build":  "cmdtest.BuildCommand: ./loadtest",
	})
	for _, fault := range standaloneReaderFaults() {
		proof.keep(t, "source/"+fault.path, standaloneReadFile(t, filepath.Join(proof.root, fault.path)))
	}
	rel := "packages/envoy/scripts/near-copy-replay.sh"
	proof.keep(t, "source/"+rel, standaloneReadFile(t, filepath.Join(proof.root, rel)))

	fixture := proof.fixture(t, binary, commit)
	for _, name := range []string{"head", "census", "replay", "export", "count"} {
		t.Run(name, func(t *testing.T) {
			arm := &standaloneReaderArm{
				proof: proof, fixture: fixture, name: name, loadgen: loadgen,
				dir: filepath.Join(proof.work, name),
			}
			standaloneMkdir(t, arm.dir)
			if name != "head" {
				arm.prepareFault(t)
			}
			for _, reader := range []string{"census", "replay", "export", "count"} {
				t.Run(reader, func(t *testing.T) { arm.checkReader(t, reader) })
			}
			proof.keepJSON(t, name+"/cases.json", arm.cases)
			wantFaults := map[string]int{"head": 0, "census": 4, "replay": 3, "export": 5, "count": 3}[name]
			if len(arm.cases) != 23 || arm.faults != wantFaults {
				t.Errorf("arm %s recorded %d/23 cases and %d/%d reader-specific faults", name, len(arm.cases), arm.faults, wantFaults)
			}
			t.Logf("%s: %d original cases, %d reader-specific lost refusals", name, len(arm.cases), arm.faults)
		})
	}
	fixture.process.Terminate(t)
	fixture.process.WaitExit(t, "all standalone reader arms")
	if !fixture.process.Cmd.ProcessState.Success() {
		t.Errorf("Dispatch exited %s after SIGTERM", fixture.process.Cmd.ProcessState)
	}
}

type standaloneReaderProof struct {
	root, work, evidence, token string
	// bun and python are the bun and python3 the readers run under (hosttool.Path).
	bun, python string
}

type standaloneReaderArm struct {
	proof   *standaloneReaderProof
	fixture *standaloneReaderFixture
	name    string
	source  string
	loadgen string
	dir     string
	cases   []standaloneReaderCase
	faults  int
}

type standaloneReaderCase struct {
	Reader   string `json:"reader"`
	Case     string `json:"case"`
	Expected string `json:"expected"`
	Observed string `json:"observed"`
	Detail   string `json:"detail"`
}

// positive is the case's assertion. fault additionally identifies the guard-removal failure,
// rather than accepting any reason positive became false.
type standaloneReaderObservation struct {
	positive, fault bool
	detail          string
}

func (arm *standaloneReaderArm) check(t *testing.T, reader, name string, observe func(*testing.T) standaloneReaderObservation) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		wantFault := arm.name == reader && slices.Contains(standaloneFaultCases(reader), name)
		row := standaloneReaderCase{Reader: reader, Case: name, Expected: "original-pass", Observed: "incomplete"}
		if wantFault {
			row.Expected = "reader-specific-fault"
		}
		defer func() {
			arm.cases = append(arm.cases, row)
			arm.proof.keepJSON(t, arm.name+"/cases/"+reader+"/"+name+".json", row)
		}()
		got := observe(t)
		row.Detail = got.detail
		switch {
		case wantFault && got.positive:
			row.Observed = "unexpected-pass"
			t.Errorf("the %s guard-removal control unexpectedly passed %s: %s", reader, name, got.detail)
		case wantFault && got.fault:
			row.Observed = "reader-specific-fault"
			arm.faults++
		case !wantFault && got.positive:
			row.Observed = "original-pass"
		default:
			row.Observed = "wrong-behavior"
			t.Errorf("%s/%s: wanted %s: %s", reader, name, row.Expected, got.detail)
		}
		t.Logf("original %s/%s: %s; %s", reader, name, row.Observed, got.detail)
	})
}

func standaloneFaultCases(reader string) []string {
	switch reader {
	case "census":
		return []string{"json-file", "json-empty", "bytes", "guard"}
	case "replay", "count":
		return []string{"json-file", "json-empty", "bytes"}
	case "export":
		return []string{"json-file", "json-empty", "bytes", "data-json", "near-copy"}
	default:
		return nil
	}
}

type standaloneReaderFault struct {
	name, path, before, after string
}

// These are the four faults, in the current source's bytes: only the attachment
// branch is removed. A changed or ambiguous site refuses setup instead of testing another fault.
func standaloneReaderFaults() []standaloneReaderFault {
	return []standaloneReaderFault{
		{"census", "scripts/dispatch/display-read-census.ts", `      if (response.ok) {
        if (!isAttachment(response.headers)) return (await response.json()) as T;
        await response.body?.cancel();
        throw new StoredFileError(
          response.status,
          ` + "`${response.status} a stored file's bytes (Content-Disposition: attachment), not JSON`" + `
        );
      }`, `      if (response.ok) return (await response.json()) as T;`},
		{"replay", "packages/envoy/loadtest/replay_fetch.go", "\t\t\tif res.attachment {\n\t\t\t\treturn nil, fmt.Errorf(\"GET %s: %w\", route, errStoredFile)\n\t\t\t}\n", ""},
		{"export", "packages/envoy/scripts/lib/dispatch-export.sh", `      if attachment "$workdir/headers"; then
        printf "GET %s answered %s with a stored file's bytes (Content-Disposition: attachment), not JSON\n" \
          "$1" "$_get_status" >&2
        return 1
      fi
`, ""},
		{"count", "docs/research/internet-of-cognition/coordination/count.py", `        if r.headers.get_content_disposition() == "attachment":
            raise StoredFileError(
                "GET %s answered a stored file's bytes (Content-Disposition: attachment), not JSON" % path
            )
`, ""},
	}
}

func (arm *standaloneReaderArm) prepareFault(t *testing.T) {
	t.Helper()
	arm.source = filepath.Join(arm.dir, "source")
	standaloneMkdir(t, arm.source)
	var fault standaloneReaderFault
	for _, candidate := range standaloneReaderFaults() {
		if candidate.name == arm.name {
			fault = candidate
		}
	}
	if fault.path == "" {
		t.Fatalf("no original fault for %s", arm.name)
	}
	original := standaloneReadFile(t, filepath.Join(arm.proof.root, fault.path))
	if strings.Count(string(original), fault.before) != 1 {
		t.Fatalf("original %s attachment branch is missing or ambiguous in %s", fault.name, fault.path)
	}
	mutated := []byte(strings.Replace(string(original), fault.before, fault.after, 1))
	path := filepath.Join(arm.source, filepath.FromSlash(fault.path))
	standaloneWriteFile(t, path, mutated)
	arm.proof.keep(t, arm.name+"/source/"+fault.path, mutated)
	arm.proof.keepJSON(t, arm.name+"/fault.json", map[string]any{
		"path": fault.path, "before": fault.before, "after": fault.after,
		"original_sha256": standaloneSHA(original), "mutated_sha256": standaloneSHA(mutated),
		"lost_refusals": standaloneFaultCases(arm.name),
	})

	// Every unchanged reader still uses the checkout itself. Only the named reader takes its
	// isolated copy, and the running Dispatch process never reads any of these copies.
	switch arm.name {
	case "census":
		standaloneSymlink(t, filepath.Join(arm.proof.root, "packages"), filepath.Join(arm.source, "packages"))
	case "replay":
		overlay := filepath.Join(arm.dir, "overlay.json")
		standaloneWriteFile(t, overlay, []byte(encodeJSON(t, map[string]any{
			"Replace": map[string]string{filepath.Join(arm.proof.root, fault.path): path},
		})))
		arm.loadgen = cmdtest.BuildCommand(t, cmdtest.Command{
			Name: "standalone-loadgen-without-attachment-check", Dir: filepath.Join(arm.proof.root, "packages/envoy"),
			Target: "./loadtest", Flags: []string{"-overlay", overlay},
		})
		arm.proof.keep(t, arm.name+"/overlay.json", standaloneReadFile(t, overlay))
		arm.proof.keepJSON(t, arm.name+"/build.json", arm.proof.binary(t, arm.loadgen))
	case "export":
		rel := "packages/envoy/scripts/near-copy-replay.sh"
		standaloneWriteFile(t, filepath.Join(arm.source, rel), standaloneReadFile(t, filepath.Join(arm.proof.root, rel)))
	}
}

func (arm *standaloneReaderArm) program(reader, relative string) string {
	root := arm.proof.root
	if arm.name == reader {
		root = arm.source
	}
	return filepath.Join(root, filepath.FromSlash(relative))
}

type standaloneReaderCommand struct {
	Argv    []string  `json:"argv"`
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	Code    int       `json:"code"`
	Stdout  string    `json:"stdout"`
	Stderr  string    `json:"stderr"`
}

// run waits on the exact child, with its process group killed on a 300 s
// hang guard. It inherits PATH alone, not a pod's tokens, proxy, preload, HOME or Dispatch config.
func (arm *standaloneReaderArm) run(t *testing.T, relative, name string, args ...string) standaloneReaderCommand {
	t.Helper()
	dir := filepath.Join(arm.dir, relative)
	standaloneMkdir(t, dir)
	home, tmp := filepath.Join(dir, "home"), filepath.Join(dir, "tmp")
	standaloneMkdir(t, home)
	standaloneMkdir(t, tmp)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 300*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + tmp,
		"XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home, "XDG_STATE_HOME=" + home,
		"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0", "PYTHONDONTWRITEBYTECODE=1",
		"DISPATCH_URL=" + arm.fixture.process.url(""), "DISPATCH_TOKEN_FILE=" + arm.fixture.tokenFile,
	}
	slices.Sort(cmd.Env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	result := standaloneReaderCommand{Argv: append([]string{name}, args...), Started: time.Now().UTC(), Code: -1}
	err := cmd.Run()
	result.Ended = time.Now().UTC()
	if cmd.Process != nil {
		result.PID = cmd.Process.Pid
	}
	result.Stdout, result.Stderr = stdout.String(), stderr.String()
	if cmd.ProcessState != nil {
		result.Code = cmd.ProcessState.ExitCode()
	}
	arm.proof.keepJSON(t, arm.name+"/"+relative+"/process.json", result)
	arm.keepOutputs(t, relative)
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("could not run %s: %v", relative, err)
	}
	if ctx.Err() != nil || result.Code < 0 {
		t.Fatalf("%s did not finish normally: %v, exit %d", relative, ctx.Err(), result.Code)
	}
	return result
}

func (arm *standaloneReaderArm) keepOutputs(t *testing.T, relative string) {
	t.Helper()
	dir := filepath.Join(arm.dir, relative)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if rel == "home" || rel == "tmp" {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("reader output %s is no regular file", path)
		}
		arm.proof.keep(t, arm.name+"/"+relative+"/"+filepath.ToSlash(rel), standaloneReadFile(t, path))
		return nil
	})
	if err != nil {
		t.Fatalf("keep %s outputs: %v", relative, err)
	}
}

var standaloneCredentialHeader = regexp.MustCompile(`(?im)^(?:authorization|cookie|set-cookie):[^\r\n]*`)

// EVIDENCE_DIR is the existing named-build convention. Without it, go test's own log keeps the
// bytes in base64, including non-UTF-8 PDF responses; no second output setting is needed.
func (proof *standaloneReaderProof) keep(t *testing.T, relative string, data []byte) {
	t.Helper()
	if proof.token != "" {
		data = bytes.ReplaceAll(data, []byte(proof.token), []byte("[run bearer removed]"))
	}
	data = standaloneCredentialHeader.ReplaceAll(data, []byte("[credential header removed]"))
	if proof.evidence != "" {
		standaloneWriteFile(t, filepath.Join(proof.evidence, filepath.FromSlash(relative)), data)
		t.Logf("evidence %s sha256=%s bytes=%d", relative, standaloneSHA(data), len(data))
		return
	}
	t.Logf("evidence %s sha256=%s bytes=%d base64=%s", relative, standaloneSHA(data), len(data), base64.StdEncoding.EncodeToString(data))
}

func (proof *standaloneReaderProof) keepJSON(t *testing.T, relative string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	proof.keep(t, relative, append(data, '\n'))
}

func (proof *standaloneReaderProof) binary(t *testing.T, path string) map[string]string {
	t.Helper()
	digest, err := fileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"path": path, "sha256": digest}
}

func standaloneSHA(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func standaloneMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func standaloneWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	standaloneMkdir(t, filepath.Dir(path))
	if err := testexec.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func standaloneReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func standaloneSymlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func standaloneJSON[T any](t *testing.T, data []byte) T {
	t.Helper()
	var value T
	if err := jsonv2.Unmarshal(data, &value); err != nil {
		t.Fatalf("decode reader JSON: %v: %s", err, data)
	}
	return value
}

func standaloneJSONLines[T any](t *testing.T, data []byte) []T {
	t.Helper()
	var values []T
	for _, line := range bytes.Split(bytes.Trim(data, " \t\r\n"), []byte{'\n'}) {
		if len(line) != 0 {
			values = append(values, standaloneJSON[T](t, line))
		}
	}
	return values
}

func standaloneFileIs(path, want string) bool {
	data, err := os.ReadFile(path)
	return err == nil && string(data) == want
}

func standaloneAbsent(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func standaloneVersionPath(id string, number int) string {
	return "/api/v1/artifacts/" + id + "/versions/" + strconv.Itoa(number)
}
