package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

const foreignSession = "ses_foreign_member"

func membersThatHold(value any, path, text string) []string {
	var held []string
	switch value := value.(type) {
	case string:
		if strings.Contains(value, text) {
			held = append(held, path)
		}
	case []any:
		for _, entry := range value {
			held = append(held, membersThatHold(entry, path+"[]", text)...)
		}
	case map[string]any:
		for name, entry := range value {
			held = append(held, membersThatHold(entry, strings.TrimPrefix(path+"."+name, "."), text)...)
		}
	}
	slices.Sort(held)
	return slices.Compact(held)
}

func TestNoMemberOfAnEventTellsAnotherSessionsIDWithoutAReason(t *testing.T) {
	t.Parallel()
	types := loadDispatchFrames(t).PayloadTypes
	const recipient = `{"session_id":"` + foreignSession + `","by":` + personJSON + `,"topics":[]}`
	written := map[string]string{
		"project.controller_changed":    `{"previous_session":"` + foreignSession + `","session":"` + foreignSession + `"}`,
		"issue.role_holders_changed":    `{"key":"PUB-1","holders":[{"role":"tester","session":"` + foreignSession + `"}],"previous_holders":[{"role":"tester","session":"` + foreignSession + `"}]}`,
		"subscription.remove_requested": recipient, "subscription.removed": recipient,
	}
	namesNone := []string{
		"architecture.sync_failed", "architecture.synced", "artifact.created", "artifact.removed", "artifact.renamed", "artifact.restored", "artifact.version",
		"child.added", "child.removed", "child.status", "decision.kept", "deploy.recorded", "deploy.written", "issue.deployed",
		wireevents.GitHubReviewSubmittedEvent,
		"issue.pull_request_attribution_changed", "issue.pull_request_closed", "issue.released", "issue.stopped", "merge_bot.group_recorded", "merge_window.stack_lending_changed",
		"project.updated", "pull_request.finalized", "result.superseded", "settings.architecture_source.updated", "settings.project_default_assignee.updated", "settings.repo_project.updated",
		"settings.spec_source.updated", "user_state.updated", "workflow.wait.acknowledged", "workflow.wait.declared",
	}
	stays := map[string]string{
		"user_agent_state.updated session_id": "a person's own mark has no project, so no session that a token holds to projects gets it",
	}
	for _, kind := range contracts.DispatchEventTypes {
		if strings.HasPrefix(kind, "comment.") || strings.HasPrefix(kind, "suggestion.") {
			stays[kind+" direct_session_id"] = "it is the address of a direct post, which only that session and the one that took it over get"
		}
	}
	for _, kind := range contracts.DispatchEventTypes {
		payload, known := json.RawMessage(written[kind]), written[kind] != "" || slices.Contains(namesNone, kind)
		if of, typed := types[kind]; typed {
			payload, known = json.RawMessage(dispatchPayload(t, of)), true
		}
		if !known {
			t.Errorf("%s: this test has neither the type of its payload nor the word that it names no session", kind)
		}
		if payload == nil || slices.Contains(namesNone, kind) {
			continue
		}
		subject := contracts.DispatchIssueSubject("PUB", "PUB-1", kind)
		data := withActor(t, dispatchEventFrame(t, "PUB", kind, payload, subject, ""), actorNamed(t, "alice, through "+foreignSession))
		shown, err := frameprojects.Read(data).Cut(frameprojects.Reader{Session: payloadSession, Sees: func(project string) bool { return project == "PUB" }})
		if err != nil {
			t.Errorf("%s: %v: %s", kind, err, payload)
			continue
		}
		envelope, around, cut := readFrame(t, shown)
		if held := append(membersThatHold(envelope, "envelope", foreignSession), membersThatHold(around, "event", foreignSession)...); len(held) != 0 {
			t.Errorf("%s: %v tells the id of another session", kind, held)
		}
		for _, member := range membersThatHold(cut, "", foreignSession) {
			if stays[kind+" "+member] == "" {
				t.Errorf("%s: %s tells the id of another session, and this test names no reason", kind, member)
			}
		}
	}
}

