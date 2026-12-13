//go:build multiprocess

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	refusalTokenRequest auditProperty = "tokenrequest-release-audit-atomicity"
	refusalAzureGuard   auditProperty = "configured-secret-approval-refusal"
	refusalAzureFile    auditProperty = "configured-secret-file-audit-atomicity"
	refusalCoverage     auditProperty = "required-refusal-coverage"
)

func TestAuditRuntimeContractRefusals(t *testing.T) {
	t.Parallel()
	if !auditChild() {
		runAuditScenario(t, "contract-refusals")
		return
	}
	in := childInputs(t)
	selected := runtimeProperties(t, string(refusalTokenRequest), string(refusalAzureGuard), string(refusalAzureFile), string(refusalCoverage))
	e := openAuditEvidence(t, in)
	w := fieldsWriter(in, e)
	observed := map[string]bool{}
	if selected[string(refusalTokenRequest)] {
		w.run(t, "azure-tokenrequest", func(t *testing.T) {
			observed[string(refusalTokenRequest)] = contractAzureTokenRequest(t, w)
		})
	}
	if selected[string(refusalAzureGuard)] {
		w.run(t, "azure-configured-approval-guard", func(t *testing.T) {
			observed[string(refusalAzureGuard)] = contractAzureApprovalGuard(t, w)
		})
	}
	if selected[string(refusalAzureFile)] {
		w.run(t, "azure-configured-file", func(t *testing.T) {
			observed[string(refusalAzureFile)] = contractAzureFile(t, w)
		})
	}
	if selected[string(refusalCoverage)] {
		contractRefusalCoverage(e, in, observed)
	}
	if !w.interrupted {
		e.record("", "scenario-complete", auditPass, "all selected observations completed; UNKNOWN coverage is not a whole-contract pass", selected)
	}
}

func contractRefusalCoverage(e *auditEvidence, in auditInputs, observed map[string]bool) {
	const inventory = "packages/envoy/internal/cipher/audit/testdata/refusal-source-inventory.json"
	raw, err := os.ReadFile(filepath.Join(in.source, inventory))
	if err != nil {
		e.record(refusalCoverage, "runtime-inventory", auditUnknown, "a readable required refusal inventory", "inventory could not be read")
		return
	}
	var declared struct {
		Members []struct {
			Member string `json:"member"`
			Holder string `json:"holder"`
		} `json:"members"`
	}
	if json.Unmarshal(raw, &declared) != nil || len(declared.Members) == 0 {
		e.record(refusalCoverage, "runtime-inventory", auditUnknown, "a nonempty required refusal inventory", "inventory could not be decoded")
		return
	}
	seen := map[string]bool{}
	var missing, ciOnly []string
	for _, member := range declared.Members {
		if member.Member == "" || seen[member.Member] {
			e.record(refusalCoverage, "runtime-inventory", auditUnknown, "unique named inventory members", "inventory has an empty or repeated member")
			return
		}
		seen[member.Member] = true
		if member.Member == "oauth-replay-context" {
			ciOnly = append(ciOnly, member.Member)
			continue
		}
		if !strings.HasPrefix(member.Holder, "contract-refusals/") {
			e.record(refusalCoverage, "runtime-inventory", auditUnknown, "every runtime obligation identified by its inventory holder", "inventory has an unclassified holder")
			return
		}
		// The Azure cases prove only a subset of one member, not its shared-airlock paths or
		// the inventory's complete failure/race matrix. No whole member is proved here yet.
		missing = append(missing, member.Member)
	}
	slices.Sort(missing)
	e.record(refusalCoverage, "unproved-required-contract", auditUnknown,
		"every runtime inventory member and canonical route/code/status obligation proved through its behavioral cases",
		map[string]any{
			"inventory": inventory, "unproved_runtime_members": missing, "ci_only_members_not_run": ciOnly,
			"partial_azure_observations":     observed,
			"unproved_canonical_obligations": []string{"canonical-code-route-stage-reconciliation", "canonical-audit-failure-503-answers"},
		})
}
