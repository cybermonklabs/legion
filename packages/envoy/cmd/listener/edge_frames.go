package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/natsgrant"
)

const withheldProjectNotHeld = "project_not_held"

const withheldAmbiguousKey = "ambiguous_key"

const withheldPrototypeKey = "prototype_key"

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// withheldDispatchProjectUnread is the reason envoy_edge_github_withheld_total counts a Dispatch
// frame under that the edge cannot place in a project: no payload, or a payload the session's
// plugin reads as no event (dispatchFrameEvent, contracts.DispatchPayloadIsEvent), an event that
// names no project and no issue and is no person's message in the session's own conversation
// (dispatchDirectMessage), or two projects that disagree (dispatchEventProject). The frame cannot
// be shown to be of a project the token lists, so it is withheld; the log line names its subject
// and this reason, never its content.
=======
// withheldDispatchProjectUnread is the reason envoy_edge_github_withheld_total counts a Dispatch
// frame under that the edge cannot place in a project: no payload, or a payload the session's
// plugin reads as no event (dispatchFrameEvent, contracts.DispatchPayloadIsEvent), an event that
// names no project and no issue and is no person's message in the session's own conversation
// (dispatchDirectMessage), or an event whose owner or child cannot be placed in a project
// (dispatchEventProjects). The log line names the subject and reason, never the frame's content.
>>>>>>> f18118e6
const withheldDispatchProjectUnread = "dispatch_project_unread"

func frameKeyWithheld(err error) frameVerdict {
	if errors.Is(err, errPrototypeFrameKey) {
		return frameDrops(withheldPrototypeKey)
	}
	return frameDrops(withheldAmbiguousKey)
}

const withheldNotAdmitted = "not_admitted"

type frameAction uint8

const (
	framePass frameAction = iota
	frameDrop
	frameHold
	frameAnswerUnknown
	frameGiveBack
)

type frameVerdict struct {
	action   frameAction
	reason   string
	answered bool
}

