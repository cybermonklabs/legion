package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	comparedTopic = "notifications.role.ACME.reviewer"
	otherSession  = "ses_somebody_else"
)

type comparedEvent struct {
	name string
	data []byte
}

type heardOfEvent struct{ what, text string }

var (
	issueKeyText = regexp.MustCompile(`\b([A-Z][A-Z0-9]{1,9})-[0-9]+\b`)
	projectText  = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}\b`)
)

// A role's holder reads its mail from the listener today, and from the role service once the role's group has
// moved. Both have to show the same text of one event, also where a project that it names is private.
//
// Three differences are allowed. The role service gives a role.undelivered that names no projects, which Dispatch
// no longer writes. It shows a message whose projects cannot be read to nobody. While nobody can say which projects
// are private, it may let a message wait that the listener judges.
//
// A limited member sees no public project beside those of its token. So whatever is private, it reads what the
// listener shows a session while each other project is private, one that nobody named among them.
func TestAHolderReadsTheSameTextFromTheListenerAndTheRoleService(t *testing.T) {
	t.Parallel()
	events := comparedEvents(t)
	asTheyAre := func(others []string) []string { return others }
	for state, s := range map[string]struct {
		names, unreadable bool
		private           func(others []string) []string
	}{
		"nothing is private":                           {private: func([]string) []string { return nil }},
		"each other project is private, and not named": {private: asTheyAre},
		"each other project is private, and named":     {names: true, private: asTheyAre},
		"a project that no event names is private":     {private: func([]string) []string { return []string{"HIDDEN"} }},
		"nobody can say which projects are private":    {unreadable: true, private: func([]string) []string { return nil }},
	} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			rig, happened := newPrivateRig(t), map[string]bool{}
			for _, event := range events {
				var others []string
				for _, found := range issueKeyText.FindAllStringSubmatch(string(event.data), -1) {
					if found[1] != "ACME" && !slices.Contains(others, found[1]) {
						others = append(others, found[1])
					}
				}
				if len(others) == 0 {
					others = []string{"SECRET"}
				}
				named, private, answers := []string{"ACME"}, s.private(others), map[string]rolelease.Answer{}
				if s.names {
					named = append(named, others...)
				}
				for _, project := range private {
					answers[project] = rolelease.No
				}
				relays := &sessionRelays{sessions: rig.deps.sessions, private: listedCopy(private...)}
				if s.unreadable {
					relays.private = newPrivateProjects(nil, logging.NewWithWriter("test", io.Discard))
					answers["SECRET"] = rolelease.Unknown
				}
				if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{MachineID: "test-machine", Projects: named, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
					t.Fatal(err)
				}
				listener, service := heardFromTheListener(relays, event.data), heardFromTheRoleService(t, event.data, rolelease.Caller{Projects: named}, answers)
				happened[listener.what] = true
				if listener.what == "gives" && listener.text != string(event.data) {
					happened["cuts"] = true
				}
				if s.unreadable && service.what == "keeps back" && heardFromTheRoleService(t, event.data, rolelease.Caller{Projects: named}, nil).what == "gives" {
					t.Errorf("%s: the role service passes over what it gives once it can say what is private", event.name)
				}
				if listener != service && !mayBeHeardOtherwise(event.name, s.unreadable, listener, service) {
					t.Errorf("%s:\nthe listener %s %s\nthe service  %s %s", event.name, listener.what, listener.text, service.what, service.text)
				}
				elsewhere := []string{"UNNAMED"}
				for _, word := range projectText.FindAllString(string(event.data), -1) {
					if !slices.Contains(named, word) {
						elsewhere = append(elsewhere, word)
					}
				}
				listener = heardFromTheListener(&sessionRelays{sessions: rig.deps.sessions, private: listedCopy(elsewhere...)}, event.data)
				service = heardFromTheRoleService(t, event.data, rolelease.Caller{Projects: named, Limited: true}, answers)
				edge := lastFrameStep(edgeFrameVerdict(nil, named, storedScope(payloadSession, comparedTopic, event.data)), event.data, true, payloadSession, logging.NewWithWriter("test", io.Discard))
				atEdge := heardOfEvent{what: "keeps back"}
				if edge.action == framePass {
					atEdge = heardOfEvent{"gives", string(edge.data(event.data))}
				}
				if atEdge != service {
					t.Logf("EDGE %s | edge %s | service %s\n   edge    %s\n   service %s", event.name, atEdge.what, service.what, atEdge.text, service.text)
				}
				if listener != service && !mayBeHeardOtherwise(event.name, false, listener, service) {
					t.Errorf("%s, for a limited member:\nthe listener %s %s\nthe service  %s %s", event.name, listener.what, listener.text, service.what, service.text)
				}
			}
			if !happened["gives"] || !happened["cuts"] || !happened["keeps back"] || happened["waits"] != s.unreadable {
				t.Errorf("the listener does no more with %d events than %v", len(events), happened)
			}
		})
	}
}

func mayBeHeardOtherwise(name string, unreadable bool, listener, service heardOfEvent) bool {
	return strings.HasPrefix(name, "recorded/role.undelivered") && listener.what != "gives" && service.what == "gives" ||
		name == "made/a payload that is no object" && service.what == "keeps back" ||
		unreadable && listener.what != "waits" && service.what == "waits"
}

func heardFromTheListener(relays *sessionRelays, data []byte) heardOfEvent {
	verdict := relays.privateWithholds(payloadSession, bus.SessionMessage{Subject: comparedTopic, Data: data})
	verdict = lastFrameStep(verdict, data, true, payloadSession, logging.NewWithWriter("test", io.Discard))
	switch verdict.action {
	case framePass:
		return heardOfEvent{"gives", string(verdict.data(data))}
	case frameGiveBack:
		return heardOfEvent{what: "waits"}
	}
	return heardOfEvent{what: "keeps back"}
}

func heardFromTheRoleService(t *testing.T, data []byte, sight rolelease.Caller, private map[string]rolelease.Answer) heardOfEvent {
	t.Helper()
	world := storetest.NewWorld(time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC))
	engine := world.Engine()
	by := rolelease.Caller{
		Kind: rolelease.CallerSession, Principal: "person-1", Session: payloadSession, Context: strings.Repeat("c", 64),
		Projects: sight.Projects, Limited: sight.Limited,
	}
	world.Seen(payloadSession, "p")
	held := engine.Claim(t.Context(), by, native.RoleClaimRequest{Role: "reviewer", Project: "ACME", ClientInstanceID: "p", Mode: native.RoleClaimModeSoft})
	if held.Result != native.RoleClaimResultHeld {
		t.Fatalf("the role is not held: %+v", held)
	}
	dispatch := rolelease.Caller{Kind: rolelease.CallerDispatch, Principal: "dispatch-1", SeesAll: true}
	later := routed(t, issueEvent("ACME", "comment.created", json.RawMessage(`{"id":"c-9","body":"later"}`)), comparedTopic, "later")
	for _, sent := range []struct {
		id   string
		body []byte
	}{{"dispatch-41", data}, {"later", later}} {
		answer, err := engine.Send(t.Context(), dispatch, roleservice.SendRequest{Role: "reviewer", Project: "ACME", ID: sent.id, Origin: "envoy.roles.v1.send.dispatch.x", Mode: rolelease.ModeOrdinary, Envelope: sent.body})
		if err != nil || answer.Result == rolelease.SendRefused {
			t.Fatalf("the send of %s hears %+v, %v", sent.id, answer, err)
		}
		world.Pass(time.Second)
		world.Seen(payloadSession, "p")
	}
	for project, public := range private {
		world.Private(project, public)
	}
	page := engine.Page(t.Context(), by, native.RoleCatchupRequest{HeldRole: native.HeldRole{Role: "reviewer", Project: "ACME", HolderEpoch: held.HolderEpoch}})
	switch {
	case page.Result != native.RoleCatchupResultPage:
		t.Fatalf("the holder reads %+v", page)
	case len(page.Copies) == 0:
		return heardOfEvent{what: "waits"}
	case strings.Contains(page.Copies[0].Body, `"dedupe_key":"later"`):
		return heardOfEvent{what: "keeps back"}
	}
	return heardOfEvent{"gives", page.Copies[0].Body}
}

func comparedEvents(t *testing.T) []comparedEvent {
	t.Helper()
	var events []comparedEvent
	add := func(name, kind, payload string, actor model.Actor, keys ...string) {
		event := issueEvent("ACME", kind, json.RawMessage(payload))
		event.Actor = actor
		var item contracts.Envelope
		if err := json.Unmarshal(routed(t, event, comparedTopic, ""), &item); err != nil {
			t.Fatal(err)
		}
		for _, key := range keys {
			if item.MentionDedupeKeys == nil {
				item.MentionDedupeKeys = map[string]string{}
			}
			item.MentionDedupeKeys[key] = contracts.AgentSendDedupeKey(key, "comment:steer")
		}
		events = append(events, comparedEvent{name, []byte(payloadJSON(t, item))})
	}
	acme := "ACME"
	otherAgent := model.Actor{Kind: "session", ID: otherSession}
	for _, row := range [][3]string{
		{"plain", "comment.created", `{"id":"c-1","body":"one"}`},
		{"a quote of an unknown source", "comment.created", `{"id":"c-1","body":"one","reply_block":{"node":"comment/c-0#b1","block_id":"b1","text":"quoted"}}`},
		{"a list of references that was cut", "issue.updated", `{"title":"one","references_changed":[{"kind":"issue","id":"ACME-2"}],"references_changed_truncated":true,"references_changed_truncated_kinds":["issue"]}`},
		{"references to two projects, cut", "issue.updated", `{"title":"one","references_changed":[{"kind":"issue","id":"SECRET-2"},{"kind":"issue","id":"OPEN-2"}],"references_changed_truncated":true,"references_changed_truncated_kinds":["issue"]}`},
		{"references to two projects", "issue.updated", `{"title":"one","references_changed":[{"kind":"issue","id":"SECRET-2"},{"kind":"issue","id":"OPEN-2"}]}`},
		{"a reference to no project", "issue.updated", `{"title":"one","references_changed":[{"kind":"issue","id":"nothing"}]}`},
		{"blockers of two projects", "issue.updated", `{"blocked_by":["SECRET-7","OPEN-1","ACME-3"]}`},
		{"a parent of another project", "issue.updated", `{"status":"in_progress","parent":"SECRET-2"}`},
		{"results of three projects", "check.state_changed", `{"check":"b1","state":"passing","results":["r1","r2","r3"],"roles":["tester","reviewer"],"result_sources":[{"project":"ACME","role":"tester"},{"project":"SECRET","role":"reviewer"},{"project":"OPEN","role":"reviewer"}]}`},
		{"results of an untold project", "check.state_changed", `{"check":"b1","state":"passing","results":["r1"],"roles":["tester"]}`},
		{"roles that are no list", "check.state_changed", `{"roles":{"tester":true},"results":["r-1"],"result_sources":[{"project":"SECRET","role":"tester"}]}`},
		{"the step of another session", "step.recorded", `{"step":"spec","session":"` + otherSession + `"}`},
		{"the step of the reader", "step.recorded", `{"step":"spec","session":"` + payloadSession + `"}`},
		{"a new controller", "project.controller_changed", `{"session":"` + otherSession + `","previous_session":"` + payloadSession + `"}`},
		{"holders", "issue.role_holders_changed", `{"holders":[{"role":"tester","session":"` + otherSession + `"}],"previous_holders":[{"role":"tester","session":"` + payloadSession + `"}]}`},
		{"followers of an ask", "comment.created", `{"id":"c-1","body":"one","ask_sessions":["` + otherSession + `","` + payloadSession + `"]}`},
		{"followers of an approval", "ask.answered", `{"id":"a-1","approval_followers":["` + otherSession + `"]}`},
		{"a follower", "thread.follower_added", `{"thread":"c-1","session_id":"` + otherSession + `"}`},
		{"two readings of one field", "comment.created", `{"id":"c-1","body":"one","Body":"two"}`},
		{"a payload that is no object", "comment.created", `"text"`},
		{"a quote that is a number", "comment.created", `{"id":"c-1","body":"one","reply_block":7}`},
		{"references that are a number", "issue.updated", `{"title":"one","references_changed":7}`},
		{"blockers that are a number", "issue.updated", `{"blocked_by":7}`},
		{"blockers that hold a number", "issue.updated", `{"blocked_by":["SECRET-7",7]}`},
		{"a parent that is a list", "issue.updated", `{"parent":["SECRET-2"]}`},
		{"holders that are a number", "issue.role_holders_changed", `{"holders":7}`},
		{"sources that are a number", "check.state_changed", `{"results":["r-1"],"roles":["tester"],"result_sources":7}`},
		{"a session that is a number", "step.recorded", `{"step":"spec","session":7}`},
		{"followers that are a number", "comment.created", `{"id":"c-1","ask_sessions":7}`},
	} {
		add("made/"+row[0], row[1], row[2], payloadPerson)
	}
	for name, actor := range map[string]model.Actor{
		"another agent without a project": otherAgent,
		"an agent of the project":         {Kind: "session", ID: otherSession, Project: &acme},
		"a person through another agent":  personThroughAgent(otherSession),
		"a person through the reader":     personThroughAgent(payloadSession),
	} {
		add("written by "+name, "comment.created", `{"id":"c-1","body":"one"}`, actor)
	}
	add("with the key of another session too", "comment.created", `{"id":"c-1","body":"one"}`, payloadPerson, payloadSession, otherSession)
	add("with the reader's own key", "comment.created", `{"id":"c-1","body":"one"}`, payloadPerson, payloadSession)
	for _, frame := range deliveryFrames() {
		for _, holder := range []string{payloadSession, otherSession} {
			_, _, data := frame.frameFor(t, holder)
			var item contracts.Envelope
			if err := json.Unmarshal([]byte(strings.ReplaceAll(string(data), "ALPHA", "ACME")), &item); err != nil {
				t.Fatal(err)
			}
			item.Topic = comparedTopic
			events = append(events, comparedEvent{"delivery/" + frame.kind + "/" + holder, []byte(payloadJSON(t, item))})
		}
	}
	files, err := filepath.Glob("../../internal/dispatch/model/testdata/event_payloads/*.*.json")
	if err != nil || len(files) < 300 {
		t.Fatalf("%d recordings of Dispatch's events (%v), want at least 300", len(files), err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var recorded struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &recorded); err != nil || recorded.Type == "" || recorded.Payload == nil {
			t.Fatalf("%s holds no event: %v", file, err)
		}
		name := "recorded/" + strings.TrimSuffix(filepath.Base(file), ".json")
		add(name, recorded.Type, string(recorded.Payload), payloadPerson)
		add(name+" by an agent", recorded.Type, string(recorded.Payload), otherAgent)
	}
	return events
}
