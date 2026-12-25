package bus

import (
	"context"

	"github.com/sjawhar/envoy/natsversion"
)

func testerFloor(client *Client) error {
	if testerCtrl("new-listener-floor-as-daemon") {
		return natsversion.ConnectedRefusal(context.Background(), client.Connection())
	}
	return natsversion.ConnectedListenerRefusal(context.Background(), client.Connection())
}
