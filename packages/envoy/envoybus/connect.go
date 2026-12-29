package envoybus

import "github.com/cybermonklabs/legion/packages/envoy/internal/bus"

func connectOptions(name string, environment func(string) (string, bool)) []bus.ConnectOption {
	return []bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(environment), bus.WithConnectInBackground(), bus.WithSilentCutDetection()}
}
