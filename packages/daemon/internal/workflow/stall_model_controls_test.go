package workflow

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
)

// stallControlManifest is what the controls read of tests/models/manifest.json.
type stallControlManifest struct {
	Models []stallControlModel `json:"models"`
}

// stallControlModel is what the controls read of a model's entry: its properties, its faults and
// its ci simulation.
type stallControlModel struct {
	ID         string `json:"id"`
	Properties []struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"properties"`
	Faults []struct {
		Name     string `json:"name"`
		Patch    string `json:"patch"`
		Violates string `json:"violates"`
		Stage    string `json:"stage"`
	} `json:"faults"`
	Depths struct {
		CI struct {
			Simulate stallControlSimulate `json:"simulate"`
		} `json:"ci"`
	} `json:"depths"`
}

// stallControlSimulate is the ci depth's simulation: the file and module livenessHeadDomain is
// checked in, and its seed.
type stallControlSimulate struct {
	Seed   string `json:"seed"`
	Main   string `json:"main"`
	Module string `json:"module"`
}

// TestStallNoticeModelControls holds the stall-notice model's controls to the model itself, with
// the pinned Quint that modelreplay.Quint finds on PATH. The manifest's two witness faults check
// their witnesses at the exhaustive stage. Each incident scenario rejects one deleted expected
// message, and the model's tests catch the registered notice-mark-removed fault and a restored
// reviewer ask after a forward merge lands. livenessHeadDomain, at the ci simulation's file,
// module and seed, is violated by an inadequate head bound and by no inert comment. Every mutated
// copy must fail on the model's own verdict, never on a parse, type or name error. That the
// unchanged scenarios and tests pass is the models command's test stage's, which runs
// stall_notice_test.qnt, cases_on_main.qnt and cases_on_merge.qnt in the same CI leg, so the
// controls do not run them again. Each control is a parallel subtest: each runs its own Quint
// process on its own copy. How the models command classifies a checker's verdict is tested in
// tools/models, not here.
func TestStallNoticeModelControls(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	modelreplay.Quint(t)
	dir := filepath.Join(root, "tests/models/stall-notice")
	data, err := os.ReadFile(filepath.Join(root, "tests/models/manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest stallControlManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("read tests/models/manifest.json: %v", err)
	}
	at := slices.IndexFunc(manifest.Models, func(m stallControlModel) bool { return m.ID == "stall-notice" })
	if at < 0 {
		t.Fatal("tests/models/manifest.json has no stall-notice model")
	}
	model := manifest.Models[at]
	kinds := map[string]string{}
	for _, p := range model.Properties {
		kinds[p.Name] = p.Kind
	}
	patches := map[string]string{}
	for _, f := range model.Faults {
		patches[f.Name] = f.Patch
	}

	t.Run("witness faults", func(t *testing.T) {
		t.Parallel()
		witnesses := map[string]string{"restart-forgets-first-read": "confirmedAcrossRestart", "merger-entry-without-an-ask": "mergerAskedOnEntry"}
		for _, f := range model.Faults {
			witness, ok := witnesses[f.Name]
			if !ok {
				continue
			}
			delete(witnesses, f.Name)
			if kinds[witness] != "witness" || f.Violates != witness || f.Stage != "exhaustive" {
				t.Errorf("fault %s violates %q (kind %q) at stage %q, want the witness %s at stage exhaustive", f.Name, f.Violates, kinds[f.Violates], f.Stage, witness)
			}
		}
		for name := range witnesses {
			t.Errorf("the manifest's stall-notice entry has no fault %s", name)
		}
	})

	for _, c := range []struct{ file, test, expected, missing string }{
		{"cases_on_main.qnt", "attempt8OnMainTest",
			"rows(ASK) == Set((IMPLEMENTER, 0), (IMPLEMENTER, 1), (IMPLEMENTER, 3))",
			"rows(ASK) == Set((IMPLEMENTER, 0), (IMPLEMENTER, 3))"},
		{"cases_on_merge.qnt", "attempt8OnMergeTest",
			"rows(NOTICE) == Set((TESTER, 0), (TESTER, 1), (TESTER, 3), (IMPLEMENTER, 3))",
			"rows(NOTICE) == Set((TESTER, 0), (TESTER, 3), (IMPLEMENTER, 3))"},
	} {
		t.Run("missing message/"+c.test, func(t *testing.T) {
			t.Parallel()
			scenarios := t.TempDir()
			copyStallModel(t, dir, scenarios, "stall_notice.qnt")
			changed := filepath.Join(scenarios, c.file)
			replaceStallOnce(t, filepath.Join(dir, c.file), changed, c.expected, c.missing)
			stallQuintTestFails(t, changed, c.test)
		})
	}

	t.Run("queue mark", func(t *testing.T) {
		t.Parallel()
		copyRoot := t.TempDir()
		copied := filepath.Join(copyRoot, "tests/models/stall-notice")
		copyStallModel(t, dir, copied, "stall_notice.qnt", "stall_notice_fixtures.qnt", "stall_notice_test.qnt")
		applyStallPatch(t, copyRoot, filepath.Join(root, patches["notice-mark-removed"]))
		stallQuintTestFails(t, filepath.Join(copied, "stall_notice_test.qnt"), "aRepeatedReadInOnePhaseKeepsTheNoticeQueueMarkTest")
	})

	t.Run("review after approval", func(t *testing.T) {
		t.Parallel()
		copied := t.TempDir()
		copyStallModel(t, dir, copied, "stall_notice_fixtures.qnt", "stall_notice_test.qnt")
		const guard = "if (MAIN_RULES and indexIn(env.line, REVIEWING) >= 0 and indexIn(env.line, x.phase) > indexIn(env.line, REVIEWING))"
		replaceStallOnce(t, filepath.Join(dir, "stall_notice.qnt"), filepath.Join(copied, "stall_notice.qnt"), guard, strings.Replace(guard, "MAIN_RULES and ", "", 1))
		stallQuintTestFails(t, filepath.Join(copied, "stall_notice_test.qnt"), "aForwardMergeAfterApprovalAsksNoNewReviewTest")
	})

	sim := model.Depths.CI.Simulate
	if sim.Main == "" || sim.Module == "" || sim.Seed == "" {
		t.Fatalf("the manifest's stall-notice ci simulation names no main, module or seed: %+v", sim)
	}
	t.Run("head domain/unchanged", func(t *testing.T) {
		t.Parallel()
		if stallHeadDomainViolated(t, dir, sim) {
			t.Error("the unchanged model violates livenessHeadDomain")
		}
	})
	// An inadequate head bound: the ci module's MAX_HEAD below every head its scenarios reach.
	t.Run("head domain/inadequate bound", func(t *testing.T) {
		t.Parallel()
		inadequate := t.TempDir()
		copyStallModel(t, dir, inadequate)
		mainFile := filepath.Join(inadequate, sim.Main)
		text, err := os.ReadFile(mainFile)
		if err != nil {
			t.Fatal(err)
		}
		bound := regexp.MustCompile(`(?s)(module ` + regexp.QuoteMeta(sim.Module) + `\s*\{.*?\bMAX_HEAD\s*=\s*)\d+`)
		match := bound.FindSubmatchIndex(text)
		if match == nil {
			t.Fatalf("%s has no MAX_HEAD in module %s", sim.Main, sim.Module)
		}
		mutant := append(append(append([]byte{}, text[:match[3]]...), "-1"...), text[match[1]:]...)
		if err := os.WriteFile(mainFile, mutant, 0o644); err != nil {
			t.Fatal(err)
		}
		if !stallHeadDomainViolated(t, inadequate, sim) {
			t.Error("an inadequate head bound (MAX_HEAD = -1) was not caught by livenessHeadDomain")
		}
	})
	// An inert mutation: a comment added to the model changes nothing it checks.
	t.Run("head domain/inert comment", func(t *testing.T) {
		t.Parallel()
		inertRoot := t.TempDir()
		inert := filepath.Join(inertRoot, "tests/models/stall-notice")
		copyStallModel(t, dir, inert)
		applyStallPatch(t, inertRoot, filepath.Join(dir, "faults/comment-only-control.patch"))
		if stallHeadDomainViolated(t, inert, sim) {
			t.Error("a comment-only patch was caught by livenessHeadDomain")
		}
	})
}

// copyStallModel copies the named files of the model's directory, or every Quint file of it when
// none is named, into to.
func copyStallModel(t *testing.T, from, to string, names ...string) {
	t.Helper()
	if len(names) == 0 {
		found, err := filepath.Glob(filepath.Join(from, "*.qnt"))
		if err != nil || len(found) == 0 {
			t.Fatalf("no Quint files in %s (%v)", from, err)
		}
		for _, path := range found {
			names = append(names, filepath.Base(path))
		}
	}
	if err := os.MkdirAll(to, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(from, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// replaceStallOnce writes from's text to to with old, which must occur exactly once, replaced by
// replacement.
func replaceStallOnce(t *testing.T, from, to, old, replacement string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if n := strings.Count(text, old); n != 1 {
		t.Fatalf("%s holds %q %d times, want once: the control is stale", from, old, n)
	}
	if err := os.WriteFile(to, []byte(strings.Replace(text, old, replacement, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// applyStallPatch applies a patch whose paths start at the repository root to a copy rooted at root.
func applyStallPatch(t *testing.T, root, patch string) {
	t.Helper()
	for _, args := range [][]string{{"apply", "--check", patch}, {"apply", patch}} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
}

// stallQuint runs the pinned Quint in dir for at most 90 seconds.
func stallQuint(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "quint", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "FORCE_COLOR=0")
	out, err := cmd.CombinedOutput()
	text := string(out)
	if strings.Contains(text, "Fetching Rust evaluator") || strings.Contains(text, "Downloading Apalache") {
		t.Fatalf("quint %s tried to download a tool:\n%s", strings.Join(args, " "), text)
	}
	return text, err
}

// stallQuintTestFails requires the named test of file to fail on its own assertion (QNT508), not
// on a parse, type or runtime error.
func stallQuintTestFails(t *testing.T, file, test string) {
	t.Helper()
	out, err := stallQuint(t, filepath.Dir(file), "test", file, "--backend=rust", "--seed=0x6565", "--match="+test)
	if err == nil || !strings.Contains(out, test+" failed after 1 test(s)") || !strings.Contains(out, "Error [QNT508]") {
		t.Fatalf("%s in %s did not fail on its assertion (QNT508): %v\n%s", test, file, err, out)
	}
}

// stallHeadDomainViolated simulates livenessHeadDomain in the copy at dir, at the ci simulation's
// file, module and seed with one sample of one step, and says whether Quint found it violated.
// A run that neither found a violation nor finished without one, such as a parse, type or name
// error, fails the test.
func stallHeadDomainViolated(t *testing.T, dir string, sim stallControlSimulate) bool {
	t.Helper()
	out, err := stallQuint(t, dir, "run", filepath.Join(dir, sim.Main), "--main="+sim.Module,
		"--invariant=livenessHeadDomain", "--max-samples=1", "--max-steps=1", "--seed="+sim.Seed,
		"--backend=rust", "--n-threads=1")
	switch {
	case err == nil && strings.Contains(out, "No violation found"):
		return false
	case err != nil && strings.Contains(out, "[violation] Found an issue") && strings.Contains(out, "error: Invariant violated"):
		return true
	}
	t.Fatalf("quint run of livenessHeadDomain in %s neither found a violation nor finished without one: %v\n%s", dir, err, out)
	return false
}
