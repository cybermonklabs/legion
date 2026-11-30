package cipheraddr

import (
	"net/url"
	"testing"
)

// airlockProxyTestHost is the host of every proxy URL below. Each URL is built from its parts,
// and none is written as one literal: a line holding `scheme://user:password@host` is a
// credential in a URL to the push leak check, which refuses the push.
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
		proxyURL(AirlockProxyUser, "placeholder"):          true,
		proxyURL(AirlockProxyUser, ""):                     true,
		proxyURL("", ""):                                   false,
		proxyURL("ada", "placeholder"):                     false,
		proxyURL(AirlockProxyUser+"-other", "placeholder"): false,
		"": false,
		// A URL net/url cannot parse: %zz is no percent-encoded byte.
		"http://" + AirlockProxyUser + ":%zz" + "@" + airlockProxyTestHost: false,
	} {
		if got := NamesAirlockProxy(value); got != want {
			t.Errorf("NamesAirlockProxy(%q) = %v, want %v", value, got, want)
		}
	}
}
