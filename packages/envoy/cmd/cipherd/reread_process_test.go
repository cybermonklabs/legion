//go:build rereadprocess

package main

// This opt-in driver uses wall-clock five-minute policy ticks. Run it outside an issue pod.
// It starts dev-broker.sh, not a second implementation of the broker stack.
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
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testbaseline"
)

// Even five sequential held reads spend at most half the real reread route's bound
// on control guards, leaving time for the original requests to finish after release.
const rereadBeforeReleaseGuard = wire.ReleaseDeadline / 10

var rereadPrograms = map[string]string{
	"broker": "cipherd", "dev-oidc-issuer": "dev-oidc-issuer", "dev-airlock-stands": "dev-proxy-stands",
	"agent-secrets": "cipher", "agent-secrets-helper": "cipher-helper", "agent-secrets-devrelay": "cipher-devrelay",
}

type rereadBinary struct {
	SHA256        string            `json:"sha256"`
	Flags         []string          `json:"flags"`
	BuildSettings map[string]string `json:"build_settings"`
}

type rereadInputs struct {
	SourceRoot   string                  `json:"source_root"`
	Head         string                  `json:"head"`
	Baseline     string                  `json:"baseline"`
	Overlay      string                  `json:"overlay,omitempty"`
	SourceSHA256 string                  `json:"source_sha256"`
	SourceFiles  map[string]string       `json:"source_files"`
	Binaries     map[string]rereadBinary `json:"binaries"`
}

type rereadEvidence struct {
	file     *os.File
	label    string
	seen     map[string]string
	expected []string
	order    int
}

func (e *rereadEvidence) row(t *testing.T, id, verdict string, observed any) {
	t.Helper()
	if _, duplicate := e.seen[id]; duplicate {
		t.Fatalf("duplicate reread evidence row %s", id)
	}
	e.seen[id] = verdict
	e.order++
	line, err := json.Marshal(map[string]any{"label": e.label, "row": id, "verdict": verdict,
		"order": e.order, "at": time.Now().UTC().Format(time.RFC3339Nano), "observed": observed})
	if err == nil {
		_, err = e.file.Write(append(line, '\n'))
	}
	if err == nil {
		err = e.file.Sync()
	}
	if err != nil {
		t.Fatalf("write reread evidence: %v", err)
	}
	if verdict != "PASS" {
		t.Errorf("%s: %s (see safe evidence)", verdict, id)
	}
}

func (e *rereadEvidence) judge(t *testing.T, id string, ok bool, observed any) {
	t.Helper()
	verdict := "PASS"
	if !ok {
		verdict = "FAIL"
	}
	e.row(t, id, verdict, observed)
}

func (e *rereadEvidence) finish(t *testing.T) {
	for _, id := range e.expected {
		if _, seen := e.seen[id]; !seen {
			e.row(t, id, "UNKNOWN", "prerequisite or earlier operation did not finish")
		}
	}
	counts := map[string]int{}
	for _, verdict := range e.seen {
		counts[verdict]++
	}
	if t.Failed() && counts["UNKNOWN"] == 0 && counts["FAIL"] == 0 {
		e.row(t, "driver", "UNKNOWN", "test or cleanup failed outside a required assertion")
		counts["UNKNOWN"]++
	}
	verdict := "PASS"
	if counts["UNKNOWN"] != 0 {
		verdict = "UNKNOWN"
	} else if counts["FAIL"] != 0 {
		verdict = "FAIL"
	}
	e.row(t, "summary", verdict, counts)
	_ = e.file.Close()
}

