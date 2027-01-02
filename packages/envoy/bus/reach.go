package bus

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/natsurl"
)

const AllowRemoteEnvVar = natsurl.AllowRemoteEnvVar

var ErrRemoteNATS = natsurl.ErrRemoteNATS

var ErrUnreadableNATSURL = errors.New("cannot be read")

func refuseRemoteNATS(urls []string, lookup func(string) (string, bool)) error {
	if allow, _ := lookup(AllowRemoteEnvVar); allow == "1" {
		return nil
	}
	if _, set := lookup(SOCKS5ProxyEnvVar); set {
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

func checkedNATSURLs(urls []string) ([]string, error) {
	trimmed, position, why := natsurl.Check(urls)
	if why != "" {
		return nil, fmt.Errorf("bus: NATS server URL %d of %d %w: %s", position, len(urls), ErrUnreadableNATSURL, why)
	}
	return trimmed, nil
}

var LocalNATSURL = natsurl.LocalNATSURL

var LoopbackNATSServer = natsurl.LoopbackNATSServer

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
