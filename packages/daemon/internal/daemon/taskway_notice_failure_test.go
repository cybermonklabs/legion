package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

func TestTaskNoticePublicationRetriesAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, acceptedBeforeRestart := range []bool{false, true} {
		name := "publication refused"
		if acceptedBeforeRestart {
			name = "publication accepted but reply lost"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var tries, delivered []notify.Message
			accepted := map[string]bool{}
			publish := func(_ context.Context, msg notify.Message) error {
				tries = append(tries, msg)
				if len(tries) != 1 || acceptedBeforeRestart {
					if !accepted[msg.IdempotencyKey] {
						delivered = append(delivered, msg)
						accepted[msg.IdempotencyKey] = true
					}
				}
				if len(tries) == 1 {
					return errors.New("no publication reply")
				}
				return nil
			}
			first := newNoticeRigOf(t)
			first.notices.send = publish
			first.pass()
			wantBefore := 0
			if acceptedBeforeRestart {
				wantBefore = 1
			}
			if len(tries) != 1 || len(delivered) != wantBefore {
				t.Fatalf("before restart: %d tries, %d accepted, want 1 and %d", len(tries), len(delivered), wantBefore)
			}

			restarted := newNoticeRigOf(t)
			restarted.at = first.at.Add(time.Second)
			restarted.notices.send = publish
			restarted.pass()
			if len(tries) != 2 || len(delivered) != 1 || tries[0] != tries[1] {
				t.Fatalf("after restart: attempts = %+v, delivered = %+v, want two identical attempts and one delivery", tries, delivered)
			}
			msg := delivered[0]
			if msg.IdempotencyKey == "" || msg.Target != startTaskSession || msg.SourceSession != dispatch.DaemonSession("S1") {
				t.Fatalf("delivered %+v, want a keyed notice from the daemon to %s", msg, startTaskSession)
			}
			restarted.passes(time.Hour)
			if len(tries) != 2 {
				t.Fatalf("after one accepted notice: %d tries, want two", len(tries))
			}
		})
	}
}

func TestAnAssignmentPublishedAgainReachesItsSessionOnce(t *testing.T) {
	t.Parallel()
	bus := newSignInRig(t, "S1")
	bus.startListener(t)
	inbox := make(chan idleRigEnvelope, 8)
	sub, err := bus.admin.Subscribe(idleRigDeliverSubjectPrefix+startTaskSession, func(message *nats.Msg) {
		if message.Header.Get(idleRigProbeHeader) != "1" {
			var envelope idleRigEnvelope
			if err := json.Unmarshal(message.Data, &envelope); err != nil {
				t.Errorf("read the Envoy delivery: %v", err)
			} else {
				inbox <- envelope
			}
		}
		_ = message.Respond([]byte(idleRigRelayDone))
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := bus.admin.Flush(); err != nil {
		t.Fatal(err)
	}
	status, body := bus.listener.call("/v1/interests/subscribe", map[string]any{
		"session_id": startTaskSession, "topics": []string{}, "self_subscribed": true,
		"delivery": map[string]any{"consumer": true, "epoch": "assignment-test"},
	})
	if status != http.StatusOK {
		t.Fatalf("register the worker session: %d %s", status, body)
	}

	publisher := notify.New(bus.listener.url, bus.listener.bearer)
	var attempts []notify.Message
	send := func(ctx context.Context, message notify.Message) error {
		attempts = append(attempts, message)
		if err := publisher.Send(ctx, message); err != nil {
			t.Fatalf("publish the task notice: %v", err)
		}
		if len(attempts) == 1 {
			return errors.New("lost the acknowledgment of the published notice")
		}
		return nil
	}
	first := newNoticeRigOf(t)
	first.notices.send = send
	first.pass()
	first.at = first.at.Add(30 * time.Second)
	first.pass()
	restarted := newNoticeRigOf(t)
	restarted.at, restarted.notices.send = first.at.Add(time.Minute), send
	restarted.pass()
	restarted.at = restarted.at.Add(time.Minute)
	restarted.takes(t, intake.ProjectResumed{Pause: 1})
	restarted.pass()
	if len(attempts) != 4 || attempts[0].IdempotencyKey == "" {
		t.Fatalf("the daemon published %+v, want a keyed first send, retry, boot and resume", attempts)
	}
	for _, attempt := range attempts[1:] {
		if attempt != attempts[0] {
			t.Fatalf("the daemon changed %+v to %+v when publishing again", attempts[0], attempt)
		}
	}

	// A following message bounds the count even if a retry is still in flight.
	const barrier = "after the assignment publications"
	if err := publisher.Send(t.Context(), notify.Message{Target: startTaskSession, SourceSession: attempts[0].SourceSession,
		Text: barrier, IdempotencyKey: "assignment-test-barrier", LiveOnly: true}); err != nil {
		t.Fatal(err)
	}
	var deliveries []idleRigEnvelope
	for {
		got := testwait.Receive(t, "the Envoy session delivery", inbox)
		if got.PayloadSummary == barrier {
			break
		}
		deliveries = append(deliveries, got)
	}
	summary, _, _ := strings.Cut(attempts[0].Text, "\n")
	if len(deliveries) != 1 || deliveries[0].EventID == "" || deliveries[0].PayloadSummary != summary || deliveries[0].Payload != attempts[0].Payload {
		t.Fatalf("the session got %+v after four publications, want exactly one task notice", deliveries)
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
