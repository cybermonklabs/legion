package main

import (
	"net/url"
	"testing"
)

func asListenerUser(t *testing.T, uri string) string {
	t.Helper()
	return asUser(t, uri, "listener")
}

func asUser(t *testing.T, uri, user string) string {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the server's URL %q: %v", uri, err)
	}
	parsed.User = url.UserPassword(user, user)
	return parsed.String()
}
