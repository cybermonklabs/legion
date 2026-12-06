package boot

import (
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

// Bindings is one provider's own parse of its service bindings. Only the service names it
// registers are policy input; the accounts it binds them to stay the provider's.
type Bindings interface {
	Services() []string
}

// ServiceBindings is every provider's service bindings parsed (LoadServiceBindings), which
// config's policy parse reads the registered services from and config.Load hands the full load
// (LoadWithServiceBindings). Its zero value holds none, so each provider parses its own.
type ServiceBindings struct {
	byKind map[identity.Kind]Bindings
}

// ServiceBindingSettings are the settings LoadServiceBindings reads in this build, sorted and each
// once: no issuer, audience, exchange or credential setting.
func ServiceBindingSettings() []string {
	settings := []string{}
	for _, e := range entries {
		settings = append(settings, e.bindingSettings...)
	}
	slices.Sort(settings)
	return slices.Compact(settings)
}

// LoadServiceBindings parses each provider's service bindings alone (ServiceBindingSettings),
// each refused in its provider's words. It loads no provider, requires no audience and reads no
// file or credential: the audience-dependent refusals stay the full load's, which
// LoadWithServiceBindings runs on this parse.
func LoadServiceBindings(getenv func(string) string) (ServiceBindings, error) {
	bindings := ServiceBindings{byKind: map[identity.Kind]Bindings{}}
	for _, e := range entries {
		if e.parseBindings == nil {
			continue
		}
		parsed, err := e.parseBindings(getenv)
		if err != nil {
			return ServiceBindings{}, err
		}
		bindings.byKind[e.kind] = parsed
	}
	return bindings, nil
}

// Services is the services every provider's bindings register, sorted and each once.
func (b ServiceBindings) Services() []string {
	services := []string{}
	for _, bindings := range b.byKind {
		services = append(services, bindings.Services()...)
	}
	slices.Sort(services)
	return slices.Compact(services)
}
