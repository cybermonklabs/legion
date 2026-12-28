package cedarconvert

import (
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// addAppField writes who may use the github_app field. Each row permits, and none forbids: what the
// broker's route refuses whatever the setting names (requests.AnswersGitHubAppField) stays refused there.
func (c *conversion) addAppField(in Inputs) {
	requesters := slices.Clone(in.Legacy.FieldRequesters)
	slices.Sort(requesters)
	requesters = slices.Compact(requesters)
	names := slices.Clone(in.Legacy.FieldSecrets)
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if _, moved := c.servedCredentials[name]; !moved || !hasFieldProfile(in, name) {
			continue
		}
		prefix := "converted/" + name
		resource := "resource == " + entity("Credential", name)
		for i, entry := range requesters {
			typ, id := principalEntity(entry)
			c.addPolicy(prefix+"/app-field/requester/"+strconv.Itoa(i+1), "permit", name, statement("permit", "principal in "+entity(typ, id), "app-field", resource, automaticDecision, "", ""))
		}
		if owner := in.Sources[name].Owner; policy.ValidPersonOwner(owner) {
			c.addPolicy(prefix+"/app-field/owner", "permit", name, statement("permit", "principal in "+entity("Person", owner), "app-field", resource, automaticDecision, "", ""))
		}
	}
}

// hasFieldProfile reports whether the applied set serves the App name through a GitHub profile the
// broker's github_app route may answer from (requests.gitHubAppServable). That route hands the token
// past the proxy, so it takes no profile of an App tagged proxy-narrowed or project-channels; the
// proxy tag alone does not stop it. An App the set serves by its own name with no profile has none to
// take, and one whose name the set serves as a profile of another App is refused by that name. The rule
// is written here a second time so that the policy gate, which asks the route itself, can catch a
// mistake in this one.
func hasFieldProfile(in Inputs, name string) bool {
	if own := in.Set.Secrets[name].Profile; own != nil && own.Source != name {
		return false
	}
	for _, served := range in.Set.Secrets {
		if p := served.Profile; p != nil && p.GitHub != nil && p.Source == name && !served.ProxyNarrowed && served.ProjectChannels == "" {
			return true
		}
	}
	return false
}
