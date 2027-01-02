package exchange_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
)

func TestNewSetRefusesAnEntryWhoseProjectIsNoProjectKey(t *testing.T) {
	for _, bad := range []string{"priv", "Acme", "A", "TOOLONGPROJ", "AC-ME", "ACME PRIV"} {
		t.Run(bad, func(t *testing.T) {
			for _, c := range []struct {
				setting   string
				accounts  []kubernetes.AccountEntry
				workflows []github.WorkflowEntry
				machines  []google.GoogleEntry
				names     string
			}{
				{setting: "BROKER_EXCHANGE_ACCOUNTS",
					accounts: []kubernetes.AccountEntry{{Account: workerAccount, Project: bad, Person: person}}, names: workerAccount},
				{setting: "BROKER_EXCHANGE_WORKFLOWS",
					workflows: []github.WorkflowEntry{{Repository: repository, Workflow: workflow, Ref: ref, Project: bad, Person: person}}, names: workflow},
				{setting: "BROKER_VM_EXCHANGE_ACCOUNTS",
					machines: []google.GoogleEntry{{Account: pinnedAccount, Service: pinnedService, Project: bad, Person: person}}, names: pinnedAccount},
			} {
				set, err := build(c.accounts, nil, c.workflows, c.machines)
				if err == nil {
					t.Errorf("NewSet with a %s entry naming the project %q = %v, want a refusal: every token it minted would name a project no list holds, and every trade would fail", c.setting, bad, set)
					continue
				}
				if !strings.Contains(err.Error(), c.names) {
					t.Errorf("NewSet refused the %s entry naming %q with %q, which does not name the entry %s", c.setting, bad, err, c.names)
				}
			}
			for _, text := range []string{bad, "public," + bad, "public,ACME," + bad} {
				job, err := exchange.ParseJobProjects(text)
				if err == nil {
					t.Errorf("ParseJobProjects(%q) = %v, want a refusal: every token a job entry of it minted would name a project no list holds", text, job)
					continue
				}
				if !strings.Contains(err.Error(), `"`+bad+`"`) {
					t.Errorf("ParseJobProjects(%q) refused with %q, which does not name the key %q", text, err, bad)
				}
			}
		})
	}
}
