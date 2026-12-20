// packages/envoy/internal/cipher/proxy/proxy_caller.go
// The caller a proxy credential's user names (proxyCaller), which each line of the calls it makes
// names beside the grant's own record.
package proxy

import "github.com/sjawhar/envoy/cipheraddr"

// proxyCaller is the caller a proxy credential's user names, as `agent-secrets gh` writes it for
// each gh call (cipheraddr.AirlockProxyUserFor): the session it runs for, the machine it runs on
// and the invocation, a word of its own per call. Each is "" where the user names none, which is
// every user but that form. It is self-asserted and decides nothing: it is what the call's line
// names, so an hour of calls is counted by session, machine and invocation, which the grant cannot
// name, since every session of a box spends its enrollment's grant.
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
