package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/natsgrant"
)

const withheldProjectNotHeld = "project_not_held"

const withheldAmbiguousKey = "ambiguous_key"

const withheldPrototypeKey = "prototype_key"

const withheldDispatchProjectUnread = "dispatch_project_unread"

const withheldAnotherSessionForm = "another_session_form"

const withheldShownFormSubject = "shown_form_subject"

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
	frameEnd
)

type frameVerdict struct {
	action        frameAction
	reason        string
	answered      bool
	storedSubject string
	projected     *json.RawMessage
}

func (verdict frameVerdict) data(data []byte) []byte {
	if verdict.projected != nil {
		return *verdict.projected
	}
	return data
}

func framePasses() frameVerdict             { return frameVerdict{action: framePass} }
func frameDrops(reason string) frameVerdict { return frameVerdict{action: frameDrop, reason: reason} }
func frameEnds(reason string) frameVerdict  { return frameVerdict{action: frameEnd, reason: reason} }
func frameHolds() frameVerdict              { return frameVerdict{action: frameHold, reason: withheldNotAdmitted} }
func frameAnswerUnknownVerdict() frameVerdict {
	return frameVerdict{action: frameAnswerUnknown, reason: withheldAnswerUnknown}
}
func frameGivesBack() frameVerdict { return frameVerdict{action: frameGiveBack} }

func edgeFrameVerdict(repositories *edgeRepositories, projects []string, scope copyScope) frameVerdict {
	if scope.topicErr != nil {
		return frameKeyWithheld(scope.topicErr)
	}
	if bus.IsTaskSubagentAgentTopic(scope.subject) || bus.IsTaskSubagentAgentTopic(scope.topic) {
		if scope.topic != scope.subject || !ownTaskSubagentTopic(scope.reader, projects, scope.subject) || !frameIsJSON(scope.data) {
			return frameDrops(withheldProjectNotHeld)
		}
		if scope.sourceErr != nil {
			return frameKeyWithheld(scope.sourceErr)
		}
		if scope.roleErr != nil {
			return frameKeyWithheld(scope.roleErr)
		}
		if scope.source != "agent" || scope.roleMark != "" {
			return frameDrops(withheldProjectNotHeld)
		}
		return framePasses()
	}
	dispatch, withheld := dispatchFrameWithheld(scope, projects)
	if withheld {
		return dispatch
	}
	verdict := edgeSubjectVerdict(repositories, projects, scope)
	if verdict.action != framePass {
		return verdict
	}
	origin := scope.originVerdict(repositories, projects)
	if origin.action != framePass {
		return origin
	}
	verdict.answered = verdict.answered || origin.answered
	verdict.projected = dispatch.projected
	return verdict
}

func edgeSubjectVerdict(repositories *edgeRepositories, projects []string, scope copyScope) frameVerdict {
	subject := scope.subject
	if contracts.UnderPerSessionFormPrefix(subject) {
		verdict := edgeFormVerdict(repositories, projects, scope)
		if verdict.action != framePass {
			return verdict
		}
		if judged := ownSubjectFrameVerdict(projects, scope); judged.action != framePass {
			return judged
		}
		return verdict
	}
	if strings.HasPrefix(subject, contracts.GithubTopicPrefix) {
		if scope.topicNamed && !strings.HasPrefix(scope.topic, contracts.GithubTopicPrefix) {
			return frameDrops(withheldProjectNotHeld)
		}
		if contracts.IsGithubCIKindSubject(subject) && scope.topic != subject {
			return frameDrops(withheldProjectNotHeld)
		}
		if repositories == nil {
			return frameAnswerUnknownVerdict()
		}
		return repositories.relayVerdict(projects, subject, scope.data)
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		if !scope.agentSubjectIsOwn(projects) {
			return frameDrops(withheldProjectNotHeld)
		}
		return ownSubjectFrameVerdict(projects, scope)
	}
	return projectFrameVerdict(projects, subject, scope.topic, scope.topicNamed)
}

func ownSubjectFrameVerdict(projects []string, scope copyScope) frameVerdict {
	if scope.roleErr != nil {
		return frameKeyWithheld(scope.roleErr)
	}
	if scope.frameErr == nil && scope.frame.Role != "" {
		if verdict, judged := roleFrameVerdict(scope.frame, projects); judged {
			return verdict
		}
	}
	if !scope.topicNamed || !frameIsJSON(scope.data) {
		return frameDrops(withheldProjectNotHeld)
	}
	if scope.topicIsOwn(projects) {
		return framePasses()
	}
	if strings.HasPrefix(scope.topic, contracts.GithubTopicPrefix) || strings.HasPrefix(scope.topic, contracts.AgentTopicPrefix) {
		return frameDrops(withheldProjectNotHeld)
	}
	return projectFrameVerdict(projects, scope.topic, scope.topic, scope.topicNamed)
}

