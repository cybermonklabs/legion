//go:build hotreadsprocess

package main

//ci:builds packages/envoy ./cmd/cipherd ./cmd/dispatch ./cmd/dev-oidc-issuer ./cmd/listener ./cmd/cipher ./cmd/cipher-helper ./internal/testnats/cmd/natsd ./cmd/natsprobe GOWORK=off pendingBuild builds and identifies the supplied actual-process executables
//ci:reads packages/envoy/** pendingSource hashes every module source input and pendingBuild archives the explicitly supplied baseline
//ci:reads packages/dispatch/e2e/** pendingSource binds the browser adapter and named proof row
//ci:reads packages/dispatch/web/** pendingSource binds the real web reader and pendingAssets identifies served output
//ci:reads packages/dispatch/package.json pendingSource binds the external browser command
//ci:reads packages/envoy-client/** pendingSource binds the installed client and Inbox consumer
//ci:reads packages/contracts/** pendingSource binds shared row contracts
//ci:reads docs/site/src/content/docs/broker/guides/** pendingSource binds the marked paging procedures
//ci:reads bun.lock pendingSource binds browser and client dependency versions
//ci:reads scripts/e2e/lib/** pendingSource binds the existing held-port stack helper
//ci:reads package.json pendingSource binds workspace dependency declarations

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/programfile"
)

// The build/run split and effective-source manifest match the reread and audit drivers.
// Nothing in run mode calls a compiler, including when a supplied executable is missing.
var pendingPrograms = []struct{ name, target string }{
	{"broker", "./cmd/cipherd"}, {"dev-oidc-issuer", "./cmd/dev-oidc-issuer"},
	{"dispatch", "./cmd/dispatch"}, {"listener", "./cmd/listener"},
	{"agent-secrets", "./cmd/cipher"}, {"agent-secrets-helper", "./cmd/cipher-helper"},
	{"natsd", "./internal/testnats/cmd/natsd"}, {"natsprobe", "./cmd/natsprobe"},
}

type pendingBinary struct {
	SHA256      string            `json:"sha256"`
	Command     []string          `json:"command"`
	Directory   string            `json:"directory"`
	Environment map[string]string `json:"environment"`
	Settings    map[string]string `json:"settings"`
}

type pendingManifest struct {
	Root            string                   `json:"source_root"`
	Parent          string                   `json:"source_parent_commit"`
	Baseline        string                   `json:"baseline"`
	Label           string                   `json:"label"`
	Overlay         string                   `json:"overlay,omitempty"`
	Candidate       string                   `json:"candidate_sha256"`
	Effective       string                   `json:"effective_sha256"`
	Files           map[string]string        `json:"source_files"`
	Binaries        map[string]pendingBinary `json:"binaries"`
	BaselineSource  string                   `json:"baseline_source"`
	ArchiveCommands [][]string               `json:"baseline_archive_commands"`
	MustFail        map[string][]string      `json:"must_fail"`
}

