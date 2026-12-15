//go:build unix

package main

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// The writer connects as a user holding exactly natsgrant.EventStore and runs every NATS call it
// makes: setup, rounds with their info reads and stored-message gets, and the read of a range
// again after a ClickHouse restore.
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
	cluster := newFakeCluster(t)
	replica := cluster.replica("first")
	t.Setenv("NATS_NKEY_SEED", seed)
	publishAll(t, js, "notifications.legion.p.state", "first")
	stop := startWriter(t, server.URL(), replica)
	waitUntil(t, "first stored", 15*time.Second, func() bool { return replica.raws()["first"] == 1 })
	stop()
	backup := replica.backup()
	publishAll(t, js, "notifications.dispatch.issue.TEST-1.updated", "second")
	stop = startWriter(t, server.URL(), replica)
	waitUntil(t, "second stored", 15*time.Second, func() bool { return replica.raws()["second"] == 1 })
	stop()
	cluster.restore(backup)
	if got := replica.raws(); got["second"] != 0 {
		t.Fatalf("the restored replica holds %v, want no second: the case judges nothing", got)
	}
	stop = startWriter(t, server.URL(), replica)
	waitUntil(t, "second read again", 15*time.Second, func() bool { return replica.raws()["second"] == 1 })
	publishAll(t, js, "notifications.github.org.repo.pr.1", "third")
	waitUntil(t, "third stored", 15*time.Second, func() bool { return replica.raws()["third"] == 1 })
	stop()
	if got := storedSubjects(replica); !slices.Equal(got, []string{"notifications.dispatch.issue.TEST-1.updated", "notifications.github.org.repo.pr.1", "notifications.legion.p.state"}) {
		t.Fatalf("stored subjects = %v", got)
	}
	if gaps := replica.gapsFinal(); len(gaps) != 0 {
		t.Fatalf("gaps = %v, want none", gaps)
	}
}
