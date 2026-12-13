package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

func TestMessageWakeContextNeverOwnsTheEventTurn(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN must name an isolated test PostgreSQL server")
	}
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%t", restarted), func(t *testing.T) {
			plans := map[string]idleRigPlan{}
			kinds := []string{pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic}
			for _, kind := range kinds {
				plans[kind] = idleRigPlan{TakeTurn: true, Topics: []string{idleRigSubscribedTopic + "." + kind}}
			}
			rig := newIdleWakeRig(t, plans, kinds...)
			for _, order := range []string{"event-before-launch", "event-during-pending-wake", "event-ended-before-explanation"} {
				for _, kind := range kinds {
					t.Run(kind+"/"+order, func(t *testing.T) {
						issue := rig.issue(kind)
						if restarted {
							rig.awaitReleased(rig.issues...)
						} else {
							rig.awaitReleased(issue)
						}
						before := rig.agents.role(issue.key, string(issue.role))
						plan := idleRigPlan{TakeTurn: true, TakeEventTurns: true, Topics: []string{idleRigSubscribedTopic + "." + kind},
							HoldWakeContext: order != "event-before-launch", HoldEventReceipt: order == "event-before-launch",
							HoldEventTurn: order == "event-during-pending-wake"}
						rig.agents.setPlan(issue.key, string(issue.role), plan)
						registrations := before.Registered + 1
						if restarted {
							rig.stopDaemon()
						}
						text := kind + "/" + order
						idleRigSendOriginal(t, rig, issue, kind, text)
						if restarted {
							rig.restart()
						}
						rig.awaitResumed(issue, registrations)
						seen := func() idleRigRole { return rig.agents.role(issue.key, string(issue.role)) }
						if order == "event-before-launch" {
							idleRigEventually(t, "context saved before the stored original is taken", func() bool { return len(seen().Contexts) == len(before.Contexts)+1 })
							plan.HoldEventReceipt = false
							rig.agents.setPlan(issue.key, string(issue.role), plan)
						} else {
							idleRigEventually(t, "the original's own turn starts", func() bool { return len(seen().Turns) > len(before.Turns) })
							if order == "event-ended-before-explanation" {
								idleRigEventually(t, "the original's own turn ends", func() bool { return !seen().Turns[len(before.Turns)].EndedAt.IsZero() })
							}
							plan.HoldWakeContext = false
							rig.agents.setPlan(issue.key, string(issue.role), plan)
							idleRigEventually(t, "context saved independently of the event turn", func() bool { return len(seen().Contexts) == len(before.Contexts)+1 })
							if order == "event-during-pending-wake" && !seen().Turns[len(before.Turns)].EndedAt.IsZero() {
								t.Fatal("busy-order barrier did not hold the original turn until context was saved")
							}
							plan.HoldEventTurn = false
							rig.agents.setPlan(issue.key, string(issue.role), plan)
						}
						idleRigEventually(t, "the event turn ended and context was acknowledged", func() bool {
							s := seen()
							return len(s.Turns) > len(before.Turns) && !s.Turns[len(before.Turns)].EndedAt.IsZero() && s.ContextAcks > before.ContextAcks
						})
						after := seen()
						turns := after.Turns[len(before.Turns):]
						if len(turns) != 1 || turns[0].Cause != "event" || turns[0].EventID == "" {
							t.Fatalf("original must own one turn, explanation none: %+v", turns)
						}
						var original string
						for _, message := range after.Messages[len(before.Messages):] {
							if message.Text == text { original = message.ID }
						}
						if original == "" || turns[0].EventID != original || len(after.Prompts) != len(before.Prompts) {
							t.Fatalf("event %q did not exclusively own the turn: turns=%+v prompts=%+v", original, turns, after.Prompts[len(before.Prompts):])
						}
						saved := after.Contexts[len(before.Contexts)]
						idleRigAssertContextOnly(t, rig, issue, saved, kind)
						if order == "event-before-launch" && !saved.At.Before(turns[0].StartedAt) {
							t.Fatal("context did not precede the event-owned turn")
						}
						if order == "event-during-pending-wake" && (!saved.At.After(turns[0].StartedAt) || !saved.At.Before(turns[0].EndedAt)) {
							t.Fatal("context was not saved during the event-owned turn")
						}
						if order == "event-ended-before-explanation" && !saved.At.After(turns[0].EndedAt) {
							t.Fatal("context was not saved after the event-owned turn ended")
						}
					})
				}
			}
			for _, missing := range []string{"absent", "skipped", "not-retained", "expired", "legacy-report"} {
				for _, kind := range kinds {
					t.Run(kind+"/"+missing, func(t *testing.T) {
						issue := rig.issue(kind)
						if restarted {
							rig.awaitReleased(rig.issues...)
						} else {
							rig.awaitReleased(issue)
						}
						before := rig.agents.role(issue.key, string(issue.role))
						plan := idleRigPlan{TakeTurn: true, TakeEventTurns: true, SkipEvent: missing == "skipped", EventExpired: missing == "expired", Topics: []string{idleRigSubscribedTopic + "." + kind}}
						rig.agents.setPlan(issue.key, string(issue.role), plan)
						if restarted {
							rig.stopDaemon()
						}
						if plan.SkipEvent || plan.EventExpired {
							idleRigSendOriginal(t, rig, issue, kind, missing)
						} else {
							payload, _ := json.Marshal(map[string]any{"kind": kind, "role": string(rig.token(issue)), "session": rig.session(issue), "topic": idleRigSubscribedTopic + "." + kind, "at": time.Now().UnixMilli()})
							rig.publish("notifications.legion.wake", "envoy", kind+"-"+missing, string(payload))
						}
						if restarted {
							rig.restart()
						}
						if plan.SkipEvent || plan.EventExpired {
							idleRigEventually(t, "the host discarded the original without a turn", func() bool {
								return len(rig.agents.role(issue.key, string(issue.role)).Discarded) == len(before.Discarded)+1
							})
						}
						idleRigEventually(t, "unavailable original leaves saved context without a turn", func() bool { return rig.agents.role(issue.key, string(issue.role)).ContextAcks > before.ContextAcks })
						after := rig.agents.role(issue.key, string(issue.role))
						if len(after.Turns) != len(before.Turns) || len(after.Prompts) != len(before.Prompts) || len(after.Contexts) != len(before.Contexts)+1 {
							t.Fatalf("unavailable original started a turn or lost context: before=%+v after=%+v", before, after)
						}
						idleRigAssertContextOnly(t, rig, issue, after.Contexts[len(before.Contexts)], kind)
						plan.SkipEvent, plan.EventExpired = false, false
						rig.agents.setPlan(issue.key, string(issue.role), plan)
						idleRigSendOriginal(t, rig, issue, kind, "ordinary-resend-"+missing)
						idleRigEventually(t, "ordinary resend owns its own turn", func() bool {
							s := rig.agents.role(issue.key, string(issue.role))
							return len(s.Turns) > len(before.Turns) && !s.Turns[len(before.Turns)].EndedAt.IsZero()
						})
						if turns := rig.agents.role(issue.key, string(issue.role)).Turns[len(before.Turns):]; len(turns) != 1 || turns[0].Cause != "event" || turns[0].EventID == "" {
							t.Fatalf("ordinary resend turns = %+v", turns)
						}
					})
				}
			}
		})
	}
}