func framePasses() frameVerdict             { return frameVerdict{action: framePass} }
func frameDrops(reason string) frameVerdict { return frameVerdict{action: frameDrop, reason: reason} }
func frameHolds() frameVerdict              { return frameVerdict{action: frameHold, reason: withheldNotAdmitted} }
func frameAnswerUnknownVerdict() frameVerdict {
	return frameVerdict{action: frameAnswerUnknown, reason: withheldAnswerUnknown}
}
func frameGivesBack() frameVerdict { return frameVerdict{action: frameGiveBack} }

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// edgeFrameVerdict is whether the edge withholds from sessionID, whose token lists projects, a
// frame of the message stored on subject with data, and why. Every field of data it judges by is
// read by its exact top-level key, as the session's plugin reads the frame (exactFrameField), and
// a frame that holds such a field under more than one key, or under a key that differs from the
// field's name only in case, is withheld: readers disagree on which of those keys a field is. A
// frame with a top-level "__proto__" key is withheld too, on every branch: the plugin reads that
// key's fields as the envelope's own (errPrototypeFrameKey). A Dispatch frame (source "dispatch")
// is never a task-subagent frame. On other subjects it is withheld unless its payload is an
// event the session's plugin shows (contracts.DispatchPayloadIsEvent) of a project the token lists
// (dispatchFrameWithheld, dispatchEventProject), or a person's message in the session's own
// conversation on its own agent subject (dispatchDirectMessage); one the edge cannot place in a
// project is withheld under dispatch_project_unread.
//
//   - a GitHub event is the repository rule's (relayVerdict), with no reader withheld
//     answer_unknown, and one whose envelope names a topic that is no GitHub event's is withheld;
//   - a message on an agent subject passes only on the session's own (ownFrameAgentSubject): a
//     role message - a role-lane forward or a role-marked send, told by the read the session
//     relay tells one by (readRoleFrame) - is judged by the project its role's claim works for
//     (roleOfProjects), not by the subject it is stored on, since a forged role claim or a kept
//     or taken copy can store another project's role's message on the session's own subject, but
//     only where a role message's topic is: a role lane, or an agent subject (roleFrameVerdict,
//     roleMarkOnAgentSubject). A frame with a role mark of a project the token does not list is
//     withheld wherever its topic points; one whose topic is neither, or names no topic, is
//     judged by its topic, as a frame with no role mark. Any other frame, a message whose role
//     that read cannot tell among them, as the relay sends one, passes by the topic its envelope
//     names: the session's own agent subject is a message to the session, a send or a dead
//     letter, which passes, and any other topic is judged as a frame of that topic. A forward of
//     a GitHub event or of another agent subject, an envelope that names no topic, and a frame
//     encoding/json does not read (frameIsJSON) that is no role message whose topic is a role lane
//     or an agent subject, are withheld;
//   - every other frame passes when contracts.SubjectProject gives it a project the token lists
//     and, where its envelope names a topic, that topic is of the same project: the subject a
//     relay header names and the envelope it carries are both what a publisher on the relay
//     subject writes, so a frame whose envelope names another project's event under a header of
//     the token's project is withheld.
=======
// edgeFrameVerdict is whether the edge withholds from sessionID, whose token lists projects, a
// frame of the message stored on subject with data, and why. Every field of data it judges by is
// read by its exact top-level key, as the session's plugin reads the frame (exactFrameField), and
// a frame that holds such a field under more than one key, or under a key that differs from the
// field's name only in case, is withheld: readers disagree on which of those keys a field is. A
// frame with a top-level "__proto__" key is withheld too, on every branch: the plugin reads that
// key's fields as the envelope's own (errPrototypeFrameKey). A Dispatch frame (source "dispatch")
// is never a task-subagent frame. On other subjects it is withheld unless its payload is an
// event the session's plugin shows (contracts.DispatchPayloadIsEvent) only of projects the token lists
// (dispatchFrameWithheld, dispatchEventProjects), or a person's message in the session's own
// conversation on its own agent subject (dispatchDirectMessage); one the edge cannot place in a
// project is withheld under dispatch_project_unread.
//
//   - a GitHub event is the repository rule's (relayVerdict), with no reader withheld
//     answer_unknown, and one whose envelope names a topic that is no GitHub event's is withheld;
//   - a message on an agent subject passes only on the session's own (ownFrameAgentSubject): a
//     role message - a role-lane forward or a role-marked send, told by the read the session
//     relay tells one by (readRoleFrame) - is judged by the project its role's claim works for
//     (roleOfProjects), not by the subject it is stored on, since a forged role claim or a kept
//     or taken copy can store another project's role's message on the session's own subject, but
//     only where a role message's topic is: a role lane, or an agent subject (roleFrameVerdict,
//     roleMarkOnAgentSubject). A frame with a role mark of a project the token does not list is
//     withheld wherever its topic points; one whose topic is neither, or names no topic, is
//     judged by its topic, as a frame with no role mark. Any other frame, a message whose role
//     that read cannot tell among them, as the relay sends one, passes by the topic its envelope
//     names: the session's own agent subject is a message to the session, a send or a dead
//     letter, which passes, and any other topic is judged as a frame of that topic. A forward of
//     a GitHub event or of another agent subject, an envelope that names no topic, and a frame
//     encoding/json does not read (frameIsJSON) that is no role message whose topic is a role lane
//     or an agent subject, are withheld;
//   - every other frame passes when contracts.SubjectProject gives it a project the token lists
//     and, where its envelope names a topic, that topic is of the same project: the subject a
//     relay header names and the envelope it carries are both what a publisher on the relay
//     subject writes, so a frame whose envelope names another project's event under a header of
//     the token's project is withheld.
>>>>>>> f18118e6
func edgeFrameVerdict(repositories *edgeRepositories, sessionID string, projects []string, subject string, data []byte) frameVerdict {
	topic, named, err := exactFrameTopic(data)
	if err != nil {
		return frameKeyWithheld(err)
	}
	if bus.IsTaskSubagentAgentTopic(subject) || bus.IsTaskSubagentAgentTopic(topic) {
		if topic != subject || !ownTaskSubagentTopic(sessionID, projects, subject) || !frameIsJSON(data) {
			return frameDrops(withheldProjectNotHeld)
		}
		source, _, err := exactFrameField(data, "source")
		if err != nil {
			return frameKeyWithheld(err)
		}
		role, _, err := exactFrameField(data, "role")
		if err != nil {
			return frameKeyWithheld(err)
		}
		if source != "agent" || role != "" {
			return frameDrops(withheldProjectNotHeld)
		}
		return framePasses()
	}
	if verdict, withheld := dispatchFrameWithheld(data, sessionID, projects, subject); withheld {
		return verdict
	}
	if strings.HasPrefix(subject, contracts.GithubTopicPrefix) {
		if named && !strings.HasPrefix(topic, contracts.GithubTopicPrefix) {
			return frameDrops(withheldProjectNotHeld)
		}
		if contracts.IsGithubCIKindSubject(subject) && topic != subject {
			return frameDrops(withheldProjectNotHeld)
		}
		if repositories == nil {
			return frameAnswerUnknownVerdict()
		}
		return repositories.relayVerdict(projects, subject, data)
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		if !ownFrameAgentSubject(sessionID, projects, subject) {
			return frameDrops(withheldProjectNotHeld)
		}
		if _, _, err := exactFrameField(data, "role"); err != nil {
			return frameKeyWithheld(err)
		}
		if frame, err := readRoleFrame(data); err == nil && frame.role != "" {
			if verdict, judged := roleFrameVerdict(frame, projects); judged {
				return verdict
			}
		}
		if !named || !frameIsJSON(data) {
			return frameDrops(withheldProjectNotHeld)
		}
		if ownFrameAgentSubject(sessionID, projects, topic) {
			return framePasses()
		}
		if strings.HasPrefix(topic, contracts.GithubTopicPrefix) || strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
			return frameDrops(withheldProjectNotHeld)
		}
		subject = topic
	}
	project, _, ok := contracts.SubjectProject(subject)
	if !ok || !slices.Contains(projects, project) {
		return frameDrops(withheldProjectNotHeld)
	}
	if named {
		if topicProject, _, ok := contracts.SubjectProject(topic); !ok || topicProject != project {
			return frameDrops(withheldProjectNotHeld)
		}
	}
	return framePasses()
}

