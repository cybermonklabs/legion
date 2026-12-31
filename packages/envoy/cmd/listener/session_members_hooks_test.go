//go:build testhooks

package main

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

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
			data := outboxFrame(t, issueEvent("PUB", row.kind, nil), row.stored, subject)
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
			person := payloadJSON(t, personThroughAgent(acting))
			act := payloadJSON(t, personThroughAgent(acting).Act)
			payload := `{"id":"a","kind":"question","question":"Readable","author":` + person + `,"answer":{"user":"alice","selected":["Yes"],"act":` + act + `},"previous_answer":{"user":"alice","selected":["No"],"act":` + act + `}}`
			event := issueEvent("PUB", "ask.answered", nil)
			event.Actor = personThroughAgent(acting)
			data := outboxFrame(t, event, payload, subject)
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
