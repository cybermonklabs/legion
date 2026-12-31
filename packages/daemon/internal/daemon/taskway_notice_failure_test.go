package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestATaskNoticeAfterADaemonRestartHasANewKey(t *testing.T) {
	t.Parallel()
	first := newNoticeRigOf(t)
	first.pass()
	second := newNoticeRigOf(t)
	second.at = first.at.Add(time.Nanosecond)
	second.pass()
	if len(first.sent) != 1 || len(second.sent) != 1 {
		t.Fatalf("notices before/after restart = %d/%d, want one each", len(first.sent), len(second.sent))
	}
	if first.sent[0].IdempotencyKey == second.sent[0].IdempotencyKey {
		t.Fatalf("the notice after restart reuses %q", first.sent[0].IdempotencyKey)
	}
}

func TestARefusedTaskNoticeWaitsAndLetsTheOtherLaunchHaveItsTurn(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	second := first
	second.Launch, second.BindingID = 2, "binding-2"
	rig := newTaskNoticeRig(t, givesWork, []store.SavedTaskLaunch{first, second})
	rig.authority.current = []store.SavedTaskLaunch{first, second}
	var sent []notify.Message
	refused := true
	rig.notices.send = func(_ context.Context, message notify.Message) error {
		sent = append(sent, message)
		if refused {
			return errors.New("the target session is not live")
		}
		return nil
	}
	rig.pass()
	if len(sent) != 2 {
		t.Fatalf("one refused notice allowed %d launches their turn, want both", len(sent))
	}
	rig.at = rig.at.Add(taskNoticePace)
	rig.pass()
	if len(sent) != 2 || rig.authority.asked != 2 {
		t.Fatalf("the sender was asked %d times and Dispatch %d before the next notice was due", len(sent), rig.authority.asked)
	}
	refused = false
	rig.at = rig.at.Add(taskNoticeFirstRepeat)
	rig.pass()
	if len(sent) != 4 {
		t.Fatalf("the refused notices were never tried again: %d sends", len(sent))
	}
}
