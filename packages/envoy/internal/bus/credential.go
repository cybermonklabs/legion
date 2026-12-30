package bus

import (
	"context"
	"net/url"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natscred"
)

const (
	nkeySeedFileVariable        = natscred.NkeySeedFileEnvVar
	NkeySeedEnvVar              = natscred.NkeySeedEnvVar
	ServiceTokenFileEnvVar      = natscred.ServiceTokenFileEnvVar
	ServiceGoogleAudienceEnvVar = natscred.ServiceGoogleAudienceEnvVar
)

var serviceVariables = []string{ServiceTokenFileEnvVar, ServiceGoogleAudienceEnvVar}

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

func ConnectsAsStaticUser(lookup func(string) (string, bool)) bool {
	return natscred.EnvironmentCredential(lookup).StaticUser()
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
