//go:build heldreadsprocess

package main

//ci:reads packages/envoy/** heldSource fingerprints the complete effective module, including private overlay substitutions (TestCipherdHeldReadProcess)
//ci:reads packages/envoy/scripts/dev-broker.sh packages/envoy/scripts/lib/check-stack.sh packages/envoy/scripts/lib/exec-env.sh the process proof starts the canonical development stack and its extra-broker environment launcher (TestCipherdHeldReadProcess)
//ci:builds packages/envoy ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dev-proxy-stands ./cmd/cipher ./cmd/cipher-helper ./cmd/cipher-devrelay heldBuildInputs builds supplied executable inputs in build mode only (TestCipherdHeldReadProcess)

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/programfile"
)

var heldPrograms = map[string]string{
	"broker": "cipherd", "dev-oidc-issuer": "dev-oidc-issuer", "dev-airlock-stands": "dev-proxy-stands",
	"agent-secrets": "cipher", "agent-secrets-helper": "cipher-helper", "agent-secrets-devrelay": "cipher-devrelay",
}

// Keep the writer names visible here and in the terminal contract. A selected subtest is
// incomplete evidence, not a smaller successful matrix. No existing test is replaced.
var heldWriterCases = []string{
	"approve", "deny", "judge_approve", "judge_deny", "cancel", "expiry", "signin_off",
	"zero_rows", "already_terminal", "batch_1000", "broker_moved", "broker_moved_reused_grant",
	"judge_handover", "judge_unknown", "judge_no_hold", "judge_lapsed_hold", "judge_terminal",
	"enrollment_end", "enrollment_lease", "enrollment_carry", "enrollment_conflict", "credential_revoke", "enrollment_dormant",
	"adoption_changed_owner", "adoption_same_owner", "handover_same_owner", "adoption_terminal",
	"resolved_person_pod_owner_mapped", "resolved_person_pod_owner_unmapped", "resolved_person_pod_owner_remapped",
	"rollback_decision", "rollback_judge_handover", "rollback_adoption", "rollback_enrollment_end",
}

var heldTimerCases = []string{
	"lost", "reconnected", "idle", "unrelated_ids", "duplicate_pending", "short_wait",
	"before_initial_snapshot", "after_initial_snapshot", "judge_lapse", "held_deadline", "already_lapsed", "caller_cancelled",
}

func heldRequiredRows() []string {
	rows := []string{"inputs", "cleanup"}
	for _, name := range heldWriterCases {
		for _, property := range []string{"started", "atomicity", "notifications", "wake", "response", "budget"} {
			rows = append(rows, "writer/"+name+"/"+property)
		}
	}
	for _, name := range heldTimerCases {
		for _, property := range []string{"started", "response", "cadence", "budget"} {
			rows = append(rows, "timer/"+name+"/"+property)
		}
	}
	return append(rows, "secret/started", "secret/gate-entered", "secret/receiver-worker", "secret/notifications",
		"secret/http-before-release", "secret/http-complete", "secret/worker-complete", "secret/one-listener")
}

type heldControlDefinition struct {
	target, before, after string
	mustFail, mustPass    []string
}

