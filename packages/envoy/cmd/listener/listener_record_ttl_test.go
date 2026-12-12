package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
)

// The listener renews its durable's selection record where it reads it (durableRead, through
// durableInfo, as its monitor's probe does every 30 seconds): a record whose last write is more
// than consumernames.RecordRenewAge old is written again as it is, over the revision the read took,
// and the read answers the durable as before. The control is the same read at the real clock,
// which writes nothing. Run with the durableInfo that renews nothing, the stale row fails.
func TestTheListenerRenewsItsDurablesRecordWhereItReadsIt(t *testing.T) {
	// Not parallel: it moves durableNamesClock, the clock every durable's selection steps read.
	rig := newDurableRig(t, consumernames.ModeFresh)
	rig.bind(t)
	ctx := context.Background()
	store := rig.client.SelectionStore()
	key := consumernames.DurableKey(rig.durable)
	before, written, err := store.Read(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := durableInfo(ctx, rig.client, rig.durable); err != nil {
		t.Fatal(err)
	}
	if _, revision, err := store.Read(ctx, key); err != nil || revision != written {
		t.Fatalf("control: a read at the real clock = revision %d, %v; want nothing written at %d", revision, err, written)
	}
	previous := durableNamesClock
	durableNamesClock = func() time.Time { return time.Now().Add(consumernames.RecordRenewAge + 24*time.Hour) }
	t.Cleanup(func() { durableNamesClock = previous })
	info, renewal, err := durableRead(ctx, rig.client, rig.durable)
	if err != nil || renewal != nil || info.Name != before.Current {
		t.Fatalf("the read of a stale record = %v, renewal %v, %v; want the durable %s and no failure", info, renewal, err, before.Current)
	}
	after, revision, err := store.Read(ctx, key)
	if err != nil || revision == written {
		t.Fatalf("the read of a record %s old wrote nothing: revision %d, %v", consumernames.RecordRenewAge+24*time.Hour, revision, err)
	}
	if after.Current != before.Current || after.Start != before.Start {
		t.Fatalf("the renewal changed the record: %+v, was %+v", after, before)
	}
}

// listenerInstanceFrom takes an instance name of 63 bytes, the host-name limit, and refuses one of
// 64, from ENVOY_INSTANCE_ID and from the host name alike, naming the limit and the name's length:
// every lease record names its holder's instance, so the name's bound is the lease's. Run with the
// listenerInstance that takes any length, both 64-byte rows fail.
func TestAnInstanceNameOverTheHostNameLimitIsRefused(t *testing.T) {
	t.Parallel()
	fits, over := strings.Repeat("a", 63), strings.Repeat("a", 64)
	env := func(value string) func(string) string {
		return func(name string) string {
			if name == "ENVOY_INSTANCE_ID" {
				return value
			}
			return ""
		}
	}
	host := func(name string) func() (string, error) { return func() (string, error) { return name, nil } }
	unreadable := func() (string, error) { return "", errors.New("no host name") }
	for _, row := range []struct {
		name     string
		getenv   func(string) string
		hostname func() (string, error)
		want     string
		refused  string
	}{
		{"ENVOY_INSTANCE_ID of 63 bytes", env(fits), unreadable, fits, ""},
		{"ENVOY_INSTANCE_ID of 64 bytes", env(over), host("pod"), "", "ENVOY_INSTANCE_ID is 64 bytes, over the host-name limit of 63 bytes"},
		{"a host name of 63 bytes", env(""), host(fits), fits, ""},
		{"a host name of 64 bytes", env(""), host(over), "", "the host name is 64 bytes, over the host-name limit of 63 bytes"},
	} {
		got, err := listenerInstanceFrom(row.getenv, row.hostname)
		switch {
		case row.refused == "" && (err != nil || got != row.want):
			t.Errorf("%s: listenerInstanceFrom = %q, %v; want %q", row.name, got, err, row.want)
		case row.refused != "" && (err == nil || !strings.Contains(err.Error(), row.refused)):
			t.Errorf("%s: listenerInstanceFrom = %q, %v; want a refusal naming %q", row.name, got, err, row.refused)
		}
	}
}
