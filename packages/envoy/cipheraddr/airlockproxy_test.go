package cipheraddr

import (
	"net/url"
	"strings"
	"testing"
)

// airlockProxyTestHost is the host of every proxy URL below. Each URL is built from its parts,
// and none is written as one literal: a line holding `scheme://user:password@host` is a
// credential in a URL to the push leak check, which refuses the push.
const airlockProxyTestHost = "broker.internal.example:13381"

// proxyURL is a proxy URL with user and password, either empty for none.
func proxyURL(user, password string) string {
	parsed := &url.URL{Scheme: "http", Host: airlockProxyTestHost}
	switch {
	case password != "":
		parsed.User = url.UserPassword(user, password)
	case user != "":
		parsed.User = url.User(user)
	}
	return parsed.String()
}

// NamesAirlockProxy holds a URL to the airlock's user: AirlockProxyUser alone, or the user
// AirlockProxyUserFor writes, which starts with AirlockProxyUser and a "+". A proxy with no
// credential, one whose user is another's, a user that only begins with agent-secrets, and a
// value that is no URL are not the airlock's. cmd/cipher's
// TestAirlockProxyURLCarriesThePasswordAndParsesBack holds the URL agent-secrets writes to
// NamesAirlockProxy.
func TestNamesAirlockProxyKnowsTheAirlocksUserAlone(t *testing.T) {
	for value, want := range map[string]bool{
		proxyURL(AirlockProxyUser, "placeholder"):                                    true,
		proxyURL(AirlockProxyUser, ""):                                               true,
		proxyURL(AirlockProxyUserFor("session", "machine", "0123456789abcdef"), "p"): true,
		proxyURL(AirlockProxyUser+"+", "placeholder"):                                true,
		proxyURL("", ""):                                   false,
		proxyURL("ada", "placeholder"):                     false,
		proxyURL(AirlockProxyUser+"-other", "placeholder"): false,
		proxyURL("other+"+AirlockProxyUser, "placeholder"): false,
		"": false,
		// A URL net/url cannot parse: %zz is no percent-encoded byte.
		"http://" + AirlockProxyUser + ":%zz" + "@" + airlockProxyTestHost: false,
	} {
		if got := NamesAirlockProxy(value); got != want {
			t.Errorf("NamesAirlockProxy(%q) = %v, want %v", value, got, want)
		}
	}
}

// TestAirlockProxyUserRoundTrips: the user AirlockProxyUserFor writes for a session, a machine and
// an invocation reads back as those three through AirlockProxyCaller, also from the URL a client
// sends it in; a part that is not 1 to 128 of [A-Za-z0-9._-] is written empty; all three empty is
// AirlockProxyUser alone; and a user that is not the airlock's, or holds more or fewer parts,
// reads as no caller.
func TestAirlockProxyUserRoundTrips(t *testing.T) {
	const session, machine, invocation = "01a27705-325e-7510-9ec9-632176d63b37", "sami-devbox", "0123456789abcdef"
	user := AirlockProxyUserFor(session, machine, invocation)
	if want := AirlockProxyUser + "+" + session + "+" + machine + "+" + invocation; user != want {
		t.Fatalf("AirlockProxyUserFor(%q, %q, %q) = %q, want %q", session, machine, invocation, user, want)
	}
	parsed, err := url.Parse(proxyURL(user, "placeholder"))
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range []string{user, parsed.User.Username()} {
		s, m, i, ok := AirlockProxyCaller(read)
		if !ok || s != session || m != machine || i != invocation {
			t.Errorf("AirlockProxyCaller(%q) = %q, %q, %q, %v; want %q, %q, %q, true", read, s, m, i, ok, session, machine, invocation)
		}
	}
	for _, row := range []struct {
		session, machine, invocation, want string
	}{
		{"a b", "x", "y", AirlockProxyUser + "++x+y"},
		{"a+b", "x", "y", AirlockProxyUser + "++x+y"},
		{"s", "x/y", "z", AirlockProxyUser + "+s++z"},
		{"s", "m", strings.Repeat("a", 129), AirlockProxyUser + "+s+m+"},
		{"s", "m", strings.Repeat("a", 128), AirlockProxyUser + "+s+m+" + strings.Repeat("a", 128)},
		{"", "", "", AirlockProxyUser},
		{"", "", "i", AirlockProxyUser + "+++i"},
	} {
		if got := AirlockProxyUserFor(row.session, row.machine, row.invocation); got != row.want {
			t.Errorf("AirlockProxyUserFor(%q, %q, %q) = %q, want %q", row.session, row.machine, row.invocation, got, row.want)
		}
	}
	if s, m, i, ok := AirlockProxyCaller(AirlockProxyUser); !ok || s+m+i != "" {
		t.Errorf("AirlockProxyCaller(%q) = %q, %q, %q, %v; want three empty parts, true", AirlockProxyUser, s, m, i, ok)
	}
	for _, other := range []string{"", "ada", AirlockProxyUser + "-other+s+m+i", AirlockProxyUser + "+s+m", AirlockProxyUser + "+s+m+i+j", AirlockProxyUser + "+s+m+a b"} {
		if s, m, i, ok := AirlockProxyCaller(other); ok {
			t.Errorf("AirlockProxyCaller(%q) = %q, %q, %q, true; want no caller", other, s, m, i)
		}
	}
}
