//go:build multiprocess

package main

// The parent invokes the script. The child drives the supplied target binaries
// and writes safe evidence. A child never invokes the script or starts another parent.
import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	auditChildEnv          = "AUDIT_CHILD"
	auditCapacityBrokerEnv = "AUDIT_CAPACITY_BROKER"
	auditBrokerEnv         = "AUDIT_BROKER"
	auditAgentSecretsEnv   = "AUDIT_AGENT_SECRETS"
	auditEvidenceFileEnv   = "AUDIT_EVIDENCE_FILE"
	auditLabelEnv          = "AUDIT_LABEL"
	auditScriptsEnv        = "AUDIT_SCRIPTS"
	auditSourceRootEnv     = "AUDIT_SOURCE_ROOT"
	auditPreviousEnv       = "AUDIT_PREVIOUS_BROKER"
	auditBinariesEnv       = "AUDIT_BINARIES"
	auditDriverEnv         = "AUDIT_DRIVER"
	auditControlsEnv       = "AUDIT_CONTROLS"
	auditEvidenceEnv       = "AUDIT_EVIDENCE"
	auditReaderPartEnv     = "AUDIT_READER_PART"
)

func auditChild() bool { return os.Getenv(auditChildEnv) == "1" }

type auditProperty string
type auditStatus string

const (
	auditPass    auditStatus = "PASS"
	auditFail    auditStatus = "FAIL"
	auditUnknown auditStatus = "UNKNOWN"
)

type auditRecord struct {
	Label    string        `json:"label"`
	Property auditProperty `json:"property"`
	Case     string        `json:"case"`
	Status   auditStatus   `json:"status"`
	Expected any           `json:"expected"`
	Observed any           `json:"observed"`
	At       string        `json:"at"`
}

// previous is the broker extracted from the pinned production image, or "" when the build
// could not extract it.
type auditInputs struct{ broker, capacityBroker, agentSecrets, evidence, label, scripts, source, previous string }

func childInputs(t *testing.T) auditInputs {
	t.Helper()
	in := auditInputs{broker: os.Getenv(auditBrokerEnv), capacityBroker: os.Getenv(auditCapacityBrokerEnv), agentSecrets: os.Getenv(auditAgentSecretsEnv), evidence: os.Getenv(auditEvidenceFileEnv), label: os.Getenv(auditLabelEnv), scripts: os.Getenv(auditScriptsEnv), source: os.Getenv(auditSourceRootEnv), previous: os.Getenv(auditPreviousEnv)}
	for name, value := range map[string]string{auditBrokerEnv: in.broker, auditAgentSecretsEnv: in.agentSecrets, auditEvidenceFileEnv: in.evidence, auditScriptsEnv: in.scripts, auditSourceRootEnv: in.source} {
		if !filepath.IsAbs(value) {
			t.Fatalf("the audit child needs %s, an absolute path, and has %q", name, value)
		}
	}
	if in.previous != "" && !filepath.IsAbs(in.previous) {
		t.Fatalf("the audit child needs %s absolute when given, and has %q", auditPreviousEnv, in.previous)
	}
	if in.label == "" {
		t.Fatalf("the audit child needs %s, the label its evidence records carry", auditLabelEnv)
	}
	return in
}

// capacity requires the manifest-selected tagged target. A control must never rebuild clean
// source or silently use the ordinary broker when its own variant is missing.
func (in auditInputs) capacity(t *testing.T) string {
	t.Helper()
	if !filepath.IsAbs(in.capacityBroker) {
		t.Fatal("UNKNOWN: the scenario needs its own manifest-selected AUDIT_CAPACITY_BROKER")
	}
	if info, err := os.Stat(in.capacityBroker); err != nil || info.Mode()&0o111 == 0 {
		t.Fatalf("UNKNOWN: the capacity broker is not executable: %v", err)
	}
	return in.capacityBroker
}

const capacityPageBound = 3
const capacityPageBoundEnv = "BROKER_AUDIT_TEST_GRANT_LOG_PAGE_BOUND=3"

type auditEvidence struct {
	t     *testing.T
	label string
	mu    sync.Mutex
	file  *os.File
}

