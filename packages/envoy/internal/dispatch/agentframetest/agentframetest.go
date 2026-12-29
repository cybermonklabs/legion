// Package agentframetest holds Dispatch events that name one agent, for the tests that search each frame of a reader for
// that agent's id and title. The fields that name a session are those that
// packages/contracts/src/dispatch-event-sessions.test.ts lists.
package agentframetest

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Agent is the agent that an event names.
type Agent struct{ ID, Title string }

// NamedIn is each text of the agent that frame holds, anywhere in its bytes.
func (agent Agent) NamedIn(frame []byte) []string {
	return slices.DeleteFunc([]string{agent.ID, agent.Title}, func(text string) bool {
		return !bytes.Contains(frame, []byte(text))
	})
}

// Actor is the agent as the writer of a row, with a credential of project, or of no project where that is empty.
func (agent Agent) Actor(project string) model.Actor {
	actor := model.Actor{Kind: "session", ID: agent.ID, Origin: &model.ActorOrigin{SessionTitle: agent.Title}}
	if project != "" {
		actor.Project = &project
	}
	return actor
}

// Scene is where the events happen: an issue of IssueProject that every reader sees, with the id of a question on it, an
// agent of the private AgentProject, a person who sees both projects, and a limited member of IssueProject.
type Scene struct {
	Issue, IssueProject string
	Question            string
	Agent               Agent
	AgentProject        string
	Person, Limited     string
}

const (
	unstored = "a-session-without-a-row"
	unplaced = "a-session-without-a-project"
	// Without its act, what an agent did for a person would read as the person's own.
	hiddenAct = `"session":"dispatch"`
)

// Seed stores the scene's agent with its title, and a session that has a row and no project.
func (scene Scene) Seed(t testing.TB, database *store.Store) {
	t.Helper()
	for _, row := range []struct {
		query     string
		arguments []any
	}{
		{`insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys) values ($1, $2, true, $3, array[$2::text])
			on conflict (id) do nothing`, []any{scene.Agent.ID, scene.AgentProject, scene.Person}},
		{`insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys) values ($1, null, false, $2, '{}')`,
			[]any{unplaced, scene.Person}},
		{`insert into session_titles (session_id, title, titled_at, writer_actor)
			values ($1, $2, now(), jsonb_build_object('kind', 'session', 'id', $1::text, 'project', $3::text))`,
			[]any{scene.Agent.ID, scene.Agent.Title, scene.AgentProject}},
	} {
		if _, err := database.Pool.Exec(t.Context(), row.query, row.arguments...); err != nil {
			t.Fatalf("seed the sessions of the scene: %v", err)
		}
	}
}

// Reader is who a frame is for.
type Reader string

const (
	// Inside sees the agent's project: the control, who finds the agent in each frame.
	Inside Reader = "inside"
	// Outside is a full member who does not see it.
	Outside Reader = "outside"
	// Limited is the scene's limited member.
	Limited Reader = "limited"
)

// Case is an event and what the frame of it has to hold for each Reader. Field is the field of its payload that names
// the agent, or actor.
type Case struct {
	Name, Field string
	Event       model.Event

	agent  Agent
	titled bool
	kept   []string
	writer string
	shown  map[Reader]bool
}

