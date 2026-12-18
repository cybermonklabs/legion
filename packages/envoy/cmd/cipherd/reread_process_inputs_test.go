//go:build rereadprocess

package main

import (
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

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/programfile"
)

const rereadMutationTarget = "packages/envoy/internal/cipher/policy/current.go"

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
	Label        string                  `json:"label"`
	SourceRoot   string                  `json:"source_root"`
	Head         string                  `json:"head"`
	Baseline     string                  `json:"baseline"`
	Candidate    string                  `json:"candidate_source_sha256"`
	Effective    string                  `json:"effective_source_sha256"`
	SourceFiles  map[string]string       `json:"source_files"`
	Overlay      map[string]string       `json:"overlay"`
	Binaries     map[string]rereadBinary `json:"binaries"`
	DriverSHA256 string                  `json:"driver_sha256"`
	MustFail     []string                `json:"must_fail"`
	MustPass     []string                `json:"must_pass"`
}

func rereadBuildInputs(t *testing.T, root, out, baseline, label string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(out, "bin"), 0o700); err != nil {
		t.Fatal("cannot create private reread inputs")
	}
	candidate, _ := rereadSource(t, root, nil)
	overlay := rereadMutation(t, root, out, label)
	rereadWriteJSON(t, filepath.Join(out, "overlay.json"), map[string]any{"Replace": overlay})
	effective, sources := rereadSource(t, root, overlay)
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = root
	head, err := cmd.Output()
	if err != nil {
		t.Fatal("cannot read candidate HEAD")
	}
	driver, err := os.Executable()
	if err != nil {
		t.Fatal("cannot identify reread driver")
	}
	fails, passes := rereadControlRows(label)
	manifest := rereadInputs{Label: label, SourceRoot: root, Head: strings.TrimSpace(string(head)), Baseline: baseline,
		Candidate: candidate, Effective: effective, SourceFiles: sources, Overlay: overlay,
		Binaries: map[string]rereadBinary{}, DriverSHA256: rereadDigest(t, driver), MustFail: fails, MustPass: passes}
	for _, name := range slices.Sorted(maps.Keys(rereadPrograms)) {
		// An explicit private overlay, even for head, overrides any GOFLAGS overlay.
		flags := []string{"-trimpath", "-buildvcs=false", "-overlay", filepath.Join(out, "overlay.json")}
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
	if after, _ := rereadSource(t, root, nil); after != candidate {
		t.Fatal("candidate source changed while building inputs")
	}
	if after, _ := rereadSource(t, root, overlay); after != effective {
		t.Fatal("effective source changed while building inputs")
	}
	rereadWriteJSON(t, filepath.Join(out, "manifest.json"), manifest)
}

// Keep the two causal mutations identical to the process controls: one shared
// writer mutex, or removal of only the two newer-observation protections.
// Every anchor must occur exactly once in this candidate, not at a fixed old hash.
func rereadMutation(t *testing.T, root, out, label string) map[string]string {
	t.Helper()
	if label == "head" {
		return map[string]string{}
	}
	original := filepath.Join(root, rereadMutationTarget)
	raw, err := os.ReadFile(original)
	if err != nil {
		t.Fatal("cannot read candidate mutation input")
	}
	source := string(raw)
	once := func(before, after string) {
		if strings.Count(source, before) != 1 {
			t.Fatal("UNKNOWN: exact-candidate control anchor missing or ambiguous for " + label)
		}
		source = strings.Replace(source, before, after, 1)
	}
	switch label {
	case "writer-lock":
		once("\t\"sync/atomic\"", "\t\"sync\"\n\t\"sync/atomic\"")
		once("type Current struct {\n", "type Current struct {\n\twriter sync.Mutex\n")
		for _, signature := range []string{
			"func (c *Current) Refresh(ctx context.Context) error {\n",
			"func (c *Current) RefreshOne(ctx context.Context, name string) (Lookup, error) {\n",
		} {
			once(signature, signature+"\tc.writer.Lock()\n\tdefer c.writer.Unlock()\n")
		}
	case "obsolete-metadata":
		once("\t\tfor name, read := range described {\n\t\t\tif before.observations[name].ticket > read.fence.ticket {\n\t\t\t\tcontinue\n\t\t\t}\n",
			"\t\tfor name, read := range described {\n")
		once("\t\tfor name, observed := range before.observations {\n\t\t\tif observed.ticket > described[name].fence.ticket &&\n\t\t\t\t(observed.ticket > ticket || now.Sub(observed.at) <= lag) {\n\t\t\t\tput(name, lookupIn(before.base, name, c.storeID(name)))\n\t\t\t}\n\t\t}\n", "")
	default:
		t.Fatal("unknown reread mutation label")
	}
	mutant := filepath.Join(out, "mutation", "current.go")
	if err := os.MkdirAll(filepath.Dir(mutant), 0o700); err != nil {
		t.Fatal("cannot retain private mutation")
	}
	if err := os.WriteFile(mutant, []byte(source), 0o600); err != nil {
		t.Fatal("cannot retain private mutation source")
	}
	rereadWriteJSON(t, filepath.Join(out, "mutation", "identity.json"), map[string]string{
		"label": label, "original": original, "candidate_sha256": rereadDigest(t, original), "mutant_sha256": rereadDigest(t, mutant)})
	return map[string]string{original: mutant}
}

// Hash the module's complete tracked and nonignored input tree, substituting the
// actual private overlay bytes. Retain every file digest, not only the mutated file.
func rereadSource(t *testing.T, root string, replacements map[string]string) (string, map[string]string) {
	t.Helper()
	for original, replacement := range replacements {
		if original != filepath.Join(root, rereadMutationTarget) || !filepath.IsAbs(replacement) {
			t.Fatal("reread controls may overlay only policy/current.go, from an absolute private file")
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
	sources := map[string]string{}
	for _, name := range names {
		if name == "" {
			continue
		}
		path := filepath.Join(root, name)
		if replacement, ok := replacements[path]; ok {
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
		sources[name] = digest
	}
	if len(sources) == 0 {
		t.Fatal("source inventory is empty")
	}
	return hex.EncodeToString(hash.Sum(nil)), sources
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
	if err := programfile.Write(to, os.O_EXCL, 0o700, source); err != nil {
		t.Fatal("copy built executable failed")
	}
}

func rereadWriteJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil || os.WriteFile(path, append(raw, '\n'), 0o600) != nil {
		t.Fatal("cannot retain safe JSON input")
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