// TestCipherdRereadProcess is the same assertion driver for head and both causal controls.
// Build-only mode emits reusable input identities; run mode consumes those identities or builds
// the same six programs once through cmdtest. No mode changes a product timer or endpoint API.
func TestCipherdRereadProcess(t *testing.T) {
	// Serial: this row measures completion while a provider operation is held on the wall clock.
	capture, root := os.Getenv("REREAD_CAPTURE"), os.Getenv("REREAD_SOURCE_ROOT")
	if !filepath.IsAbs(capture) || !filepath.IsAbs(root) || !filepath.IsAbs(os.Getenv("TMPDIR")) {
		t.Fatal("REREAD_CAPTURE, REREAD_SOURCE_ROOT and TMPDIR must be absolute paths")
	}
	if err := os.MkdirAll(capture, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(capture, "evidence.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("create new evidence.jsonl: %v", err)
	}
	e := &rereadEvidence{file: file, label: os.Getenv("REREAD_LABEL"), seen: map[string]string{}, expected: []string{"inputs"}}
	defer e.finish(t)
	if e.label == "" {
		t.Fatal("REREAD_LABEL must name head or this control")
	}
	action := os.Getenv("REREAD_ACTION")
	if action != "build" && action != "run" {
		t.Fatal("REREAD_ACTION must be build or run")
	}
	if action == "run" {
		for _, stage := range []string{"list", "describe", "value"} {
			for _, property := range []string{"started", "sdk-reachable", "full-refresh-completed", "observation-no-store-read"} {
				e.expected = append(e.expected, stage+"/"+property)
			}
			for _, name := range rereadNames(stage) {
				for _, property := range []string{"gate-entered", "http-before-release", "http-complete", "obsolete-http-completed", "cached-retained"} {
					e.expected = append(e.expected, stage+"/"+name+"/"+property)
				}
				if stage == "describe" {
					e.expected = append(e.expected, stage+"/"+name+"/changed-answer-anchor")
				}
			}
		}
	}
	baseline := testbaseline.Commit(t)
	inputsDir := os.Getenv("REREAD_INPUTS")
	if inputsDir == "" {
		inputsDir = filepath.Join(capture, "inputs")
		rereadBuildInputs(t, root, inputsDir, baseline)
	} else if action == "build" {
		t.Fatal("build mode does not consume REREAD_INPUTS")
	}
	if !filepath.IsAbs(inputsDir) {
		t.Fatal("REREAD_INPUTS must be absolute")
	}
	var inputs rereadInputs
	rereadReadJSON(t, filepath.Join(inputsDir, "manifest.json"), &inputs)
	if inputs.SourceRoot != root || inputs.Baseline != baseline {
		t.Fatal("input source root or baseline differs from this run")
	}
	sum, sources := rereadSource(t, root, inputs.Overlay)
	if sum != inputs.SourceSHA256 {
		t.Fatal("consumed source differs from the binary build manifest")
	}
	for name := range rereadPrograms {
		binary := filepath.Join(inputsDir, "bin", name)
		info, err := os.Stat(binary)
		if err != nil || info.Mode()&0o111 == 0 || rereadDigest(t, binary) != inputs.Binaries[name].SHA256 {
			t.Fatalf("missing or mismatched prebuilt executable %s", name)
		}
	}
	driver, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e.row(t, "inputs", "PASS", map[string]any{"source_root": root, "head": inputs.Head, "baseline": baseline,
		"source_sha256": sum, "sources": sources, "binaries": inputs.Binaries, "driver_sha256": rereadDigest(t, driver),
		"scheduler":   "cmd/cipherd/main.go policyRefresh -> loadFirstPolicy -> policy.NewCurrent; Current.NewCurrentOn calls Refresh synchronously before ticks.Next; no leased-loader scheduled entry",
		"observation": "api.readSettings uses Machine.Policy.Get().Secrets/JudgeSeconds; policy.NewUnservableSecrets uses Current.Get().Refused"})
	if action == "build" {
		t.Logf("REREAD_INPUTS=%s", inputsDir)
		return
	}
	if os.Getenv("DEV_BROKER_POSTGRES_URL") == "" {
		t.Fatal("run requires DEV_BROKER_POSTGRES_URL naming a disposable real PostgreSQL server with CREATEDB")
	}
	for _, stage := range []string{"list", "describe", "value"} {
		t.Run(stage, func(t *testing.T) { rereadProcessStage(t, root, inputsDir, stage, e) })
	}
}

func rereadBuildInputs(t *testing.T, root, out, baseline string) {
	t.Helper()
	overlay := os.Getenv("ENVOY_TEST_GO_OVERLAY")
	sum, sources := rereadSource(t, root, overlay)
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = root
	head, err := cmd.Output()
	if err != nil {
		t.Fatal("cannot read source HEAD")
	}
	manifest := rereadInputs{SourceRoot: root, Head: strings.TrimSpace(string(head)), Baseline: baseline,
		Overlay: overlay, SourceSHA256: sum, SourceFiles: sources, Binaries: map[string]rereadBinary{}}
	if err := os.MkdirAll(filepath.Join(out, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(rereadPrograms)) {
		flags := []string{"-trimpath", "-buildvcs=false"}
		binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "reread-" + name, Dir: filepath.Join(root, "packages/envoy"),
			Target: "./cmd/" + rereadPrograms[name], Flags: flags, Env: append(rereadChildEnv(t), "GOWORK=off")})
		destination := filepath.Join(out, "bin", name)
		rereadCopy(t, binary, destination)
		built, err := buildinfo.ReadFile(destination)
		if err != nil || built.Path != "github.com/sjawhar/envoy/cmd/"+rereadPrograms[name] {
			t.Fatalf("not the requested built command %s", name)
		}
		settings := map[string]string{"go_version": built.GoVersion, "command": built.Path, "GOFLAGS": os.Getenv("GOFLAGS")}
		for _, setting := range built.Settings {
			settings[setting.Key] = setting.Value
		}
		manifest.Binaries[name] = rereadBinary{SHA256: rereadDigest(t, destination), Flags: append([]string{"GOWORK=off"}, flags...), BuildSettings: settings}
	}
	if after, _ := rereadSource(t, root, overlay); after != sum {
		t.Fatal("source changed while building inputs")
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "manifest.json"), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Hash the module's complete tracked and nonignored input tree, substituting the actual Go
// overlay bytes. The manifest shape follows audit-check.sh's source/binary digest contract.
func rereadSource(t *testing.T, root, overlay string) (string, map[string]string) {
	t.Helper()
	replacements := struct{ Replace map[string]string }{}
	if overlay != "" {
		if !filepath.IsAbs(overlay) {
			t.Fatal("overlay must be absolute")
		}
		rereadReadJSON(t, overlay, &replacements)
		for original, replacement := range replacements.Replace {
			if original != filepath.Join(root, "packages/envoy/internal/cipher/policy/current.go") || !filepath.IsAbs(replacement) {
				t.Fatal("reread controls may overlay only policy/current.go, from an absolute scratch file")
			}
		}
	}
	cmd := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "packages/envoy")
	cmd.Dir = root
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal("cannot enumerate module source inputs")
	}
	names := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	slices.Sort(names)
	hash := sha256.New()
	critical := map[string]string{}
	for _, name := range names {
		if name == "" {
			continue
		}
		path := filepath.Join(root, name)
		if replacement, ok := replacements.Replace[path]; ok {
			path = replacement
		}
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatalf("source input %s unavailable", name)
		}
		var digest string
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(target))
			digest = hex.EncodeToString(sum[:])
		} else {
			digest = rereadDigest(t, path)
		}
		_, _ = fmt.Fprintf(hash, "%s\x00%s\x00", name, digest)
		if name == "packages/envoy/go.mod" || name == "packages/envoy/go.sum" ||
			strings.HasPrefix(name, "packages/envoy/cmd/cipherd/") && !strings.HasSuffix(name, "_test.go") ||
			strings.HasPrefix(name, "packages/envoy/internal/cipher/policy/") && !strings.HasSuffix(name, "_test.go") ||
			strings.HasPrefix(name, "packages/envoy/scripts/lib/") || name == "packages/envoy/scripts/dev-broker.sh" ||
			name == "packages/envoy/internal/cipher/secretstore/aws/store.go" || name == "packages/envoy/internal/clock/ticker.go" {
			critical[name] = digest
		}
	}
	if len(critical) == 0 {
		t.Fatal("source inventory is empty")
	}
	return hex.EncodeToString(hash.Sum(nil)), critical
}

