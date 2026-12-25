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
	option, keeper, err := natscred.FromEnvironment(lookup)
	if err != nil || keeper == nil {
		return option, err
	}
	return allOf(option, keepAlongside(keeper)), nil
}

func ConnectsAsStaticUser(lookup func(string) (string, bool)) bool {
	set := func(name string) bool { _, ok := lookup(name); return ok }
	return (set(nkeySeedFileVariable) || set(NkeySeedEnvVar)) && !set(ServiceTokenFileEnvVar) && !set(ServiceGoogleAudienceEnvVar)
}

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
// and the SOCKS5 proxy (socks5Proxy). A client made with WithoutReconnect runs no keeper: a keeper
// moves its connection to a later token by a reconnect in place (nats.Conn.ForceReconnect), which
// nats.go makes even on a connection made with no reconnect, so such a client's owner ends its
// connection before the token lapses and dials another.
func WithCredential(option nats.Option, keeper natscred.Keeper) DialOption {
	return func(o *connectOpts) { o.credential, o.keeper = allOf(option), keeper }
}

// WithServiceToken has a client connect as user, a service's CONNECT user (natscred.ServiceUser,
// or a kind's own such as natscred.CatchupStoreUser), presenting as the password the platform
// identity token reader answers at each CONNECT, with the keeper that moves a reconnecting
// connection to a later token (natscred.ServiceAs). It is WithCredential of that credential, with
// its rules: the client reads none of the credential variables, and a client made with
// WithoutReconnect runs no keeper.
func WithServiceToken(user string, reader natscred.TokenReader) DialOption {
	return WithCredential(natscred.ServiceAs(reader, user))
}

// presentedCredential is the credential every connection of the client presents: WithCredential's,
// with its keeper unless the client is made WithoutReconnect, or else the one environment names
// (credential).
func (o connectOpts) presentedCredential(environment func(string) (string, bool)) (nats.Option, error) {
	switch {
	case o.credential == nil:
		return credential(environment)
	case o.keeper == nil || o.withoutReconnect:
		return o.credential, nil
	}
	return allOf(o.credential, keepAlongside(o.keeper)), nil
}

var HoldsSeed = natscred.HoldsSeed
