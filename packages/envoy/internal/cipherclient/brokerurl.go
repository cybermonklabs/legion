package cipherclient

import (
	"net/netip"
	"net/url"
	"strings"
)

// TrustedBrokerURL is whether raw is a broker URL a session may send an identity token to: https,
// or plain http on a loopback host. The broker names the audience the token is minted for, so
// whoever answers a plain-http URL on the network could take a token good for themselves.
func TrustedBrokerURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		if strings.EqualFold(host, "localhost") {
			return true
		}
		addr, err := netip.ParseAddr(host)
		return err == nil && addr.IsLoopback()
	}
	return false
}