// Cases are the events that name the scene's agent: one for each Place, and one for each other credential that the
// agent can write with. A session that belongs to no project is hidden from a limited member who does not own it, and
// from nobody else, so its cases are against hiding too much.
func (scene Scene) Cases(t testing.TB) []Case {
	t.Helper()
	var cases []Case
	for _, place := range Places(t) {
		framed := Case{Name: place.Kind + " " + place.Field, Field: place.Field, Event: place.event(t, scene), agent: scene.Agent, titled: place.Titled}
		if strings.HasSuffix(place.Field, "act.session") {
			framed.kept = []string{scene.Person, hiddenAct}
		}
		cases = append(cases, framed)
	}
	written := func(actor model.Actor) model.Event {
		return Event(t, scene.Issue, "comment.created", actor, `{"id":`+post+`,"body":"Readable"}`)
	}
	person := model.Actor{Kind: "user", ID: scene.Person, Act: &model.ActorAct{Session: scene.Agent.ID}}
	cases = append(cases,
		Case{Name: "a hidden writer with a credential of no project", Event: written(scene.Agent.Actor("")), agent: scene.Agent, titled: true},
		Case{Name: "a hidden writer with a credential of the public project", Event: written(scene.Agent.Actor(scene.IssueProject)), agent: scene.Agent, titled: true},
		Case{Name: "a hidden agent that acts with a person's token", Event: written(person), agent: scene.Agent, kept: []string{scene.Person, hiddenAct}},
		Case{Name: "a hidden agent that acts with a person's token in an event that names nobody else", agent: scene.Agent, kept: []string{scene.Person, hiddenAct},
			Event: Event(t, scene.Issue, "decision.kept", person, `{"artifact_id":`+post+`,"block_id":"a-decision","version":1}`)})
	for _, session := range []struct {
		name, id string
		shown    map[Reader]bool
	}{
		{"a session without a stored row", unstored, map[Reader]bool{Inside: true, Outside: true, Limited: false}},
		{"the daemon of the hidden project", contracts.LegionDaemonSessionPrefix + scene.AgentProject, map[Reader]bool{Inside: true, Outside: false, Limited: false}},
	} {
		named := strings.NewReplacer("ISSUE", scene.Issue, "AGENT", session.id)
		for _, row := range fieldRows() {
			if !slices.Contains([]string{model.StepRecordedEventType, "project.controller_changed", "issue.role_holders_changed"}, row.kinds[0]) {
				continue
			}
			cases = append(cases, Case{Name: session.name + " in " + row.kinds[0] + " " + row.field, writer: session.id, shown: session.shown,
				Event: Event(t, scene.Issue, row.kinds[0], model.Actor{Kind: "user", ID: scene.Person}, named.Replace(row.payload))})
		}
	}
	for _, session := range []struct{ name, id string }{{"a writer without a stored row", unstored}, {"a writer without a project", unplaced}} {
		cases = append(cases,
			Case{Name: session.name, Event: written(model.Actor{Kind: "session", ID: session.id}), writer: session.id,
				shown: map[Reader]bool{Inside: true, Outside: true, Limited: false}},
			Case{Name: session.name + " whom the limited member owns", Event: written(model.Actor{Kind: "session", ID: session.id, Owner: &scene.Limited}),
				writer: session.id, shown: map[Reader]bool{Inside: true, Limited: true}})
	}
	return cases
}

// Check fails t where the whole bytes of the frame that reader got hold what they may not, or lack what they must.
func (framed Case) Check(t testing.TB, reader Reader, frame []byte) {
	t.Helper()
	if frame == nil && reader == Limited && framed.Event.Type == notForLimited {
		return
	}
	if frame == nil {
		t.Fatalf("the %s reader got no frame", reader)
	}
	if framed.writer != "" {
		want, judged := framed.shown[reader]
		if named := bytes.Contains(frame, []byte(framed.writer)); judged && named != want {
			t.Errorf("the frame of the %s reader names %s: %t, want %t: %s", reader, framed.writer, named, want, frame)
		}
		return
	}
	named := framed.agent.NamedIn(frame)
	if reader == Inside {
		want := []string{framed.agent.ID}
		if framed.titled {
			want = append(want, framed.agent.Title)
		}
		if !slices.Equal(named, want) {
			t.Errorf("control: the frame of the reader who sees the agent holds %q of it, want %q: %s", named, want, frame)
		}
		return
	}
	if len(named) != 0 {
		t.Errorf("the frame of the %s reader holds %q of a hidden agent: %s", reader, named, frame)
	}
	unquoted := bytes.ReplaceAll(frame, []byte(`\"`), []byte(`"`))
	for _, kept := range framed.kept {
		if !bytes.Contains(unquoted, []byte(kept)) {
			t.Errorf("the frame of the %s reader lost %q: %s", reader, kept, frame)
		}
	}
}

// Place is one field in which an event of Kind names the agent. Titled is whether that field also holds its title.
type Place struct {
	Kind, Field string
	Titled      bool
	payload     string
	byAgent     bool
}

func (place Place) event(t testing.TB, scene Scene) model.Event {
	t.Helper()
	actor := model.Actor{Kind: "user", ID: scene.Person}
	if place.byAgent {
		actor = scene.Agent.Actor(scene.AgentProject)
	}
	payload := strings.NewReplacer("ISSUE", scene.Issue, "QUESTION", scene.Question, "PERSON", scene.Person, "AGENT", scene.Agent.ID, "TITLE", scene.Agent.Title,
		"PLACE", scene.AgentProject).Replace(place.payload)
	return Event(t, scene.Issue, place.Kind, actor, payload)
}