func pendingEnv(t *testing.T) []string {
	t.Helper()
	env := []string{"HOME=" + t.TempDir(), "LANG=C.UTF-8"}
	for _, name := range []string{"PATH", "TMPDIR", "GOCACHE", "GOMODCACHE", "GOTMPDIR", "GOTOOLCHAIN", "GOMAXPROCS", "PLAYWRIGHT_BROWSERS_PATH"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func pendingJSON(t testing.TB, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err == nil {
		err = os.WriteFile(path, append(raw, '\n'), 0o600)
	}
	if err != nil {
		t.Fatal("write private process JSON: ", err)
	}
}

func pendingReadJSON(t testing.TB, path string, value any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, value) != nil {
		t.Fatalf("unreadable process JSON %s", path)
	}
}

func pendingDigest(t testing.TB, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Retain every effective input digest, not just the files each control changes.
func pendingSource(t testing.TB, root, overlay string) (string, map[string]string) {
	t.Helper()
	replace := struct{ Replace map[string]string }{}
	if overlay != "" {
		pendingReadJSON(t, overlay, &replace)
		for from, to := range replace.Replace {
			rel, err := filepath.Rel(root, from)
			if err != nil || !slices.Contains([]string{
				"packages/envoy/internal/cipher/requests/machine_read.go",
				"packages/envoy/internal/dispatch/cipher/client.go",
			}, rel) || !filepath.IsAbs(to) {
				t.Fatal("pending overlay is outside the two declared causal boundaries")
			}
		}
	}
	cmd := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--",
		"packages/envoy", "packages/dispatch/e2e", "packages/dispatch/web", "packages/dispatch/package.json", "packages/envoy-client", "packages/contracts", "bun.lock", "go.work", "go.work.sum", "docs/site/src/content/docs/broker/guides", "scripts/e2e/lib", "package.json")
	cmd.Dir = root
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal("enumerate pending source inputs")
	}
	names := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	slices.Sort(names)
	h, files := sha256.New(), map[string]string{}
	for _, name := range names {
		if name == "" {
			continue
		}
		path := filepath.Join(root, name)
		if alternate, ok := replace.Replace[path]; ok {
			path = alternate
		}
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal("missing source input: ", name)
		}
		var sum string
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256([]byte(target))
			sum = hex.EncodeToString(digest[:])
		} else {
			sum = pendingDigest(t, path)
		}
		files[name] = sum
		_, _ = fmt.Fprintf(h, "%s\x00%s\x00", name, sum)
	}
	if len(files) == 0 {
		t.Fatal("empty pending source inventory")
	}
	return hex.EncodeToString(h.Sum(nil)), files
}

func pendingCopy(t testing.TB, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := programfile.Write(to, os.O_EXCL, 0o700, in); err != nil {
		t.Fatal("copy retained executable")
	}
}

func pendingBinaryInfo(t testing.TB, path, directory string, command []string) pendingBinary {
	t.Helper()
	built, err := buildinfo.ReadFile(path)
	if err != nil {
		t.Fatal("read actual Go build identity: ", err)
	}
	settings := map[string]string{"go_version": built.GoVersion, "path": built.Path}
	for _, setting := range built.Settings {
		settings[setting.Key] = setting.Value
	}
	return pendingBinary{SHA256: pendingDigest(t, path), Command: command, Directory: directory, Environment: map[string]string{"GOWORK": "off"}, Settings: settings}
}

// cmdtest.runBuild owns execution. Keep its exact argv (including its temporary
// output path) with the retained binary, rather than recording a shell recipe.
func pendingBuildArgv(output, overlay, target string, flags []string) []string {
	args := []string{"go", "build", "-buildvcs=false", "-o", output}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	args = append(args, flags...)
	return append(args, target)
}