// Build and run share the label's mutation and ordered expectation declarations.
// Retained inputs record this contract; they cannot redefine a caught control.
func heldControl(t *testing.T, label string) heldControlDefinition {
	t.Helper()
	control := heldControlDefinition{}
	switch label {
	case "head":
	case "omitted-notify":
		control.target = "internal/cipher/requests/machine_state.go"
		control.before = "\tif updated.RowsAffected() != 0 {\n\t\tif err := store.NotifyRequestDecided(ctx, tx, requestID); err != nil {\n\t\t\treturn Decision{}, false, err\n\t\t}\n\t}"
		control.after = "\t_ = updated // private causal control: omit decision hints"
		for _, name := range []string{"approve", "deny", "judge_approve", "judge_deny"} {
			control.mustFail = append(control.mustFail, "writer/"+name+"/notifications", "writer/"+name+"/wake")
		}
	case "synchronous-listener":
		control.target = "internal/cipher/reread/reread.go"
		control.before = "\thub.Handle(Channel, w.enqueue)"
		control.after = "\thub.Handle(Channel, func(payload string) {\n\t\tnote, err := parse(payload)\n\t\tif err == nil && note.Sender != w.sender {\n\t\t\tw.notified(context.Background(), note)\n\t\t}\n\t})"
		control.mustFail = []string{"secret/http-before-release"}
	case "polling-500ms":
		control.target = "internal/cipher/api/handlers_requests.go"
		control.before = "requestWaitFallback   = 5 * time.Second"
		control.after = "requestWaitFallback   = 500 * time.Millisecond"
		for _, name := range []string{"idle", "unrelated_ids", "duplicate_pending", "short_wait", "judge_lapse", "held_deadline", "already_lapsed"} {
			control.mustFail = append(control.mustFail, "timer/"+name+"/cadence", "timer/"+name+"/budget")
		}
		for _, name := range []string{"lost", "reconnected"} {
			control.mustFail = append(control.mustFail, "timer/"+name+"/cadence")
		}
		for _, name := range []string{"zero_rows", "judge_unknown", "judge_no_hold", "judge_lapsed_hold", "enrollment_dormant",
			"adoption_same_owner", "handover_same_owner", "resolved_person_pod_owner_mapped",
			"rollback_decision", "rollback_judge_handover", "rollback_adoption", "rollback_enrollment_end"} {
			control.mustFail = append(control.mustFail, "writer/"+name+"/budget")
		}
	default:
		t.Fatal("unknown held control label")
	}
	for _, row := range heldRequiredRows() {
		if !slices.Contains(control.mustFail, row) {
			control.mustPass = append(control.mustPass, row)
		}
	}
	return control
}

func heldValidateControl(t *testing.T, manifest heldInputManifest, label string) []string {
	t.Helper()
	control := heldControl(t, label)
	if manifest.Label != label || !slices.Equal(manifest.MustFail, control.mustFail) || !slices.Equal(manifest.MustPass, control.mustPass) {
		t.Fatal("retained held label/control expectations differ from the assertion driver")
	}
	if label == "head" {
		if len(manifest.Overlay) != 0 {
			t.Fatal("head inputs must contain the unmodified candidate")
		}
	} else if len(manifest.Overlay) != 1 || manifest.Overlay[filepath.Join(manifest.Root, "packages/envoy", control.target)] == "" {
		t.Fatal("retained held mutation differs from its control label")
	}
	return control.mustFail
}

type heldBinaryIdentity struct {
	SHA256   string            `json:"sha256"`
	Flags    []string          `json:"flags"`
	Settings map[string]string `json:"build_settings"`
}

type heldInputManifest struct {
	Label     string                        `json:"label"`
	Root      string                        `json:"source_root"`
	Head      string                        `json:"head"`
	Baseline  string                        `json:"baseline"`
	Candidate string                        `json:"candidate_source_sha256"`
	Effective string                        `json:"effective_source_sha256"`
	Sources   map[string]string             `json:"source_files"`
	Overlay   map[string]string             `json:"overlay"`
	Binaries  map[string]heldBinaryIdentity `json:"binaries"`
	MustFail  []string                      `json:"must_fail"`
	MustPass  []string                      `json:"must_pass"`
}

type heldEvidence struct {
	file               *os.File
	label, action      string
	seen               map[string]string
	expected, mustFail []string
	order              int
	head               *heldInputManifest
	cleanupFailed      bool
}

func (e *heldEvidence) row(t *testing.T, id, verdict string, observed any) {
	t.Helper()
	if _, exists := e.seen[id]; exists {
		t.Fatalf("duplicate held evidence row %s", id)
	}
	e.seen[id] = verdict
	e.order++
	line, err := json.Marshal(map[string]any{"label": e.label, "action": e.action, "row": id, "verdict": verdict,
		"order": e.order, "at": time.Now().UTC().Format(time.RFC3339Nano), "observed": observed})
	if err == nil {
		_, err = e.file.Write(append(line, '\n'))
	}
	if err == nil {
		err = e.file.Sync()
	}
	if err != nil {
		e.seen[id] = "UNKNOWN"
		t.Fatal("UNKNOWN: cannot persist safe held evidence")
	}
	// Defer measured failures until finish, after cleanup. Until then t.Failed
	// identifies native errors even when a control has its exact expected FAILs.
}

