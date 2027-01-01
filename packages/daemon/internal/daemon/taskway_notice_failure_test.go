package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// TestTheSameMessageGoesOutAgain holds the three cases in which the daemon publishes the message of a launch again. Its key
// stays, so Envoy gives it only to an agent that it did not reach.
func TestTheSameMessageGoesOutAgain(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before func(*taskNoticeRig)
		again  func(*testing.T, *taskNoticeRig) *taskNoticeRig
	}{
		"the publish failed": {before: func(r *taskNoticeRig) {
			send := r.notices.send
			r.notices.send = func(ctx context.Context, m notify.Message) error {
				return errors.Join(send(ctx, m), errors.New("the listener did not answer"))
			}
		}, again: func(_ *testing.T, r *taskNoticeRig) *taskNoticeRig {
			r.passes(taskNoticeRetry - taskNoticePace)
			r.notices.send = func(_ context.Context, m notify.Message) error {
				r.sent = append(r.sent, m)
				return nil
			}
			return r
		}},
		"the daemon starts": {again: func(t *testing.T, r *taskNoticeRig) *taskNoticeRig {
			t.Helper()
			next := newNoticeRigOf(t)
			next.at, next.sent, next.authority = r.at.Add(time.Second), r.sent, r.authority
			next.notices.authority = r.authority
			return next
		}},
		"a pause of the project ends": {again: func(t *testing.T, r *taskNoticeRig) *taskNoticeRig {
			t.Helper()
			r.takes(t, intake.ProjectResumed{Pause: 1})
			return r
		}},
	} {
		for _, read := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", and the agent has read its task"}[read], func(t *testing.T) {
				t.Parallel()
				rig := newNoticeRigOf(t)
				if c.before != nil {
					c.before(rig)
				}
				rig.pass()
				if len(rig.sent) != 1 {
					t.Fatalf("UNKNOWN: the daemon sent %d notices before this case, want one", len(rig.sent))
				}
				rig.at = rig.at.Add(taskNoticePace)
				rig = c.again(t, rig)
				rig.authority.textRead = read
				rig.passes(6 * time.Hour)
				want := 2
				if read {
					want = 1
				}
				if len(rig.sent) != want || rig.sent[0].IdempotencyKey != rig.sent[len(rig.sent)-1].IdempotencyKey {
					t.Fatalf("the daemon sent %+v, want %d, each with the same key", rig.sent, want)
				}
			})
		}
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
	rig.at = rig.at.Add(taskNoticeRetry)
	rig.pass()
	if len(sent) != 4 {
		t.Fatalf("the refused notices were never tried again: %d sends", len(sent))
	}
}
