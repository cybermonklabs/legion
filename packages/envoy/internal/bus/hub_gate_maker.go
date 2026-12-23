package bus

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsversion"
)

// HubGateMaker makes the hub gate of service over connections, as NewHubGate does: a service on the
// hub takes one, so a test can give it NewHubGateForTest under a rule of the test's own.
type HubGateMaker func(service natsversion.Service, connections ...func() *nats.Conn) *HubGate

// HubBuild is the version and git_commit of the INFO the bus's dialer kept for the server the
// client's connection is on now, as a HubGate reads them, so a service logs the build each of its
// checks read. It waits for a connection that is reconnecting as a HubGate's check does.
func (c *Client) HubBuild(ctx context.Context) (natsversion.HubBuild, error) {
	conn := c.Connection()
	if conn == nil {
		return natsversion.HubBuild{}, errors.New("the client has no connection")
	}
	build, _, err := connectedHubBuild(ctx, conn)
	return build, err
}
