package cedarconvert

import (
	"maps"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

func (c *conversion) addAppOperations(in Inputs) error {
	for _, caller := range slices.Sorted(maps.Keys(in.Legacy.AppOperations)) {
		binding := in.Legacy.AppOperations[caller]
		row, ok := c.servedCredentials[binding.Source]
		if !ok {
			continue
		}
		name := row.Name + ".app-operations." + caller
		if _, exists := c.profiles[name]; exists {
			return duplicateProfile(name)
		}
		c.profiles[name] = policyrev.ProfileRow{Name: name, Credential: row.Name, BindingAppID: binding.AppID}
		accounts := slices.Clone(in.APIAccounts[caller])
		slices.Sort(accounts)
		for i, account := range slices.Compact(accounts) {
			suffix := "/" + caller + "/" + strconv.Itoa(i+1)
			prefix := "converted/" + row.Name
			principal := "principal == " + entity("Workload", account)
			var condition string
			if patterns := in.Legacy.Repositories[account]; len(patterns) != 0 {
				condition = repositories(patterns)
			}
			c.addPolicy(prefix+"/app-operation"+suffix, "permit", row.Name, statement("permit", principal, "app-operation", "resource == "+entity("Profile", name), automaticDecision, condition, ""))
		}
	}
	return nil
}