// Event is an event of kind on issue as Dispatch's broker appends it: some kinds only as their typed payload, and a
// record of a run with no owner.
func Event(t testing.TB, issue, kind string, actor model.Actor, payload string) model.Event {
	t.Helper()
	event := model.Event{IssueKey: &issue, Type: kind, Actor: actor, Payload: json.RawMessage(payload)}
	var err error
	switch kind {
	case "ask.opened":
		event.Payload, err = decoded[model.AskEventPayload](payload)
	case model.StepRecordedEventType:
		event.IssueKey = nil
		event.Payload, err = decoded[model.StepRecordedEventPayload](payload)
	case model.PlanRecordedEventType:
		event.IssueKey = nil
		event.Payload, err = decoded[model.PlanRecordedEventPayload](payload)
	}
	if err != nil {
		t.Fatalf("decode the payload of %s: %v", kind, err)
	}
	return event
}

func decoded[T any](payload string) (value T, err error) {
	return value, json.Unmarshal([]byte(payload), &value)
}

const (
	ownMark = "a person's own mark reaches that person alone"
	person  = `{"kind":"user","id":"PERSON"}`
	agent   = `{"kind":"session","id":"AGENT","project":"PLACE","origin":{"session_title":"TITLE"}}`
	post    = `"5a660655-04ad-4ce0-8a9b-93dd03c412b7"`
	at      = `"2026-12-27T10:00:00Z"`
	refusal = `"session AGENT (TITLE) does not advertise btw"`
)

// notForLimited is the one event type that the event feed keeps from a limited member.
const notForLimited = "settings.project_default_assignee.updated"

// uncovered are the event types that no Place holds, and the reason.
var uncovered = map[string]string{
	"user_agent_state.updated":  ownMark,
	"user_state.updated":        "its pins name items, no agent, and TestAnotherPersonReadsOnlyThePinsWhoseItemTheyFind keeps each to its readers",
	"user_thread_state.updated": ownMark,
}

// uncoveredFields are the listed fields that no Place holds, and the reason.
var uncoveredFields = map[string]string{
	"artifact.* artifact.session_id": "only a file of an agent's conversation has a session, and Dispatch writes no event about one",
	"project.* write_recipients":     "only a write's answer holds them; Dispatch writes no event with them",
	"any target or route":            "session:<id> there is text that somebody typed, and typed text stays",
}

// writerAlone are the event types whose payload names no session, so the event's actor is the one place.
var writerAlone = []string{
	"access_group.changed", "architecture.sync_failed", "architecture.synced", "artifact.human_edited", "ask.rewrite_failed",
	"ask.rewriting", "block.invalid", "block.repaired", "check.state_changed", "child.added", "child.removed", "child.status",
	"decision.kept", "deploy.recorded", "deploy.written", "github_repository.invalidated", "handoff.recorded", "issue.deployed",
	"issue.pull_request_attribution_changed", "issue.pull_request_closed", "merge_bot.group_recorded",
	"merge_window.stack_lending_changed", "plan.recorded", "priority.updated", "project.access_changed", "project.created",
	"project.updated", "references.published", "role.undelivered", "settings.architecture_source.updated",
	"settings.project_default_assignee.updated", "settings.repo_project.updated", "settings.spec_source.updated",
	"workflow.report.accepted",
}

type fieldRow struct {
	kinds           []string
	field, payload  string
	titled, byAgent bool
}

