package envoybus

import (
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscred"
)

const (
	ReplicasEnvVar            string = bus.ReplicasEnvVar
	StreamsOperatorMadeEnvVar string = bus.StreamsOperatorMadeEnvVar
)

// ConnectOption changes what ConnectDispatchSessions and ConnectPublisher open.
type ConnectOption func(*connectSettings)

type connectSettings struct{ credential *natscred.Credential }

// WithCredential is what WithRoleServiceCredential is for ConnectRoleService.
func WithCredential(credential natscred.Credential) ConnectOption {
	return func(s *connectSettings) { s.credential = &credential }
}

// credentialOf is nil where no option names a credential, so each dial reads the environment's.
func credentialOf(options []ConnectOption) (bus.DialOption, error) {
	var settings connectSettings
	for _, option := range options {
		option(&settings)
	}
	if settings.credential == nil {
		return nil, nil
	}
	return bus.WithProcessCredential(*settings.credential)
}

func connectOptions(name string, environment func(string) (string, bool)) []bus.ConnectOption {
	return []bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(environment), bus.WithConnectInBackground(), bus.WithSilentCutDetection()}
}
