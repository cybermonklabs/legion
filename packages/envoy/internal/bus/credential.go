package bus

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natscred"
)

const (
	nkeySeedFileVariable        = natscred.NkeySeedFileEnvVar
	NkeySeedEnvVar              = natscred.NkeySeedEnvVar
	ServiceTokenFileEnvVar      = natscred.ServiceTokenFileEnvVar
	ServiceGoogleAudienceEnvVar = natscred.ServiceGoogleAudienceEnvVar
)

func credential(lookup func(string) (string, bool)) (nats.Option, error) {
	return processCredential(natscred.EnvironmentCredential(lookup))
}

func processCredential(c natscred.Credential) (nats.Option, error) {
	option, keeper, err := c.Option()
	if err != nil || keeper == nil {
		return option, err
	}
	return allOf(option, keepAlongside(keeper)), nil
}

func ConnectsAsStaticUser(lookup func(string) (string, bool)) bool {
	return natscred.EnvironmentCredential(lookup).StaticUser()
}

func keepAlongside(keeper natscred.Keeper) nats.Option {
	return func(o *nats.Options) error {
		connected := o.ConnectedCB
		o.ConnectedCB = func(nc *nats.Conn) {
			ctx := context.Background()
			if dialer, ok := nc.Opts.CustomDialer.(*severableDialer); ok {
				ctx = dialer.severing
			}
			go keeper.Keep(ctx, nc)
			if connected != nil {
				connected(nc)
			}
		}
		return nil
	}
}

// WithProcessCredential uses the process credential c without reading credential variables from
// the environment. An unset c presents no credential. Service keepers run beside each connection
// until it closes; their Failed method is inert because every login reads the token again.
func WithProcessCredential(c natscred.Credential) (DialOption, error) {
	option, err := processCredential(c)
	if err != nil {
		return nil, err
	}
	return func(o *connectOpts) { o.credential, o.notConnected = allOf(option), nil }, nil
}

// WithCredential has a client connect as option, a credential the caller holds, such as the one
// natscred.Session returns for a broker session, in place of the one the environment names, with
// keeper running beside each connection the client makes until it closes (keepAlongside); a nil
// keeper runs none, and a nil option presents no credential. With it the client reads none of the
// credential variables, set or not (NATS_NKEY_SEED_FILE, NATS_NKEY_SEED, NATS_SERVICE_TOKEN_FILE
// and NATS_SERVICE_GOOGLE_AUDIENCE; credential), so a process connects as the one identity it was
// handed and never falls back to another. Every other setting the environment names still applies
// as it does without it: the refusal of a server that is not this machine's (refuseRemoteNATS)
// and the SOCKS5 proxy (socks5Proxy).
//
// A first connection with a keeper dials one server at a time and tells the keeper of each that did
// not take it, since nats.go answers for a whole list with its last server's error alone. The
// connection then knows every server for its reconnects. Connect and ConnectOwningStream refuse a keeper.
func WithCredential(option nats.Option, keeper natscred.Keeper) DialOption {
	credential := allOf(option)
	var notConnected func(error)
	if keeper != nil {
		credential, notConnected = allOf(option, keepAlongside(keeper)), keeper.Failed
	}
	return func(o *connectOpts) { o.credential, o.notConnected = credential, notConnected }
}

func (o connectOpts) connectCredential(environment func(string) (string, bool)) (nats.Option, error) {
	if o.credential != nil {
		return o.credential, nil
	}
	return credential(environment)
}

var HoldsSeed = natscred.HoldsSeed