func fieldRows() []fieldRow {
	comments := []string{
		"comment.created", "comment.answered", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
		"comment.anchor_refreshed", "suggestion.accepted", "suggestion.rejected",
	}
	messages := []string{"message.created", "message.answered", "message.edited", "message.deleted"}
	questions := []string{"ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.handed_back", "ask.asked_of", "ask.anchor_refreshed"}
	followers := []string{"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed"}
	removals := []string{"subscription.remove_requested", "subscription.removed"}
	const attempt = `"target":"role:reviewer","attempt":1,"delivery":"btw","session_id":"AGENT","envelope_id":"an-envelope","duplicate":false,` +
		`"state":"failed","error":` + refusal + `,"reply_id":null,"created_at":` + at
	posted := func(fields string) string { return `{"id":` + post + `,"body":"Readable",` + fields + `}` }
	question := func(fields string) string {
		return `{"id":"QUESTION","issue_key":"ISSUE","question":"Which way?","kind":"question","options":[],"urgency":"normal","state":"open","created_at":` + at + `,` + fields + `}`
	}
	answer := func(session string) string {
		return `{"user":"PERSON","selected":["Yes"],"text":null,"at":` + at + `,"act":{"session":"` + session + `"}}`
	}
	step := func(session string) string {
		return `{"id":"a-step","issue":"ISSUE","task":"build","step":1,"kind":"step","role":"implementer","session":"` + session +
			`","generation":1,"attempt":1,"changed":["session"]}`
	}
	holders := func(now, before string) string {
		return `{"key":"ISSUE","holders":[` + now + `],"previous_holders":[` + before + `]}`
	}
	const holder = `{"role":"implementer","session":"AGENT","recorded_at":` + at + `}`
	const claim = `{"actor":` + agent + `,"at":` + at + `}`
	return []fieldRow{
		{kinds: []string{"message.delivery"}, field: "session_id, title and error", titled: true,
			payload: `{"message_id":` + post + `,"attempt":1,"delivery":"btw","session_id":"AGENT","target":"role:reviewer","title":"TITLE","state":"failed","error":` + refusal + `}`},
		{kinds: []string{"comment.delivery"}, field: "session_id and error", titled: true,
			payload: `{"comment_id":` + post + `,"ask_id":null,"target":"role:reviewer","attempt":1,"delivery":"btw","session_id":"AGENT","reply_id":null,"state":"failed","error":` + refusal + `}`},
		{kinds: []string{"message.accepted"}, field: "session_id", byAgent: true, titled: true,
			payload: `{"message_id":` + post + `,"attempt":1,"session_id":"AGENT","accepted_as":"user_turn","target":"role:reviewer"}`},
		{kinds: []string{"message.withdrawn"}, field: "session_id",
			payload: `{"message_id":` + post + `,"attempt":1,"session_id":"AGENT","target":"role:reviewer","turn_id":"turn-1"}`},
		{kinds: removals, field: "session_id", payload: `{"session_id":"AGENT","by":` + person + `,"topics":[]}`},
		{kinds: removals, field: "by", titled: true, payload: `{"session_id":"AGENT","by":` + agent + `,"topics":[]}`},
		{kinds: comments, field: "deliveries[]", titled: true, payload: posted(`"deliveries":[{"comment_id":` + post + `,"resolve_error":` + refusal + `,` + attempt + `}]`)},
		{kinds: comments, field: "mentions[].session_id", payload: posted(`"mentions":[{"target":"role:reviewer","delivery":"btw","session_id":"AGENT"}]`)},
		{kinds: comments, field: "ask_sessions[]", payload: posted(`"ask_id":"QUESTION","ask_sessions":["AGENT"]`)},
		{kinds: []string{"comment.created"}, field: "suppressed_route_session_id", payload: posted(`"suppressed_route":"role:reviewer","suppressed_route_session_id":"AGENT"`)},
		{kinds: messages, field: "deliveries[]", titled: true, payload: posted(`"target":"role:reviewer","deliveries":[{"message_id":` + post + `,` + attempt + `}]`)},
		{kinds: slices.Concat(comments, messages), field: "author", titled: true, payload: posted(`"author":` + agent)},
		{kinds: followers, field: "session_id", payload: `{"ask_id":"QUESTION","session_id":"AGENT","by":` + person + `}`},
		{kinds: followers, field: "by", titled: true, payload: `{"ask_id":"QUESTION","session_id":"AGENT","by":` + agent + `}`},
		{kinds: []string{"project.controller_changed"}, field: "session", payload: `{"previous_session":null,"session":"AGENT","written_at":` + at + `}`},
		{kinds: []string{"project.controller_changed"}, field: "previous_session", payload: `{"previous_session":"AGENT","session":null,"written_at":` + at + `}`},
		{kinds: []string{model.StepRecordedEventType}, field: "session", payload: step("AGENT")},
		{kinds: questions, field: "author", titled: true, payload: question(`"author":` + agent)},
		{kinds: questions, field: "answer.act.session", payload: question(`"author":` + person + `,"answer":` + answer("AGENT"))},
		{kinds: []string{"ask.answered"}, field: "previous_answer.act.session", payload: question(`"author":` + person + `,"previous_answer":` + answer("AGENT"))},
		{kinds: []string{"issue.role_holders_changed"}, field: "holders[].session", payload: holders(holder, "")},
		{kinds: []string{"issue.role_holders_changed"}, field: "previous_holders[].session", payload: holders("", holder)},
		{kinds: []string{"issue.created", "issue.updated", "issue.closed", "issue.claimed", "issue.released"}, field: "claim.actor", titled: true,
			payload: `{"key":"ISSUE","claim":` + claim + `}`},
		{kinds: []string{"issue.claimed", "issue.released"}, field: "previous_claim.actor", titled: true, payload: `{"key":"ISSUE","claim":null,"previous_claim":` + claim + `}`},
		{kinds: []string{"result.recorded", "result.retracted"}, field: "by", titled: true, payload: `{"issue":"ISSUE","check":"k1","by":` + agent + `}`},
		{kinds: []string{"artifact.created", "artifact.renamed", "artifact.removed", "artifact.restored"}, field: "artifact.created_by", titled: true,
			payload: `{"artifact":{"id":` + post + `,"name":"Notes","created_by":` + agent + `}}`},
		{kinds: []string{"artifact.version"}, field: "version.authors[]", titled: true, payload: `{"id":` + post + `,"version":{"number":1,"authors":[` + agent + `]}}`},
		{kinds: []string{"artifact.approved", "artifact.changes_requested"}, field: "actor", titled: true, payload: `{"id":` + post + `,"version":1,"actor":` + agent + `}`},
		{kinds: []string{"document.retired"}, field: "superseded_approval.approved_by", titled: true, payload: `{"id":` + post + `,"superseded_approval":{"version":1,"approved_by":` + agent + `}}`},
		{kinds: []string{model.ControllerFeedEventType}, field: "write.actor", titled: true,
			payload: `{"project":"P","write":{"event_type":"issue.updated","event_id":1,"actor":` + agent + `},"changes":[],"text":"A change"}`},
	}
}

