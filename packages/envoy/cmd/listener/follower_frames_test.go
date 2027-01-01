package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/visible"
)

const (
	otherFollower    = "ses_other_follower"
	personJSON       = `{"kind":"user","id":"alice"}`
	hiddenWriterJSON = `{"kind":"session","id":"private-writer","project":"PRIV","owner":"private-owner"}`
	systemActorJSON  = `{"kind":"system","id":"dispatch"}`
)

type frameJudge func(subject string, data []byte) frameVerdict

func publicSessionRig(t *testing.T) *privateRig {
	t.Helper()
	rig := newPrivateRig(t)
	if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{
		MachineID: "test-machine", Projects: []string{"PUB"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	return rig
}

func relayFrames(rig *privateRig, private *privateProjects) frameJudge {
	relays := &sessionRelays{sessions: rig.deps.sessions, private: private}
	return func(subject string, data []byte) frameVerdict {
		return relays.privateWithholds(payloadSession, bus.SessionMessage{Subject: subject, Data: data})
	}
}

func limitedMemberFrames(subject string, data []byte) frameVerdict {
	text := storedScope(payloadSession, subject, data).copied.TextFor(visible.Reader{Session: payloadSession})
	return cutFrame(text, frameprojects.Reader{Session: payloadSession, Sees: func(string) bool { return true }})
}

func edgeFrames(projects ...string) frameJudge {
	return func(subject string, data []byte) frameVerdict {
		return edgeFrameVerdict(nil, projects, storedScope(payloadSession, subject, data))
	}
}

func outboxFrame(t *testing.T, name, stored, subject string) []byte {
	t.Helper()
	frame := withTopic(t, dispatchFrame(t, name), subject)
	if _, _, payload := readFrame(t, frame); !reflect.DeepEqual(payload, decodedJSON(t, stored)) {
		t.Fatalf("%s holds the frame %q with the payload %v, want %s", dispatchOutboxFramesFile, name, payload, stored)
	}
	return frame
}

func readFrame(t *testing.T, data []byte) (envelope, event map[string]any, payload any) {
	t.Helper()
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	text, _ := envelope["payload"].(string)
	if err := json.Unmarshal([]byte(text), &event); err != nil {
		t.Fatal(err)
	}
	payload = event["payload"]
	delete(envelope, "payload")
	delete(event, "payload")
	return envelope, event, payload
}

func decodedJSON(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestFollowerFramesNameOnlyTheReceivingSessionUnlessEverythingIsPublic(t *testing.T) {
	t.Parallel()
	rig := publicSessionRig(t)
	type row struct{ name, kind, stored, shown, summary string }
	reply := func(sessions string) string {
		return `{"id":"reply","ask_id":"question","body":"Readable reply","author":` + personJSON + `,"ask_sessions":` + sessions + `}`
	}
	rows := []row{
		{"the reader and another", "comment.created", reply(`["ses_other_follower","ses_v"]`), reply(`["ses_v"]`), "PUB-1 comment created: Readable reply"},
		{"another alone", "comment.answered", reply(`["ses_other_follower"]`), reply(`[]`), "PUB-1 comment answered: Readable reply"},
		{"the reader alone", "comment.created", reply(`["ses_v"]`), reply(`["ses_v"]`), "PUB-1 comment created: Readable reply"},
	}
	for _, change := range []struct{ kind, item, summary string }{
		{"ask.follower_added", "ask_id", "PUB-1 ask follower_added"},
		{"ask.follower_removed", "ask_id", "PUB-1 ask follower_removed"},
		{"thread.follower_added", "comment_id", "PUB-1 thread follower_added"},
		{"thread.follower_removed", "comment_id", "PUB-1 thread follower_removed"},
	} {
		follow := func(follower string) string {
			return `{"` + change.item + `":"followed-item",` + follower + `"by":` + personJSON + `}`
		}
		own := follow(`"session_id":"ses_v",`)
		rows = append(rows,
			row{"the reader", change.kind, own, own, change.summary + ": ses_v"},
			row{"another", change.kind, follow(`"session_id":"ses_other_follower",`), follow(""), change.summary})
	}
	for _, reader := range []struct {
		name  string
		hides bool
		judge frameJudge
	}{
		{"nothing private", false, relayFrames(rig, listedCopy())},
		{"a private project", true, relayFrames(rig, listedCopy("PRIV"))},
		{"a limited member and no private project", true, limitedMemberFrames},
		{"an edge listener", true, edgeFrames("PUB")},
		{"an edge listener of both projects", true, edgeFrames("PUB", "PRIV")},
	} {
		t.Run(reader.name, func(t *testing.T) {
			for _, row := range rows {
				for route, subject := range map[string]string{
					"issue topic": contracts.DispatchIssueSubject("PUB", "PUB-1", row.kind),
					"own topic":   contracts.LegacyAgentSubject(payloadSession),
				} {
					t.Run(row.kind+"/"+row.name+"/"+route, func(t *testing.T) {
						data := outboxFrame(t, row.kind+" on PUB-1, followed by "+row.name, row.stored, subject)
						verdict := reader.judge(subject, data)
						if verdict.action != framePass {
							t.Fatalf("a readable frame was withheld: %+v", verdict)
						}
						output := verdict.data(data)
						if !reader.hides || row.stored == row.shown {
							if !bytes.Equal(output, data) {
								t.Fatalf("the frame changed:\n got %s\nwant %s", output, data)
							}
							return
						}
						if bytes.Contains(output, []byte(otherFollower)) {
							t.Fatalf("the frame names another follower: %s", output)
						}
						wantEnvelope, wantEvent, _ := readFrame(t, data)
						wantEnvelope["payload_summary"] = row.summary
						envelope, event, payload := readFrame(t, output)
						if !reflect.DeepEqual(envelope, wantEnvelope) || !reflect.DeepEqual(event, wantEvent) ||
							!reflect.DeepEqual(payload, decodedJSON(t, row.shown)) {
							t.Fatalf("the frame changed beyond the other follower: %s", output)
						}
					})
				}
			}
		})
	}
}

func TestAFrameNamingAnotherFollowerWaitsWhileThePrivateProjectsAreUnread(t *testing.T) {
	t.Parallel()
	judge := relayFrames(publicSessionRig(t), newPrivateProjects(nil, logging.New("test")))
	for _, row := range []struct{ kind, item, payload string }{
		{"ask.follower_added", "of a question that FOLLOWER follows", `{"ask_id":"question","session_id":"FOLLOWER","by":` + personJSON + `}`},
		{"thread.follower_removed", "of a thread that FOLLOWER follows", `{"comment_id":"thread","session_id":"FOLLOWER","by":` + personJSON + `}`},
		{"comment.created", "in the thread of a question that FOLLOWER follows",
			`{"id":"reply","ask_id":"question","body":"Readable reply","author":` + personJSON + `,"ask_sessions":["FOLLOWER"]}`},
	} {
		for follower, want := range map[string]frameAction{otherFollower: frameGiveBack, payloadSession: framePass} {
			t.Run(row.kind+"/"+follower, func(t *testing.T) {
				subject := contracts.DispatchIssueSubject("PUB", "PUB-1", row.kind)
				named := strings.NewReplacer("FOLLOWER", follower)
				data := outboxFrame(t, row.kind+" on PUB-1, "+named.Replace(row.item), named.Replace(row.payload), subject)
				if verdict := judge(subject, data); verdict.action != want || !bytes.Equal(verdict.data(data), data) {
					t.Fatalf("action %d with %s, want action %d with the stored bytes", verdict.action, verdict.data(data), want)
				}
			})
		}
	}
}

func TestASessionKeepsItsOwnFollowerIDWhereItsRecordedActIsHidden(t *testing.T) {
	t.Parallel()
	const self = `{"kind":"session","id":"ses_v","project":"PRIV"}`
	rig := publicSessionRig(t)
	for name, judge := range map[string]frameJudge{
		"a private project": relayFrames(rig, listedCopy("PRIV")),
		"an edge listener":  edgeFrames("PUB"),
	} {
		for _, row := range []struct{ kind, stored, shown, summary string }{
			{
				"ask.follower_added",
				`{"ask_id":"question","session_id":"ses_v","by":` + self + `}`,
				`{"ask_id":"question","session_id":"ses_v","by":` + systemActorJSON + `}`,
				"PUB-1 ask follower_added: ses_v",
			},
			{
				"thread.follower_added",
				`{"comment_id":"thread","session_id":"ses_v","by":` + self + `}`,
				`{"comment_id":"thread","session_id":"ses_v","by":` + systemActorJSON + `}`,
				"PUB-1 thread follower_added: ses_v",
			},
			{
				"comment.created",
				`{"id":"reply","ask_id":"question","body":"Readable reply","author":` + personJSON + `,"ask_sessions":["ses_v"],"approval_followers":{"ses_v":` + self + `}}`,
				`{"id":"reply","ask_id":"question","body":"Readable reply","author":` + personJSON + `,"ask_sessions":["ses_v"]}`,
				"PUB-1 comment created: Readable reply",
			},
		} {
			t.Run(name+"/"+row.kind, func(t *testing.T) {
				subject := contracts.DispatchIssueSubject("PUB", "PUB-1", row.kind)
				data := outboxFrame(t, row.kind+" on PUB-1, by the reader under PRIV", row.stored, subject)
				verdict := judge(subject, data)
				if verdict.action != framePass {
					t.Fatalf("a readable frame was withheld: %+v", verdict)
				}
				envelope, _, payload := readFrame(t, verdict.data(data))
				if !reflect.DeepEqual(payload, decodedJSON(t, row.shown)) || envelope["payload_summary"] != row.summary {
					t.Fatalf("summary %q, payload %v, want %q and %s", envelope["payload_summary"], payload, row.summary, row.shown)
				}
			})
		}
	}
}

func TestAFrameWhoseFollowersCannotBeReadIsWithheldUnlessEverythingIsPublic(t *testing.T) {
	t.Parallel()
	rig := publicSessionRig(t)
	subject := contracts.DispatchIssueSubject("PUB", "PUB-1", "comment.created")
	data := outboxFrame(t, "comment.created on PUB-1, whose followers are no list",
		`{"id":"reply","body":"Readable reply","author":`+personJSON+`,"ask_sessions":{"ses_other_follower":true}}`, subject)
	for _, reader := range []struct {
		name  string
		want  frameVerdict
		judge frameJudge
	}{
		{"nothing private", framePasses(), relayFrames(rig, listedCopy())},
		{"a private project", frameDrops(withheldDispatchProjectUnread), relayFrames(rig, listedCopy("PRIV"))},
		{"an edge listener", frameDrops(withheldDispatchProjectUnread), edgeFrames("PUB")},
	} {
		if got := reader.judge(subject, data); got != reader.want {
			t.Errorf("%s: verdict %+v, want %+v", reader.name, got, reader.want)
		}
	}
}

func TestFramesHideEverySessionActorOfAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := publicSessionRig(t)
	rows := []struct{ kind, actor, stored string }{
		{"comment.created", hiddenWriterJSON, `{"id":"c","body":"Readable","author":` + hiddenWriterJSON + `,"reply_block":{"node":"comment/parent#b1","block_id":"b1","text":"Readable quote","deleted_by":` + hiddenWriterJSON + `},"reply_block_projects":[]}`},
		{"comment.resolved", personJSON, `{"id":"c","body":"Readable","author":` + personJSON + `,"resolved_by":` + hiddenWriterJSON + `}`},
		{"message.created", hiddenWriterJSON, `{"id":"m","body":"Readable","author":` + hiddenWriterJSON + `,"reply_block":{"node":"message/parent#b1","block_id":"b1","text":"Readable quote","deleted_by":` + hiddenWriterJSON + `}}`},
		{"ask.opened", hiddenWriterJSON, `{"id":"a","kind":"question","question":"Readable","author":` + hiddenWriterJSON + `}`},
		{"ask.answered", personJSON, `{"id":"a","kind":"question","question":"Readable","author":` + hiddenWriterJSON + `,"answer":{"actor":` + hiddenWriterJSON + `,"text":"Readable answer"}}`},
		{"issue.updated", hiddenWriterJSON, `{"key":"PUB-1","title":"Readable","created_by":` + hiddenWriterJSON + `,"claim":{"actor":` + hiddenWriterJSON + `}}`},
		{"block.repaired", hiddenWriterJSON, `{"block_id":"b1","repairs":[{"by":` + hiddenWriterJSON + `}]}`},
		{"thread.follower_added", hiddenWriterJSON, `{"comment_id":"thread","session_id":"ses_v","by":` + hiddenWriterJSON + `}`},
	}
	for _, reader := range []struct {
		name  string
		hides bool
		judge frameJudge
	}{
		{"nothing private", false, relayFrames(rig, listedCopy())},
		{"a private project", true, relayFrames(rig, listedCopy("PRIV"))},
		{"a limited member and no private project", false, limitedMemberFrames},
		{"an edge listener", true, edgeFrames("PUB")},
		{"an edge listener of both projects", false, edgeFrames("PUB", "PRIV")},
	} {
		for _, row := range rows {
			t.Run(reader.name+"/"+row.kind, func(t *testing.T) {
				subject := contracts.DispatchIssueSubject("PUB", "PUB-1", row.kind)
				data := outboxFrame(t, row.kind+" on PUB-1, naming a writer of PRIV", row.stored, subject)
				verdict := reader.judge(subject, data)
				if verdict.action != framePass {
					t.Fatalf("a readable frame was withheld: %+v", verdict)
				}
				output := verdict.data(data)
				if !reader.hides {
					if !bytes.Equal(output, data) {
						t.Fatalf("a frame whose actors are visible changed:\n got %s\nwant %s", output, data)
					}
					return
				}
				for _, hidden := range []string{"private-writer", "private-owner", "PRIV"} {
					if bytes.Contains(output, []byte(hidden)) {
						t.Fatalf("the frame names %s: %s", hidden, output)
					}
				}
				wantEnvelope, wantEvent, _ := readFrame(t, data)
				if !reflect.DeepEqual(wantEvent["actor"], decodedJSON(t, row.actor)) {
					t.Fatalf("the stored event is by %v, want %s", wantEvent["actor"], row.actor)
				}
				if row.actor == hiddenWriterJSON {
					delete(wantEnvelope, "source_session")
					wantEvent["actor"] = decodedJSON(t, systemActorJSON)
				}
				envelope, event, payload := readFrame(t, output)
				if !reflect.DeepEqual(envelope, wantEnvelope) || !reflect.DeepEqual(event, wantEvent) ||
					!reflect.DeepEqual(payload, decodedJSON(t, strings.ReplaceAll(row.stored, hiddenWriterJSON, systemActorJSON))) {
					t.Fatalf("the frame changed beyond its hidden actors: %s", output)
				}
			})
		}
	}
}

func TestADirectMessageHidesItsWriterOfAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := publicSessionRig(t)
	own := contracts.LegacyAgentSubject(payloadSession)
	for _, sent := range []string{"a direct message written by a session of PRIV", "a direct post written by a session of PRIV"} {
		data := dispatchFrame(t, sent)
		for _, reader := range []struct {
			name  string
			hides bool
			judge frameJudge
		}{
			{"nothing private", false, relayFrames(rig, listedCopy())},
			{"a private project", true, relayFrames(rig, listedCopy("PRIV"))},
			{"an edge listener", true, edgeFrames("PUB")},
			{"an edge listener of both projects", false, edgeFrames("PUB", "PRIV")},
		} {
			t.Run(sent+"/"+reader.name, func(t *testing.T) {
				verdict := reader.judge(own, data)
				if verdict.action != framePass {
					t.Fatalf("the session's own message was withheld: %+v", verdict)
				}
				output := verdict.data(data)
				if !reader.hides {
					if !bytes.Equal(output, data) {
						t.Fatalf("a message whose writer is visible changed: %s", output)
					}
					return
				}
				var got, want contracts.Envelope
				if err := json.Unmarshal(output, &got); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(data, &want); err != nil {
					t.Fatal(err)
				}
				if !contracts.DispatchPayloadIsEvent([]byte(got.Payload)) {
					t.Fatalf("a host no longer reads the message: %s", got.Payload)
				}
				shown := strings.ReplaceAll(want.Payload, actorNamed(t, "private-writer of PRIV").written, systemActorJSON)
				if shown == want.Payload || !reflect.DeepEqual(decodedJSON(t, got.Payload), decodedJSON(t, shown)) {
					t.Fatalf("got %s, want the message with its writer hidden: %s", got.Payload, shown)
				}
				got.Payload, want.Payload = "", ""
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("the message's envelope changed: %+v, want %+v", got, want)
				}
			})
		}
	}
}
