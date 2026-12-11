package main

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/lint/layers"

	"gopkg.in/yaml.v3"
)

// compareBaseline takes the baseline's bytes as text, the merged findings, and the
// number reported by golangci-lint before merging. It returns the check exit code
// and its diagnostics. Finding paths are relative to the daemon module.
func requireComparison(t *testing.T, baseline string, findings []lintFinding, golangciFindings, wantStatus int, want ...string) string {
	t.Helper()
	status, diagnostic := compareBaseline(baseline, findings, golangciFindings)
	if status != wantStatus {
		t.Errorf("check returned %d, want %d; diagnostic: %q", status, wantStatus, diagnostic)
	}
	for _, part := range want {
		if !strings.Contains(diagnostic, part) {
			t.Errorf("diagnostic %q does not name %q", diagnostic, part)
		}
	}
	return diagnostic
}

func TestANewFindingFailsTheCheck(t *testing.T) {
	t.Parallel()
	const baseline = "errcheck\tinternal/alpha/a.go\tunhandled error\tn=1\n"
	known := lintFinding{Linter: "errcheck", Path: "internal/alpha/a.go", Line: 12, Text: "unhandled error"}
	for _, tc := range []struct {
		name    string
		finding lintFinding
		want    string
	}{
		{"new linter", lintFinding{Linter: "govet", Path: "internal/alpha/a.go", Line: 31, Text: "unhandled error"}, "internal/alpha/a.go:31: govet: unhandled error"},
		{"new path", lintFinding{Linter: "errcheck", Path: "internal/beta/b.go", Line: 32, Text: "unhandled error"}, "internal/beta/b.go:32: errcheck: unhandled error"},
		{"new text", lintFinding{Linter: "errcheck", Path: "internal/alpha/a.go", Line: 33, Text: "another error"}, "internal/alpha/a.go:33: errcheck: another error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireComparison(t, baseline, []lintFinding{known, tc.finding}, 2, 1, tc.want)
		})
	}
	t.Run("more occurrences than the baseline", func(t *testing.T) {
		duplicate := known
		duplicate.Line = 99
		out := requireComparison(t, baseline, []lintFinding{known, duplicate}, 2, 1, "errcheck", "internal/alpha/a.go", "unhandled error")
		if !strings.Contains(out, ":12:") && !strings.Contains(out, ":99:") {
			t.Errorf("diagnostic %q names neither occurrence of the over-count finding", out)
		}
	})
}

func TestABaselinedFindingPasses(t *testing.T) {
	t.Parallel()
	const baseline = "errcheck\tinternal/alpha/a.go\tunhandled error\tn=2\n"
	findings := []lintFinding{
		{Linter: "errcheck", Path: "internal/alpha/a.go", Line: 12, Text: "unhandled error"},
		{Linter: "errcheck", Path: "internal/alpha/a.go", Line: 99, Text: "unhandled error"},
	}
	if out := requireComparison(t, baseline, findings, 2, 0); strings.TrimSpace(out) != "" {
		t.Errorf("baselined findings should be quiet, got %q", out)
	}
	// Line numbers do not form part of the key, and fewer occurrences are allowed.
	findings[0].Line = 200
	if out := requireComparison(t, baseline, findings[:1], 1, 0); strings.TrimSpace(out) != "" {
		t.Errorf("one occurrence below the count should be quiet, got %q", out)
	}
}

func TestAMeasuredFindingThatGrewFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, baseline, linter, text string
	}{
		{"funlen lines", "funlen\tinternal/alpha/a.go\tFunction 'BaselineAgentTold' is too long ({n} > 60)\tmax=60\n", "funlen", "Function 'BaselineAgentTold' is too long (61 > 60)"},
		{"funlen statements", "funlen\tinternal/alpha/a.go\tFunction 'OrderLine' has too many statements ({n} > 40)\tmax=54\n", "funlen", "Function 'OrderLine' has too many statements (55 > 40)"},
		{"gocognit", "gocognit\tinternal/alpha/a.go\tcognitive complexity {n} of func `OrderLine` is high (> 30)\tmax=36\n", "gocognit", "cognitive complexity 37 of func `OrderLine` is high (> 30)"},
		{"revive file length", "revive:file-length-limit\tinternal/alpha/a.go\tfile-length-limit: file length is {n} lines, which exceeds the limit of 1000\tmax=2298\n", "revive:file-length-limit", "file-length-limit: file length is 2299 lines, which exceeds the limit of 1000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := lintFinding{Linter: tc.linter, Path: "internal/alpha/a.go", Line: 17, Text: tc.text}
			requireComparison(t, tc.baseline, []lintFinding{f}, 1, 1, "internal/alpha/a.go:17: "+tc.linter+": "+tc.text)
		})
	}
}

