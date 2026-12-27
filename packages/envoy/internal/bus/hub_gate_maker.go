package bus

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/natsversion"
)

// HubGateMaker makes the hub gate of service over clients, as NewHubGate does: a service on the
// hub takes one, so a test can give it NewHubGateForTest under a rule of the test's own.
type HubGateMaker func(service natsversion.Service, clients ...*Client) *HubGate

// HubBuild is the version and git_commit of the INFO the bus's dialer kept for the server the
// client's connection is on now. It waits for a reconnect as a HubGate's check does.
// Use HubGate.ServingWithBuilds to log a verdict's builds; a reconnect can change HubBuild after
// that verdict was decided.
func (c *Client) HubBuild(ctx context.Context) (natsversion.HubBuild, error) {
	conn := c.Connection()
	if conn == nil {
		return natsversion.HubBuild{}, errors.New("the client has no connection")
	}
	build, _, err := connectedHubBuild(ctx, conn)
	return build, err
}