func rereadDigest(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open digest input %s: %v", path, err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func rereadCopy(t *testing.T, from, to string) {
	t.Helper()
	source, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(target, source)
	closeErr := target.Close()
	if copyErr != nil || closeErr != nil {
		t.Fatal("copy built executable failed")
	}
}

func rereadReadJSON(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, into) != nil {
		t.Fatalf("unreadable JSON input %s", path)
	}
}

// Match dev-stack.sh's isolated-child contract, including a HOME of this test's own. No
// credential, cloud endpoint, proxy, production BROKER_* or session database setting is inherited.
func rereadChildEnv(t *testing.T) []string {
	t.Helper()
	env := []string{"HOME=" + t.TempDir(), "LANG=C.UTF-8"}
	for _, name := range []string{"PATH", "TMPDIR", "GOCACHE", "GOMODCACHE", "GOTMPDIR", "GOTOOLCHAIN", "GOMAXPROCS", "GOFLAGS"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func rereadNames(stage string) []string {
	names := []string{"SERVED", "ABSENT", "REFUSED"}
	if stage == "value" {
		names = append(names, "TYPE_SERVED", "TYPE_REFUSED")
	}
	return names
}

func rereadFixture(name, guidance, secretType, value string) awstest.LocalSecret {
	s := awstest.Judged(awstest.Secret("REREAD_"+name, "ada@example.com", policy.TierHuman, value), 60, guidance)
	if secretType != "" {
		s.Tags[policy.TagType] = secretType
	}
	return s
}

type rereadWire struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	Bytes       int    `json:"bytes"`
	SHA256      string `json:"body_sha256"`
	Name        string `json:"name"`
	Served      bool   `json:"served"`
	Reason      string `json:"reason,omitempty"`
	Type        string `json:"type,omitempty"`
	Complete    bool   `json:"complete"`
	Ended       string `json:"ended,omitempty"`
}

type rereadExpectation struct {
	Served                 bool
	Reason, Type, Guidance string
}

func (want rereadExpectation) matches(got rereadWire, name string) bool {
	return got.Complete && got.Status == http.StatusOK && got.Name == "REREAD_"+name &&
		got.Served == want.Served && got.Reason == want.Reason && got.Type == want.Type
}

type rereadHeld struct {
	name  string
	gate  *awstest.ReadGate
	entry awstest.ReadEvent
	err   error
}

type rereadAttempt struct {
	held   rereadHeld
	want   rereadExpectation
	answer <-chan rereadWire
	got    rereadWire
	before bool
}

func rereadProcessStage(t *testing.T, root, inputs, stage string, e *rereadEvidence) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 14*time.Minute)
	defer cancel()
	names := rereadNames(stage)
	local := awstest.NewLocal()
	valid := policytest.TypeValue(policy.TypeGoogleLogin)
	for _, name := range names {
		secretType := ""
		if stage == "value" {
			secretType = policy.TypeGoogleLogin
		}
		local.Put(rereadFixture(name, "boot", secretType, valid))
	}
	local.Put(rereadFixture("AUTH", "authentication", "", "synthetic"))
	stand, err := awstest.NewReadStand(local)
	if err != nil {
		t.Fatal("start loopback AWS stand failed")
	}
	t.Cleanup(stand.Close)
	t.Cleanup(func() { // Only the stand's value-free operation events are captured.
		file, err := os.OpenFile(filepath.Join(os.Getenv("REREAD_CAPTURE"), stage+"-provider.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			t.Error(err)
			return
		}
		if err := json.NewEncoder(file).Encode(stand.Events()); err != nil {
			t.Error(err)
		}
		_ = file.Close()
	})
	stack, exports := rereadStartStack(t, ctx, root, inputs, stand.URL())
	base := exports["AGENT_SECRETS_URL"]
	key := proofKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	enroll := exec.CommandContext(ctx, filepath.Join(inputs, "bin/dev-airlock-stands"), "enroll-pod",
		"--url", base, "--service", exports["DEV_BROKER_SERVICE"], "--token-file", filepath.Join(exports["DEV_BROKER_DIR"], "registrar-token"),
		"--pod-token-file", filepath.Join(exports["DEV_BROKER_DIR"], "pod-token"), "--pod-uid", exports["DEV_BROKER_POD_UID"], "--thumbprint", thumbprint)
	enroll.Env = rereadChildEnv(t)
	raw, err := enroll.Output()
	if err != nil {
		t.Fatal("authentic local-issuer service login/pod enrollment failed (unjudged)")
	}
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	if json.Unmarshal(raw, &enrolled) != nil || enrolled.EnrollmentID == "" {
		t.Fatal("enrollment returned no identity")
	}
	session := pod{key: key, enrollmentID: enrolled.EnrollmentID}
	call := func(name string) rereadWire { return rereadHTTP(ctx, base, session, name) }
	if got := call("AUTH"); !(rereadExpectation{Served: true}).matches(got, "AUTH") {
		t.Fatal("authenticated preread did not complete HTTP 200")
	}
	e.row(t, stage+"/started", "PASS", map[string]any{"harness": "scripts/dev-broker.sh", "pid": exports["DEV_BROKER_PID"],
		"command": filepath.Join(exports["DEV_BROKER_DIR"], "bin/broker"), "binary_sha256": rereadDigest(t, filepath.Join(exports["DEV_BROKER_DIR"], "bin/broker")),
		"health_status": 200, "store": "aws-secrets-manager", "stand": stand.URL(), "prefix": testSecretsPrefix, "stack_pid": stack.Cmd.Process.Pid})

	// Exercise all three SDK operations before using any operation as a proof gate. A changed
	// typed probe forces DescribeSecret and GetSecretValue; boot already used ListSecrets.
	probe := rereadFixture("PROBE", "reachability", policy.TypeGoogleLogin, valid)
	local.Put(probe)
	if got := call("PROBE"); !(rereadExpectation{Served: true, Type: policy.TypeGoogleLogin}).matches(got, "PROBE") {
		t.Fatal("SDK reachability probe did not complete")
	}
	seen := map[awstest.ReadOperation]bool{}
	for _, event := range stand.Events() {
		if event.Phase == "completed" && event.Outcome == "written" && event.Status == 200 {
			seen[event.Operation] = true
		}
	}
	if !seen[awstest.ListSecrets] || !seen[awstest.DescribeSecret] || !seen[awstest.GetSecretValue] {
		t.Fatal("actual cipherd SDK did not reach all three stand operations")
	}
	e.row(t, stage+"/sdk-reachable", "PASS", seen)

	operation := map[string]awstest.ReadOperation{"list": awstest.ListSecrets, "describe": awstest.DescribeSecret, "value": awstest.GetSecretValue}[stage]
	gates := map[string]*awstest.ReadGate{}
	for _, name := range names {
		if stage == "describe" {
			local.Put(rereadFixture(name, "anchor", "", valid))
			got := call(name)
			if !(rereadExpectation{Served: true}).matches(got, name) {
				t.Fatal("changed-answer anchor preread failed")
			}
			cached, _ := rereadCachedObservation(t, ctx, base, exports["DEV_BROKER_METRICS_URL"])
			if cached.JudgeKeys["REREAD_"+name].Guidance != "anchor" {
				t.Fatal("preread did not change the cached boot answer")
			}
			e.row(t, stage+"/"+name+"/changed-answer-anchor", "PASS", map[string]any{"response": got,
				"guidance_before": "boot", "cached_guidance_after": "anchor", "list_lag": "5m0s",
				"source": "aws.Store.ListLag -> awsListLag; Current.reread records a recent anchor only when answers differs"})
		}
		if stage == "value" {
			value := valid + "\n"
			if name == "SERVED" || name == "ABSENT" {
				value = "malformed-synthetic-value"
			}
			if name == "TYPE_SERVED" {
				value = policytest.TypeValue(policy.TypeAzureLogin)
			}
			local.Put(rereadFixture(name, "wire-old", policy.TypeGoogleLogin, value))
		}
		if stage != "list" {
			target := policytest.ID("REREAD_" + name)
			if stage == "value" {
				target = awstest.ARN(target)
			}
			gates[name], err = stand.Arm(operation, target)
			if err != nil {
				t.Fatal(err)
			}
			defer gates[name].Release()
		}
	}
	full, err := stand.Arm(awstest.ListSecrets, testSecretsPrefix)
	if err != nil {
		t.Fatal(err)
	}
	defer full.Release()
	fullEntry, err := full.WaitEntered(ctx)
	if err != nil || fullEntry.Status != 200 {
		t.Fatal("next real scheduled full ListSecrets did not enter successfully")
	}
	// No HTTP call initiates a full load. Boot/catch-up finished before the harness's ready
	// banner; this List is NewCurrentOn's actual scheduled Refresh. The following List cannot
	// enter until that same goroutine's previous Refresh, including readValues, returned.
	barrier, err := stand.Arm(awstest.ListSecrets, testSecretsPrefix)
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Release()
	entered := make(chan rereadHeld, len(names))
	if stage == "list" {
		for _, name := range names {
			gates[name] = full
			entered <- rereadHeld{name: name, gate: full, entry: fullEntry}
		}
	} else {
		for name, gate := range gates {
			go func() {
				entry, err := gate.WaitEntered(ctx)
				entered <- rereadHeld{name: name, gate: gate, entry: entry, err: err}
			}()
		}
		full.Release()
	}
	wants := map[string]rereadExpectation{}
	var attempts []*rereadAttempt
	checkBeforeRelease := func(attempt *rereadAttempt, timer <-chan time.Time, expired *bool) {
		if !*expired {
			select {
			case attempt.got = <-attempt.answer:
				attempt.before = true
			case <-timer:
				*expired = true
			case <-ctx.Done():
				t.Fatal("stage ended before reread completion could be judged")
			}
		}
		if !attempt.before {
			select {
			case attempt.got = <-attempt.answer:
				attempt.before = true
			default:
			}
		}
		stillHeld := true
		select {
		case <-attempt.held.gate.Done():
			stillHeld = false
		default:
		}
		verdict := "PASS"
		if !attempt.before && stillHeld {
			verdict = "FAIL"
		} else if !attempt.before || !stillHeld || !attempt.want.matches(attempt.got, attempt.held.name) {
			verdict = "UNKNOWN"
		}
		e.row(t, stage+"/"+attempt.held.name+"/http-before-release", verdict, map[string]any{
			"gate_sequence": attempt.held.entry.Sequence, "gate_still_held": stillHeld, "response": attempt.got,
			"guard": rereadBeforeReleaseGuard.String(), "completed_before_release": attempt.before})
	}
	for range names {
		var held rereadHeld
		select {
		case held = <-entered:
		case <-ctx.Done():
			t.Fatal("full refresh did not reach all required provider gates")
		}
		id := stage + "/" + held.name
		if held.err != nil || held.entry.Status != 200 {
			t.Fatal("required full-refresh gate was not reached successfully")
		}
		e.row(t, id+"/gate-entered", "PASS", held.entry)
		want := rereadExpectation{Served: true, Guidance: "new"}
		secretType, value := "", valid
		if stage == "value" {
			secretType, value = policy.TypeGoogleLogin, valid+"\n\n"
			want.Type = secretType
		}
		switch held.name {
		case "ABSENT":
			local.Delete(policytest.ID("REREAD_" + held.name))
			want = rereadExpectation{Reason: policy.ReasonAbsent}
		case "REFUSED":
			changed := rereadFixture(held.name, "new", secretType, "malformed-synthetic-value-new")
			want = rereadExpectation{Reason: policy.ReasonValueMalformed}
			if stage != "value" {
				changed.Tags[policy.TagTier] = "invalid"
				want.Reason = policy.ReasonTierTagMalformed
			}
			local.Put(changed)
		case "TYPE_SERVED":
			// Same value version, different type: the obsolete decoder refuses these bytes as
			// google-login; the reread must serve them as azure-login without that old refusal.
			local.Put(rereadFixture(held.name, "new", policy.TypeAzureLogin, policytest.TypeValue(policy.TypeAzureLogin)))
			want.Type = policy.TypeAzureLogin
		case "TYPE_REFUSED":
			// Same value version, different type in the other direction: an obsolete successful
			// google-login decode must not clear the azure-login refusal of these bytes.
			local.Put(rereadFixture(held.name, "new", policy.TypeAzureLogin, valid+"\n"))
			want = rereadExpectation{Reason: policy.ReasonValueMalformed}
		default:
			local.Put(rereadFixture(held.name, "new", secretType, value))
		}
		wants[held.name] = want
		answer := make(chan rereadWire, 1)
		go func() { answer <- call(held.name) }()
		attempt := &rereadAttempt{held: held, want: want, answer: answer}
		attempts = append(attempts, attempt)
		if stage != "list" {
			timer := time.NewTimer(rereadBeforeReleaseGuard)
			expired := false
			checkBeforeRelease(attempt, timer.C, &expired)
			timer.Stop()
			held.gate.Release()
		}
	}
	if stage == "list" {
		// All three requests start before the one shared listing is released. One common
		// guard prevents a lock control's first request from spending the later ones' bounds.
		timer := time.NewTimer(rereadBeforeReleaseGuard)
		expired := false
		for _, attempt := range attempts {
			checkBeforeRelease(attempt, timer.C, &expired)
		}
		timer.Stop()
	}
	full.Release()
	for _, attempt := range attempts {
		if !attempt.before {
			// Do not cancel at the observation guard: the lock control must still complete
			// the original authenticated HTTP call after all the full-load gates open.
			select {
			case attempt.got = <-attempt.answer:
			case <-ctx.Done():
				t.Fatal("released reread never completed")
			}
		}
		e.judge(t, stage+"/"+attempt.held.name+"/http-complete", attempt.want.matches(attempt.got, attempt.held.name), attempt.got)
	}
	for _, attempt := range attempts {
		select {
		case <-attempt.held.gate.Done():
		case <-ctx.Done():
			t.Fatal("obsolete provider HTTP did not complete")
		}
	}
	completions := stand.Events()
	for _, attempt := range attempts {
		var completed awstest.ReadEvent
		for _, event := range completions {
			if event.Sequence == attempt.held.entry.Sequence && event.Phase == "completed" {
				completed = event
				break
			}
		}
		e.judge(t, stage+"/"+attempt.held.name+"/obsolete-http-completed", completed.Outcome == "written" && completed.Status == 200, completed)
	}
	barrierEntry, err := barrier.WaitEntered(ctx)
	if err != nil || barrierEntry.Status != 200 {
		t.Fatal("next scheduled List did not establish full Refresh completion")
	}
	if len(recordsWith(stack.Output.String(), policy.LoadFailedMessage, nil)) != 0 {
		e.row(t, stage+"/full-refresh-completed", "UNKNOWN", "a scheduled full refresh failed; its next tick is not successful obsolete-work proof")
		return
	}
	e.row(t, stage+"/full-refresh-completed", "PASS", map[string]any{"previous_list_sequence": fullEntry.Sequence, "next_list_held": barrierEntry,
		"source": "policy/current.go NewCurrentOn: Refresh -> cancel -> ticks.Next -> next tick; Refresh includes readValues"})
	beforeEvents := len(stand.Events())
	settings, refusals := rereadCachedObservation(t, ctx, base, exports["DEV_BROKER_METRICS_URL"])
	for _, name := range names {
		want := wants[name]
		key, served := settings.JudgeKeys["REREAD_"+name]
		refused := refusals[policytest.ID("REREAD_"+name)]
		ok := served == want.Served && refused == want.Reason
		if want.Reason == policy.ReasonAbsent {
			ok = !served && refused == ""
		}
		if want.Served {
			ok = ok && key.Seconds == 60 && key.Guidance == want.Guidance
		}
		e.judge(t, stage+"/"+name+"/cached-retained", ok, map[string]any{"expected": want, "cached_judge_key": key, "served": served, "refusal": refused,
			"completion_barrier_sequence": barrierEntry.Sequence})
	}
	afterEvents := len(stand.Events())
	e.judge(t, stage+"/observation-no-store-read", afterEvents == beforeEvents, map[string]any{"provider_events_before": beforeEvents, "provider_events_after": afterEvents,
		"surfaces": []string{"GET /v1/settings judge_keys", "GET /metrics broker_unservable_secrets"}, "next_full_listing_still_held": true})
}

