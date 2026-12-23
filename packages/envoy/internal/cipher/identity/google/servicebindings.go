package google

import (
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

// ServiceBindings is BROKER_VM_SERVICES parsed and nothing else: no issuer, audience or exchange
// setting. Its entries keep each account and its text for the full loader's refusals, which still
// run on it (LoadConfigWithServiceBindings); only the service names are policy input (Services).
type ServiceBindings struct {
	entries []serviceAccountEntry
}

// ParseServiceBindings reads BROKER_VM_SERVICES alone, with the parser LoadConfig reads it with,
// and refuses in its words. It reads no other setting, no credential and no file, so the policy
// descriptor's parse can ask for it without loading the provider: the audience it needs is the
// full loader's to require.
func ParseServiceBindings(getenv func(string) string) (ServiceBindings, error) {
	entries, err := parseServiceAccounts("BROKER_VM_SERVICES", getenv("BROKER_VM_SERVICES"))
	return ServiceBindings{entries: entries}, err
}

// Services is the services the bindings register, sorted and each once.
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

// LoadConfigWithServiceBindings is LoadConfig on bindings, the parse the policy descriptor read,
// rather than a second parse of BROKER_VM_SERVICES. Every other setting, and every refusal that
// needs the audience, is LoadConfig's.
func LoadConfigWithServiceBindings(getenv func(string) string, bindings ServiceBindings) (Config, error) {
	return loadConfig(getenv, func() (ServiceBindings, error) { return bindings, nil })
}
