// Package hopheader removes from a header the fields that belong to one connection rather than to
// the message it carries (RFC 9110 section 7.6.1): the fixed set httputil.ReverseProxy removes,
// which httputil does not export, and each field the header's own Connection field names. It is
// the one statement of that set for every package of this module that forwards, caches, stores
// or replays a message's headers. It sits at the module's root and imports only the standard
// library, since Dispatch reaches this module only through its public packages
// (.golangci-boundaries.yml, dispatch-reaches-envoy-through-public-packages).
package hopheader

import (
	"net/http"
	"strings"
)

// connectionHeaders belong to one connection, not to the forwarded or stored representation.
// ReverseProxy removes them from requests and responses before forwarding.
var connectionHeaders = []string{
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

// Remove removes the fixed connection fields and each field nominated by Connection.
func Remove(header http.Header) {
	for _, value := range header.Values("Connection") {
		for name := range strings.SplitSeq(value, ",") {
			if name = strings.TrimSpace(name); name != "" {
				header.Del(name)
			}
		}
	}
	for _, name := range connectionHeaders {
		header.Del(name)
	}
}
