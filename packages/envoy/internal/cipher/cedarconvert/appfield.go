package cedarconvert

import (
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

func (c *conversion) addAppField(in Inputs) {
	requesters := slices.Clone(in.Legacy.FieldRequesters)
	slices.Sort(requesters)
	requesters = slices.Compact(requesters)
	names := slices.Clone(in.Legacy.FieldSecrets)
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if _, moved := c.servedCredentials[name]; !moved {
			continue
		}
		// The field hands the token past the proxy, so an App that a tag holds to the proxy gets no
		// permit for it, as the broker refuses it today (requests.gitHubAppServable).
		if app := in.Sources[name]; app.ProxyNarrowed || app.ProjectChannels != "" {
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
