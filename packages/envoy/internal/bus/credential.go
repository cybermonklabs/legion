package bus

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natscred"
)

// Credential settings keep their bus spellings; natscred owns the environment rules.
const (
	nkeySeedFileVariable        = natscred.NkeySeedFileEnvVar
	NkeySeedEnvVar              = natscred.NkeySeedEnvVar
	ServiceTokenFileEnvVar      = natscred.ServiceTokenFileEnvVar
	ServiceGoogleAudienceEnvVar = natscred.ServiceGoogleAudienceEnvVar
)

// credential reads the shared environment rules and runs a service's keeper beside each
// connection. The public parser itself never starts a keeper or connects.
func credential(lookup func(string) (string, bool)) (nats.Option, error) {
	option, keeper, err := natscred.FromEnvironment(lookup)
	if err != nil || keeper == nil {
		return option, err
	}
	return allOf(option, keepAlongside(keeper)), nil
}

// ConnectsAsStaticUser reports whether a process whose environment lookup reads connects to NATS as
// an nkey user (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED) and with no service token: a user whose grant
// is the hub's own configuration, not the auth service's answer (internal/cipher/natscallout). Such
// a grant holds no call the auth service alone grants, PrivateProjectsBucket's among them, so a
// caller that would make one asks nothing: the server would refuse it.
func ConnectsAsStaticUser(lookup func(string) (string, bool)) bool {
	set := func(name string) bool { _, ok := lookup(name); return ok }
	return (set(nkeySeedFileVariable) || set(NkeySeedEnvVar)) && !set(ServiceTokenFileEnvVar) && !set(ServiceGoogleAudienceEnvVar)
}

// keepAlongside runs keeper beside the connection the options it applies to make, from that
// connection's first connect until it closes: the service's keeper reconnects it with a later
// token before the user its current one was admitted as expires, and ends when the connection
// closes, by any path (natscred.Keeper), the discard of a replacement that clears the
// connection's ClosedCB among them (ensureConnWithContext). The ConnectedCB the options already
// hold runs as before.
func keepAlongside(keeper natscred.Keeper) nats.Option {
	return func(o *nats.Options) error {
		connected := o.ConnectedCB
		o.ConnectedCB = func(nc *nats.Conn) {
			go keeper.Keep(context.Background(), nc)
			if connected != nil {
				connected(nc)
			}
		}
		return nil
	}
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
func WithCredential(option nats.Option, keeper natscred.Keeper) DialOption {
	credential := allOf(option)
	if keeper != nil {
		credential = allOf(option, keepAlongside(keeper))
	}
	return func(o *connectOpts) { o.credential = credential }
}

// connectCredential is the credential every connection of a client presents: WithCredential's
// when the client was given one, and otherwise the one environment names (credential).
func (o connectOpts) connectCredential(environment func(string) (string, bool)) (nats.Option, error) {
	if o.credential != nil {
		return o.credential, nil
	}
	return credential(environment)
}

// HoldsSeed is natscred.HoldsSeed under the bus's name, which infra/ and internal/cipher/config read.
var HoldsSeed = natscred.HoldsSeed