func TestTheControllerTheStepTheRoleHoldersAndAStopNameNothingHidden(t *testing.T) {
	t.Parallel()
	rig := publicSessionRig(t)
	empties := func(member string) func(map[string]any) {
		return func(payload map[string]any) { payload[member] = "" }
	}
	drops := func(members ...string) func(map[string]any) {
		return func(payload map[string]any) {
			for _, member := range members {
				delete(payload, member)
			}
		}
	}
	type members map[string]any
	rows := []struct {
		name, kind string
		about      members
		secret     string
		hide       func(payload map[string]any)
	}{
		{"a hidden controller comes", "project.controller_changed", members{"session": foreignSession, "previous_session": nil}, foreignSession, empties("session")},
		{"a hidden controller goes", "project.controller_changed", members{"session": nil, "previous_session": foreignSession}, foreignSession, empties("previous_session")},
		{"the reader takes over from a hidden controller", "project.controller_changed", members{"session": payloadSession, "previous_session": foreignSession}, foreignSession, empties("previous_session")},
		{"the step of another", "step.recorded", members{"session": foreignSession}, foreignSession, empties("session")},
		{"the reader's own step", "step.recorded", members{"session": payloadSession}, "", nil},
		{"an issue that a hidden one stopped", "issue.stopped", members{"by": "PRIV-2", "by_seq": 41.0}, "PRIV-2", drops("by", "by_seq")},
		{"an issue that a visible one stopped", "issue.stopped", members{"by": "PUB-2", "by_seq": 41.0}, "", nil},
		{"a hidden holder comes", "issue.role_holders_changed", members{"holders": []any{foreignSession}, "previous_holders": []any{}}, foreignSession, drops("holders")},
		{"a hidden holder goes", "issue.role_holders_changed", members{"holders": []any{}, "previous_holders": []any{foreignSession}}, foreignSession, drops("previous_holders")},
		{"the reader replaces a hidden holder", "issue.role_holders_changed", members{"holders": []any{payloadSession}, "previous_holders": []any{foreignSession}}, foreignSession, drops("previous_holders")},
		{"the reader beside a hidden holder", "issue.role_holders_changed", members{"holders": []any{payloadSession, foreignSession}, "previous_holders": []any{}}, foreignSession, drops("holders")},
	}
	for _, reader := range []struct {
		name  string
		hides bool
		judge frameJudge
	}{
		{"nothing private", false, relayFrames(rig, listedCopy())},
		{"a private project", true, relayFrames(rig, listedCopy("PRIV"))},
		{"an edge listener", true, edgeFrames("PUB")},
	} {
		for _, row := range rows {
			subject := contracts.DispatchIssueSubject("PUB", "PUB-1", row.kind)
			data := withTopic(t, dispatchFrame(t, row.kind+" on PUB-1, "+row.name), subject)
			verdict := reader.judge(subject, data)
			_, _, want := readFrame(t, data)
			for member, value := range row.about {
				stored, held := want.(map[string]any)[member]
				if holders, list := stored.([]any); list {
					sessions := []any{}
					for _, holder := range holders {
						sessions = append(sessions, holder.(map[string]any)["session"])
					}
					stored = sessions
				}
				if !held || !reflect.DeepEqual(stored, value) {
					t.Fatalf("%s: the frame's payload has %v in %s, want %v: %s", row.name, stored, member, value, data)
				}
			}
			if reader.hides && row.hide != nil {
				want = hiddenPayload(t, data, row.secret, row.hide)
			}
			_, _, shown := readFrame(t, verdict.data(data))
			if verdict.action != framePass || !reflect.DeepEqual(shown, want) {
				t.Errorf("%s, %s: action %d, payload %v, want %v", reader.name, row.name, verdict.action, shown, want)
			}
		}
	}
}

func TestAFrameTellsWhichAgentActedForAPersonOnlyToThatAgent(t *testing.T) {
	t.Parallel()
	rig := publicSessionRig(t)
	subject := contracts.DispatchIssueSubject("PUB", "PUB-1", "ask.answered")
	for _, reader := range []struct {
		name  string
		hides bool
		judge frameJudge
	}{
		{"nothing private", false, relayFrames(rig, listedCopy())},
		{"a private project", true, relayFrames(rig, listedCopy("PRIV"))},
		{"an edge listener", true, edgeFrames("PUB")},
	} {
		for _, acting := range []string{payloadSession, foreignSession} {
			act := payloadJSON(t, actorNamed(t, "alice, through "+acting).decoded(t)["act"])
			data := withTopic(t, dispatchFrame(t, "ask.answered on PUB-1, by alice through "+acting), subject)
			_, stored, payload := readFrame(t, data)
			if through := membersThatHold(payload, "", acting); !slices.Equal(through, []string{"answer.act.session", "author.act.session", "previous_answer.act.session"}) {
				t.Fatalf("the frame's payload names %s in %v, want the author and both answers", acting, through)
			}
			for member, selected := range map[string]string{"answer": "Yes", "previous_answer": "No"} {
				if got := payload.(map[string]any)[member].(map[string]any)["selected"]; !reflect.DeepEqual(got, []any{selected}) {
					t.Fatalf("the frame's %s selects %v, want %s: %s", member, got, selected, data)
				}
			}
			verdict := reader.judge(subject, data)
			output := verdict.data(data)
			if verdict.action != framePass {
				t.Fatalf("%s: a readable answer was withheld: %+v", reader.name, verdict)
			}
			if !reader.hides || acting == payloadSession {
				if !bytes.Equal(output, data) {
					t.Errorf("%s, by %s: the frame changed:\n got %s\nwant %s", reader.name, acting, output, data)
				}
				continue
			}
			hidden := `{"session":"dispatch"}`
			_, around, shown := readFrame(t, output)
			if !reflect.DeepEqual(shown, withValueReplaced(t, payload, act, hidden)) || !reflect.DeepEqual(around, withValueReplaced(t, stored, act, hidden)) {
				t.Errorf("%s: the session gets %s, want the person with a hidden agent in the event, the author and both answers", reader.name, output)
			}
		}
	}
}
