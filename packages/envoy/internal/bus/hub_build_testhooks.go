//go:build testhooks

package bus

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsversion"
)

// NewHubGateForTest is NewHubGate checking rule in place of the hub's own rule, which is unset
// until a release hold or the first fixed build, for a test of a service on the hub.
func NewHubGateForTest(service natsversion.Service, rule natsversion.HubRule, connections ...func() *nats.Conn) *HubGate {
	return newHubGate(func(ctx context.Context, read func(context.Context) (natsversion.HubBuild, error)) error {
		return rule.Refusal(ctx, service, read)
	}, connections)
}