func openAuditEvidence(t *testing.T, in auditInputs) *auditEvidence {
	t.Helper()
	file, err := os.OpenFile(in.evidence, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("open the evidence file: %v", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return &auditEvidence{t: t, label: in.label, file: file}
}

// record writes one evidence line. Drivers record from subtests, on goroutines other than the one
// running e.t, so a failure to encode or write is reported with Errorf and the line is left out,
// never with FailNow: the property it would have carried then has no record, which the runner
// reads as UNKNOWN.
func (e *auditEvidence) record(property auditProperty, caseName string, status auditStatus, expected, observed any) {
	e.t.Helper()
	line, err := json.Marshal(auditRecord{Label: e.label, Property: property, Case: caseName, Status: status, Expected: expected, Observed: observed, At: time.Now().UTC().Format(time.RFC3339Nano)})
	if err != nil {
		e.t.Errorf("encode evidence of %s in %s: %v", property, caseName, err)
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.file.Write(append(line, '\n')); err != nil {
		e.t.Errorf("write evidence of %s in %s: %v", property, caseName, err)
		return
	}
	if err := e.file.Sync(); err != nil {
		e.t.Errorf("sync evidence: %v", err)
	}
}
func (e *auditEvidence) judge(property auditProperty, caseName string, ok bool, expected, observed any) {
	e.t.Helper()
	status := auditPass
	if !ok {
		status = auditFail
		e.t.Errorf("FAIL: %s in %s: expected %v, observed %v", property, caseName, expected, observed)
	}
	e.record(property, caseName, status, expected, observed)
}
func (e *auditEvidence) unknown(property auditProperty, caseName string, expected any, why string) {
	e.t.Helper()
	e.t.Errorf("UNKNOWN: %s in %s: %s", property, caseName, why)
	e.record(property, caseName, auditUnknown, expected, why)
}
func auditScriptsDir(t *testing.T) string {
	t.Helper()
	return testcheckout.In(t, filepath.Join("..", "..", "scripts"))
}

func runAuditScenario(t *testing.T, mode string) {
	t.Helper()
	// architecture runs the architecture checker and its coverage helper over note files alone.
	if mode != "architecture" && os.Getenv(storetest.DatabaseURLEnv) == "" && os.Getenv("DEV_BROKER_POSTGRES_URL") == "" {
		t.Fatalf("audit %s requires %s; missing runtime proof cannot skip", mode, storetest.DatabaseURLEnv)
	}
	scripts := auditScriptsDir(t)
	script := filepath.Join(scripts, "audit-check.sh")
	binaries, driver, controls, previous := os.Getenv(auditBinariesEnv), os.Getenv(auditDriverEnv), os.Getenv(auditControlsEnv), os.Getenv(auditPreviousEnv)
	// AUDIT_READER_PART names one reader-resources part, which the build and the scenario take as
	// --part (audit-check.sh's reader_parts); unset, the run is the full one of every part.
	part := os.Getenv(auditReaderPartEnv)
	switch {
	case binaries == "" && driver == "":
		built := runAuditBuild(t, script, filepath.Dir(filepath.Dir(filepath.Dir(scripts))), mode, part)
		binaries, driver, controls, previous = built[auditBinariesEnv], built[auditDriverEnv], built[auditControlsEnv], built[auditPreviousEnv]
	case binaries == "" || driver == "":
		t.Fatalf("%s and %s must be given together", auditBinariesEnv, auditDriverEnv)
	}
	evidence := os.Getenv(auditEvidenceEnv)
	if evidence == "" {
		// Under Bazel, the test's undeclared outputs, which a CI leg keeps beside its test.log.
		evidence = os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	}
	if evidence == "" {
		var err error
		evidence, err = os.MkdirTemp("", "audit-evidence-")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s evidence retained at %s", mode, evidence)
	}
	args := []string{script, mode, "--binaries", binaries, "--driver", driver, "--out", filepath.Join(evidence, mode)}
	// The script refuses a part for any mode but reader-resources.
	if part != "" {
		args = append(args, "--part", part)
	}
	if controls != "" {
		args = append(args, "--control-manifest", controls)
	}
	if previous != "" {
		args = append(args, "--previous-broker", previous)
	}
	if mode == "writer" || mode == "backfill" {
		inputs := [][2]string{
			{"AUDIT_WRITER_CATALOG", "--writer-catalog"},
			{"AUDIT_COMPAT_BASE", "--compat-base"},
			{"AUDIT_COMPAT_PREVIOUS", "--compat-previous"},
		}
		if mode == "writer" {
			inputs = append(inputs, [2]string{"AUDIT_CAPTURE_BASELINE", "--capture-baseline"})
		}
		for _, input := range inputs {
			if value := os.Getenv(input[0]); value != "" {
				args = append(args, input[1], value)
			}
		}
	}
	out, code := runAuditScript(t, args, auditBinariesEnv+"="+binaries)
	if code != 0 {
		t.Fatalf("audit-check.sh %s exited %d; want all head properties passed and each causal control caught:\n%s", mode, code, out)
	}
}

var auditBuilds sync.Map

type auditBuild struct {
	sync.Once
	inputs map[string]string
}

// runAuditBuild builds the inputs of mode once per source root, baseline and reader-resources
// part. writer and backfill capture the real producers of the integration base, so their build
// also builds that base, and the two share it. A part's build makes that part's
// c-reader-resources controls alone (audit-check.sh build --part).
func runAuditBuild(t *testing.T, script, root, mode, part string) map[string]string {
	t.Helper()
	baseline := ""
	if mode == "writer" || mode == "backfill" {
		baseline = auditIntegrationBase(t)
	}
	entry, _ := auditBuilds.LoadOrStore(root+":"+baseline+":"+part, &auditBuild{})
	build := entry.(*auditBuild)
	build.Do(func() {
		head := releaseGit(t, root, "rev-parse", "HEAD")
		args := []string{script, "build", "--source-root", root, "--head", head, "--out", cmdtest.TempDir(t, "audit-build-")}
		if baseline != "" {
			args = append(args, "--integration-base", baseline)
		}
		if part != "" {
			args = append(args, "--checks", "c-reader-resources", "--part", part)
		}
		text, code := runAuditScript(t, args)
		if code != 0 {
			t.Fatalf("audit-check.sh build exited %d:\n%s", code, text)
		}
		built := map[string]string{}
		scanner := bufio.NewScanner(strings.NewReader(text))
		for scanner.Scan() {
			if name, value, ok := strings.Cut(scanner.Text(), "="); ok && strings.HasPrefix(name, "AUDIT_") {
				built[name] = value
			}
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
		if built[auditBinariesEnv] == "" || built[auditDriverEnv] == "" {
			t.Fatalf("build printed no binaries/driver:\n%s", text)
		}
		build.inputs = built
	})
	if build.inputs == nil {
		t.Fatal("audit build incomplete")
	}
	return build.inputs
}

// auditIntegrationBase is the commit writer and backfill build as the integration base: the one
// BASELINE_SHA names (testbaseline.Commit), or, where BASELINE_SHA is unset, the change base a CI
// leg exports as LEGION_BASE_SHA, which audit-check.sh's scenario modes take as BASELINE_SHA too.
// The build resolves either to a full commit id of the checkout, and refuses one it lacks.
func auditIntegrationBase(t *testing.T) string {
	t.Helper()
	if base := os.Getenv("LEGION_BASE_SHA"); os.Getenv(testbaseline.Variable) == "" && base != "" {
		return base
	}
	return testbaseline.Commit(t)
}
func runAuditScript(t *testing.T, args []string, env ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("bash", args...)
	cmd.Env = append(os.Environ(), env...)
	output, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatalf("run bash %s: %v", strings.Join(args, " "), err)
	}
	t.Logf("$ bash %s\n%s", strings.Join(args, " "), output)
	return string(output), cmd.ProcessState.ExitCode()
}
func auditWait(within time.Duration, ok func() bool) bool {
	deadline := time.Now().Add(within)
	for {
		if ok() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}
func fieldsOf(m map[string]any) string {
	encoded, err := json.Marshal(m)
	if err != nil {
		return fmt.Sprint(m)
	}
	return string(encoded)
}

// Match audit-check.sh's source copy: omit only Lean's generated .lake tree, and copy each
// symbolic link as a link, as its tar does. Every Go, module and migration input remains from the
// selected target source.
func copyRuntimeModule(t *testing.T, module, target string) {
	t.Helper()
	if err := os.CopyFS(target, runtimeModuleFS{os.DirFS(module)}); err != nil {
		t.Fatal(err)
	}
}

// runtimeModuleFS is the module's os.DirFS without Lean's .lake tree. It passes ReadLink and Lstat
// through (fs.ReadLinkFS), which the embedded fs.FS alone hides: without them os.CopyFS refuses
// the module's tracked link (internal/dispatch/architecture/notes/testdata/mixed/link.md) as
// "readlink: invalid argument", and every probe build fails before it compiles.
type runtimeModuleFS struct{ fs.FS }

func (source runtimeModuleFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(source.FS, name)
	if name == "internal/cipher/proxyrules/lean" {
		entries = slices.DeleteFunc(entries, func(entry fs.DirEntry) bool { return entry.Name() == ".lake" })
	}
	return entries, err
}

func (source runtimeModuleFS) ReadLink(name string) (string, error) {
	return fs.ReadLink(source.FS, name)
}

func (source runtimeModuleFS) Lstat(name string) (fs.FileInfo, error) {
	return fs.Lstat(source.FS, name)
}

// copyRuntimeModule copies a module that holds a symbolic link, as packages/envoy holds one, with
// the link kept as a link, and leaves out Lean's .lake tree and nothing else.
func TestTheRuntimeModuleCopyKeepsALinkAndOmitsLeansBuildTree(t *testing.T) {
	t.Parallel()
	module, target := t.TempDir(), t.TempDir()
	for path, data := range map[string]string{
		"notes/target.md": "note",
		"internal/cipher/proxyrules/lean/Rules.lean":      "rules",
		"internal/cipher/proxyrules/lean/.lake/build/out": "built",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(module, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(module, path), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("target.md", filepath.Join(module, "notes", "link.md")); err != nil {
		t.Fatal(err)
	}
	copyRuntimeModule(t, module, target)
	if link, err := os.Readlink(filepath.Join(target, "notes", "link.md")); err != nil || link != "target.md" {
		t.Errorf("copied link = %q, %v; want a link to target.md", link, err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "internal/cipher/proxyrules/lean/Rules.lean")); err != nil || string(data) != "rules" {
		t.Errorf("copied Rules.lean = %q, %v; want its bytes", data, err)
	}
	if _, err := os.Lstat(filepath.Join(target, "internal/cipher/proxyrules/lean/.lake")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("copied .lake: %v; want it left out", err)
	}
}