func written(kind string) string {
	if field := contracts.DispatchSecondIssueField(kind); field != "" {
		return `{"` + field + `":"ISSUE"}`
	}
	switch {
	case strings.HasPrefix(kind, "ask."):
		return `{"id":"QUESTION","ask_id":"QUESTION","issue_key":"ISSUE","author":` + person + `,"question":"Which way?","options":[],"created_at":` + at + `}`
	case kind == model.RoleUndeliveredEventType:
		return `{"event_id":1,"event_type":"comment.created","role":"reviewer","keeps":3,"kept_at":` + at + `,"dropped_at":` + at + `,"reason":"nobody took it"}`
	case kind == model.StepRecordedEventType:
		return `{"id":"a-step","issue":"ISSUE","task":"build","step":1,"kind":"step","role":"implementer","generation":1,"attempt":1,"changed":["result"]}`
	case kind == model.PlanRecordedEventType:
		return `{"id":"a-plan","issue":"ISSUE","generation":1,"source":"default","tasks":[],"changed":["tasks"]}`
	}
	return `{"key":"ISSUE"}`
}

// Places are the events that name the agent, one for each place in which an event type can: its actor, and each field of
// its payload. It fails t for an event type of contracts.DispatchEventTypes that this package does not place.
func Places(t testing.TB) []Place {
	t.Helper()
	fields := map[string][]Place{}
	for _, row := range fieldRows() {
		for _, kind := range row.kinds {
			fields[kind] = append(fields[kind], Place{Kind: kind, Field: row.field, Titled: row.titled, payload: row.payload, byAgent: row.byAgent})
		}
	}
	var places []Place
	for _, kind := range contracts.DispatchEventTypes {
		reason, left := uncovered[kind]
		ways := 0
		for _, placed := range []bool{left, slices.Contains(writerAlone, kind), len(fields[kind]) > 0} {
			if placed {
				ways++
			}
		}
		if ways != 1 || left && reason == "" {
			t.Errorf("agentframetest places %s in %d ways, want one: give each field in which it names a session a row of fieldRows, or list it in writerAlone, or in uncovered with a reason", kind, ways)
		}
		if left {
			continue
		}
		places = append(places, Place{Kind: kind, Field: "actor", Titled: true, payload: written(kind), byAgent: true})
		places = append(places, fields[kind]...)
	}
	for _, kind := range slices.Concat(writerAlone, slices.Collect(maps.Keys(uncovered)), slices.Collect(maps.Keys(fields))) {
		if !slices.Contains(contracts.DispatchEventTypes, kind) {
			t.Errorf("agentframetest places %s, which is no event type", kind)
		}
	}
	for field, reason := range uncoveredFields {
		t.Logf("not searched: %s: %s", field, reason)
	}
	for kind, reason := range uncovered {
		t.Logf("not searched: %s: %s", kind, reason)
	}
	return places
}
