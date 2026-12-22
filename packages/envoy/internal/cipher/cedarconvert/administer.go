package cedarconvert

import "github.com/sjawhar/envoy/internal/cipher/policy"

func (c *conversion) addAdministration() {
	for _, row := range c.rows.Credentials {
		owner := row.Attributes.Owner
		if !policy.ValidPersonOwner(owner) && !policy.ValidGroupOwner(owner) {
			continue
		}
		typ, id := principalEntity(owner)
		c.addPolicy("converted/"+row.Name+"/administer", "permit", row.Name, statement("permit", "principal in "+entity(typ, id), "administer", "resource == "+entity("Credential", row.Name), automaticDecision, "", ""))
	}
}
