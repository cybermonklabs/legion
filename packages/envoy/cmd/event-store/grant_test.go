//go:build unix

package main

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// The writer connects as a user holding exactly natsgrant.EventStore and runs every NATS call it
// makes: setup, the durable's create and recreation, pulls, acknowledgements, the coverage check,
// the stored-message read at last_seen and the read-back.
func TestWriterRunsUnderTheEventStoreGrant(t *testing.T) {
	seed, public := testnats.User(t)
	grant := natsgrant.EventStore()
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	admin := testnats.Connect(t, server.AdminURL)
	defer admin.Close()
	js, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "granted")
	tables := newFakeTables()
	_, replica := serveReplica(t, tables)
	t.Setenv("NATS_NKEY_SEED", seed)
	publishAll(t, js, "notifications.legion.p.state", "first")
	stop := startWriter(t, server.URL(), replica)
	waitUntil(t, "first stored", 15*time.Second, func() bool { return tables.raws()["first"] == 1 && settled(js) })
	stop()
	backup := tables.copy()
	publishAll(t, js, "notifications.dispatch.issue.TEST-1.updated", "second")
	stop = startWriter(t, server.URL(), replica)
	waitUntil(t, "second stored", 15*time.Second, func() bool { return tables.raws()["second"] == 1 && settled(js) })
	stop()
	tables.restore(backup)
	stop = startWriter(t, server.URL(), replica)
	waitUntil(t, "second read back", 15*time.Second, func() bool { return tables.raws()["second"] == 1 })
	if err := js.DeleteConsumer(streamName, natsgrant.EventStoreDurable); err != nil {
		t.Fatal(err)
	}
	publishAll(t, js, "notifications.github.org.repo.pr.1", "third")
	waitUntil(t, "third stored after the durable's recreation", 15*time.Second, func() bool { return tables.raws()["third"] == 1 })
	stop()
	if got := tables.subjects(); !slices.Equal(got, []string{"notifications.dispatch.issue.TEST-1.updated", "notifications.github.org.repo.pr.1", "notifications.legion.p.state"}) {
		t.Fatalf("stored subjects = %v", got)
	}
	if gaps := tables.gapList(); len(gaps) != 0 {
		t.Fatalf("gaps = %v, want none", gaps)
	}
	if _, err := js.ConsumerInfo(streamName, natsgrant.EventStoreDurable, nats.MaxWait(time.Second)); err != nil {
		t.Fatalf("durable after the run: %v", err)
	}
}
