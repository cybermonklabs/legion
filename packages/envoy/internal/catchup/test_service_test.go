package catchup

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsversion"
)

// newTestService is New for a test of this package, which cannot import catchuptest: unless cfg
// names a hub gate, the service's is a gate of t's under natsversion.HubRule{}, a rule that checks
// no service, so the service serves on any test server whatever hub rule the test binary takes.
func newTestService(t testing.TB, cfg Config) (*Service, error) {
	t.Helper()
	if cfg.HubGate == nil {
		cfg.HubGate = func(service natsversion.Service, connections ...func() *nats.Conn) *bus.HubGate {
			return bus.NewHubGateForTest(t, service, natsversion.HubRule{}, connections...)
		}
	}
	return New(cfg)
}