func TestAMeasuredFindingThatShrankPasses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, baseline, linter, smaller, equal string
	}{
		{"funlen lines", "funlen\tinternal/alpha/a.go\tFunction 'BaselineAgentTold' is too long ({n} > 60)\tmax=82\n", "funlen", "Function 'BaselineAgentTold' is too long (61 > 60)", "Function 'BaselineAgentTold' is too long (82 > 60)"},
		{"funlen statements", "funlen\tinternal/alpha/a.go\tFunction 'OrderLine' has too many statements ({n} > 40)\tmax=55\n", "funlen", "Function 'OrderLine' has too many statements (41 > 40)", "Function 'OrderLine' has too many statements (55 > 40)"},
		{"gocognit", "gocognit\tinternal/alpha/a.go\tcognitive complexity {n} of func `OrderLine` is high (> 30)\tmax=37\n", "gocognit", "cognitive complexity 31 of func `OrderLine` is high (> 30)", "cognitive complexity 37 of func `OrderLine` is high (> 30)"},
		{"revive file length", "revive:file-length-limit\tinternal/alpha/a.go\tfile-length-limit: file length is {n} lines, which exceeds the limit of 1000\tmax=2299\n", "revive:file-length-limit", "file-length-limit: file length is 1001 lines, which exceeds the limit of 1000", "file-length-limit: file length is 2299 lines, which exceeds the limit of 1000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, text := range []string{tc.smaller, tc.equal} {
				f := lintFinding{Linter: tc.linter, Path: "internal/alpha/a.go", Line: 17, Text: text}
				if out := requireComparison(t, tc.baseline, []lintFinding{f}, 1, 0); strings.TrimSpace(out) != "" {
					t.Errorf("measurement %q should be quiet, got %q", text, out)
				}
			}
		})
	}
}

func TestAStaleBaselineLineWarnsAndPasses(t *testing.T) {
	t.Parallel()
	const baseline = "errcheck\tinternal/alpha/a.go\tunhandled error\tn=1\ngovet\tinternal/beta/b.go\told diagnostic\tn=1\n"
	f := lintFinding{Linter: "errcheck", Path: "internal/alpha/a.go", Line: 12, Text: "unhandled error"}
	out := requireComparison(t, baseline, []lintFinding{f}, 1, 0, "warning", "govet", "internal/beta/b.go", "old diagnostic")
	if strings.Contains(out, "internal/alpha/a.go") {
		t.Errorf("warning %q also names the finding that still matches", out)
	}
	if out := requireComparison(t, "errcheck\tinternal/alpha/a.go\tunhandled error\tn=1\n", []lintFinding{f}, 1, 0); strings.TrimSpace(out) != "" {
		t.Errorf("a baseline with no stale lines should be quiet, got %q", out)
	}
}

func TestNoFindingAtAllIsUnknownNotAPass(t *testing.T) {
	t.Parallel()
	const baseline = "errcheck\tinternal/alpha/a.go\tunhandled error\tn=1\n"
	requireComparison(t, baseline, nil, 0, 3)
	// An analyzer finding cannot conceal that golangci-lint reported nothing.
	analyzerFinding := lintFinding{Linter: "issuerefs", Path: "internal/beta/b.go", Line: 9, Text: "issue reference"}
	requireComparison(t, baseline, []lintFinding{analyzerFinding}, 0, 3)
	// An empty baseline and an empty lint run are not an unexplained disappearance.
	if out := requireComparison(t, "", nil, 0, 0); strings.TrimSpace(out) != "" {
		t.Errorf("an empty baseline and run should be quiet, got %q", out)
	}
	known := lintFinding{Linter: "errcheck", Path: "internal/alpha/a.go", Line: 12, Text: "unhandled error"}
	if out := requireComparison(t, baseline, []lintFinding{known}, 1, 0); strings.TrimSpace(out) != "" {
		t.Errorf("the matching non-empty run should be quiet, got %q", out)
	}
}

