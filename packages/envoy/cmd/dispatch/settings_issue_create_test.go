package main

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_ISSUE_CREATE_SCOPE": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_ISSUE_CREATE_SCOPE": "on"})
		if !boot.IssueCreateScope {
			t.Error("DISPATCH_ISSUE_CREATE_SCOPE=on: IssueCreateScope false")
		}
		for name, overrides := range map[string]map[string]string{
			"unset": {},
			"off":   {"DISPATCH_ISSUE_CREATE_SCOPE": "off"},
		} {
			boot := resolveWith(t, overrides)
			if boot.IssueCreateScope {
				t.Errorf("DISPATCH_ISSUE_CREATE_SCOPE %s: IssueCreateScope true", name)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_ISSUE_CREATE_SCOPE": "yes"}, `DISPATCH_ISSUE_CREATE_SCOPE="yes"`)
	},
	"DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS": " ACME\tLEGION\n"})
		if want := []string{"ACME", "LEGION"}; !slices.Equal(boot.OutageIssueProjects, want) {
			t.Errorf("OutageIssueProjects = %q, want %q", boot.OutageIssueProjects, want)
		}
		if boot := resolveWith(t, map[string]string{}); len(boot.OutageIssueProjects) != 0 {
			t.Errorf("unset: OutageIssueProjects = %q, want no project granted", boot.OutageIssueProjects)
		}
		refusedWith(t, map[string]string{"DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS": "ACME acme"},
			`DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS entry 2 ("acme") is no project key: `+contracts.ProjectKeyRule)
		refusedWith(t, map[string]string{"DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS": "ACME ACME"}, "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS names project ACME twice")
	},
})
