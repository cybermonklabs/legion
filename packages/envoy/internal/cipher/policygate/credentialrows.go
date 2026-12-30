package policygate

import (
	"context"
	"fmt"
	"reflect"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// compareCredentialRows compares each converted App's row with the tags and the App ID it was made
// from, field by field. Much of a row limits only profiles added after the conversion, so no
// request or decision of today shows that such a field was lost. What a field should hold is
// worked out here and not asked of cedarconvert, which is the code under test. The row's owner is
// compared with the owner table instead (compareAuthorityDecisions).
func compareCredentialRows(_ context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, _ []policy.Requester, report *Report) error {
	for _, row := range snapshot.Rows().Credentials {
		source, known := in.Sources[row.Name]
		if !known {
			addDecisionDifference(report, Case{Credential: row.Name, Variant: "credential row"}, "no such App", "a converted row")
			continue
		}
		secretType, storeID, _, err := policy.ParseTypeSource(source.Source)
		if err != nil {
			return fmt.Errorf("source of %s: %w", row.Name, err)
		}
		today := policyrev.CredentialAttributes{
			Kind: policy.TypeGitHubApp, Owner: row.Attributes.Owner, Tier: source.Tier, Admin: source.Admin,
			Project: source.Project, ProjectChannels: source.ProjectChannels, Proxied: source.Proxy != "",
			Accounts: append([]string{}, source.GitHubOwnerLogins()...), Legacy: map[string]string{policy.TagType: secretType},
		}
		if _, unserved := in.Unserved[row.Name]; !unserved {
			today.AppID = in.AppIDs[row.Name]
		}
		for tag, value := range map[string]string{policy.TagProxy: source.Proxy, policy.TagSupersededBy: source.SupersededBy, policy.TagGuidance: source.Guidance} {
			if value != "" {
				today.Legacy[tag] = value
			}
		}
		if source.ProxyNarrowed {
			today.Legacy[policy.TagProxyNarrowed] = policy.ProxyNarrowedTrue
		}
		if source.SessionDefault {
			today.Legacy[policy.TagDefaultGrant] = policy.DefaultGrantSession
		}
		converted := row.Attributes
		converted.Accounts = append([]string{}, converted.Accounts...)
		report.Sources["credential rows"]++
		c := Case{Credential: row.Name}
		if storeID != row.StoreID {
			c.Variant = "credential store_id"
			addDecisionDifference(report, c, storeID, row.StoreID)
		}
		if err := compareFields(c, "credential ", reflect.ValueOf(today), reflect.ValueOf(converted), report); err != nil {
			return err
		}
	}
	return nil
}
