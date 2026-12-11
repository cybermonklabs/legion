package requests

import (
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// judgedGrantEvidence records a posted verdict's grant from the decision transaction's fenced
// snapshot and requested names. issueKey is the verdict reasons' key, checked by issueOfEachGrant.
// Automatic names beside the judge's names belong to the same grant, but not to its verdict.
func judgedGrantEvidence(set *policy.Set, requested []requestedSecret, who decider, grantID, requestID, scopeDigest, issueKey string) *audit.GrantEvidence {
	head := policy.NewHeadIdentity(set.Head)
	evidence := &audit.GrantEvidence{
		Version: audit.EvidenceVersion, GrantID: grantID, RequestID: requestID,
		Policy: audit.PolicyIdentity{Revision: head.Revision, SnapshotDigest: head.SnapshotDigest,
			ProfileGeneration: head.ProfileGeneration, ProfileFileDigest: head.ProfileFileDigest,
			ConfigurationDigest: head.ConfigurationDigest, DescriptorVersion: head.DescriptorVersion},
		ScopeDigest: scopeDigest, IssueKey: issueKey, Model: who.judged.Model, PromptDigest: *who.judged.PromptDigest,
		Names: make([]audit.NameEvidence, len(requested)),
	}
	rules := set.ProxyRules()
	for i, granted := range requested {
		served := set.Secrets[granted.name]
		name := audit.NameEvidence{Name: granted.name, DecidedBy: audit.DecidedByJudge,
			Delivery: audit.DeliveryReleased, Fingerprint: served.ProfileDigest}
		if granted.decision == policy.Automatic {
			name.DecidedBy = audit.DecidedByAutomatic
		}
		// A binding is exactly what readRelease holds back, including an inline kind.
		if rules.Lookup(granted.name) != nil {
			name.Delivery = audit.DeliveryAirlock
		}
		if served.TargetKind != "" {
			if target := airlockTarget(served, who.actor(), granted.target); target != nil {
				name.TargetKind, name.TargetResources = target.Kind, audit.TargetResourcesOf(target.Resources)
			}
		}
		evidence.Names[i] = name
	}
	return evidence
}
