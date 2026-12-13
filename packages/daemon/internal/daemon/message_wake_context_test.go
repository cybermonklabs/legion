package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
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
						rig.awaitReleased(issue)
						before := rig.agents.role(issue.key, string(issue.role))
						plan := idleRigPlan{TakeTurn: true, TakeEventTurns: true, Topics: []string{idleRigSubscribedTopic + "." + kind},
							HoldWakeContext: order != "event-before-launch", HoldEventReceipt: order == "event-before-launch",
							HoldEventTurn: order == "event-during-pending-wake"}
						rig.agents.setPlan(issue.key, string(issue.role), plan)
						starts := rig.pods.starts(issue.pod)
						if restarted {
							rig.stopDaemon()
						}
						text := kind + "/" + order
						idleRigSendOriginal(t, rig, issue, kind, text)
						if restarted {
							rig.restart()
						}
						rig.awaitResumed(issue, starts+1)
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
					})
				}
			}
			for _, missing := range []string{"absent", "skipped", "not-retained", "expired", "legacy-report"} {
				for _, kind := range kinds {
					t.Run(kind+"/"+missing, func(t *testing.T) {
						issue := rig.issue(kind)
						rig.awaitReleased(issue)
						before := rig.agents.role(issue.key, string(issue.role))
						plan := idleRigPlan{TakeTurn: true, TakeEventTurns: true, SkipEvent: missing == "skipped", EventExpired: missing == "expired", Topics: []string{idleRigSubscribedTopic + "." + kind}}
						rig.agents.setPlan(issue.key, string(issue.role), plan)
						if plan.SkipEvent || plan.EventExpired {
							idleRigSendOriginal(t, rig, issue, kind, missing)
						} else {
							payload, _ := json.Marshal(map[string]any{"kind": kind, "role": string(rig.token(issue)), "session": rig.session(issue), "topic": idleRigSubscribedTopic + "." + kind, "at": time.Now().UnixMilli()})
							rig.publish("notifications.legion.wake", "envoy", kind+"-"+missing, string(payload))
						}
						idleRigEventually(t, "unavailable original leaves saved context without a turn", func() bool { return rig.agents.role(issue.key, string(issue.role)).ContextAcks > before.ContextAcks })
						after := rig.agents.role(issue.key, string(issue.role))
						if len(after.Turns) != len(before.Turns) || len(after.Prompts) != len(before.Prompts) || len(after.Contexts) != len(before.Contexts)+1 {
							t.Fatalf("unavailable original started a turn or lost context: before=%+v after=%+v", before, after)
						}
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
