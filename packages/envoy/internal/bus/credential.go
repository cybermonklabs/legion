package bus

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/natscred"
)

// Credential settings keep their bus spellings; natscred owns the environment rules.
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

// ConnectsAsStaticUser reports whether a process whose environment lookup reads connects to NATS as
// an nkey user (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED) and with no service token: a user whose grant
// is the hub's own configuration, not the auth service's answer (internal/cipher/natscallout). Such
// a grant holds no call the auth service alone grants, PrivateProjectsBucket's among them, so a
// caller that would make one asks nothing: the server would refuse it.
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

// CheckUserSeed's refusals: ErrNoSeed of text in which nkeys reads no seed, ErrNotUserSeed of a seed
// of another type than a user's. Neither carries the text.
var (
	ErrNoSeed      = errors.New("bus: no nkey seed")
	ErrNotUserSeed = errors.New("bus: an nkey seed that is not a user's")
)

// CheckUserSeed reports whether seed, a credential file's trimmed contents, is a user nkey seed, the
// credential a connection presents, so a program can refuse a file at its start before it dials. It
// wipes the key it decoded.
func CheckUserSeed(seed []byte) error {
	key, err := nkeys.FromSeed(seed)
	if err != nil {
		return ErrNoSeed
	}
	defer key.Wipe()
	if public, err := key.PublicKey(); err != nil || !nkeys.IsValidPublicUserKey(public) {
		return ErrNotUserSeed
	}
	return nil
}

// HoldsSeed is natscred.HoldsSeed under the bus's name, which infra/ and internal/cipher/config read.
var HoldsSeed = natscred.HoldsSeed