func rereadHTTP(ctx context.Context, base string, session pod, name string) rereadWire {
	url := base + "/v1/secrets/REREAD_" + name + "/reread"
	status, headers, raw, err := sendSessionReread(ctx, url, session.enrollmentID, session.key)
	got := rereadWire{Status: status, ContentType: headers.Get("Content-Type"), Bytes: len(raw)}
	if err != nil {
		got.Ended = "transport-or-body"
		return got
	}
	var body struct {
		Name   string `json:"name"`
		Served bool   `json:"served"`
		Reason string `json:"reason"`
		Type   string `json:"type"`
	}
	if json.Unmarshal(raw, &body) != nil {
		got.Ended = "json"
		return got
	}
	sum := sha256.Sum256(raw)
	got.SHA256, got.Name, got.Served, got.Reason, got.Type, got.Complete = hex.EncodeToString(sum[:]), body.Name, body.Served, body.Reason, body.Type, true
	return got
}

type rereadSettings struct {
	Store     string `json:"store"`
	Prefix    string `json:"secrets_prefix"`
	JudgeKeys map[string]struct {
		Seconds  int    `json:"seconds"`
		Guidance string `json:"guidance"`
	} `json:"judge_keys"`
}

func rereadCachedObservation(t *testing.T, ctx context.Context, base, metrics string) (rereadSettings, map[string]string) {
	t.Helper()
	get := func(url string) []byte {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal("cached observation transport failed")
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != 200 {
			t.Fatal("cached observation did not complete HTTP 200")
		}
		return raw
	}
	var settings rereadSettings
	if json.Unmarshal(get(base+"/v1/settings"), &settings) != nil || settings.Store != "aws-secrets-manager" || settings.Prefix != testSecretsPrefix {
		t.Fatal("cached settings store identity mismatch")
	}
	refusals := map[string]string{}
	for line := range strings.Lines(string(get(metrics))) {
		if !strings.HasPrefix(line, "broker_unservable_secrets{") {
			continue
		}
		for _, name := range []string{"SERVED", "ABSENT", "REFUSED", "TYPE_SERVED", "TYPE_REFUSED"} {
			id := policytest.ID("REREAD_" + name)
			if !strings.Contains(line, "secret="+strconv.Quote(id)) {
				continue
			}
			_, rest, found := strings.Cut(line, `reason="`)
			if !found {
				t.Fatal("refusal sample has no reason")
			}
			reason, _, found := strings.Cut(rest, `"`)
			if !found || !strings.HasSuffix(strings.TrimSpace(line), " 1") {
				t.Fatal("invalid refusal sample")
			}
			refusals[id] = reason
		}
	}
	return settings, refusals
}

