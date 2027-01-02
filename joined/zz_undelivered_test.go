package rolescenarios

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func zzEventOf(t *testing.T, kind string, payload any) string {
	t.Helper()
	key := "ACME-1"
	event, err := json.Marshal(struct {
		model.Event
		Quiet bool `json:"quiet"`
	}{Event: model.Event{
		ID: 41, IssueKey: &key, Project: "ACME", Seq: 7, Type: kind, Actor: model.Actor{Kind: "user", ID: "alice"}, Notify: true, CreatedAt: time.Now().UTC(), Payload: payload,
	}})
	if err != nil {
		t.Fatal(err)
	}
	return string(event)
}

// zzHiddenEvents are events of the public project ACME that tell of a thing in PRIV.
func zzHiddenEvents(t *testing.T) map[string]string {
	return map[string]string{
		"an event of the project": issueEvent(t, "PRIV", "secret one"),
		"a notice that an event of the project reached nobody": zzEventOf(t, model.RoleUndeliveredEventType, model.RoleUndeliveredEventPayload{
			EventID: 7, EventType: "issue.updated", Role: "reviewer", Keeps: 1, KeptAt: time.Now().UTC(), DroppedAt: time.Now().UTC(), Reason: "expired", EventProjects: []string{"ACME", "PRIV"},
		}),
		zzDelivery: zzEventOf(t, "comment.delivery", map[string]any{"target": "role:PRIV.reviewer", "comment_id": "c-1", "status": "delivered"}),
	}
}

const zzDelivery = "a notice of a delivery to a role of the project"

// zzPushes is takes, and looks for a hidden word in each push.
func (a *agent) zzPushes(pushed <-chan *nats.Msg) (n int) {
	a.r.t.Helper()
	const last = "last"
	for _, p := range a.r.replicas {
		if err := p.pushes.Publish(a.liveSubject(), []byte(last)); err != nil {
			a.r.t.Fatal(err)
		}
	}
	for range a.r.replicas {
		for {
			push := testwait.Receive(a.r.t, "the last message of a replica", pushed)
			if string(push.Data) == last {
				break
			}
			n++
			zzHoldsNothingHidden(a.r.t, "a push", push)
		}
	}
	return n
}

func zzHoldsNothingHidden(t *testing.T, what string, m *nats.Msg) {
	t.Helper()
	for _, word := range []string{"PRIV", "secret"} {
		if strings.Contains(string(m.Data), word) || strings.Contains(m.Subject, word) {
			t.Errorf("RED: %s holds %q: %s %s", what, word, m.Subject, m.Data)
		}
		for name, values := range m.Header {
			if strings.Contains(name+strings.Join(values, " "), word) {
				t.Errorf("RED: the header %s of %s holds %q", name, what, word)
			}
		}
	}
}

func TestZZAHolderThatLostTheProjectEndsNoMessageOfIt(t *testing.T) {
	for name, event := range zzHiddenEvents(t) {
		for _, lost := range []string{"its token loses the project", "the project turns private"} {
			for _, end := range []string{"receipt", "refusal"} {
				t.Run(name+", "+lost+", "+end, func(t *testing.T) {
					r := newRig(t)
					projects := []string{"ACME"}
					if lost == "its token loses the project" {
						projects = append(projects, "PRIV")
						r.privateProjects("PRIV")
					}
					a := r.agent("ses_a", projects...).holds()
					r.dispatches("event-1", event)
					copies := a.reads()
					if len(copies) != 1 {
						t.Fatalf("UNKNOWN: a holder that sees the project reads %d copies, want 1", len(copies))
					}
					if lost == "its token loses the project" {
						epoch := a.epoch
						a = r.agent("ses_a")
						a.epoch = epoch
					} else {
						r.privateProjects("PRIV")
					}
					if got := a.reads(); len(got) != 0 {
						t.Errorf("after the loss the holder reads %d copies", len(got))
					}
					ends := a.receipt
					if end == "refusal" {
						ends = a.refuses
					}
					if got := ends(copies[0]); got != native.RoleEndResultDone {
						t.Errorf("its %s hears %s, want done", end, got)
					}
					if n := r.inMailbox(); n != 1 {
						t.Errorf("after its %s %d copies wait, want 1: it ended a message that it may not see", end, n)
					}
					if n := len(r.stored(bus.KeptExpiredSubject(reviewer.Key()))); n != 0 {
						t.Errorf("Dispatch is told %d times of an end", n)
					}
					insider := r.agent("ses_insider", "ACME", "PRIV")
					insider.beat()
					if got := insider.claim(native.RoleClaimModeHard); got.Result != native.RoleClaimResultHeld {
						t.Fatalf("UNKNOWN: a session of both projects claims the role and hears %+v", got)
					}
					got := insider.reads()
					if len(got) != 1 {
						t.Fatalf("a new holder with the project reads %d copies, want 1", len(got))
					}
					if answer := insider.receipt(got[0]); answer != native.RoleEndResultDone || r.inMailbox() != 0 {
						t.Errorf("its receipt hears %s and leaves %d copies", answer, r.inMailbox())
					}
				})
			}
		}
	}
}

func TestZZAMessageThatNobodyMaySeePushesAndWakesNobody(t *testing.T) {
	for name, event := range zzHiddenEvents(t) {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.privateProjects("PRIV")
			a := r.agent("ses_a").holds()
			pushed := r.pushesTo(a)
			r.dispatches("event-1", event)
			atSend := a.zzPushes(pushed)
			read := len(a.reads())
			passes := 0
			for range 5 {
				r.clock.Pass(time.Minute)
				a.beat()
				r.pass()
				passes += a.zzPushes(pushed)
			}
			r.clock.Pass(301 * time.Second)
			r.pass()
			wakes := r.wakes(reviewer)
			t.Logf("the holder reads %d copies; pushes: %d at the send, %d in five minutes; %d wakes once it is silent; %d copies wait", read, atSend, passes, wakes, r.inMailbox())
			if read != 0 {
				t.Errorf("a holder outside the project reads %d copies of it", read)
			}
			for _, lane := range []string{bus.LegionWakeTopic, contracts.LegionWakeSubject("*")} {
				for _, m := range r.stored(lane) {
					zzHoldsNothingHidden(t, "a wake", m)
				}
			}
			if atSend+passes != 0 {
				t.Errorf("%d pushes tell a holder outside the project of its message", atSend+passes)
			}
			if wakes != 0 {
				t.Errorf("%d wakes for a silent holder that may not see it", wakes)
			}
			r.dispatches("event-2", issueEvent(t, "ACME", "public two"))
			if n := r.wakes(reviewer); n == 0 {
				t.Error("UNKNOWN: a public message wakes nobody, so this scene shows nothing of a wake")
			}
		})
	}
}
