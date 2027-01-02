package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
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

func hiddenPayload(t *testing.T, data []byte, secret string, hide func(payload map[string]any)) any {
	t.Helper()
	_, _, payload := readFrame(t, data)
	if len(membersThatHold(payload, "", secret)) == 0 {
		t.Fatalf("the frame's payload names no %s, which this row hides: %s", secret, data)
	}
	hide(payload.(map[string]any))
	if held := membersThatHold(payload, "", secret); len(held) != 0 {
		t.Fatalf("this row leaves %s in %v", secret, held)
	}
	return payload
}

func withValueReplaced(t *testing.T, value any, old, new string) any {
	t.Helper()
	stored := payloadJSON(t, value)
	shown := strings.ReplaceAll(stored, payloadJSON(t, decodedJSON(t, old)), new)
	if shown == stored {
		t.Fatalf("%s holds no %s", stored, old)
	}
	return decodedJSON(t, shown)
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
	type row struct {
		name, kind string
		member     string
		followers  []string
		hide       func(payload map[string]any)
		summary    string
	}
	followedBy := func(sessions ...any) func(map[string]any) {
		return func(payload map[string]any) { payload["ask_sessions"] = append([]any{}, sessions...) }
	}
	rows := []row{
		{"the reader and another", "comment.created", "ask_sessions[]", []string{payloadSession, otherFollower}, followedBy(payloadSession), "PUB-1 comment created: Readable reply"},
		{"another alone", "comment.answered", "ask_sessions[]", []string{otherFollower}, followedBy(), "PUB-1 comment answered: Readable reply"},
		{"the reader alone", "comment.created", "ask_sessions[]", []string{payloadSession}, nil, "PUB-1 comment created: Readable reply"},
	}
	for _, change := range []struct{ kind, summary string }{
		{"ask.follower_added", "PUB-1 ask follower_added"},
		{"ask.follower_removed", "PUB-1 ask follower_removed"},
		{"thread.follower_added", "PUB-1 thread follower_added"},
		{"thread.follower_removed", "PUB-1 thread follower_removed"},
	} {
		rows = append(rows,
			row{"the reader", change.kind, "session_id", []string{payloadSession}, nil, change.summary + ": ses_v"},
			row{"another", change.kind, "session_id", []string{otherFollower}, func(payload map[string]any) { delete(payload, "session_id") }, change.summary})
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
						data := withTopic(t, dispatchFrame(t, row.kind+" on PUB-1, followed by "+row.name), subject)
						_, _, stored := readFrame(t, data)
						for _, follower := range []string{payloadSession, otherFollower} {
							var want []string
							if slices.Contains(row.followers, follower) {
								want = []string{row.member}
							}
							if held := membersThatHold(stored, "", follower); !slices.Equal(held, want) {
								t.Fatalf("the frame's payload names %s in %v, want %v: %s", follower, held, want, data)
							}
						}
						verdict := reader.judge(subject, data)
						if verdict.action != framePass {
							t.Fatalf("a readable frame was withheld: %+v", verdict)
						}
						output := verdict.data(data)
						if !reader.hides || row.hide == nil {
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
							!reflect.DeepEqual(payload, hiddenPayload(t, data, otherFollower, row.hide)) {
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
	for _, row := range []struct{ kind, item string }{
		{"ask.follower_added", "of a question that FOLLOWER follows"},
		{"thread.follower_removed", "of a thread that FOLLOWER follows"},
		{"comment.created", "in the thread of a question that FOLLOWER follows"},
	} {
		for follower, want := range map[string]frameAction{otherFollower: frameGiveBack, payloadSession: framePass} {
			t.Run(row.kind+"/"+follower, func(t *testing.T) {
				subject := contracts.DispatchIssueSubject("PUB", "PUB-1", row.kind)
				data := withTopic(t, dispatchFrame(t, row.kind+" on PUB-1, "+strings.ReplaceAll(row.item, "FOLLOWER", follower)), subject)
				if _, _, payload := readFrame(t, data); len(membersThatHold(payload, "", follower)) == 0 {
					t.Fatalf("the frame's payload does not name its follower %s: %s", follower, data)
				}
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
		for _, row := range []struct{ kind, summary string }{
			{"ask.follower_added", "PUB-1 ask follower_added: ses_v"},
			{"thread.follower_added", "PUB-1 thread follower_added: ses_v"},
			{"comment.created", "PUB-1 comment created: Readable reply"},
		} {
			t.Run(name+"/"+row.kind, func(t *testing.T) {
				subject := contracts.DispatchIssueSubject("PUB", "PUB-1", row.kind)
				data := withTopic(t, dispatchFrame(t, row.kind+" on PUB-1, by the reader under PRIV"), subject)
				_, _, stored := readFrame(t, data)
				want := withValueReplaced(t, stored, self, systemActorJSON).(map[string]any)
				delete(want, "approval_followers")
				verdict := judge(subject, data)
				if verdict.action != framePass {
					t.Fatalf("a readable frame was withheld: %+v", verdict)
				}
				envelope, _, payload := readFrame(t, verdict.data(data))
				if !reflect.DeepEqual(payload, want) || envelope["payload_summary"] != row.summary {
					t.Fatalf("summary %q, payload %v, want %q and %v", envelope["payload_summary"], payload, row.summary, want)
				}
			})
		}
	}
}

func TestAFrameWhoseFollowersCannotBeReadIsWithheldUnlessEverythingIsPublic(t *testing.T) {
	t.Parallel()
	rig := publicSessionRig(t)
	subject := contracts.DispatchIssueSubject("PUB", "PUB-1", "comment.created")
	data := withTopic(t, dispatchFrame(t, "comment.created on PUB-1, whose followers are no list"), subject)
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
	rows := []struct {
		kind, actor string
		written     []string
	}{
		{"comment.created", hiddenWriterJSON, []string{"author.id", "reply_block.deleted_by.id"}},
		{"comment.resolved", personJSON, []string{"resolved_by.id"}},
		{"message.created", hiddenWriterJSON, []string{"author.id", "reply_block.deleted_by.id"}},
		{"ask.opened", hiddenWriterJSON, []string{"author.id"}},
		{"ask.answered", personJSON, []string{"answer.actor.id", "author.id"}},
		{"issue.updated", hiddenWriterJSON, []string{"claim.actor.id", "created_by.id"}},
		{"block.repaired", hiddenWriterJSON, []string{"repairs[].by.id"}},
		{"thread.follower_added", hiddenWriterJSON, []string{"by.id"}},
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
				data := withTopic(t, dispatchFrame(t, row.kind+" on PUB-1, naming a writer of PRIV"), subject)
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
				wantEnvelope, wantEvent, stored := readFrame(t, data)
				if !reflect.DeepEqual(wantEvent["actor"], decodedJSON(t, row.actor)) {
					t.Fatalf("the stored event is by %v, want %s", wantEvent["actor"], row.actor)
				}
				if written := membersThatHold(stored, "", "private-writer"); !slices.Equal(written, row.written) {
					t.Fatalf("the stored payload names the writer in %v, want %v", written, row.written)
				}
				if row.actor == hiddenWriterJSON {
					delete(wantEnvelope, "source_session")
					wantEvent["actor"] = decodedJSON(t, systemActorJSON)
				}
				envelope, event, payload := readFrame(t, output)
				if !reflect.DeepEqual(envelope, wantEnvelope) || !reflect.DeepEqual(event, wantEvent) ||
					!reflect.DeepEqual(payload, withValueReplaced(t, stored, hiddenWriterJSON, systemActorJSON)) {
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