func rereadStartStack(t *testing.T, ctx context.Context, root, inputs, endpoint string) (*cmdtest.Process, map[string]string) {
	t.Helper()
	scripts := filepath.Join(root, "packages/envoy/scripts")
	work := t.TempDir()
	cmd := exec.Command("bash", filepath.Join(scripts, "dev-broker.sh"))
	cmd.Dir = filepath.Join(root, "packages/envoy")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(rereadChildEnv(t), "TMPDIR="+work, "DEV_BROKER_POSTGRES_URL="+os.Getenv("DEV_BROKER_POSTGRES_URL"),
		"DEV_BROKER_BINARIES="+filepath.Join(inputs, "bin"), "DEV_BROKER_AWS_STAND_URL="+endpoint)
	stack := cmdtest.Start(t, "dev-broker reread stack", cmd)
	t.Cleanup(func() {
		select {
		case <-stack.Exited:
			return
		default:
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-stack.Exited:
		case <-time.After(stopGrace):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-stack.Exited
		}
	})
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	exports := map[string]string{}
	for {
		text := stack.Output.String()
		if strings.Contains(text, "dev-broker: ready.\n") && strings.Contains(text, "  stand-in files:") {
			for line := range strings.Lines(text) {
				if entry, ok := strings.CutPrefix(strings.TrimSpace(line), "export "); ok {
					if name, value, ok := strings.Cut(strings.TrimSpace(entry), "="); ok {
						exports[name] = value
					}
				}
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("development harness startup did not complete (unjudged)")
		case <-stack.Exited:
			t.Fatal("development harness exited before ready (unjudged)")
		case <-tick.C:
		}
	}
	for _, name := range []string{"AGENT_SECRETS_URL", "DEV_BROKER_DIR", "DEV_BROKER_METRICS_URL", "DEV_BROKER_POD_UID", "DEV_BROKER_SERVICE", "DEV_BROKER_PID"} {
		if exports[name] == "" {
			t.Fatalf("development harness did not export %s", name)
		}
	}
	// Reuse check-stack.sh's complete-JSON log reader rather than a second broker-log parser.
	read := exec.CommandContext(ctx, "bash", "-c", `. "$1/lib/check-stack.sh"; log_records 'broker listening' "$2/broker.log"`, "reread-log", scripts, exports["DEV_BROKER_DIR"])
	read.Env = rereadChildEnv(t)
	listening, err := read.Output()
	var records []struct {
		Addr string `json:"addr"`
	}
	if err != nil || json.Unmarshal(listening, &records) != nil || len(records) != 1 || records[0].Addr == "" {
		t.Fatal("check-stack could not identify this broker's actual listener")
	}
	pid, err := strconv.Atoi(exports["DEV_BROKER_PID"])
	if err != nil {
		t.Fatal("invalid child broker pid")
	}
	command, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || string(command) != filepath.Join(exports["DEV_BROKER_DIR"], "bin/broker")+"\x00" {
		t.Fatal("actual child command identity mismatch")
	}
	if rereadDigest(t, filepath.Join(exports["DEV_BROKER_DIR"], "bin/broker")) != rereadDigest(t, filepath.Join(inputs, "bin/broker")) {
		t.Fatal("harness did not execute supplied broker bytes")
	}
	environment, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		t.Fatal("cannot verify child store/environment identity")
	}
	values := map[string]string{}
	for _, entry := range strings.Split(string(environment), "\x00") {
		if k, v, ok := strings.Cut(entry, "="); ok {
			values[k] = v
		}
	}
	for k, want := range map[string]string{"AWS_ENDPOINT_URL_SECRETS_MANAGER": endpoint, "AWS_ENDPOINT_URL_STS": endpoint, "AWS_ENDPOINT_URL_KMS": endpoint,
		"AWS_ACCESS_KEY_ID": "AKIAEXAMPLEKEY", "AWS_SECRET_ACCESS_KEY": "not-a-secret", "AWS_EC2_METADATA_DISABLED": "true", "AWS_REGION": "us-east-1",
		"BROKER_SECRETS_STORE": "aws-secrets-manager", "BROKER_SECRETS_KMS_KEY_ARN": awstest.KeyARN, "BROKER_SECRETS_PREFIX": testSecretsPrefix} {
		if values[k] != want {
			t.Fatalf("child environment identity mismatch for %s", k)
		}
	}
	for k, v := range values {
		if strings.HasPrefix(k, "BROKER_AIRLOCK_TEST_") && v != "" ||
			(slices.Contains([]string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_SESSION_TOKEN", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"}, k) && v != "") {
			t.Fatalf("forbidden child fallback setting %s", k)
		}
	}
	for _, k := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		raw, err := os.ReadFile(values[k])
		if err != nil || len(raw) != 0 {
			t.Fatalf("child %s is not an empty isolated file", k)
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, exports["AGENT_SECRETS_URL"]+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	health, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal("actual broker health request failed")
	}
	_, readErr := io.Copy(io.Discard, health.Body)
	_ = health.Body.Close()
	if readErr != nil || health.StatusCode != 200 {
		t.Fatal("actual broker health did not complete 200")
	}
	return stack, exports
}