func (e *heldEvidence) judge(t *testing.T, id string, ok bool, observed any) {
	t.Helper()
	verdict := "PASS"
	if !ok {
		verdict = "FAIL"
	}
	e.row(t, id, verdict, observed)
}

// Registered before any stack/database/provider cleanup, so the terminal row describes
// cleanup too. An unrelated error can never become a caught causal control.
func (e *heldEvidence) finish(t *testing.T) {
	if t.Failed() {
		e.row(t, "driver", "UNKNOWN", "test or cleanup failed outside a required assertion")
	}
	for _, id := range e.expected {
		if _, exists := e.seen[id]; !exists {
			e.row(t, id, "UNKNOWN", "required observation did not finish")
		}
	}
	failed, unknown := []string{}, []string{}
	for id, verdict := range e.seen {
		switch verdict {
		case "FAIL":
			failed = append(failed, id)
		case "UNKNOWN":
			unknown = append(unknown, id)
		}
	}
	slices.Sort(failed)
	slices.Sort(unknown)
	want := slices.Clone(e.mustFail)
	slices.Sort(want)
	verdict, control := "PASS", "not-applicable"
	if len(unknown) != 0 {
		verdict = "UNKNOWN"
	} else if len(failed) != 0 {
		verdict = "FAIL"
	}
	if e.action == "run" && e.label != "head" {
		control = "NOT_CAUGHT"
		if e.head != nil && len(unknown) == 0 && len(want) != 0 && slices.Equal(want, failed) && e.seen["cleanup"] == "PASS" {
			control = "CAUGHT"
		}
	}
	if verdict != "PASS" {
		t.Errorf("%s: held evidence has %d failed and %d unknown rows (see safe evidence)", verdict, len(failed), len(unknown))
	}
	line, err := json.Marshal(map[string]any{"label": e.label, "action": e.action, "row": "summary", "verdict": verdict,
		"required": e.expected, "failed": failed, "unknown": unknown, "control": control, "cleanup_finished": e.seen["cleanup"] == "PASS"})
	if err == nil {
		_, err = e.file.Write(append(line, '\n'))
	}
	if err == nil {
		err = e.file.Sync()
	}
	e.finishFile(t, err)
}

func (e *heldEvidence) finishFile(t *testing.T, err error) {
	t.Helper()
	if closeErr := e.file.Close(); err != nil || closeErr != nil {
		// Invalidate the file if possible. A filesystem that refuses both attempts
		// requires panic's native exit 2, never the accepted caught-control exit 1.
		if renameErr := os.Rename(e.file.Name(), e.file.Name()+".incomplete"); renameErr != nil {
			if removeErr := os.Remove(e.file.Name()); removeErr != nil {
				panic("UNKNOWN: cannot invalidate unpersisted terminal held evidence")
			}
		}
		t.Error("UNKNOWN: cannot persist terminal held evidence")
	}
}

