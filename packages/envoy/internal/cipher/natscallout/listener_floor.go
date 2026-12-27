package natscallout

import (
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
)

const (
	// LabelListenerProtocolFloor is the metric reason label for refusing a listener-kind
	// connection whose name carries no readable marker at or above bus.ListenerProtocolFloor.
	LabelListenerProtocolFloor = "listener_protocol_floor"

	// LabelNonListenerProtocolFloor is the metric reason label for refusing a non-listener
	// connection whose name carries a readable marker below bus.ListenerProtocolFloor.
	LabelNonListenerProtocolFloor = "non_listener_protocol_floor"
)

func listenerProtocolRefusal(kind config.NATSServiceKind, name string) *Refusal {
	version, found, err := bus.ParseListenerProtocol(name)
	switch kind {
	case config.NATSListener, config.NATSWebhookListener, config.NATSEdgeListener:
		if err != nil || !found || version < bus.ListenerProtocolFloor {
			return refuse(LabelListenerProtocolFloor, "listener protocol floor: connection must name "+bus.ListenerProtocolMarker(bus.ListenerProtocolFloor)+" or newer")
		}
	default:
		if err == nil && found && version < bus.ListenerProtocolFloor {
			return refuse(LabelNonListenerProtocolFloor, "non-listener protocol floor: connection names a marker below "+bus.ListenerProtocolMarker(bus.ListenerProtocolFloor))
		}
	}
	return nil
}
