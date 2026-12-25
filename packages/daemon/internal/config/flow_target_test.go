package config

import (
	"math/big"
	"strings"
	"testing"
)

func TestFlowTargetPerRepository(t *testing.T) {
	t.Parallel()
	body := func(project string) string {
		return strings.Replace(minimalFile, "projects:\n  DEMO: {}\n", "projects:\n  DEMO: "+project+"\n  OTHER: {}\n", 1)
	}
	t.Run("per repository and project", func(t *testing.T) {
		t.Parallel()
		cfg, err := Load(writeConfigFile(t, body("{flow_target_hours: {Acme/Widgets: 85.5000000000000000001, acme/tools: 36}}")), noEnv)
		if err != nil {
			t.Fatalf("flow_target_hours: got %v, want an exact positive decimal per named repository", err)
		}
		for _, row := range []struct{ project, repo, want string }{
			{"DEMO", "acme/widgets", "855000000000000000001/10000000000000000000"},
			{"DEMO", "acme/tools", "36"},
			{"DEMO", "acme/absent", "unset"},
			{"OTHER", "acme/widgets", "unset"},
		} {
			target := cfg.Projects[row.project].FlowTargetHours[row.repo]
			got := "unset"
			if target != nil {
				got = target.RatString()
			}
			if got != row.want {
				t.Errorf("%s/%s flow target: got %s, want %s", row.project, row.repo, got, row.want)
			}
		}
	})
	for _, row := range []struct{ name, targets, extra, want string }{
		{"zero", "{acme/widgets: 0}", "", "positive decimal"},
		{"negative", "{acme/widgets: -1}", "", "positive decimal"},
		{"nondecimal", "{acme/widgets: 0x2}", "", "positive decimal"},
		{"fraction expression", "{acme/widgets: 3/2}", "", "positive decimal"},
		{"not a repository", "{widgets: 1}", "", `must be "owner/name"`},
		{"duplicate", "{acme/widgets: 1, acme/widgets: 2}", "", "names one repository twice"},
		{"case equivalent", "{acme/widgets: 1, Acme/Widgets: 2}", "", "names one repository twice"},
		{"configured rename", "{acme/widgets: 1, acme/tools: 2}", "repository_renames: [{from: acme/widgets, to: acme/tools}]\n", "names one repository twice"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := Load(writeConfigFile(t, body("{flow_target_hours: "+row.targets+"}")+row.extra), noEnv)
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("flow_target_hours: got %v, want refusal containing %q", err, row.want)
			}
		})
	}
}

func TestFlowTargetTakesAtMost32Characters(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, written    string
		asWritten, exact int
		loads            bool
	}{
		{"32 characters as written", "85.50000000000000000000000000001", 32, 32, true},
		{"32 characters as the exact decimal", "1e-30", 5, 32, true},
		{"33 characters as written", "85.500000000000000000000000000001", 33, 33, false},
		{"33 characters as the exact decimal", "1e-31", 5, 33, false},
		{"the review's exponent", "!!float 1e550000", 8, 550001, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			written := strings.TrimPrefix(row.written, "!!float ")
			parsed, ok := new(big.Rat).SetString(written)
			if !ok {
				t.Fatalf("the case's target %q is no decimal", written)
			}
			digits, _ := parsed.FloatPrec()
			if len(written) != row.asWritten || len(parsed.FloatString(digits)) != row.exact {
				t.Fatalf("the case's target %q takes %d characters as written and %d as the exact decimal, want %d and %d",
					written, len(written), len(parsed.FloatString(digits)), row.asWritten, row.exact)
			}
			file := strings.Replace(minimalFile, "projects:\n  DEMO: {}\n", "projects:\n  DEMO: {flow_target_hours: {acme/widgets: "+row.written+"}}\n", 1)
			cfg, err := Load(writeConfigFile(t, file), noEnv)
			if row.loads {
				if err != nil {
					t.Fatalf("flow_target_hours %s: got %v, want it loaded", row.written, err)
				}
				if got := cfg.Projects["DEMO"].FlowTargetHours["acme/widgets"]; got == nil || got.Cmp(parsed) != 0 {
					t.Fatalf("flow_target_hours %s: got target %v, want %s", row.written, got, parsed.RatString())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "flow_target_hours") || !strings.Contains(err.Error(), "acme/widgets") ||
				!strings.Contains(err.Error(), "at most 32 characters") {
				t.Fatalf("flow_target_hours %s: got %v, want a refusal naming the key, the repository acme/widgets and the bound of at most 32 characters",
					row.written, err)
			}
		})
	}
}
