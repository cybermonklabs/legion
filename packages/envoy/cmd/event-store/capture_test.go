//go:build unix

package main

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestWriterStoresEveryLegionDispatchAndGitHubMessage(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "capture")
	tables := newFakeTables()
	_, replica := serveReplica(t, tables)
	startWriter(t, url, replica)
	for _, subject := range []string{"notifications.agent.ses_1", "notifications.role.architect", "notifications.slack.channel"} {
		publishAll(t, js, subject, "excluded "+subject)
	}
	captured := []string{
		"notifications.dispatch.issue.TEST-1.updated",
		"notifications.github.org.repo.pr.17",
		"notifications.legion.p.agents.ses_1",
		"notifications.legion.p.state",
		"notifications.legion.p.wake",
		"notifications.legion.p.worker",
		"notifications.legion.wake",
	}
	for _, subject := range captured {
		publishAll(t, js, subject, "captured "+subject)
	}
	waitUntil(t, "every captured subject stored", 15*time.Second, func() bool { return len(tables.subjects()) >= len(captured) })
	if got := tables.subjects(); !slices.Equal(got, captured) {
		t.Fatalf("stored subjects = %v, want %v", got, captured)
	}
}

func TestRunningWriterRecreatesItsDeletedDurable(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "durable")
	tables := newFakeTables()
	_, replica := serveReplica(t, tables)
	startWriter(t, url, replica)
	publishAll(t, js, "notifications.legion.p.state", "before-delete")
	waitUntil(t, "the first message stored", 15*time.Second, func() bool { return tables.raws()["before-delete"] == 1 && settled(js) })
	if err := js.DeleteConsumer(streamName, "event-store"); err != nil {
		t.Fatal(err)
	}
	publishAll(t, js, "notifications.legion.p.state", "after-delete")
	waitUntil(t, "the message published after the delete stored", 15*time.Second, func() bool { return tables.raws()["after-delete"] == 1 })
	if got := tables.raws(); got["before-delete"] != 1 || len(got) != 2 {
		t.Fatalf("stored rows = %v, want each message once", got)
	}
	if gaps := tables.gapList(); len(gaps) != 0 {
		t.Fatalf("gaps = %v, want none: nothing expired", gaps)
	}
}
