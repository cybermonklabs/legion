package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"gopkg.in/yaml.v3"
)

func TestTheReporterSkipsUnsupportedPushRefs(t *testing.T) {
	path := testcheckout.Runfile(".github/workflows/test-report.yaml")
	if os.Getenv("TEST_SRCDIR") == "" {
		path = "../../../../.github/workflows/test-report.yaml"
	}
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				ID, If, Run string
			}
		}
	}
	if err := yaml.Unmarshal(source, &workflow); err != nil {
		t.Fatal(err)
	}
	steps := workflow.Jobs["report"].Steps
	if len(steps) < 2 || steps[0].ID != "eligible" || steps[0].Run == "" || steps[0].If != "" {
		t.Fatal("the report job must start by deciding ref eligibility")
	}
	for _, row := range []struct{ ref, report string }{
		{"refs/heads/automation/merge-bot/7", "false"},
		{"refs/heads/automation/merge-bot/7/3", "true"},
		{"refs/heads/automation/merge-bot/7/3/x", "false"},
		{"refs/heads/feature/x", "false"},
		{"refs/tags/v1", "false"},
		{"refs/heads/main", "true"},
	} {
		t.Run(row.ref, func(t *testing.T) {
			dir := t.TempDir()
			output, summary := filepath.Join(dir, "output"), filepath.Join(dir, "summary")
			cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail", "-c", steps[0].Run)
			cmd.Env = append(os.Environ(), "GITHUB_EVENT_NAME=push", "GITHUB_REF="+row.ref,
				"GITHUB_OUTPUT="+output, "GITHUB_STEP_SUMMARY="+summary)
			if got, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("ref admission failed: %v\n%s", err, got)
			}
			if got := string(reportTestRead(t, output)); got != "report="+row.report+"\n" {
				t.Fatalf("output = %q, want report=%s", got, row.report)
			}
			if row.report == "true" {
				if _, err := os.Stat(summary); !os.IsNotExist(err) {
					t.Fatalf("admitted ref wrote a skip summary: %v", err)
				}
				return
			}
			got := string(reportTestRead(t, summary))
			if strings.Count(got, "\n") != 1 || !strings.Contains(got, row.ref) || !strings.Contains(got, "refs/heads/automation/merge-bot/*/*") {
				t.Fatalf("skip summary = %q, want one line naming this ref and the allowed staging pattern", got)
			}
		})
	}
	for i, step := range steps[1:] {
		condition := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(step.If, "${{"), "}}"))
		condition = strings.TrimPrefix(strings.TrimPrefix(condition, "always() && "), "!cancelled() && ")
		const eligible = "steps.eligible.outputs.report == 'true'"
		if (condition != eligible && !strings.HasPrefix(condition, eligible+" && ")) || hasTopLevelDisjunction(condition) {
			t.Errorf("step %d does not require eligible report: %q", i+2, step.If)
		}
	}
}

// A disjunction within parentheses cannot bypass the eligibility conjunction.
func hasTopLevelDisjunction(condition string) bool {
	depth := 0
	quoted := false
	for i := range len(condition) {
		if condition[i] == '\'' {
			quoted = !quoted
			continue
		}
		if quoted {
			continue
		}
		switch condition[i] {
		case '(':
			depth++
		case ')':
			depth--
		case '|':
			if depth == 0 && i+1 < len(condition) && condition[i+1] == '|' {
				return true
			}
		}
	}
	return false
}