func projectFrameVerdict(projects []string, subject, topic string, named bool) frameVerdict {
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

func roleFrameVerdict(frame roleframe.Frame, projects []string) (frameVerdict, bool) {
	topic, _ := roleframe.FieldText("topic", frame.Topic)
	if mark, _ := roleframe.FieldText("role", frame.Mark); mark != "" {
		if markRole := store.RoleClaimKeyOf(mark); markRole != "" && !roleOfProjects(markRole, projects) {
			return frameDrops(withheldProjectNotHeld), true
		}
	}
	if _, lane := roleframe.RoleOfTopic(topic); !lane && !roleMarkOnAgentSubject(projects, topic) {
		return frameDrops(withheldProjectNotHeld), false
	}
	if roleOfProjects(frame.Role, projects) {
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
	return json.Valid(roleframe.TrimBOM(data))
}

func exactFrameField(data []byte, key string) (string, bool, error) {
	return exactJSONString(roleframe.TrimBOM(data), key)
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

func dispatchFrameWithheld(scope copyScope, projects []string) (frameVerdict, bool) {
	if scope.sourceErr != nil {
		return frameKeyWithheld(scope.sourceErr), true
	}
	if scope.source != "dispatch" {
		return frameDrops(withheldProjectNotHeld), false
	}
	if scope.eventErr != nil {
		return frameKeyWithheld(scope.eventErr), true
	}
	if scope.event == nil {
		return frameDrops(withheldDispatchProjectUnread), true
	}
	if scope.projectsErr != nil {
		return frameKeyWithheld(scope.projectsErr), true
	}
	switch project, child := scope.owner, scope.child; {
	case project != "" && slices.Contains(projects, project) && (child == "" || slices.Contains(projects, child)):
		projected := scope.projection().project(scope.data, func(project string) bool { return slices.Contains(projects, project) }, nil)
		return projected, projected.action != framePass
	case project != "":
		return frameDrops(withheldProjectNotHeld), true
	case scope.placed || scope.delivery == nil:
		return frameDrops(withheldDispatchProjectUnread), true
	}
	switch {
	case scope.directErr != nil:
		return frameKeyWithheld(scope.directErr), true
	case scope.direct && (scope.agentSubjectIsOwn(projects) || scope.ownDispatchForm()):
		return frameDrops(withheldProjectNotHeld), false
	}
	return frameDrops(withheldDispatchProjectUnread), true
}

type dispatchProjectableFrame struct {
	event    map[string]json.RawMessage
	delivery json.RawMessage
}

func (frame dispatchProjectableFrame) project(data []byte, sees func(string) bool, seesUnknownReplySource func() bool) frameVerdict {
	if frame.event == nil {
		return framePasses()
	}
	projection := contracts.ProjectableDispatchEvent(jsonText(frame.event["type"]))
	if !projection.Needed() {
		return framePasses()
	}
	payload, err := exactJSONObject(frame.event["payload"])
	if err != nil {
		return frameKeyWithheld(err)
	}
	if payload == nil {
		return framePasses()
	}
	originalBody := payload["body"]
	projected, err := projection.Apply(payload, sees, seesUnknownReplySource)
	if err != nil {
		return frameDrops(withheldDispatchProjectUnread)
	}
	if projected == nil {
		return framePasses()
	}
	shown := maps.Clone(frame.event)
	shown["payload"] = projected
	event, err := json.Marshal(shown)
	if err == nil && frame.delivery != nil {
		event, err = json.Marshal(map[string]json.RawMessage{"event": event, "delivery": frame.delivery})
	}
	if err != nil {
		return frameDrops(withheldDispatchProjectUnread)
	}
	envelope, err := exactJSONObject(roleframe.TrimBOM(data))
	if err != nil {
		return frameKeyWithheld(err)
	}
	if envelope == nil {
		return frameDrops(withheldDispatchProjectUnread)
	}
	envelope["payload"], _ = json.Marshal(string(event))
	if body := payload["body"]; !bytes.Equal(body, originalBody) {
		owner := jsonText(frame.event["issue_key"])
		if slug := jsonText(payload["artifact_slug"]); slug != "" {
			owner = jsonText(frame.event["project"]) + "/" + slug
		}
		summary := contracts.DispatchPayloadSummary(owner, jsonText(frame.event["type"]), jsonText(body))
		envelope["payload_summary"], _ = json.Marshal(summary)
	}
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return frameDrops(withheldDispatchProjectUnread)
	}
	raw := json.RawMessage(encoded)
	return frameVerdict{action: framePass, projected: &raw}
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

func dispatchEventProjects(event map[string]json.RawMessage) (owner, child string, named bool, err error) {
	owner, issueKey := jsonText(event["project"]), jsonText(event["issue_key"])
	if issueKey != "" {
		issueProject, ok := contracts.IssueProject(issueKey)
		if !ok || (owner != "" && owner != issueProject) {
			return "", "", true, nil
		}
		owner = issueProject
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

func directMessageSession(event map[string]json.RawMessage, delivery json.RawMessage) (string, error) {
	if !jsonKeysAmong(event, directMessageEventKeys...) || jsonText(event["type"]) != "message.created" ||
		jsonText(event["artifact_id"]) != "" {
		return "", nil
	}
	steps, err := exactJSONObject(delivery)
	if err != nil || steps == nil || !jsonKeysAmong(steps, "attempt", "mode") {
		return "", err
	}
	message, err := exactJSONObject(event["payload"])
	if err != nil || message == nil {
		return "", err
	}
	target, thread := jsonText(message["target"]), jsonText(message["thread_target"])
	session, named := strings.CutPrefix(target, "session:")
	if !named || !jsonKeysAmong(message, directMessageKeys...) || jsonText(message["issue_key"]) != "" || (thread != "" && thread != target) {
		return "", nil
	}
	return session, nil
}

var directPostKeys = []string{"id", "issue_key", "artifact_id", "artifact_name", "direct_session_id", "broadcast_id",
	"author", "body", "body_truncated", "reply_to", "answers", "ask_id", "thread_root_id", "created_at", "edited_at",
	"deleted_at", "deleted_by", "mentions", "deliveries", "reply_block"}

func directPostSession(event map[string]json.RawMessage, delivery json.RawMessage) (string, error) {
	if !jsonKeysAmong(event, directMessageEventKeys...) || jsonText(event["type"]) != "comment.created" ||
		!jsonNull(event["issue_key"]) || !jsonNull(event["artifact_id"]) {
		return "", nil
	}
	line, err := exactJSONObject(delivery)
	if err != nil || line == nil || !jsonKeysAmong(line, "attempt", "mode", "comment_id", "target") {
		return "", err
	}
	target := jsonText(line["target"])
	session, named := strings.CutPrefix(target, "session:")
	if !named || session == "" {
		return "", nil
	}
	post, err := exactJSONObject(event["payload"])
	if err != nil || post == nil {
		return "", err
	}
	if !jsonKeysAmong(post, directPostKeys...) || jsonText(post["id"]) == "" || jsonText(line["comment_id"]) != jsonText(post["id"]) ||
		jsonText(post["direct_session_id"]) != session || !jsonNull(post["issue_key"]) || !jsonNull(post["artifact_id"]) ||
		!jsonNull(post["ask_id"]) || !jsonEmptyText(post["artifact_name"]) || !jsonNullOrText(post["broadcast_id"]) {
		return "", nil
	}
	mentions, listed, err := jsonObjectList(post["mentions"])
	if err != nil || !listed || len(mentions) != 1 || jsonText(mentions[0]["target"]) != target {
		return "", err
	}
	attempts, listed, err := jsonObjectList(post["deliveries"])
	if err != nil || !listed {
		return "", err
	}
	for _, attempt := range attempts {
		if jsonText(attempt["target"]) != target {
			return "", nil
		}
	}
	return session, nil
}

func exactJSONObject(doc []byte) (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	folded := map[string]bool{}
	ambiguous, prototype := false, false
	_, err := roleframe.TopLevelJSONFields(doc, func(token, raw []byte) {
		name := roleframe.JSONKey(token)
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

func jsonNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func jsonNullOrText(raw json.RawMessage) bool {
	var text *string
	return json.Unmarshal(raw, &text) == nil
}

func jsonEmptyText(raw json.RawMessage) bool {
	var text *string
	return json.Unmarshal(raw, &text) == nil && text != nil && *text == ""
}

func jsonObjectList(raw json.RawMessage) ([]map[string]json.RawMessage, bool, error) {
	if raw == nil || jsonNull(raw) {
		return nil, true, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, false, nil
	}
	objects := make([]map[string]json.RawMessage, len(items))
	for index, item := range items {
		object, err := exactJSONObject(item)
		if err != nil || object == nil {
			return nil, false, err
		}
		objects[index] = object
	}
	return objects, true, nil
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
	_, err := roleframe.TopLevelJSONFields(doc, func(token, raw []byte) {
		name := roleframe.JSONKey(token)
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
