package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
)

func TestATakeOverHandsOverADirectMessageStoredUnderTheProjectForm(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"INFRA", contracts.NoProject} {
		t.Run(project, func(t *testing.T) {
			t.Parallel()
			rig := newCopiesRig(t)
			oldID, nextID, role := "ses_forms_old_"+id.New(), "ses_forms_next_"+id.New(), "forms-role-"+id.New()
			setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: copiesRelayCopyHeld(role)})
			old, _, roleEvents := rig.handoverUnread(t, oldID, "old-process", "agent", 0, role)
			rig.crash(t, oldID, old)
			item := contracts.AgentSendEnvelope(oldID, project, id.New(), contracts.Message{Source: "dispatch", Text: "an unread project-form direct message"})
			if _, err := rig.harness.client.PublishAckWithin(rig.ctx, item); err != nil {
				t.Fatal(err)
			}
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
			taker := rig.startTaker(t, nextID)
			rig.claimReplacing(t, nextID, role, oldID, "")
			received := copiesReceived{}
			rig.throughHandover(t, taker, nextID, role, received)
			copiesRequireEach(t, received, nextID, append(roleEvents, item.EventID)...)
			if copies := rig.handedOverCopies(t, nextID, item.EventID); copies != 1 {
				t.Fatalf("successor has %d copies of the project-form direct message, want 1", copies)
			}
		})
	}
}
