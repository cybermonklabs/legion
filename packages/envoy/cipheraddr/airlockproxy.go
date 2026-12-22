package cipheraddr

import (
	"net/url"
	"regexp"
	"strings"
)

// AirlockProxyUser is the user name of the proxy credential in the airlock proxy URL: the URL
// `agent-secrets NAME -- command` puts in the command's HTTPS_PROXY and https_proxy when the
// broker holds NAME's value back (cmd/cipher's airlock.go), with the grant's proxy password beside
// this name. The proxy authenticates the call by the password alone, and reads the user only for
// the caller its lines name (AirlockProxyCaller, the proxy's proxyCredential), so it is a fixed
// word, or that word and a caller, that says which program built the URL rather than the secret's
// name: a name in a proxy URL reaches a proxy log and a client's own error text.
const AirlockProxyUser = "agent-secrets"

// PlaceholderPrefix opens every placeholder the broker hands a command in place of a value its
// proxy holds, of a kind that sets no placeholder_prefix: a kind of the profiles file that sets one
// opens its placeholders with that prefix in place of this one (proxyrules.Kind.PlaceholderPrefix).
// internal/cipher/placeholder.Prefix, by which the broker mints and masks placeholders, and
// packages/daemon's leakguard.TokenChildKeeps, which tells a gh directory's placeholder by its
// text, read it, so both read one string.
const PlaceholderPrefix = "agent-secrets-placeholder-"

// NamesAirlockProxy reports whether value, the value of a proxy variable such as HTTPS_PROXY, is
// an airlock proxy URL: one whose user is AirlockProxyUser, or the user AirlockProxyUserFor writes
// for one caller, which begins with AirlockProxyUser and a "+". packages/daemon's
// leakguard.TokenChildKeeps reads it, and says why.
func NamesAirlockProxy(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil || parsed.User == nil {
		return false
	}
	user := parsed.User.Username()
	return user == AirlockProxyUser || strings.HasPrefix(user, AirlockProxyUser+"+")
}

// callerPart is the shape of each part of a caller AirlockProxyUserFor writes: 1 to 128 of the
// characters a session id, a host name or an invocation id is written in, none of which is the
// "+" that separates the parts or a character a URL's user must escape.
var callerPart = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// AirlockProxyUserFor is the proxy URL's user `agent-secrets gh` writes for one gh call: the
// session it runs for, the machine it runs on and the invocation, a word of its own per call, each
// after AirlockProxyUser and a "+", so the airlock's line for each call names its caller. The proxy
// takes the password alone and never refuses a call on its user, so the caller is self-asserted,
// and is a count, not a credential. A part outside [A-Za-z0-9._-]{1,128} is written empty; with
// all three empty the user is AirlockProxyUser alone.
func AirlockProxyUserFor(session, machine, invocation string) string {
	parts := []string{session, machine, invocation}
	if session == "" && machine == "" && invocation == "" {
		return AirlockProxyUser
	}
	for i, part := range parts {
		if !callerPart.MatchString(part) {
			parts[i] = ""
		}
	}
	return AirlockProxyUser + "+" + strings.Join(parts, "+")
}

// AirlockProxyCaller is the session, machine and invocation a proxy URL's user names, as
// AirlockProxyUserFor writes it, each "" where it names none: three empty parts for
// AirlockProxyUser alone. ok is false for a user that is not the airlock's, and for one that holds
// other than three parts or a part of another shape.
func AirlockProxyCaller(user string) (session, machine, invocation string, ok bool) {
	if user == AirlockProxyUser {
		return "", "", "", true
	}
	rest, found := strings.CutPrefix(user, AirlockProxyUser+"+")
	if !found {
		return "", "", "", false
	}
	// At most four parts: a fourth is the rest of the user, refused below, so a user of many "+"
	// costs no string header for each.
	parts := strings.SplitN(rest, "+", 4)
	if len(parts) != 3 {
		return "", "", "", false
	}
	for _, part := range parts {
		if part != "" && !callerPart.MatchString(part) {
			return "", "", "", false
		}
	}
	return parts[0], parts[1], parts[2], true
}
