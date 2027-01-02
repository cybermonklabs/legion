package rolescenarios

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func zzUndelivered(t *testing.T, projects ...string) string {
	return zzEventOf(t, model.RoleUndeliveredEventType, model.RoleUndeliveredEventPayload{
		EventID: 7, EventType: "issue.updated", Role: "reviewer", Keeps: 1, KeptAt: time.Now().UTC(), DroppedAt: time.Now().UTC(), Reason: "expired", EventProjects: projects,
	})
}

// zzUncut is the one case that keeps today's rule: the page cannot cut it, so it is withheld while any project is private,
// and its own project can be read, so it is still pushed for.
const zzUncut = "an event with a part that cannot be cut"

// A push and a wake follow the same rule as a read: R5. Who may see a message hears of it, and nobody else does.
func TestZZAPushAndAWakeGoWhereAReadGoes(t *testing.T) {
	receipt := func(kind, role, session string) string {
		payload := map[string]any{"target": "role:" + role, "comment_id": "c-1", "status": "delivered"}
		if session != "" {
			payload["session_id"] = session
		}
		return zzEventOf(t, kind, payload)
	}
	both := []string{"ACME", "PRIV"}
	for _, row := range []struct {
		name, event       string
		outsider, insider bool
	}{
		{"an undelivered event with an empty entry", zzUndelivered(t, "ACME", ""), false, false},
		{"an undelivered event with an entry that is no project key", zzUndelivered(t, "ACME", "no key!"), false, false},
		{"an undelivered event with no list", zzUndelivered(t), false, false},
		{"an undelivered event of both projects", zzUndelivered(t, both...), false, true},
		{"an undelivered event of the public project", zzUndelivered(t, "ACME"), true, true},
		{"a comment's receipt that cannot be read", zzEventOf(t, "comment.delivery", "no object"), false, false},
		{"a message's receipt that cannot be read", zzEventOf(t, "message.delivery", "no object"), false, false},
		{"a comment's receipt about a role of the private project", receipt("comment.delivery", "PRIV.reviewer", ""), false, true},
		{"a message's receipt about a role of the private project", receipt("message.delivery", "PRIV.reviewer", ""), false, true},
		{"a comment's receipt about a role of the public project", receipt("comment.delivery", "ACME.reviewer", ""), true, true},
		{"an event whose payload is no object", zzEventOf(t, "issue.updated", "no object"), false, false},
		{zzUncut, zzEventOf(t, "comment.created", map[string]any{"reply_block": 7}), false, false},
		{"an undelivered event of a public project that the token does not name", zzUndelivered(t, "ACME", "OPEN"), true, true},
		{"a comment's receipt that reached this session", receipt("comment.delivery", "PRIV.reviewer", "ses_a"), false, true},
		{"a taken comment of a role of the private project", receipt("comment.accepted", "PRIV.reviewer", ""), false, true},
		{"a taken comment of a role of the private project that reached this session", receipt("comment.accepted", "PRIV.reviewer", "ses_a"), false, true},
		{"a taken comment of a role of the public project", receipt("comment.accepted", "ACME.reviewer", ""), true, true},
		{"a taken comment that cannot be read", zzEventOf(t, "comment.accepted", "no object"), false, false},
		{"a withdrawn comment of a role of the private project", receipt("comment.withdrawn", "PRIV.reviewer", ""), false, true},
		{"a withdrawn comment of a role of the private project that reached this session", receipt("comment.withdrawn", "PRIV.reviewer", "ses_a"), false, true},
		{"a withdrawn comment of a role of the public project", receipt("comment.withdrawn", "ACME.reviewer", ""), true, true},
		{"a withdrawn comment that cannot be read", zzEventOf(t, "comment.withdrawn", "no object"), false, false},
		{"a taken message of a role of the private project", receipt("message.accepted", "PRIV.reviewer", ""), false, true},
		{"a taken message of a role of the private project that reached this session", receipt("message.accepted", "PRIV.reviewer", "ses_a"), false, true},
		{"a taken message of a role of the public project", receipt("message.accepted", "ACME.reviewer", ""), true, true},
		{"a taken message that cannot be read", zzEventOf(t, "message.accepted", "no object"), false, false},
		{"a withdrawn message of a role of the private project", receipt("message.withdrawn", "PRIV.reviewer", ""), false, true},
		{"a withdrawn message of a role of the private project that reached this session", receipt("message.withdrawn", "PRIV.reviewer", "ses_a"), false, true},
		{"a withdrawn message of a role of the public project", receipt("message.withdrawn", "ACME.reviewer", ""), true, true},
		{"a withdrawn message that cannot be read", zzEventOf(t, "message.withdrawn", "no object"), false, false},
	} {
		for who, sees := range map[string]bool{"a holder outside": row.outsider, "a holder inside": row.insider} {
			t.Run(row.name+", "+who, func(t *testing.T) {
				r := newRig(t)
				r.privateProjects("PRIV")
				projects := []string{"ACME"}
				if who == "a holder inside" {
					projects = both
				}
				a := r.agent("ses_a", projects...).holds()
				pushed := r.pushesTo(a)
				r.dispatches("event-1", row.event)
				atSend := a.takes(pushed)
				read := len(a.reads())
				passes := 0
				for range 5 {
					r.clock.Pass(time.Minute)
					a.beat()
					r.pass()
					passes += a.takes(pushed)
				}
				r.clock.Pass(301 * time.Second)
				r.pass()
				wakes, waiting := r.wakes(reviewer), r.inMailbox()
				t.Logf("FACT %s, %s: reads %d; pushes %d at the send, %d in five minutes; %d wakes; %d copies wait", row.name, who, read, atSend, passes, wakes, waiting)
				if waiting != 1 {
					t.Errorf("%d copies wait, want 1", waiting)
				}
				if got := read == 1; got != sees {
					t.Errorf("RED: it reads %d copies, want sees %t", read, sees)
				}
				if row.name == zzUncut {
					return
				}
				if got := atSend > 0; got != sees {
					t.Errorf("RED: %d pushes at the send, want a push %t", atSend, sees)
				}
				if !sees && passes != 0 {
					t.Errorf("RED: %d pushes in five minutes for a holder that may not see it", passes)
				}
				if got := wakes > 0; got != sees {
					t.Errorf("RED: %d wakes once it is silent, want a wake %t", wakes, sees)
				}
				if who == "a holder outside" && !sees {
					for _, lane := range []string{bus.LegionWakeTopic, contracts.LegionWakeSubject("*")} {
						for _, m := range r.stored(lane) {
							zzHoldsNothingHidden(t, "a wake", m)
						}
					}
				}
			})
		}
	}
}
