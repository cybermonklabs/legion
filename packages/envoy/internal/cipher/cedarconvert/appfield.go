package cedarconvert

import (
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

func (c *conversion) addAppField(in config.LegacyGitHubInputs) {
	requesters := slices.Clone(in.FieldRequesters)
	slices.Sort(requesters)
	requesters = slices.Compact(requesters)
	names := slices.Clone(in.FieldSecrets)
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		row, moved := c.credentials[name]
		if !moved {
			continue
		}
		prefix := "converted/" + name
		resource := "resource == " + entity("Credential", name)
		for i, entry := range requesters {
			typ, id := principalEntity(entry)
			c.addPolicy(prefix+"/app-field/requester/"+strconv.Itoa(i+1), "permit", name, statement("permit", "principal in "+entity(typ, id), "app-field", resource, automaticDecision, "", ""))
		}
		if owner := row.Attributes.Owner; policy.ValidPersonOwner(owner) {
			c.addPolicy(prefix+"/app-field/owner", "permit", name, statement("permit", "principal in "+entity("Person", owner), "app-field", resource, automaticDecision, "", ""))
		}
	}
}
