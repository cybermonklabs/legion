package envoybus

import "github.com/sjawhar/envoy/internal/bus"

const StreamsOperatorMadeEnvVar = bus.StreamsOperatorMadeEnvVar

func connectOptions(name string, environment func(string) (string, bool)) []bus.ConnectOption {
	return []bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(environment), bus.WithConnectInBackground(), bus.WithSilentCutDetection()}
}
