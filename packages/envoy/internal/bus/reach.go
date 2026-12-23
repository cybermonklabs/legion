package bus

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/natsurl"
)

// AllowRemoteEnvVar opts a run into remote NATS reach under natsurl's rule.
const AllowRemoteEnvVar = natsurl.AllowRemoteEnvVar

// ErrRemoteNATS is the shared refusal of a NATS server this machine does not run.
var ErrRemoteNATS = natsurl.ErrRemoteNATS

// ErrUnreadableNATSURL marks a refusal before dialing a server URL nats.go would not read as written.
var ErrUnreadableNATSURL = errors.New("cannot be read")

// refuseRemoteNATS reports the first of urls, the list as it was configured, that names another
// machine, unless the run opted in through lookup (the connect's environment, WithEnvironment). An
// empty urls is nats.go's own default, this machine's server, and passes, and so does a blank
// entry, which the connect drops (natsurl.Check). A set SOCKS5ProxyEnvVar is remote reach whatever
// the URLs say: the proxy chooses the server a connection reaches, so a loopback URL no longer
// names this machine's.
//
// The refusal names the URL by its position in urls alone (`NATS server URL 2 of 3`), never by any
// of its text, and so does every line the bus logs about a server (serverOf, natsconn.ConnectionClass). A
// caller splits its list on commas, so a token or password holding ",nats://" (or tls, ws or wss)
// leaves its head a URL of its own, whose host is a piece of the credential: natsurl's tail rule
// lets such a list through, since a later URL that carries a user name and names a NATS scheme is
// one a person writes, and nothing that reads the head can tell it from a host.
func refuseRemoteNATS(urls []string, lookup func(string) (string, bool)) error {
	if allow, _ := lookup(AllowRemoteEnvVar); allow == "1" {
		return nil
	}
	if _, set := lookup(SOCKS5ProxyEnvVar); set {
		// Not the value: a proxy can be written with credentials, and this refusal is logged.
		return fmt.Errorf("%w: %s is set, which sends every connection through a proxy that chooses the server (set %s=1 to reach it)", ErrRemoteNATS, SOCKS5ProxyEnvVar, AllowRemoteEnvVar)
	}
	for index, raw := range urls {
		if strings.TrimSpace(raw) == "" || LocalNATSURL(raw) {
			continue
		}
		return fmt.Errorf("%w: NATS server URL %d of %d names another machine (set %s=1 to reach it)", ErrRemoteNATS, index+1, len(urls), AllowRemoteEnvVar)
	}
	return nil
}

// checkedNATSURLs is urls trimmed, the list Dial and newClient dial, or a refusal naming by its
// position the first URL nats.go would read other than as written (natsurl.Check), before any
// dial: refuseRemoteNATS reads no URL of a run that may reach remote NATS, so this reads them for
// every run. nats.go would refuse such a URL with url.Parse's error, which quotes it whole, after
// the connect's ten attempts, or dial a credential's head as a host name and log it.
func checkedNATSURLs(urls []string) ([]string, error) {
	trimmed, position, why := natsurl.Check(urls)
	if why != "" {
		return nil, fmt.Errorf("bus: NATS server URL %d of %d %w: %s", position, len(urls), ErrUnreadableNATSURL, why)
	}
	return trimmed, nil
}

// LocalNATSURL checks whether a URL names this machine without resolving its host.
var LocalNATSURL = natsurl.LocalNATSURL

// LoopbackNATSServer names the loopback server a URL names, read as LocalNATSURL reads it.
var LoopbackNATSServer = natsurl.LoopbackNATSServer

// NATSURLWithoutUserinfo renders raw, a configured NATS server URL, for a log line or an error
// that is logged, with no userinfo at all. nats.go authenticates with the URL's userinfo
// (connectProto, nats.go v1.55.0 nats.go:3133-3143): a user name alone is a token and
// user:password a password, so both parts are the credential, and url.URL.Redacted, which keeps
// the user name, would log a token whole. raw is read as LocalNATSURL reads it. A URL with no "@"
// carries no userinfo and comes back as written. Any other comes back as nothing that preceded an
// "@" in it: parsed and rendered without its userinfo when that leaves no "@", and otherwise -
// a URL that does not parse, or one with an "@" past its authority - as what follows its last "@".
// bus.Connect refuses both of those before any dial (natsurl.Refusal).
func NATSURLWithoutUserinfo(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.Contains(trimmed, "@") {
		return trimmed
	}
	withScheme := trimmed
	if !strings.Contains(withScheme, "://") {
		withScheme = "nats://" + withScheme
	}
	if parsed, err := url.Parse(withScheme); err == nil {
		parsed.User = nil
		if rendered := parsed.String(); !strings.Contains(rendered, "@") {
			return rendered
		}
	}
	return trimmed[strings.LastIndex(trimmed, "@")+1:]
}
