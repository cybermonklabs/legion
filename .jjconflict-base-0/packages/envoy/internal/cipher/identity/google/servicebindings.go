package google

import "slices"

type ServiceBindings struct {
	entries []serviceAccountEntry
}

func ParseServiceBindings(getenv func(string) string) (ServiceBindings, error) {
	entries, err := parseServiceAccounts("BROKER_VM_SERVICES", getenv("BROKER_VM_SERVICES"))
	return ServiceBindings{entries: entries}, err
}

func (b ServiceBindings) Services() []string {
	services := make([]string, 0, len(b.entries))
	for _, entry := range b.entries {
		services = append(services, entry.service)
	}
	slices.Sort(services)
	return slices.Compact(services)
}

func LoadConfigWithServiceBindings(getenv func(string) string, bindings ServiceBindings) (Config, error) {
	return loadConfigWithPilot(getenv, func() (ServiceBindings, error) { return bindings, nil })
}