func idleRigSendOriginal(t *testing.T, rig *idleWakeRig, issue idleRigIssue, kind, text string) {
	t.Helper()
	request := map[string]any{"message": text, "source": "agent", "source_session": idleRigSender, "idempotency_key": kind + "-" + text}
	var status int
	var body string
	switch kind {
	case pods.WakeRoleMessage:
		request["topic"] = notify.RoleTopicPrefix + string(rig.token(issue))
		status, body = rig.listener.publish(request)
	case pods.WakeAgentMessage:
		request["target_session"] = rig.session(issue)
		status, body = rig.listener.send(request)
	case pods.WakeFollowedTopic:
		request["topic"] = idleRigSubscribedTopic + "." + kind
		status, body = rig.listener.publish(request)
	}
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("original %s send = %d %s", kind, status, body)
	}
}

func idleRigAssertContextOnly(t *testing.T, rig *idleWakeRig, issue idleRigIssue, saved idleRigMessage, kind string) {
	t.Helper()
	id, err := strconv.ParseInt(saved.ID, 10, 64)
	if err != nil || id <= 0 || saved.WakeKind != kind || saved.EventID != "" {
		t.Fatalf("saved context identity = %+v, %v; wake reports carry no original event ID", saved, err)
	}
	idleRigEventually(t, "the context start finished after its durable write", func() bool {
		var finished bool
		err := rig.pool.QueryRow(context.Background(), `select not exists (select 1 from outbox where id = $1)`, id).Scan(&finished)
		if err != nil {
			t.Fatal(err)
		}
		return finished
	})
	var active bool
	if err := rig.pool.QueryRow(context.Background(), `select exists (select 1 from pending_task_deliveries where claim_token = $1 and delivery_id = $2)`,
		string(rig.token(issue)), outboxDeliveryPrefix+saved.ID).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active {
		t.Fatalf("context %s also became pending active work", saved.ID)
	}
}
