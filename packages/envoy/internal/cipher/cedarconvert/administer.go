package cedarconvert

func (c *conversion) addAdministration() {
	for _, row := range c.rows.Credentials {
		c.addPolicy("converted/"+row.Name+"/administer", "permit", row.Name, statement("permit", ownerScope(row.Attributes.Owner), "administer", "resource == "+entity("Credential", row.Name), automaticDecision, "", ""))
	}
}
