package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func asListenerUser(t *testing.T, uri string) string {
	t.Helper()
	return parttest.AsUser(t, uri, "listener")
}

func entryGrant(t *testing.T, kind, machineID string) testnats.Grant {
	t.Helper()
	entry, err := natsgrant.ListenerEntry(kind, machineID, natslayout.StoreAccountWords(), true)
	if err != nil {
		t.Fatalf("the grant of the auth service's entry of kind %s for %s: %v", kind, machineID, err)
	}
	return parttest.ServerGrant(entry)
}