func pendingBuild(t *testing.T, root, out, label, overlay, baselineDir string) pendingManifest {
	t.Helper()
	baseline := testbaseline.Commit(t)
	candidate, _ := pendingSource(t, root, "")
	effective, files := pendingSource(t, root, overlay)
	manifest := pendingManifest{Root: root, Parent: releaseGit(t, root, "rev-parse", "HEAD"), Baseline: baseline,
		Label: label, Overlay: overlay, Candidate: candidate, Effective: effective, Files: files,
		Binaries: map[string]pendingBinary{}, MustFail: pendingControlFailures(label)}
	bin := filepath.Join(out, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	// cmdtest owns overlay passing and the one build per exact command. Setenv is why
	// these opt-in tests stay serial. Children still receive a restricted environment.
	t.Setenv("ENVOY_TEST_GO_OVERLAY", overlay)
	for _, program := range pendingPrograms {
		flags := []string{"-trimpath", "-ldflags", "-X main.buildCommit=source-sha256-" + effective}
		env := append(pendingEnv(t), "GOWORK=off")
		built := cmdtest.BuildCommand(t, cmdtest.Command{Name: "pending-" + label + "-" + program.name,
			Dir: filepath.Join(root, "packages/envoy"), Target: program.target, Flags: flags, Env: env})
		to := filepath.Join(bin, program.name)
		pendingCopy(t, built, to)
		manifest.Binaries[program.name] = pendingBinaryInfo(t, to, filepath.Join(root, "packages/envoy"), pendingBuildArgv(built, overlay, program.target, flags))
	}
	t.Setenv("ENVOY_TEST_GO_OVERLAY", "")
	if baselineDir == "" {
		baselineDir = filepath.Join(out, "baseline-source")
		if err := os.MkdirAll(baselineDir, 0o700); err != nil {
			t.Fatal(err)
		}
		archiveRelease(t, root, baseline, baselineDir)
		module := filepath.Join(baselineDir, "packages/envoy")
		flags := []string{"-trimpath", "-ldflags", "-X main.buildCommit=" + baseline}
		built := cmdtest.BuildCommand(t, cmdtest.Command{Name: "pending-baseline", Dir: module,
			Target: "./cmd/cipherd", Flags: flags, Env: append(pendingEnv(t), "GOWORK=off")})
		pendingCopy(t, built, filepath.Join(bin, "baseline-broker"))
		manifest.BaselineSource = baselineDir
		manifest.ArchiveCommands = [][]string{{"git", "-C", root, "archive", baseline, "packages/envoy"}, {"tar", "-x", "-C", baselineDir}}
		manifest.Binaries["baseline-broker"] = pendingBinaryInfo(t, filepath.Join(bin, "baseline-broker"), module, pendingBuildArgv(built, "", "./cmd/cipherd", flags))
	} else {
		var head pendingManifest
		pendingReadJSON(t, filepath.Join(baselineDir, "manifest.json"), &head)
		pendingCopy(t, filepath.Join(baselineDir, "bin/baseline-broker"), filepath.Join(bin, "baseline-broker"))
		manifest.BaselineSource, manifest.ArchiveCommands = head.BaselineSource, head.ArchiveCommands
		manifest.Binaries["baseline-broker"] = head.Binaries["baseline-broker"]
	}
	// The driver links Client.Pending too. Build each control's driver from the SAME
	// overlay as Dispatch; running the head driver would miss the mixed-prefix mutant.
	args := []string{"test", "-tags=hotreadsprocess", "-c", "-o", filepath.Join(bin, "driver")}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	args = append(args, "./cmd/cipherd")
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Env = filepath.Join(root, "packages/envoy"), append(pendingEnv(t), "GOWORK=off")
	if err := cmd.Run(); err != nil {
		t.Fatal("build retained pending assertion driver failed (unjudged)")
	}
	manifest.Binaries["driver"] = pendingBinaryInfo(t, filepath.Join(bin, "driver"), cmd.Dir, cmd.Args)
	if after, _ := pendingSource(t, root, overlay); after != effective {
		t.Fatal("source changed during pending build")
	}
	pendingJSON(t, filepath.Join(out, "manifest.json"), manifest)
	return manifest
}

func pendingControlFailures(label string) map[string][]string {
	switch label {
	case "head":
		return nil
	case "truncated-continuation":
		return map[string][]string{"pending": {"go-client/251", "dispatch/v1", "dispatch/v2", "browser/fake/ids-urls", "browser/fake/needs-you", "browser/real/ids-urls", "browser/real/needs-you", "browser/envoy/credentialPending-inbox"}, "skew": {"new_new_new", "new_then_old_complete", "dispatch/new_new_new", "dispatch/new_then_old_complete", "later_failure", "dispatch/later_failure", "caller_cancellation"}}
	case "capped-legacy":
		return map[string][]string{"pending": {"browser/approval/100-151-current-once"}}
	case "appended-mixed-prefix":
		return map[string][]string{"skew": {"new_then_old_complete", "dispatch/new_then_old_complete"}}
	default:
		panic("unknown pending control label")
	}
}

func pendingBuildAll(t *testing.T, root, capture string) {
	head := filepath.Join(capture, "head")
	pendingBuild(t, root, head, "head", "", "")
	controls := []struct{ label, path, before, after string }{
		{"truncated-continuation", "internal/dispatch/cipher/client.go", "if after == \"\" {", "if after == \"\" || len(entries) >= 100 {"},
		{"capped-legacy", "internal/cipher/requests/machine_read.go", "return m.pendingRows(ctx, login, states, query, args, nil)", "rows, err := m.pendingRows(ctx, login, states, query, args, nil)\n\tif len(rows) > 100 { rows = rows[:100] }\n\treturn rows, err"},
		{"appended-mixed-prefix", "internal/dispatch/cipher/client.go", "return body, PendingTraversal{Rows: traversal.Rows + len(complete), Pages: traversal.Pages + 1}, nil", "all, err := json.Marshal(append(entries, complete...))\n\t\t\tif err != nil { return nil, traversal, err }\n\t\t\tanswer[\"pending\"] = all\n\t\t\tbody, err = json.Marshal(answer)\n\t\t\treturn body, PendingTraversal{Rows: traversal.Rows + len(complete), Pages: traversal.Pages + 1}, err"},
	}
	for _, control := range controls {
		dir := filepath.Join(capture, control.label)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		original := filepath.Join(root, "packages/envoy", control.path)
		raw, err := os.ReadFile(original)
		if err != nil || bytes.Count(raw, []byte(control.before)) != 1 {
			t.Fatalf("control %s did not match exact candidate once", control.label)
		}
		replacement := filepath.Join(dir, "control.go")
		if err := os.WriteFile(replacement, bytes.Replace(raw, []byte(control.before), []byte(control.after), 1), 0o600); err != nil {
			t.Fatal(err)
		}
		overlay := filepath.Join(dir, "overlay.json")
		pendingJSON(t, overlay, map[string]any{"Replace": map[string]string{original: replacement}})
		pendingBuild(t, root, dir, control.label, overlay, head)
	}
}

func pendingLoadInputs(t *testing.T, root, dir string) pendingManifest {
	t.Helper()
	if !filepath.IsAbs(dir) {
		t.Fatal("run-only mode requires absolute PENDING_INPUTS; it never builds missing inputs")
	}
	var manifest pendingManifest
	pendingReadJSON(t, filepath.Join(dir, "manifest.json"), &manifest)
	candidate, _ := pendingSource(t, root, "")
	effective, _ := pendingSource(t, root, manifest.Overlay)
	if manifest.Root != root || manifest.Candidate != candidate || manifest.Effective != effective || manifest.Baseline != testbaseline.Commit(t) || manifest.Label != os.Getenv("PENDING_LABEL") {
		t.Fatal("source/baseline/control identity differs from retained build manifest")
	}
	want := pendingControlFailures(manifest.Label)
	if !slices.Equal(manifest.MustFail["pending"], want["pending"]) || !slices.Equal(manifest.MustFail["skew"], want["skew"]) {
		t.Fatal("retained control expectations differ from the assertion driver")
	}
	for name, binary := range manifest.Binaries {
		path := filepath.Join(dir, "bin", name)
		info, err := os.Stat(path)
		if err != nil || info.Mode()&0o111 == 0 || pendingDigest(t, path) != binary.SHA256 {
			t.Fatalf("missing/mismatched supplied binary %s", name)
		}
	}
	for _, program := range pendingPrograms {
		if _, ok := manifest.Binaries[program.name]; !ok {
			t.Fatal("incomplete supplied binary manifest")
		}
	}
	for _, name := range []string{"baseline-broker", "driver"} {
		if _, ok := manifest.Binaries[name]; !ok {
			t.Fatal("incomplete baseline/driver manifest")
		}
	}
	driver, err := os.Executable()
	if err != nil || pendingDigest(t, driver) != manifest.Binaries["driver"].SHA256 {
		t.Fatal("run this input's retained bin/driver, not a different assertion executable")
	}
	return manifest
}

func pendingAssets(t *testing.T, directory string) map[string]string {
	t.Helper()
	root, err := filepath.EvalSymlinks(directory)
	if err != nil {
		t.Fatal("built Dispatch assets are required before process startup")
	}
	files := map[string]string{}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("non-regular served asset")
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(name)] = pendingDigest(t, path)
		return nil
	})
	if err != nil || len(files) == 0 {
		t.Fatal("cannot identify actual served web assets")
	}
	return files
}
