package main

import (
	"net/url"
	"testing"
)

// asListenerUser is uri with the credentials listenerGrantConfig's configuration gives the
// listener's NATS user (asUser).
func asListenerUser(t *testing.T, uri string) string {
	t.Helper()
	return asUser(t, uri, "listener")
}

// asUser is uri with the credentials of a configuration's user whose password is its name. They
// are set through net/url rather than written into the string, so no literal of the form
// scheme://user:password@host stands in the tree.
func asUser(t *testing.T, uri, user string) string {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the server's URL %q: %v", uri, err)
	}
	parsed.User = url.UserPassword(user, user)
	return parsed.String()
}
