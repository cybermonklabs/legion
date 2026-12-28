// The rules this file holds answer the old github_app field while the served policy store is
// unconverted, and they are the rules of the release before this one. A deployment activates a
// policy only once every serving process holds the candidate, so this image must serve an
// unconverted store exactly as its predecessor did. They go with
// BROKER_GITHUB_APP_FIELD_REQUESTERS and BROKER_GITHUB_APP_FIELD_SECRETS: when the settings go,
// this file goes with them.
package requests

import (
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// unconvertedFieldServes reports whether the old body is answered for this caller and this stored
// secret at all, before any profile is chosen. The profiles file alone would be wider than the
// broker the field comes from: a profile with no requesters list is granted to every agent-tier
// caller, and that caller would be handed a real token outside the airlock. So the field is
// answered only for the callers the deployment names in BROKER_GITHUB_APP_FIELD_REQUESTERS (a
// registered service's name or a person's login), and for a person asking for their own App, which
// owner, the stored secret's owner tag as its profiles carry it, names. Unset or empty, the list
// answers no service and no person but that one.
func (m *Machine) unconvertedFieldServes(requester policy.Requester, owner string) bool {
	if owner != "" && requester.Operator != "" && owner == record.CanonicalLogin(requester.Operator) {
		return true
	}
	for _, entry := range m.GitHubAppFieldRequesters {
		if requester.Service != "" && entry == requester.Service ||
			requester.Operator != "" && record.CanonicalLogin(entry) == record.CanonicalLogin(requester.Operator) {
			return true
		}
	}
	return false
}

// unconvertedFieldSecret reports whether name is one the deployment lets the field hand over
// outside the airlock (BROKER_GITHUB_APP_FIELD_SECRETS), unset naming none. This answer hands the
// token past the proxy, so the Apps that may leave it are named one by one rather than taken from
// the requester list, which bounds who asks and not which App.
func (m *Machine) unconvertedFieldSecret(name string) bool {
	return slices.Contains(m.GitHubAppFieldSecrets, name)
}

// unconvertedCandidates is every profile of the stored secret name the old body may be served as,
// in the profiles file's order with name's own profile first, and the owner of that secret as its
// profiles carry it. A secret the profiles file serves only through profiles of other names holds
// no entry of its own name, so the owner is read from the first candidate rather than from that
// entry. Which profiles may be served at all is the one rule both sides share
// (gitHubAppServable), so no App the proxy holds leaves by the field on either side.
func unconvertedCandidates(set *policy.Set, name string) (candidates []string, owner string) {
	for _, candidate := range append([]string{name}, set.ProfilesOf(name)...) {
		served, ok := set.Secrets[candidate]
		if !ok || !gitHubAppServable(served, name) {
			continue
		}
		if owner == "" {
			owner = served.Owner
		}
		candidates = append(candidates, candidate)
	}
	return candidates, owner
}

// unconvertedField is the whole gate the release before this one put on the field, in its order:
// the deployment lets that App leave the airlock, the profiles file serves it as a github-app
// profile, and the caller is one the field is answered for. A release names its grant's profile,
// which the release before this one held to the candidates only after that gate passed, naming the
// profile and not its App; this answers that profile alone where it is one of them.
func (m *Machine) unconvertedField(set *policy.Set, name, profile string, requester policy.Requester) ([]string, error) {
	if !m.unconvertedFieldSecret(name) {
		return nil, gitHubAppFieldRefused("BROKER_GITHUB_APP_FIELD_SECRETS does not name " + name + ", so no release of it is handed over outside the airlock")
	}
	candidates, owner := unconvertedCandidates(set, name)
	if len(candidates) == 0 {
		return nil, gitHubAppFieldRefused(name + " is no github-app profile the field may narrow")
	}
	if !m.unconvertedFieldServes(requester, owner) {
		return nil, gitHubAppFieldRefused("this requester is served no github_app field: BROKER_GITHUB_APP_FIELD_REQUESTERS does not name it and it does not own " + name)
	}
	if profile == "" {
		return candidates, nil
	}
	if !slices.Contains(candidates, profile) {
		return nil, gitHubAppFieldRefused(profile + " is no github-app profile the field may narrow")
	}
	return []string{profile}, nil
}
