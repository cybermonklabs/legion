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
	frame := scope.projection()
	held := func(project string) bool { return project != "" && slices.Contains(projects, project) }
	switch {
	case held(scope.owner) && (scope.second == "" || held(scope.second)):
		projected := frame.project(scope.data, held, nil, nil)
		return projected, projected.action != framePass
	case scope.owner != "":
		return frameDrops(withheldProjectNotHeld), true
	case scope.placed || scope.delivery == nil:
		return frameDrops(withheldDispatchProjectUnread), true
	}
	switch {
	case scope.directErr != nil:
		return frameKeyWithheld(scope.directErr), true
	case scope.direct && (scope.agentSubjectIsOwn(projects) || scope.ownDispatchForm()):
		projected := frame.project(scope.data, held, nil, nil)
		return projected, projected.action != framePass
	}
	return frameDrops(withheldDispatchProjectUnread), true
}

var followerEventTypes = []string{"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed"}

type dispatchProjectableFrame struct {
	event    map[string]json.RawMessage
	delivery json.RawMessage
	session  string
}

// project is what the frame's reader may see of it. sees answers for a project, seesUnplaced for a session or a referenced
// item that no project is recorded for, and seesUnknownQuote for a quote whose source is not recorded; nil answers no.
func (frame dispatchProjectableFrame) project(data []byte, sees func(string) bool, seesUnplaced, seesUnknownQuote func() bool) frameVerdict {
	if frame.event == nil {
		return framePasses()
	}
	frame.event = maps.Clone(frame.event)
	kind, source := jsonText(frame.event["type"]), jsonText(frame.event["project"])
	actorHidden, err := frame.hideActor(source, sees)
	if err != nil {
		return frameKeyWithheld(err)
	}
	payload, err := exactJSONObject(frame.event["payload"])
	if err != nil {
		return frameKeyWithheld(err)
	}
	followerEvent := slices.Contains(followerEventTypes, kind)
	var originalFollower json.RawMessage
	if followerEvent {
		originalFollower = payload["session_id"]
	}
	originalBody, originalSessions := payload["body"], payload["ask_sessions"]
	projected, err := contracts.ProjectableDispatchEvent(kind).Apply(frame.event["payload"], payload, source, sees, seesUnknownQuote,
		func(string, string) bool { return seesUnplaced != nil && seesUnplaced() })
	if err != nil {
		return frameDrops(withheldDispatchProjectUnread)
	}
	followersChanged, err := frame.keepOwnFollower(payload, originalFollower, originalSessions, seesUnplaced)
	if err != nil {
		return frameDrops(withheldDispatchProjectUnread)
	}
	if followersChanged {
		projected, err = contracts.EncodeInStoredOrder(frame.event["payload"], payload)
		if err != nil {
			return frameDrops(withheldDispatchProjectUnread)
		}
	}
	if projected != nil {
		frame.event["payload"] = projected
	}
	redacted, payloadActorHidden, err := contracts.RedactDispatchActors(frame.event["payload"], source, sees)
	if err != nil {
		return frameDrops(withheldDispatchProjectUnread)
	}
	if !actorHidden && projected == nil && !payloadActorHidden {
		return framePasses()
	}
	document := roleframe.TrimBOM(data)
	envelope, err := exactJSONObject(document)
	if err != nil {
		return frameKeyWithheld(err)
	}
	if envelope == nil {
		return frameDrops(withheldDispatchProjectUnread)
	}
	stored := []byte(jsonText(envelope["payload"]))
	storedEvent := stored
	if frame.delivery != nil {
		targeted, err := exactJSONObject(stored)
		if err != nil {
			return frameKeyWithheld(err)
		}
		storedEvent = targeted["event"]
	}
	frame.event["payload"] = redacted
	event, err := contracts.EncodeInStoredOrder(storedEvent, frame.event)
	if err == nil && frame.delivery != nil {
		event, err = contracts.EncodeInStoredOrder(stored, map[string]json.RawMessage{"event": event, "delivery": frame.delivery})
	}
	if err != nil {
		return frameDrops(withheldDispatchProjectUnread)
	}
	envelope["payload"], _ = json.Marshal(string(event))
	if actorHidden {
		delete(envelope, "source_session")
	}
	if body := payload["body"]; followerEvent || !bytes.Equal(body, originalBody) {
		owner := jsonText(frame.event["issue_key"])
		if slug := jsonText(payload["artifact_slug"]); slug != "" {
			owner = source + "/" + slug
		}
		detail := jsonText(body)
		if followerEvent {
			detail = jsonText(payload["session_id"])
		}
		rebuilt := contracts.DispatchPayloadSummary(owner, kind, detail)
		envelope["payload_summary"], _ = json.Marshal(rebuilt)
	}
	encoded, err := contracts.EncodeInStoredOrder(document, envelope)
	if err != nil {
		return frameDrops(withheldDispatchProjectUnread)
	}
	return frameVerdict{action: framePass, projected: &encoded}
}

func (frame dispatchProjectableFrame) hideActor(source string, sees func(string) bool) (bool, error) {
	fields, err := exactJSONObject(frame.event["actor"])
	if err != nil {
		return false, err
	}
	if _, err := exactJSONObject(fields["act"]); err != nil {
		return false, err
	}
	actor, hidden, err := contracts.RedactDispatchActors(frame.event["actor"], source, sees)
	if err != nil || !hidden {
		return false, err
	}
	frame.event["actor"] = actor
	return true, nil
}

func (frame dispatchProjectableFrame) keepOwnFollower(payload map[string]json.RawMessage, follower, sessions json.RawMessage, seesUnplaced func() bool) (bool, error) {
	hidesUnplaced := func() bool { return seesUnplaced == nil || !seesUnplaced() }
	changed := false
	if follower != nil {
		_, shown := payload["session_id"]
		own := jsonText(follower) == frame.session
		if own && !shown {
			payload["session_id"] = follower
			changed = true
		} else if !own && shown && hidesUnplaced() {
			delete(payload, "session_id")
			changed = true
		}
	}
	if sessions == nil {
		return changed, nil
	}
	var followers []string
	if err := json.Unmarshal(sessions, &followers); err != nil {
		return false, err
	}
	own := slices.DeleteFunc(followers, func(id string) bool { return id != frame.session })
	if len(own) != len(followers) {
		if !hidesUnplaced() {
			return changed, nil
		}
		sessions, _ = json.Marshal(own)
	}
	if bytes.Equal(payload["ask_sessions"], sessions) {
		return changed, nil
	}
	payload["ask_sessions"] = sessions
	return true, nil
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

func dispatchEventProjects(event map[string]json.RawMessage) (owner, second string, named bool, err error) {
	owner, issueKey := jsonText(event["project"]), jsonText(event["issue_key"])
	if issueKey != "" {
		issueProject, ok := contracts.IssueProject(issueKey)
		if !ok || (owner != "" && owner != issueProject) {
			return "", "", true, nil
		}
		owner = issueProject
	}
	if field := contracts.DispatchSecondIssueField(jsonText(event["type"])); field != "" {
		fields, err := exactJSONObject(event["payload"])
		if err != nil {
			return "", "", true, err
		}
		project, ok := contracts.IssueProject(jsonText(fields[field]))
		if !ok || issueKey == "" {
			return "", "", true, nil
		}
		if project != owner {
			second = project
		}
	}
	return owner, second, owner != "", nil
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