// TestCipherdHeldReadProcess has separate build/run phases. Run has no build fallback.
func TestCipherdHeldReadProcess(t *testing.T) {
	// Not parallel: real-process held responses are measured against the one-second wall-clock bound.
	root, capture := os.Getenv("HELD_SOURCE_ROOT"), os.Getenv("HELD_CAPTURE")
	for _, path := range []string{root, capture, os.Getenv("TMPDIR")} {
		if !filepath.IsAbs(path) {
			t.Fatal("HELD_SOURCE_ROOT, HELD_CAPTURE and TMPDIR must be absolute")
		}
	}
	action, label := os.Getenv("HELD_ACTION"), os.Getenv("HELD_LABEL")
	if action != "build" && action != "run" || !slices.Contains([]string{"head", "omitted-notify", "synchronous-listener", "polling-500ms"}, label) {
		t.Fatal("set HELD_ACTION=build|run and HELD_LABEL=head|omitted-notify|synchronous-listener|polling-500ms")
	}
	if os.Getenv("ENVOY_TEST_GO_OVERLAY") != "" {
		t.Fatal("held controls create and retain their own exact-candidate overlays; inherited overlays are refused")
	}
	if err := os.MkdirAll(capture, 0o700); err != nil {
		t.Fatal("cannot create held capture directory")
	}
	file, err := os.OpenFile(filepath.Join(capture, "evidence.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal("HELD_CAPTURE must have no evidence.jsonl")
	}
	e := &heldEvidence{file: file, label: label, action: action, seen: map[string]string{}, expected: []string{"inputs"}}
	t.Cleanup(func() { e.finish(t) })
	if action == "run" {
		e.expected = heldRequiredRows()
	}
	baseline := testbaseline.Commit(t)
	inputs := os.Getenv("HELD_INPUTS")
	if action == "build" {
		if inputs != "" {
			t.Fatal("build does not consume HELD_INPUTS")
		}
		inputs = filepath.Join(capture, "inputs")
		heldBuildInputs(t, root, inputs, baseline, label)
	} else if !filepath.IsAbs(inputs) {
		t.Fatal("run requires absolute HELD_INPUTS; no runtime fallback build exists")
	}
	var manifest heldInputManifest
	heldReadJSON(t, filepath.Join(inputs, "manifest.json"), &manifest)
	e.mustFail = heldValidateControl(t, manifest, label)
	candidate, _ := heldSource(t, root, nil)
	effective, sources := heldSource(t, root, manifest.Overlay)
	sourceHead := exec.Command("git", "rev-parse", "HEAD")
	sourceHead.Dir = root
	actualHead, err := sourceHead.Output()
	if err != nil || strings.TrimSpace(string(actualHead)) != manifest.Head {
		t.Fatal("candidate HEAD differs from the retained build identity")
	}
	if manifest.Root != root || manifest.Baseline != baseline || manifest.Label != label || manifest.Candidate != candidate || manifest.Effective != effective {
		t.Fatal("source/label/baseline identity differs from retained build inputs")
	}
	for name := range heldPrograms {
		path := filepath.Join(inputs, "bin", name)
		stat, err := os.Stat(path)
		if err != nil || stat.Mode()&0o111 == 0 || heldDigest(t, path) != manifest.Binaries[name].SHA256 {
			t.Fatal("missing or mismatched supplied executable " + name)
		}
	}
	driver, err := os.Executable()
	if err != nil {
		t.Fatal("cannot identify held driver")
	}
	if action == "run" && label != "head" {
		e.head = heldPassingHead(t, os.Getenv("HELD_HEAD_CAPTURE"), manifest, heldDigest(t, driver))
	}
	e.row(t, "inputs", "PASS", map[string]any{"manifest": manifest, "sources": sources, "driver_sha256": heldDigest(t, driver)})
	if action == "build" {
		t.Logf("HELD_INPUTS=%s", inputs)
		return
	}
	if os.Getenv("HELD_POSTGRES_URL") == "" {
		t.Fatal("HELD_POSTGRES_URL must name an owned disposable loopback PostgreSQL server with CREATEDB")
	}
	// This cleanup runs after all subtests' stack/database cleanups, before finish.
	t.Cleanup(func() {
		verdict := "PASS"
		if t.Failed() || e.cleanupFailed {
			verdict = "UNKNOWN"
		}
		e.row(t, "cleanup", verdict, "every owned process, connection and whole database was torn down")
	})
	for _, name := range heldWriterCases {
		t.Run(name, func(t *testing.T) { heldWriter(t, root, inputs, name, e) })
	}
	for _, name := range heldTimerCases {
		t.Run(name, func(t *testing.T) { heldTimer(t, root, inputs, name, e) })
	}
	t.Run("blocked-secret-worker", func(t *testing.T) { heldBlockedSecret(t, root, inputs, e) })
}

func heldBuildInputs(t *testing.T, root, out, baseline, label string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(out, "bin"), 0o700); err != nil {
		t.Fatal("cannot create private inputs")
	}
	candidate, _ := heldSource(t, root, nil)
	overlay := heldMutation(t, root, out, label)
	effective, sources := heldSource(t, root, overlay)
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = root
	head, err := cmd.Output()
	if err != nil {
		t.Fatal("cannot read candidate HEAD")
	}
	control := heldControl(t, label)
	manifest := heldInputManifest{Label: label, Root: root, Head: strings.TrimSpace(string(head)), Baseline: baseline,
		Candidate: candidate, Effective: effective, Sources: sources, Overlay: overlay,
		Binaries: map[string]heldBinaryIdentity{}, MustFail: control.mustFail, MustPass: control.mustPass}
	for _, name := range slices.Sorted(maps.Keys(heldPrograms)) {
		flags := []string{"-trimpath", "-buildvcs=false"}
		if len(overlay) != 0 {
			flags = append(flags, "-overlay", filepath.Join(out, "overlay.json"))
		}
		binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "held-" + name, Dir: filepath.Join(root, "packages/envoy"),
			Target: "./cmd/" + heldPrograms[name], Flags: flags, Env: append(heldChildEnv(t), "GOWORK=off")})
		destination := filepath.Join(out, "bin", name)
		from, err := os.Open(binary)
		if err != nil {
			t.Fatal("cannot open built executable")
		}
		err = programfile.Write(destination, os.O_EXCL, 0o700, from)
		_ = from.Close()
		if err != nil {
			t.Fatal("cannot copy guarded executable")
		}
		info, err := buildinfo.ReadFile(destination)
		if err != nil || info.Path != "github.com/sjawhar/envoy/cmd/"+heldPrograms[name] {
			t.Fatal("supplied executable has the wrong command identity")
		}
		settings := map[string]string{"go_version": info.GoVersion, "command": info.Path}
		for _, setting := range info.Settings {
			settings[setting.Key] = setting.Value
		}
		manifest.Binaries[name] = heldBinaryIdentity{SHA256: heldDigest(t, destination), Flags: flags, Settings: settings}
	}
	if after, _ := heldSource(t, root, overlay); after != effective {
		t.Fatal("source changed during held build")
	}
	heldWriteJSON(t, filepath.Join(out, "manifest.json"), manifest)
}