func exactFrameTopic(data []byte) (string, bool, error) {
	return exactFrameField(data, "topic")
}

func roleFrameVerdict(frame roleFrame, projects []string) (frameVerdict, bool) {
	topic, _ := fieldText("topic", frame.topic)
	if mark, _ := fieldText("role", frame.mark); mark != "" {
		if markRole := store.RoleClaimKeyOf(mark); markRole != "" && !roleOfProjects(markRole, projects) {
			return frameDrops(withheldProjectNotHeld), true
		}
	}
	if _, lane := roleOfLaneTopic(topic); !lane && !roleMarkOnAgentSubject(projects, topic) {
		return frameDrops(withheldProjectNotHeld), false
	}
	if roleOfProjects(frame.role, projects) {
		return framePasses(), true
	}
	return frameDrops(withheldProjectNotHeld), true
}

func roleMarkOnAgentSubject(projects []string, topic string) bool {
	rest, ok := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
	if !ok {
		return false
	}
	project, session, scoped := strings.Cut(rest, ".")
	if !scoped {
		return natsgrant.SessionToken(project)
	}
	return slices.Contains(projects, project) && natsgrant.SessionToken(session)
}

var errAmbiguousFrameKey = errors.New("a frame names the field under more than one key, or under a key that differs from its name in case")

var errPrototypeFrameKey = errors.New(`a frame holds a "__proto__" key, whose fields the plugin reads as the envelope's own`)

func frameIsJSON(data []byte) bool {
	return json.Valid(bytes.TrimPrefix(data, utf8BOM))
}

func exactFrameField(data []byte, key string) (string, bool, error) {
	return exactJSONString(bytes.TrimPrefix(data, utf8BOM), key)
}

