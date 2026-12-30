package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

const foreignSession = "ses_foreign_member"

func namesASession(member string) bool {
	return strings.Contains(member, "session") || member == "suppressed_route"
}

func personThroughAgent(session string) model.Actor {
	person := payloadPerson
	person.Act = &model.ActorAct{Session: session, SessionProven: true, TokenName: "architect", Scopes: []string{"person"}}
	return person
}

func fillSessions(value reflect.Value, member string, depth int) {
	if depth == 0 {
		return
	}
	switch value.Kind() {
	case reflect.Pointer:
		value.Set(reflect.New(value.Type().Elem()))
		fillSessions(value.Elem(), member, depth-1)
	case reflect.String:
		switch {
		case member == "suppressed_route":
			value.SetString("session:" + foreignSession)
		case member == "target":
			value.SetString("role:reviewer")
		case member == "kind":
			value.SetString("issue")
		case member == "issue" || member == "issue_key":
			value.SetString("PUB-1")
		case member == "reference":
			value.SetString("dispatch://PUB-1/artifact/plan#b-work")
		case namesASession(member):
			value.SetString(foreignSession)
		}
	case reflect.Slice:
		if value.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		value.Set(reflect.MakeSlice(value.Type(), 1, 1))
		fillSessions(value.Index(0), member, depth-1)
	case reflect.Struct:
		switch value.Type() {
		case reflect.TypeFor[time.Time]():
			return
		case reflect.TypeFor[model.Actor]():
			value.Set(reflect.ValueOf(personThroughAgent(foreignSession)))
			return
		}
		for index := range value.NumField() {
			field := value.Type().Field(index)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.IsExported() && name != "-" {
				fillSessions(value.Field(index), name, depth-1)
			}
		}
	}
}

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
	comment, message := reflect.TypeFor[model.CommentEventPayload](), reflect.TypeFor[model.MessageEventPayload]()
	ask, issue := reflect.TypeFor[model.AskEventPayload](), reflect.TypeFor[model.IssueEventPayload]()
	typed := map[string]reflect.Type{
		"access_group.changed": reflect.TypeFor[model.AccessGroupEventPayload](), "artifact.approved": reflect.TypeFor[model.ArtifactReviewEventPayload](),
		"artifact.changes_requested": reflect.TypeFor[model.ArtifactReviewEventPayload](), "artifact.human_edited": reflect.TypeFor[model.ArtifactHumanEditedEventPayload](),
		"ask.anchor_refreshed": ask, "ask.asked_of": ask, "ask.handed_back": ask, "ask.opened": ask, "ask.resolved": ask,
		"ask.answered": reflect.TypeFor[model.AskAnsweredEventPayload](), "ask.edited": reflect.TypeFor[model.AskEditEventPayload](),
		"ask.follower_added": reflect.TypeFor[model.AskFollowerEventPayload](), "ask.follower_removed": reflect.TypeFor[model.AskFollowerEventPayload](),
		"ask.rewriting": reflect.TypeFor[model.AskRewriteEventPayload](), "ask.rewrite_failed": reflect.TypeFor[model.AskRewriteEventPayload](),
		"block.invalid": reflect.TypeFor[model.BlockInvalidEventPayload](), "block.repaired": reflect.TypeFor[model.BlockRepairedEventPayload](),
		"check.state_changed":      reflect.TypeFor[model.CheckStateChangedEventPayload](),
		"comment.anchor_refreshed": comment, "comment.answered": comment, "comment.created": comment, "comment.deleted": comment, "comment.edited": comment,
		"comment.reopened": comment, "comment.resolved": comment, "suggestion.accepted": comment, "suggestion.rejected": comment,
		"comment.accepted": reflect.TypeFor[model.CommentAcceptedEventPayload](), "comment.withdrawn": reflect.TypeFor[model.CommentWithdrawnEventPayload](),
		"comment.delivery": reflect.TypeFor[model.CommentDeliveryEventPayload](), "controller.feed": reflect.TypeFor[model.ControllerFeedEventPayload](),
		"document.retired": reflect.TypeFor[model.DocumentRetiredEventPayload](), "github_repository.invalidated": reflect.TypeFor[wireevents.GitHubRepositoryInvalidatedEventPayload](),
		"handoff.recorded": reflect.TypeFor[model.HandoffRecordedEventPayload](), "issue.claimed": reflect.TypeFor[model.IssueClaimEventPayload](),
		"issue.closed": issue, "issue.created": issue, "issue.updated": issue, "issue.eligibility_changed": reflect.TypeFor[model.IssueEligibilityChangedEventPayload](),
		"message.accepted": reflect.TypeFor[model.MessageAcceptedEventPayload](), "message.answered": message, "message.created": message, "message.deleted": message,
		"message.delivery": reflect.TypeFor[model.MessageDeliveryEventPayload](), "message.edited": message, "message.withdrawn": reflect.TypeFor[model.MessageWithdrawnEventPayload](),
		"node.changed":  reflect.TypeFor[model.NodeChangedEventPayload](),
		"plan.recorded": reflect.TypeFor[model.PlanRecordedEventPayload](), "priority.updated": reflect.TypeFor[model.PriorityEventPayload](),
		"project.access_changed": reflect.TypeFor[model.ProjectAccessEventPayload](), "project.created": reflect.TypeFor[model.ProjectCreatedPayload](),
		"references.published": reflect.TypeFor[model.ReferencesPublishedEventPayload](), "result.recorded": reflect.TypeFor[model.CheckResultEventPayload](),
		"result.retracted": reflect.TypeFor[model.CheckResultRetractedEventPayload](), "role.undelivered": reflect.TypeFor[model.RoleUndeliveredEventPayload](),
		"step.recorded": reflect.TypeFor[model.StepRecordedEventPayload](), "thread.follower_added": reflect.TypeFor[model.ThreadFollowerEventPayload](),
		"thread.follower_removed": reflect.TypeFor[model.ThreadFollowerEventPayload](), "user_agent_state.updated": reflect.TypeFor[model.UserAgentStateEventPayload](),
		"user_thread_state.updated": reflect.TypeFor[model.UserThreadStateEventPayload](), "workflow.report.accepted": reflect.TypeFor[report.Wake](),
		"workflow.task.changed": reflect.TypeFor[report.TaskChanged](), "workflow.task.github_readiness.changed": reflect.TypeFor[report.TaskGitHubReadinessWake](),
	}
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
		if of := typed[kind]; of != nil {
			filled := reflect.New(of).Elem()
			fillSessions(filled, "", 8)
			payload, known = json.RawMessage(payloadJSON(t, filled.Interface())), true
		}
		if !known {
			t.Errorf("%s: this test has neither the type of its payload nor the word that it names no session", kind)
		}
		if payload == nil || slices.Contains(namesNone, kind) {
			continue
		}
		subject := contracts.DispatchIssueSubject("PUB", "PUB-1", kind)
		event := issueEvent("PUB", kind, payload)
		event.Actor = personThroughAgent(foreignSession)
		data := routed(t, event, subject, "")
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