// Mutations exist only as retained private inputs to go build -overlay. Each anchor must
// occur exactly once in the candidate whose complete digest the manifest records.
func heldMutation(t *testing.T, root, out, label string) map[string]string {
	t.Helper()
	control := heldControl(t, label)
	if label == "head" {
		return nil
	}
	original := filepath.Join(root, "packages/envoy", control.target)
	raw, err := os.ReadFile(original)
	if err != nil || strings.Count(string(raw), control.before) != 1 {
		t.Fatal("UNKNOWN: exact-candidate control anchor missing or ambiguous for " + label)
	}
	mutant := filepath.Join(out, "mutation", filepath.Base(control.target))
	if err := os.MkdirAll(filepath.Dir(mutant), 0o700); err != nil {
		t.Fatal("cannot retain private mutation")
	}
	if err := os.WriteFile(mutant, []byte(strings.Replace(string(raw), control.before, control.after, 1)), 0o600); err != nil {
		t.Fatal("cannot retain private mutation source")
	}
	overlay := map[string]string{original: mutant}
	heldWriteJSON(t, filepath.Join(out, "overlay.json"), map[string]any{"Replace": overlay})
	heldWriteJSON(t, filepath.Join(out, "mutation", "identity.json"), map[string]string{
		"label": label, "original": original, "candidate_sha256": heldDigest(t, original), "mutant_sha256": heldDigest(t, mutant)})
	return overlay
}

