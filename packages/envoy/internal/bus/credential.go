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

// WithCredential has every connection the client makes present credential, the option of a
// natscred credential, in place of the one its environment names, with keeper beside each
// connection from its first connect until it closes (keepAlongside). A client made with
// WithoutReconnect runs no keeper: a keeper moves its connection to a later token by a reconnect
// in place (nats.Conn.ForceReconnect), which nats.go makes even on a connection made with no
// reconnect, so such a client's owner ends its connection before the token lapses and dials
// another.
func WithCredential(credential nats.Option, keeper natscred.Keeper) ConnectOption {
	return clientOption(func(o *connectOpts) { o.credential, o.keeper = credential, keeper })
}

// presentedCredential is the credential every connection of the client presents: WithCredential's,
// with its keeper unless the client is made WithoutReconnect, or else the one its environment
// names (credential).
func (o connectOpts) presentedCredential() (nats.Option, error) {
	switch {
	case o.credential == nil:
		return credential(o.environment)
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
