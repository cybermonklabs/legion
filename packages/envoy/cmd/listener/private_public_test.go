package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

func publicReader(t *testing.T, answer string, judge func(contracts.Envelope) bus.DispatchSessionAccessAnswer) func(contracts.Envelope) []byte {
	t.Helper()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Item == nil {
			return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
		}
		return judge(*request.Item), nil
	})
	if answer != bus.PrivacyAnswerRestricted {
		rigPrivacyAnswer(t, rig, answer)
	}
	if projects, readable := rig.private.current(); !readable || len(projects) != 0 {
		t.Fatalf("private projects = %v, readable = %t; want a readable empty list", projects, readable)
	}
	reader := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	requireStatus(t, rig.subscribe(t, rig.personToken(privIntruder, "INFRA"), privIntruder, "notifications.dispatch.issue.INFRA.>"),
		http.StatusOK, "the reader's registration")
	awaitReceivingReports(t, rig)
	return func(item contracts.Envelope) []byte {
		t.Helper()
		publishItem(t, rig, item.Topic, item)
		marker, _ := rig.storeEvent(t, item.Topic)
		frame := receiveFrames(t, reader, 1)[0]
		if frame.item.EventID == marker.EventID {
			return nil
		}
		reader.noneBefore(t, marker)
		return frame.msg.Data
	}
}

func dispatchItem(t *testing.T, data []byte) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatal(err)
	}
	return item
}

func infraItem(t *testing.T, kind, payload string) contracts.Envelope {
	t.Helper()
	return dispatchItem(t, routed(t, issueEvent("INFRA", kind, json.RawMessage(payload)), contracts.DispatchIssueSubject("INFRA", "INFRA-1", kind), ""))
}

func namingAnother(t *testing.T) contracts.Envelope {
	t.Helper()
	item := infraItem(t, "comment.created", `{"id":"c1","body":"Readable"}`)
	item.DedupeKey = contracts.AgentSendDedupeKey(otherFollower, "k1")
	item.MentionDedupeKeys = map[string]string{otherFollower: "the-key-of-a-mention"}
	return item
}

// TestAFrameKeepsItsBytesWhileNothingIsHidden reads the answer that Dispatch stores while the row rules are on, and has
// nothing hidden. The session gets what the listener sends under an `open` answer: all but what the event holds for the
// servers alone. Control: let the first stage go by the stored answer.
func TestAFrameKeepsItsBytesWhileNothingIsHidden(t *testing.T) {
	t.Parallel()
	acting := issueEvent("INFRA", "comment.created", json.RawMessage(
		`{"id":"c1","body":"Readable","author":{"kind":"user","id":"alice","act":{"session":"`+otherFollower+`","session_proven":true}}}`))
	acting.Actor = model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: otherFollower, SessionProven: true}}
	undelivered := func(projects ...string) contracts.Envelope {
		_, data := undeliveredFrame(t, projects...)
		return dispatchItem(t, data)
	}
	state := func(sources []contracts.DispatchCheckResultSource) contracts.Envelope {
		_, data := checkStateFrame(t, sources)
		return dispatchItem(t, data)
	}
	rows := []struct {
		name string
		item contracts.Envelope
	}{
		{"the followers of an ask", infraItem(t, "comment.created", `{"id":"c1","ask_id":"a1","body":"Readable","ask_sessions":["`+otherFollower+`","`+privIntruder+`"]}`)},
		{"the holders of a role", infraItem(t, "issue.role_holders_changed", `{"key":"INFRA-1","holders":[{"role":"tester","session":"`+otherFollower+`"}],"previous_holders":[]}`)},
		{"the agent that acted for a person", dispatchItem(t, routed(t, acting, contracts.DispatchIssueSubject("INFRA", "INFRA-1", "comment.created"), ""))},
		{"a notice of an event of a project that the token does not name", undelivered("PUB")},
		{"a notice that names no projects", undelivered()},
		{"a check's state that a result of a project decides which the token does not name", state([]contracts.DispatchCheckResultSource{{Project: "INFRA", Role: "tester"}, {Project: "PUB", Role: "reviewer"}})},
		{"a check's state that does not say where its results were recorded", state(nil)},
		{"another session in the envelope alone", namingAnother(t)},
	}
	for _, answer := range []string{bus.PrivacyAnswerOpen, bus.PrivacyAnswerRestricted} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			var judged atomic.Int32
			frameOf := publicReader(t, answer, func(contracts.Envelope) bus.DispatchSessionAccessAnswer {
				judged.Add(1)
				return bus.DispatchSessionAccessAnswer{Allowed: true, SeesAll: true}
			})
			for _, row := range rows {
				want, err := frameprojects.WithoutListenerFields(marshalListenerEnvelope(t, row.item))
				if err != nil {
					t.Fatal(err)
				}
				if got := frameOf(row.item); !bytes.Equal(got, want) {
					t.Errorf("%s: the session gets %s, want %s", row.name, got, want)
				}
			}
			if asked := judged.Load() > 0; asked != (answer == bus.PrivacyAnswerRestricted) {
				t.Errorf("the listener asked Dispatch: %t", asked)
			}
		})
	}
}

