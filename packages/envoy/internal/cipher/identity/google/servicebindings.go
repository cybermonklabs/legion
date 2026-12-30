package google

import (
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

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

func (b ServiceBindings) MachineService(subject string) string {
	var provider Provider
	read, claimed := provider.ReadSubject(subject)
	if !claimed || read.Kind != identity.SubjectMachine {
		return ""
	}
	for _, entry := range b.entries {
		if entry.account == read.Account.Address {
			return entry.service
		}
	}
	return ""
}

func LoadConfigWithServiceBindings(getenv func(string) string, bindings ServiceBindings) (Config, error) {
	return loadConfigWithPilot(getenv, func() (ServiceBindings, error) { return bindings, nil })
}
