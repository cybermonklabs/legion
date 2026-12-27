package envoybus

import "github.com/sjawhar/envoy/internal/bus"

// ProbeListenerFloor makes one connection named below the listener protocol floor, closes it, and
// reports whether the hub admitted it. A refusal and a hub it cannot reach each return an error.
func ProbeListenerFloor(name string, urls []string, environment func(string) (string, bool)) (admitted bool, err error) {
	conn, err := bus.Dial(name, urls, environment, bus.WithOneTry(), bus.WithListenerProtocol(bus.ListenerProtocolBelowFloor))
	if err != nil {
		return false, err
	}
	conn.Close()
	return true, nil
}