// TestALimitedPersonsFrameIsWhatDispatchAnswers has no private project and a limited person behind the session. The listener
// asks about the event as it is stored, since Dispatch alone knows what that person may read. Controls: let the first stage
// go by the stored answer; keep the envelope without Dispatch's word that its receiver sees all.
func TestALimitedPersonsFrameIsWhatDispatchAnswers(t *testing.T) {
	t.Parallel()
	const quote = `"node":"comment/00000000-0000-4000-8000-000000000742#b2","block_id":"b2"`
	unchanged := namingAnother(t)
	shownUnchanged := unchanged
	shownUnchanged.DedupeKey, shownUnchanged.MentionDedupeKeys = contracts.ReceiverDedupeKey(unchanged.DedupeKey, privIntruder), nil
	if bytes.Contains(marshalListenerEnvelope(t, shownUnchanged), []byte(otherFollower)) {
		t.Fatalf("the frame wanted of the unchanged event names %s", otherFollower)
	}
	rows := []struct {
		name         string
		stored, want contracts.Envelope
	}{
		{"an issue that the person may not read",
			infraItem(t, "issue.updated", `{"key":"INFRA-1","title":"Open","blocked_by":["PUB-2","INFRA-3"]}`),
			infraItem(t, "issue.updated", `{"key":"INFRA-1","title":"Open","blocked_by":["INFRA-3"]}`)},
		{"an entry that names no project",
			infraItem(t, "comment.created", `{"id":"c1","body":"Readable","references_changed":[{"kind":"issue","id":"INFRA-2"},{"kind":"ask","id":"00000000-0000-4000-8000-000000000731"}]}`),
			infraItem(t, "comment.created", `{"id":"c1","body":"Readable","references_changed":[{"kind":"issue","id":"INFRA-2"}]}`)},
		{"a reply whose source is unknown",
			infraItem(t, "comment.created", `{"id":"c1","body":"Readable","reply_block":{`+quote+`,"text":"quoted words","removed":false}}`),
			infraItem(t, "comment.created", `{"id":"c1","body":"Readable","reply_block":{`+quote+`,"text":"","removed":false}}`)},
		{"another session in the envelope of an event that Dispatch leaves as it is", unchanged, shownUnchanged},
	}
	answers := map[string]string{}
	for _, row := range rows {
		answers[row.stored.Payload] = ""
		if row.want.Payload != row.stored.Payload {
			answers[row.stored.Payload] = row.want.Payload
		}
	}
	frameOf := publicReader(t, bus.PrivacyAnswerRestricted, func(item contracts.Envelope) bus.DispatchSessionAccessAnswer {
		payload, stored := answers[item.Payload]
		if !stored {
			t.Errorf("the listener asks about %s, want the event as it is stored", item.Payload)
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true, Payload: payload}
	})
	for _, row := range rows {
		if got, want := frameOf(row.stored), marshalListenerEnvelope(t, row.want); !bytes.Equal(got, want) {
			t.Errorf("%s: the session gets %s, want %s", row.name, got, want)
		}
	}
}
