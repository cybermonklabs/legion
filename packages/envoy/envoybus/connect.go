package envoybus

import "github.com/cybermonklabs/legion/packages/envoy/internal/bus"

const (
	ReplicasEnvVar            string = bus.ReplicasEnvVar
	StreamsOperatorMadeEnvVar string = bus.StreamsOperatorMadeEnvVar
)

func connectOptions(name string, environment func(string) (string, bool)) []bus.ConnectOption {
	return []bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(environment), bus.WithConnectInBackground(), bus.WithSilentCutDetection()}
}
