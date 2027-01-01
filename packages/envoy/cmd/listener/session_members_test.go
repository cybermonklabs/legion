package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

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
	const (
		own     = `{"role":"tester","session":"ses_v","recorded_at":"2026-12-29T00:00:00Z"}`
		foreign = `{"role":"reviewer","session":"` + foreignSession + `","recorded_at":"2026-12-29T00:00:00Z"}`
	)
	rows := []struct{ name, kind, stored, shown string }{
		{"a hidden controller comes", "project.controller_changed", `{"previous_session":null,"session":"` + foreignSession + `"}`, `{"previous_session":null,"session":""}`},
		{"a hidden controller goes", "project.controller_changed", `{"previous_session":"` + foreignSession + `","session":null}`, `{"previous_session":"","session":null}`},
		{"the reader takes over from a hidden controller", "project.controller_changed", `{"previous_session":"` + foreignSession + `","session":"ses_v"}`, `{"previous_session":"","session":"ses_v"}`},
		{"the step of another", "step.recorded", `{"role":"tester","session":"` + foreignSession + `"}`, `{"role":"tester","session":""}`},
		{"the reader's own step", "step.recorded", `{"role":"tester","session":"ses_v"}`, `{"role":"tester","session":"ses_v"}`},
		{"an issue that a hidden one stopped", "issue.stopped", `{"by":"PRIV-2","cause":"cancelled","by_seq":41}`, `{"cause":"cancelled"}`},
		{"an issue that a visible one stopped", "issue.stopped", `{"by":"PUB-2","cause":"cancelled","by_seq":41}`, `{"by":"PUB-2","cause":"cancelled","by_seq":41}`},
		{"a hidden holder comes", "issue.role_holders_changed", `{"key":"PUB-1","holders":[` + foreign + `],"previous_holders":[]}`, `{"key":"PUB-1","previous_holders":[]}`},
		{"a hidden holder goes", "issue.role_holders_changed", `{"key":"PUB-1","holders":[],"previous_holders":[` + foreign + `]}`, `{"key":"PUB-1","holders":[]}`},
		{"the reader replaces a hidden holder", "issue.role_holders_changed", `{"key":"PUB-1","holders":[` + own + `],"previous_holders":[` + foreign + `]}`, `{"key":"PUB-1","holders":[` + own + `]}`},
		{"the reader beside a hidden holder", "issue.role_holders_changed", `{"key":"PUB-1","holders":[` + own + `,` + foreign + `],"previous_holders":[]}`, `{"key":"PUB-1","previous_holders":[]}`},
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
			data := outboxFrame(t, row.kind+" on PUB-1, "+row.name, row.stored, subject)
			verdict := reader.judge(subject, data)
			want := row.shown
			if !reader.hides {
				want = row.stored
			}
			_, _, shown := readFrame(t, verdict.data(data))
			if verdict.action != framePass || !reflect.DeepEqual(shown, decodedJSON(t, want)) {
				t.Errorf("%s, %s: action %d, payload %v, want %s", reader.name, row.name, verdict.action, shown, want)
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
			person := actorNamed(t, "alice, through "+acting).written
			var through struct {
				Act json.RawMessage `json:"act"`
			}
			if err := json.Unmarshal([]byte(person), &through); err != nil {
				t.Fatal(err)
			}
			act := string(through.Act)
			payload := `{"id":"a","kind":"question","question":"Readable","author":` + person + `,"answer":{"user":"alice","selected":["Yes"],"act":` + act + `},"previous_answer":{"user":"alice","selected":["No"],"act":` + act + `}}`
			data := outboxFrame(t, "ask.answered on PUB-1, by alice through "+acting, payload, subject)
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
			hidden := `{"session":"dispatch","token_name":"architect","scopes":["person"]}`
			_, around, shown := readFrame(t, output)
			want := decodedJSON(t, strings.ReplaceAll(payload, act, hidden))
			if !reflect.DeepEqual(shown, want) || !reflect.DeepEqual(around["actor"], decodedJSON(t, strings.ReplaceAll(person, act, hidden))) {
				t.Errorf("%s: the session gets %s, want the person with a hidden agent in the event, the author and both answers", reader.name, output)
			}
		}
	}
}
