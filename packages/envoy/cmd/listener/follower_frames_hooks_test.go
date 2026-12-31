//go:build testhooks

package main

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

const (
	otherFollower    = "ses_other_follower"
	hiddenWriterJSON = `{"kind":"session","id":"private-writer","project":"PRIV","owner":"private-owner"}`
)

func limitedMemberFrames(subject string, data []byte) frameVerdict {
	_, text, _ := privateFrameProjects(storedScope(payloadSession, subject, data))
	return cutFrame(text, frameprojects.Reader{Session: payloadSession, Sees: func(string) bool { return true }})
}

func outboxFrame(t *testing.T, event model.Event, payload, subject string) []byte {
	t.Helper()
	stored, err := model.DecodeEventPayload(event.Type, []byte(payload))
	if err != nil {
		stored = model.UndecodedEventPayload(payload)
	}
	event.Payload = stored
	item, _, err := outbox.Envelope(event, "")
	if err != nil {
		t.Fatal(err)
	}
	item.Topic = subject
	return marshalListenerEnvelope(t, item)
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
						data := outboxFrame(t, issueEvent("PUB", row.kind, nil), row.stored, subject)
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
	for _, row := range []struct{ kind, payload string }{
		{"ask.follower_added", `{"ask_id":"question","session_id":"FOLLOWER","by":` + personJSON + `}`},
		{"thread.follower_removed", `{"comment_id":"thread","session_id":"FOLLOWER","by":` + personJSON + `}`},
		{"comment.created", `{"id":"reply","ask_id":"question","body":"Readable reply","author":` + personJSON + `,"ask_sessions":["FOLLOWER"]}`},
	} {
		for follower, want := range map[string]frameAction{otherFollower: frameGiveBack, payloadSession: framePass} {
			t.Run(row.kind+"/"+follower, func(t *testing.T) {
				subject := contracts.DispatchIssueSubject("PUB", "PUB-1", row.kind)
				data := outboxFrame(t, issueEvent("PUB", row.kind, nil), strings.ReplaceAll(row.payload, "FOLLOWER", follower), subject)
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
				data := outboxFrame(t, issueEvent("PUB", row.kind, nil), row.stored, subject)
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
	data := outboxFrame(t, issueEvent("PUB", "comment.created", nil),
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
	rows := []struct {
		kind   string
		actor  model.Actor
		stored string
	}{
		{"comment.created", hiddenWriter, `{"id":"c","body":"Readable","author":` + hiddenWriterJSON + `}`},
		{"comment.resolved", payloadPerson, `{"id":"c","body":"Readable","author":` + personJSON + `,"resolved_by":` + hiddenWriterJSON + `}`},
		{"message.created", hiddenWriter, `{"id":"m","body":"Readable","author":` + hiddenWriterJSON + `,"reply_block":{"node":"message/parent#b1","block_id":"b1","text":"Readable quote","deleted_by":` + hiddenWriterJSON + `}}`},
		{"ask.opened", hiddenWriter, `{"id":"a","kind":"question","question":"Readable","author":` + hiddenWriterJSON + `}`},
		{"ask.answered", payloadPerson, `{"id":"a","kind":"question","question":"Readable","author":` + hiddenWriterJSON + `,"answer":{"actor":` + hiddenWriterJSON + `,"text":"Readable answer"}}`},
		{"issue.updated", hiddenWriter, `{"key":"PUB-1","title":"Readable","created_by":` + hiddenWriterJSON + `,"claim":{"actor":` + hiddenWriterJSON + `}}`},
		{"block.repaired", hiddenWriter, `{"block_id":"b1","repairs":[{"by":` + hiddenWriterJSON + `}]}`},
		{"thread.follower_added", hiddenWriter, `{"comment_id":"thread","session_id":"ses_v","by":` + hiddenWriterJSON + `}`},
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
				stored := issueEvent("PUB", row.kind, nil)
				stored.Actor = row.actor
				data := outboxFrame(t, stored, row.stored, subject)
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
				if row.actor.Kind == "session" {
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