func exactFramePayload(data []byte) (json.RawMessage, bool, error) {
	payload, named, err := exactFrameField(data, "payload")
	if err != nil || !named {
		return nil, false, err
	}
	doc := json.RawMessage(payload)
	if !json.Valid(doc) {
		return nil, false, nil
	}
	return doc, true, nil
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// dispatchFrameWithheld is the edge's verdict on a Dispatch frame (an envelope whose exact "source"
// key holds "dispatch", as the plugin tells one, packages/envoy-client/src/delivery.ts) and true
// when it withholds it: under withheldProjectNotHeld when the project of the event it carries
// (dispatchFrameEvent, dispatchEventProject) is not one of projects, under
// withheldDispatchProjectUnread when the edge cannot place the event in a project and it is no
// person's message to the session on its own agent subject (dispatchDirectMessage), and under
// ambiguous_key or prototype_key when the source, the payload or a field of the event is a key
// readers disagree on. It answers false for any other frame, for a Dispatch frame of one of
// projects, and for such a direct message, each of which the rest of the rule then judges; the
// verdict beside false is a drop, so a caller that ignores the bool withholds the frame. Every edge
// token is an outside token, restricted to the projects it lists, and edgeFrameVerdict runs at the
// edge alone (sessionRelays.edgeWithholds, relaySocket.forward); a listener that is no edge one
// reads a Dispatch frame's event project with the same readers for the private rule alone
// (privateFrameProjects).
=======
// dispatchFrameWithheld is the edge's verdict on a Dispatch frame (an envelope whose exact "source"
// key holds "dispatch", as the plugin tells one, packages/envoy-client/src/delivery.ts) and true
// when it withholds it: under withheldProjectNotHeld when an owner or child project it carries
// (dispatchFrameEvent, dispatchEventProjects) is not one of projects, under
// withheldDispatchProjectUnread when the edge cannot place the event in a project and it is no
// person's message to the session on its own agent subject (dispatchDirectMessage), and under
// ambiguous_key or prototype_key when the source, the payload or a field of the event is a key
// readers disagree on. It answers false for any other source, for a Dispatch frame of only
// projects it holds, and for such a direct message, each of which the rest of the rule then judges; the
// verdict beside false is a drop, so a caller that ignores the bool withholds the frame. Every edge
// token is an outside token, restricted to the projects it lists, and edgeFrameVerdict runs at the
// edge alone (sessionRelays.edgeWithholds, relaySocket.forward); a listener that is no edge one
// reads a Dispatch frame's event projects with the same readers for the private rule alone
// (privateFrameProjects).
>>>>>>> f18118e6
func dispatchFrameWithheld(data []byte, sessionID string, projects []string, subject string) (frameVerdict, bool) {
	source, _, err := exactFrameField(data, "source")
	if err != nil {
		return frameKeyWithheld(err), true
	}
	if source != "dispatch" {
		return frameDrops(withheldProjectNotHeld), false
	}
	event, delivery, err := dispatchFrameEvent(data)
	if err != nil {
		return frameKeyWithheld(err), true
	}
	if event == nil {
		return frameDrops(withheldDispatchProjectUnread), true
	}
	project, child, named, err := dispatchEventProjects(event)
	if err != nil {
		return frameKeyWithheld(err), true
	}
	switch {
	case project != "" && slices.Contains(projects, project) && (child == "" || slices.Contains(projects, child)):
		return frameDrops(withheldProjectNotHeld), false
	case project != "":
		return frameDrops(withheldProjectNotHeld), true
	case named || delivery == nil:
		return frameDrops(withheldDispatchProjectUnread), true
	}
	direct, err := dispatchDirectMessage(event, delivery, sessionID)
	switch {
	case err != nil:
		return frameKeyWithheld(err), true
	case direct && ownFrameAgentSubject(sessionID, projects, subject):
		return frameDrops(withheldProjectNotHeld), false
	}
	return frameDrops(withheldDispatchProjectUnread), true
}

func dispatchFrameEvent(data []byte) (event map[string]json.RawMessage, delivery json.RawMessage, err error) {
	payload, named, err := exactFramePayload(data)
	if err != nil || !named {
		return nil, nil, err
	}
	frame, err := exactJSONObject(payload)
	if err != nil || frame == nil {
		return nil, nil, err
	}
	event = frame
	if raw, targeted := frame["delivery"]; targeted {
		if len(frame) != 2 || frame["event"] == nil {
			return nil, nil, nil
		}
		if event, err = exactJSONObject(frame["event"]); err != nil || event == nil {
			return nil, nil, err
		}
		delivery = raw
	}
	if !contracts.DispatchPayloadIsEvent(payload) {
		return nil, nil, nil
	}
	return event, delivery, nil
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
func dispatchEventProject(event map[string]json.RawMessage) (project string, named bool) {
	project, issueKey := jsonText(event["project"]), jsonText(event["issue_key"])
	if issueKey == "" {
		return project, project != ""
||||||| 31582146
// dispatchEventProject is the project of event, a Dispatch event dispatchFrameEvent read: its
// "project", or, where that is empty, the project its "issue_key" names (contracts.IssueProject),
// since Dispatch's mention and targeted-message frames carry an issue's event with an empty
// project; both named must agree. It answers "" for an event it cannot place in one project (an
// issue key that is none, or a project and an issue key that disagree), and named false for an
// event that names neither field.
func dispatchEventProject(event map[string]json.RawMessage) (project string, named bool) {
	project, issueKey := jsonText(event["project"]), jsonText(event["issue_key"])
	if issueKey == "" {
		return project, project != ""
=======
// dispatchEventProjects reads the owner and, for a child event, the project of the child whose
// details it carries. The outbox publishes those details under the parent's topic, which only
// proves the project of the owner. An unplaceable event has an empty owner and named true.
func dispatchEventProjects(event map[string]json.RawMessage) (owner, child string, named bool, err error) {
	owner, issueKey := jsonText(event["project"]), jsonText(event["issue_key"])
	if issueKey != "" {
		issueProject, ok := contracts.IssueProject(issueKey)
		if !ok || (owner != "" && owner != issueProject) {
			return "", "", true, nil
		}
		owner = issueProject
>>>>>>> f18118e6
	}
	if contracts.IsDispatchChildEvent(jsonText(event["type"])) {
		fields, err := exactJSONObject(event["payload"])
		if err != nil {
			return "", "", true, err
		}
		childProject, ok := contracts.IssueProject(jsonText(fields[contracts.DispatchChildKeyField]))
		if !ok || issueKey == "" {
			return "", "", true, nil
		}
		if childProject != owner {
			child = childProject
		}
	}
	return owner, child, owner != "", nil
}

var (
	directMessageEventKeys = []string{"id", "issue_key", "artifact_id", "project", "seq", "type", "actor", "notify", "created_at", "payload"}
	directMessageKeys      = []string{"id", "issue_key", "author", "body", "target", "in_reply_to", "broadcast_id",
		"created_at", "edited_at", "deleted_at", "deleted_by", "deliveries", "reply_block", "body_truncated", "reply_body", "thread_target"}
)

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// dispatchDirectMessage reports whether event, the event of a targeted Dispatch payload whose
// delivery is delivery and that names no project and no issue (dispatchEventProject), is a direct
// message to sessionID: a person's message in the session's own conversation (POST
// /api/v1/agents/{session_id}/messages, the dashboard's conversation send, a broadcast's copy to
// the session), which belongs to no issue. Such a message is the session's own, as a send to it
// is, and the edge passes it on the session's own agent subject. Dispatch's targeted frame of a
// message names its recipient in the message's "target" ("session:<id>"); its delivery line holds
// the attempt and the mode alone. The outbox publishes no issue-less event (its batch skips an
// event with no owner), and a message's delivery receipt is never sent to a session, so this
// payload is the API's delivery frame alone (message_delivery.go). It holds the message and
// nothing else (the keys directMessageEventKeys and directMessageKeys name); an event naming a
// document, a message aimed at another session or in another session's thread, or an event of any
// other type is none, and is withheld as a frame the edge cannot place in a project. A comment
// mention's event names its project on every send (lockEventOwner stamps the first send's event,
// and a re-send reads it back), so it never reaches here; one whose event names no project is a
// comment.created event, which this refuses.
=======
// dispatchDirectMessage reports whether event, the event of a targeted Dispatch payload whose
// delivery is delivery and that names no project and no issue (dispatchEventProjects), is a direct
// message to sessionID: a person's message in the session's own conversation (POST
// /api/v1/agents/{session_id}/messages, the dashboard's conversation send, a broadcast's copy to
// the session), which belongs to no issue. Such a message is the session's own, as a send to it
// is, and the edge passes it on the session's own agent subject. Dispatch's targeted frame of a
// message names its recipient in the message's "target" ("session:<id>"); its delivery line holds
// the attempt and the mode alone. The outbox publishes no issue-less event (its batch skips an
// event with no owner), and a message's delivery receipt is never sent to a session, so this
// payload is the API's delivery frame alone (message_delivery.go). It holds the message and
// nothing else (the keys directMessageEventKeys and directMessageKeys name); an event naming a
// document, a message aimed at another session or in another session's thread, or an event of any
// other type is none, and is withheld as a frame the edge cannot place in a project. A comment
// mention's event names its project on every send (lockEventOwner stamps the first send's event,
// and a re-send reads it back), so it never reaches here; one whose event names no project is a
// comment.created event, which this refuses.
>>>>>>> f18118e6
func dispatchDirectMessage(event map[string]json.RawMessage, delivery json.RawMessage, sessionID string) (bool, error) {
	target := "session:" + sessionID
	if !jsonKeysAmong(event, directMessageEventKeys...) || jsonText(event["type"]) != "message.created" ||
		jsonText(event["artifact_id"]) != "" {
		return false, nil
	}
	steps, err := exactJSONObject(delivery)
	if err != nil || steps == nil || !jsonKeysAmong(steps, "attempt", "mode") {
		return false, err
	}
	message, err := exactJSONObject(event["payload"])
	if err != nil || message == nil {
		return false, err
	}
	thread := jsonText(message["thread_target"])
	return jsonKeysAmong(message, directMessageKeys...) && jsonText(message["issue_key"]) == "" &&
		jsonText(message["target"]) == target && (thread == "" || thread == target), nil
}

func exactJSONObject(doc []byte) (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	folded := map[string]bool{}
	ambiguous, prototype := false, false
	_, err := topLevelJSONFields(doc, func(token, raw []byte) {
		name := jsonKey(token)
		if name == "__proto__" {
			prototype = true
			return
		}
		fold := foldedKey(name)
		if folded[fold] {
			ambiguous = true
			return
		}
		folded[fold], fields[name] = true, raw
	})
	switch {
	case err != nil:
		return nil, nil
	case prototype:
		return nil, errPrototypeFrameKey
	case ambiguous:
		return nil, errAmbiguousFrameKey
	}
	return fields, nil
}

func foldedKey(key string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, key)
}

func jsonText(raw json.RawMessage) string {
	var text string
	if raw == nil || json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return text
}

func jsonKeysAmong(fields map[string]json.RawMessage, keys ...string) bool {
	for name := range fields {
		if !slices.Contains(keys, name) {
			return false
		}
	}
	return true
}

func exactJSONString(doc []byte, key string) (string, bool, error) {
	value, found, err := exactJSONField(doc, key)
	if err != nil || !found {
		return "", false, err
	}
	var text string
	if err := json.Unmarshal(value, &text); err != nil || text == "" {
		return "", false, nil
	}
	return text, true, nil
}

func exactJSONField(doc []byte, key string) (json.RawMessage, bool, error) {
	var value json.RawMessage
	found, ambiguous, prototype := false, false, false
	_, err := topLevelJSONFields(doc, func(token, raw []byte) {
		name := jsonKey(token)
		if name == "__proto__" {
			prototype = true
			return
		}
		if !strings.EqualFold(name, key) {
			return
		}
		if name != key || found {
			ambiguous = true
			return
		}
		found, value = true, raw
	})
	switch {
	case err != nil:
		return nil, false, nil
	case prototype:
		return nil, false, errPrototypeFrameKey
	case ambiguous:
		return nil, false, errAmbiguousFrameKey
	}
	return value, found, nil
}

func ownFrameAgentSubject(sessionID string, projects []string, subject string) bool {
	return ownAgentSubject(sessionID, projects, subject) && subject != contracts.AgentTopicPrefix+"*."+sessionID
}

type edgeAdmissions struct {
	mu       sync.Mutex
	admitted map[string]edgeAdmission
}

type edgeAdmission struct {
	projects []string
	at       time.Time
}

const edgeAdmissionGrace = relayPruneInterval

func (a *edgeAdmissions) admit(sessionID string, projects []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.admitted == nil {
		a.admitted = map[string]edgeAdmission{}
	}
	a.admitted[sessionID] = edgeAdmission{projects: slices.Clone(projects), at: time.Now()}
}

func (a *edgeAdmissions) of(sessionID string) ([]string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	admission, admitted := a.admitted[sessionID]
	return admission.projects, admitted
}

func (a *edgeAdmissions) prune(cutoff time.Time, gone func(sessionID string) bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for sessionID, admission := range a.admitted {
		if admission.at.Before(cutoff) && gone(sessionID) {
			delete(a.admitted, sessionID)
		}
	}
}
