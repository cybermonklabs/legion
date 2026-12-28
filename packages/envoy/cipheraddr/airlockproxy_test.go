package cipheraddr

import (
	"net/url"
	"runtime"
	"strings"
	"testing"
)

const airlockProxyTestHost = "broker.internal.example:13381"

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
		"http://" + AirlockProxyUser + ":%zz" + "@" + airlockProxyTestHost: false,
	} {
		if got := NamesAirlockProxy(value); got != want {
			t.Errorf("NamesAirlockProxy(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestAirlockProxyUserRoundTrips(t *testing.T) {
	const session, machine, invocation = "00000000-0000-4000-8000-000000000001", "devbox-1", "0123456789abcdef"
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

func TestAUserOfAMebibyteOfPlusSignsIsReadInFewBytes(t *testing.T) {
	user := AirlockProxyUser + "+" + strings.Repeat("+", 1<<20)
	if s, m, i, ok := AirlockProxyCaller(user); ok {
		t.Fatalf("AirlockProxyCaller of a mebibyte of +: %q, %q, %q, true; want no caller", s, m, i)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	AirlockProxyCaller(user)
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 64<<10 {
		t.Errorf("AirlockProxyCaller of a mebibyte of + allocated %d bytes; want at most 64 KiB", allocated)
	}
}
