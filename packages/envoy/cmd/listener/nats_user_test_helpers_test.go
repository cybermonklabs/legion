package main

import (
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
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

func entryGrant(t *testing.T, kind, machineID string) testnats.Grant {
	t.Helper()
	entry, err := natsgrant.ListenerEntry(kind, machineID, natslayout.StoreAccountWords(), true)
	if err != nil {
		t.Fatalf("the grant of the auth service's entry of kind %s for %s: %v", kind, machineID, err)
	}
	return serverGrant(entry)
}