func heldSource(t *testing.T, root string, replacements map[string]string) (string, map[string]string) {
	t.Helper()
	cmd := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "packages/envoy")
	cmd.Dir = root
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal("cannot enumerate held source inputs")
	}
	names := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	slices.Sort(names)
	hash := sha256.New()
	sources := map[string]string{}
	for _, name := range names {
		if name == "" {
			continue
		}
		path := filepath.Join(root, name)
		if replacement, ok := replacements[path]; ok {
			path = replacement
		}
		stat, err := os.Lstat(path)
		if err != nil {
			t.Fatal("missing source input " + name)
		}
		var digest string
		if stat.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				t.Fatal("cannot read source symlink")
			}
			sum := sha256.Sum256([]byte(target))
			digest = hex.EncodeToString(sum[:])
		} else {
			digest = heldDigest(t, path)
		}
		_, _ = fmt.Fprintf(hash, "%s\x00%s\x00", name, digest)
		sources[name] = digest
	}
	if len(sources) == 0 {
		t.Fatal("empty source inventory")
	}
	return hex.EncodeToString(hash.Sum(nil)), sources
}

func heldDigest(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal("cannot open digest input")
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal("cannot digest input")
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func heldWriteJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil || os.WriteFile(path, append(raw, '\n'), 0o600) != nil {
		t.Fatal("cannot write safe JSON input")
	}
}

func heldReadJSON(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, into) != nil {
		t.Fatal("unreadable held JSON input")
	}
}

func heldChildEnv(t *testing.T) []string {
	t.Helper()
	env := []string{"HOME=" + t.TempDir(), "LANG=C.UTF-8", "NO_PROXY=*", "no_proxy=*"}
	for _, name := range []string{"PATH", "TMPDIR", "GOCACHE", "GOMODCACHE", "GOTMPDIR", "GOTOOLCHAIN", "GOMAXPROCS"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func heldPassingHead(t *testing.T, capture string, control heldInputManifest, driver string) *heldInputManifest {
	t.Helper()
	if !filepath.IsAbs(capture) {
		t.Fatal("a control run requires absolute HELD_HEAD_CAPTURE with complete passing head evidence")
	}
	exit, err := os.ReadFile(filepath.Join(capture, "test-exit-code"))
	if err != nil || strings.TrimSpace(string(exit)) != "0" {
		t.Fatal("head evidence needs its externally recorded zero test-exit-code")
	}
	raw, err := os.ReadFile(filepath.Join(capture, "evidence.jsonl"))
	if err != nil {
		t.Fatal("missing head evidence")
	}
	seen := map[string]bool{}
	var head heldInputManifest
	terminal := false
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var row struct {
			Label, Action, Row, Verdict string
			Observed                    json.RawMessage
		}
		if json.Unmarshal([]byte(line), &row) != nil || row.Label != "head" || row.Action != "run" || row.Verdict != "PASS" || terminal || seen[row.Row] {
			t.Fatal("head evidence is incomplete, duplicated or not passing")
		}
		seen[row.Row] = true
		if row.Row == "inputs" {
			var observed struct {
				Manifest heldInputManifest `json:"manifest"`
				Driver   string            `json:"driver_sha256"`
			}
			if json.Unmarshal(row.Observed, &observed) != nil {
				t.Fatal("head inputs observation is not a manifest object")
			}
			head = observed.Manifest
			if observed.Driver != driver {
				t.Fatal("head and control must use identical driver bytes")
			}
		}
		terminal = row.Row == "summary"
	}
	if !terminal || len(seen) != len(heldRequiredRows())+1 {
		t.Fatal("head lacks the exact terminal held row set")
	}
	for _, row := range heldRequiredRows() {
		if !seen[row] {
			t.Fatal("head lacks required held row " + row)
		}
	}
	heldValidateControl(t, head, "head")
	if head.Candidate != control.Candidate || head.Effective != head.Candidate || head.Baseline != control.Baseline || head.Head != control.Head || head.Binaries["broker"].SHA256 == control.Binaries["broker"].SHA256 {
		t.Fatal("control is not a private mutation of this exact passing candidate")
	}
	return &head
}

// Use the test's own context, never a production/session database context.
func heldContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(t.Context(), 2*time.Minute)
}