func TestTheGeneratedModuleOrderSectionMatchesTheLayerTable(t *testing.T) {
	t.Parallel()
	section := generateModuleOrder(layers.Modules)
	if strings.TrimSpace(section) == "" {
		t.Fatal("module-order generator returned an empty section")
	}
	var rules map[string]struct {
		Files []string `yaml:"files"`
		Deny  []struct {
			Pkg string `yaml:"pkg"`
		} `yaml:"deny"`
	}
	if err := yaml.Unmarshal([]byte(section), &rules); err != nil {
		t.Fatalf("generated module-order section is not a YAML rule mapping: %v", err)
	}
	if len(rules) != len(layers.Modules) {
		t.Errorf("generated %d module-order rules for %d modules", len(rules), len(layers.Modules))
	}
	for _, tc := range []struct {
		module, imported string
		wantDenied       bool
	}{
		{"tree", "ask", true},       // higher layer
		{"tree", "repos", false},    // lower layer
		{"tree", "tree", false},     // own module
		{"ask", "experiment", true}, // same layer, different module
		{"ask", "tree", false},      // lower layer
	} {
		rule, ok := rules["module-order-"+tc.module]
		if !ok {
			t.Errorf("missing generated rule for %s", tc.module)
			continue
		}
		if !slices.Contains(rule.Files, "**/internal/domain/"+tc.module+"/**") || !slices.Contains(rule.Files, "!$test") {
			t.Errorf("module-order-%s files = %q, want its domain and ! $test", tc.module, rule.Files)
		}
		denied := false
		for _, item := range rule.Deny {
			if item.Pkg == layers.DomainRoot+tc.imported {
				denied = true
			}
		}
		if denied != tc.wantDenied {
			t.Errorf("module-order-%s denies %s = %t, want %t", tc.module, tc.imported, denied, tc.wantDenied)
		}
	}
	if err := checkModuleOrder(section, layers.Modules); err != nil {
		t.Fatalf("the section generated from the unchanged table was refused: %v", err)
	}
	changed := maps.Clone(layers.Modules)
	if changed["tree"] != 1 {
		t.Fatalf("fixture requires tree at layer 1, got %d", changed["tree"])
	}
	changed["tree"] = 9
	if err := checkModuleOrder(section, changed); err == nil {
		t.Error("check accepted the old generated section after tree moved from layer 1 to layer 9")
	}
}

func TestAGolangciLintOfAnotherReleaseIsRefused(t *testing.T) {
	t.Parallel()
	const pin = "package tools\nconst GolangciVersion = \"v2.15.0\"\n"
	const same = "golangci-lint has version 2.15.0 built with go1.27.3"
	const other = "golangci-lint has version 2.14.0 built with go1.27.3"
	if err := checkGolangciVersion(same, []byte(pin)); err != nil {
		t.Fatalf("the pinned golangci-lint release was refused: %v", err)
	}
	if err := checkGolangciVersion(other, []byte(pin)); err == nil {
		t.Error("golangci-lint 2.14.0 was accepted against the v2.15.0 pin")
	} else if !strings.Contains(err.Error(), "2.14.0") || !strings.Contains(err.Error(), "2.15.0") {
		t.Errorf("release mismatch does not name both versions: %v", err)
	}
	const movedPin = "package tools\nconst GolangciVersion = \"v2.14.0\"\n"
	if err := checkGolangciVersion(other, []byte(movedPin)); err != nil {
		t.Fatalf("the same binary should be accepted after the pin moves: %v", err)
	}
	if err := checkGolangciVersion(same, []byte(movedPin)); err == nil {
		t.Error("the old pinned binary was accepted after the pin moved")
	}
}

func TestTheCheckedInModuleSectionCannotDrift(t *testing.T) {
	t.Parallel()
	input := "before\n" + moduleBegin + "\n" + moduleEnd + "\nafter\n"
	generated, err := writeModuleSection(input, layers.Modules)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkModuleSection(generated, layers.Modules); err != nil {
		t.Fatal(err)
	}
	changed := maps.Clone(layers.Modules)
	changed["tree"] = 9
	if err := checkModuleSection(generated, changed); err == nil {
		t.Fatal("changed layer table passed")
	}
	if err := checkModuleSection("before\nafter\n", layers.Modules); err == nil {
		t.Fatal("missing markers passed")
	}
}
