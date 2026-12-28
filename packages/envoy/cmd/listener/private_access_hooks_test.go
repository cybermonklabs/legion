//go:build testhooks

package main

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAListenerWhoseCopyLacksTheSessionNarrowsItsAccess: a session's token names PRIV and its next
// one does not. The registration with that one reaches a listener whose copy of the session registry
// does not hold the session yet, and fails. PRIV's records reach the session no more, whether that
// listener's own read of the entry from the leader answers or fails. It fails where that listener
// decides by its own copy alone, and where it takes a failed read for an entry that loses nothing.
func TestAListenerWhoseCopyLacksTheSessionNarrowsItsAccess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		failed error
	}{{"the leader answers", nil}, {"the leader read fails", errors.New("the leader of the session registry does not answer")}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			narrowsWhereTheCopyLacksTheSession(t, row.failed)
		})
	}
}

func narrowsWhereTheCopyLacksTheSession(t *testing.T, failed error) {
	t.Helper()
	private := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond})
	private.makePrivate(t, "INFRA")
	private.makePrivate(t, "PRIV")
	c := &accessCase{rig: private.edgeRig, private: private}
	lacking, err := session.OpenSessionRegistry(t.Context(), c.rig.harness.client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's session registry: %v", err)
	}
	lacking.StopWatch()
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	c.register(t, http.StatusOK, c.token("INFRA", "PRIV"), c.topics("INFRA", "PRIV")...)
	c.requireNone(t)
	if _, err := lacking.Get(accessSession); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the other listener's copy holds the session: %v", err)
	}

	if failed != nil {
		t.Cleanup(lacking.SetStoredByWriterSeamForTest(accessSession, session.SessionEntry{}, false, failed))
	}
	restore := limitMessageSize(t, c.rig.relayRig, "KV_"+bus.InterestBucket, 1)
	c.registerElsewhere(t, lacking, http.StatusRequestEntityTooLarge, c.token("INFRA"), append(c.topics("INFRA"), "notifications.dispatch.issue.OSS.>")...)
	restore()

	testwait.Until(t, "the relaying listener's copy to hold the narrowed access", func() ([]string, bool) {
		entry, err := c.rig.deps.sessions.Get(accessSession)
		return entry.Projects, err == nil && slices.Equal(entry.Projects, []string{"INFRA"})
	})
	own := c.record(t, "INFRA", true)
	c.record(t, "PRIV", true)
	requireFrames(t, c.standIn.receive(t, 1), own)
	c.requireNone(t)
}
