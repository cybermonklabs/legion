package config

import (
	"reflect"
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
			// Resolve the setting by name so the test runs against a daemon without the field.
			field := reflect.ValueOf(cfg.Projects[row.project]).FieldByName("FlowTargetHours")
			if !field.IsValid() {
				t.Fatalf("%s flow_target_hours: got no setting, want a repository map", row.project)
			}
			got := "unset"
			if value := field.MapIndex(reflect.ValueOf(row.repo)); value.IsValid() {
				got = value.Interface().(interface{ RatString() string }).RatString()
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
