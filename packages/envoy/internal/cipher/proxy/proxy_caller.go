// packages/envoy/internal/cipher/proxy/proxy_caller.go
// The caller a proxy credential's user names (proxyCaller), which each line of the calls it makes
// names beside the grant's own record.
package proxy

import "github.com/sjawhar/envoy/cipheraddr"

// proxyCaller holds the optional session, machine and invocation from the proxy user
// (cipheraddr.AirlockProxyCaller). These self-asserted fields are only for logs: a
// grant can cover several sessions and cannot identify the individual caller.
type proxyCaller struct {
	session, machine, invocation string
}

// proxyCallerOf is the caller user names (cipheraddr.AirlockProxyCaller), and none for a user of
// any other form.
func proxyCallerOf(user string) proxyCaller {
	session, machine, invocation, ok := cipheraddr.AirlockProxyCaller(user)
	if !ok {
		return proxyCaller{}
	}
	return proxyCaller{session: session, machine: machine, invocation: invocation}
}

// fields is the caller's fields of a line: session, machine and invocation, each where it is
// named.
func (u proxyCaller) fields() []any {
	var fields []any
	for _, field := range [...]struct{ name, value string }{{"session", u.session}, {"machine", u.machine}, {"invocation", u.invocation}} {
		if field.value != "" {
			fields = append(fields, field.name, field.value)
		}
	}
	return fields
}
