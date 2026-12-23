package bus

import (
	"context"
	"net/url"
	"strings"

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

// serviceVariables are the variables a process names a service's platform token with, the ones
// natscred.FromEnvironment presents one from and ServiceCredentialSources names.
var serviceVariables = []string{ServiceTokenFileEnvVar, ServiceGoogleAudienceEnvVar}

// credential reads the shared environment rules and runs a service's keeper beside each
// connection. The public parser itself never starts a keeper or connects.
func credential(lookup func(string) (string, bool)) (nats.Option, error) {
	option, keeper, err := natscred.FromEnvironment(lookup)
	if err != nil || keeper == nil {
		return option, err
	}
	return allOf(option, keepAlongside(keeper)), nil
}

// ServiceCredentialSources names what in a connection's settings would present a service's
// credential, which the auth service (internal/cipher/natscallout) answers with the grant of the
// account the token names: variables, each of the service variables lookup finds set (the list
// credential presents a token from), and positions, the 1-based position in urls of each URL whose
// user info names a service's user (natscred.IsServiceUser) with a password that is not empty.
// nats.go sends such a URL's user and password in its CONNECT in place of every credential the
// options give (connectProto, nats.go v1.55.0 nats.go:3133-3158), and the auth service reads them as
// a service's user and its token. Each URL is read as nats.go reads one, trimmed and with nats://
// added where it names no scheme; one that does not parse names no user, and Connect and Dial
// refuse it before any dial (checkedNATSURLs). It answers names and positions alone, never a value,
// a user, a password or any other part of a URL, so a caller refuses naming these.
func ServiceCredentialSources(lookup func(string) (string, bool), urls []string) (variables []string, positions []int) {
	for _, name := range serviceVariables {
		if _, set := lookup(name); set {
			variables = append(variables, name)
		}
	}
	for index, raw := range urls {
		server := strings.TrimSpace(raw)
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		parsed, err := url.Parse(server)
		if err != nil || parsed.User == nil {
			continue
		}
		if password, ok := parsed.User.Password(); ok && password != "" && natscred.IsServiceUser(parsed.User.Username()) {
			positions = append(positions, index+1)
		}
	}
	return variables, positions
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

// HoldsSeed is natscred.HoldsSeed under the bus's name, which infra/ and internal/cipher/config read.
var HoldsSeed = natscred.HoldsSeed
