//go:build unix

package main

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

// storedSubjects is each subject of the replica's events.bus FINAL, sorted.
func storedSubjects(replica *fakeReplica) []string {
	var subjects []string
	for _, row := range replica.busFinal() {
		subjects = append(subjects, row.Subject)
	}
	slices.Sort(subjects)
	return subjects
}

func TestWriterStoresEveryLegionDispatchAndGitHubMessage(t *testing.T) {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "capture")
	replica := newFakeCluster(t).replica("first")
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
	waitUntil(t, "every captured subject stored", 15*time.Second, func() bool { return len(storedSubjects(replica)) >= len(captured) })
	if got := storedSubjects(replica); !slices.Equal(got, captured) {
		t.Fatalf("stored subjects = %v, want %v", got, captured)
	}
}
