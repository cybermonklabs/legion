package policywrite

import (
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/scopediff"
)

// repositoryField is the one request field a token held to a list of repositories is itself held
// to, so a policy that reads it and nothing else still limits such a profile: GitHub holds the
// installation token to the repositories the profile lists, and the grant is decided at each of
// them.
const repositoryField = "repository"

// needsProxyProblems refuses a profile that is behind no proxy where a policy covering it reads a
// field of a request. A token handed to the session is never decided request by request, so such
// a policy would limit nothing: the session holds the value and calls what it likes with it.
//
// The one case that still holds is a policy reading the repository alone over a profile that
// lists its repositories. GitHub itself constrains the installation token to that list, and the
// grant is decided at each repository, so the policy really decides. A profile that lists none
// reaches every repository of the installation, and is refused with the words that say to list
// them.
//
// It weighs a profile the change writes, and a live one only where the change widens what it
// reaches (scopediff.Wider): an edit that leaves a raw profile no wider goes through as before,
// and a policy written over an existing raw profile is never refused for it. The policies it asks
// are those of the revision the change leaves, so a policy put in the same change counts.
func (s *Service) needsProxyProblems(p *proposal) []Problem {
	if len(p.change.Put.Profiles) == 0 {
		return nil
	}
	live, next := rowIndex(p.base), rowIndex(p.next)
	declared := s.kinds().Kinds()
	var problems []Problem
	for _, written := range p.change.Put.Profiles {
		row, held := next.profiles[written.Name]
		if !held || row.BindingAppID != "" {
			continue
		}
		credential, ok := next.credentials[row.Credential]
		if !ok {
			continue
		}
		kind, err := row.Kind(credential.Attributes.Legacy[policy.TagProxy], declared)
		if err != nil || kind != nil {
			// Behind a kind, or a kind nobody can read, which the host rule refuses first.
			continue
		}
		after, err := scopediff.Of(row, credential, s.kinds(), 0)
		if err != nil {
			continue
		}
		if was, bound := live.profiles[row.Name]; bound {
			before, err := scopediff.Of(was, credential, s.kinds(), 0)
			if err == nil && len(scopediff.Wider(before, after)) == 0 {
				// No wider than it was: the same raw profile, kept as it is.
				continue
			}
		}
		problems = append(problems, s.policiesOver(p.next, row, len(after.Repositories) > 0)...)
	}
	return problems
}

// decidesTokens reports whether a policy can decide who is handed a token: one on use or on app-field, and
// one whose action scope names no one action. One on another action, such as administer or app-operation,
// limits no token.
func decidesTokens(parsed cedarpolicy.Policy) bool {
	switch policy.Action(parsed.ActionScope()) {
	case "", policy.ActionUse, policy.ActionAppField:
		return true
	}
	return false
}

// policiesOver is the refusal of each policy of the revision that covers the profile, by the scope its
// text names and never by the row's stored list of credentials, and that reads a field of a request the
// profile cannot be held to.
func (s *Service) policiesOver(rows policyrev.Rows, row policyrev.ProfileRow, lists bool) []Problem {
	var problems []Problem
	for _, written := range rows.Policies {
		parsed, err := cedarpolicy.ParsePolicyUnchecked(written.ID, written.Text)
		if err != nil || !decidesTokens(parsed) || !policyCoversProfile(parsed, row, row.Name) {
			continue
		}
		fields := parsed.RequestFields()
		if len(fields) == 0 {
			continue
		}
		if slices.Equal(fields, []string{repositoryField}) {
			if lists {
				continue
			}
			problems = append(problems, problem("profile", row.Name, ReasonProfileNeedsProxy,
				"it is served behind no proxy and lists no repository, so its token reaches every repository of the installation, and the policy %s limits it by repository: list the repositories it is for",
				written.ID))
			continue
		}
		problems = append(problems, problem("profile", row.Name, ReasonProfileNeedsProxy,
			"it is served behind no proxy, so its token is handed to the session and no request of it is decided, and the policy %s limits it by %s",
			written.ID, fields[0]))
	}
	return problems
}
