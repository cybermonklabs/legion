package cedarconvert

import "github.com/sjawhar/envoy/internal/cipher/policy"

func (c *conversion) addAdministration(administrators string) {
	for _, row := range c.rows.Credentials {
		owner := row.Attributes.Owner
		if owner == policy.OwnerShared || isService(owner) {
			owner = administrators
		}
		if owner == "" {
			continue
		}
		typ, id := principalEntity(owner)
		c.addPolicy("converted/"+row.Name+"/administer", "permit", row.Name, statement("permit", "principal in "+entity(typ, id), "administer", "resource == "+entity("Credential", row.Name), automaticDecision, "", ""))
	}
	if administrators != "" {
		typ, id := principalEntity(administrators)
		c.addPolicy("converted/administrators-broker", "permit", "", statement("permit", "principal in "+entity(typ, id), "administer", "resource == "+entity("Broker", "cipher"), automaticDecision, "", ""))
	}
}
