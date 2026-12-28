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
	action    frameAction
	reason    string
	answered  bool
	projected *json.RawMessage
}

func (verdict frameVerdict) data(data []byte) []byte {
	if verdict.projected != nil {
		return *verdict.projected
	}
	return data
}

func framePasses() frameVerdict             { return frameVerdict{action: framePass} }
func frameDrops(reason string) frameVerdict { return frameVerdict{action: frameDrop, reason: reason} }
func frameHolds() frameVerdict              { return frameVerdict{action: frameHold, reason: withheldNotAdmitted} }
func frameAnswerUnknownVerdict() frameVerdict {
	return frameVerdict{action: frameAnswerUnknown, reason: withheldAnswerUnknown}
}
func frameGivesBack() frameVerdict { return frameVerdict{action: frameGiveBack} }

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
	dispatch, withheld := dispatchFrameWithheld(data, sessionID, projects, subject)
	if withheld {
		return dispatch
	}
	verdict := edgeSubjectVerdict(repositories, sessionID, projects, subject, topic, named, data)
	if verdict.action == framePass {
		verdict.projected = dispatch.projected
	}
	return verdict
}

func edgeSubjectVerdict(repositories *edgeRepositories, sessionID string, projects []string, subject, topic string, named bool, data []byte) frameVerdict {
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
		if frame, err := roleframe.Read(data); err == nil && frame.Role != "" {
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
	project, second, named, err := dispatchEventProjects(event)
	if err != nil {
		return frameKeyWithheld(err), true
	}
	frame := dispatchProjectableFrame{event: event, delivery: delivery, session: sessionID}
	held := func(project string) bool { return project != "" && slices.Contains(projects, project) }
	switch {
	case held(project) && (second == "" || held(second)):
		projected := frame.project(data, held, nil, nil)
		return projected, projected.action != framePass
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
		projected := frame.project(data, held, nil, nil)
		return projected, projected.action != framePass
	}
	return frameDrops(withheldDispatchProjectUnread), true
}

const (
	messageAccepted             = "message.accepted"
	subscriptionRemoveRequested = "subscription.remove_requested"
)

var followerEventTypes = []string{
	"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed",
	subscriptionRemoveRequested, "subscription.removed",
}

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
	recipientsChanged, err := frame.keepOwnDelivery(kind, payload, seesUnplaced)
	if err != nil {
		return frameDrops(withheldDispatchProjectUnread)
	}
	// Who accepts a message is the session that got it, so its name leaves with session_id.
	if recipientsChanged && kind == messageAccepted {
		frame.event["actor"] = json.RawMessage(`{"kind":"system","id":"` + contracts.DispatchHiddenWorkflowActorID + `"}`)
		actorHidden = true
	}
	if followersChanged || recipientsChanged {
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
		if followerEvent && kind != subscriptionRemoveRequested {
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

const hiddenDeliveryErrorJSON = `"the delivery failed"`

// keepOwnDelivery holds the sessions that a post was delivered to by the rule of keepOwnFollower. A hidden one
// takes the shape that a delivery without a session has, and the state of the delivery stays.
func (frame dispatchProjectableFrame) keepOwnDelivery(kind string, payload map[string]json.RawMessage, seesUnplaced func() bool) (bool, error) {
	shown := maps.Clone(payload)
	changed, err := frame.hideDeliveries(kind, payload)
	if err != nil || !changed {
		return false, err
	}
	if seesUnplaced != nil && seesUnplaced() {
		maps.Copy(payload, shown)
		return false, nil
	}
	return true, nil
}

func (frame dispatchProjectableFrame) hideDeliveries(kind string, payload map[string]json.RawMessage) (bool, error) {
	switch {
	case kind == "message.delivery" || kind == messageAccepted || kind == "message.withdrawn":
		return frame.hideDelivery(payload, `""`), nil
	case kind == "comment.delivery":
		return frame.hideDelivery(payload, `null`), nil
	case !strings.HasPrefix(kind, "comment.") && !strings.HasPrefix(kind, "suggestion.") && !strings.HasPrefix(kind, "message."):
		return false, nil
	}
	changed := false
	if session := jsonText(payload["suppressed_route_session_id"]); session != "" && session != frame.session {
		delete(payload, "suppressed_route_session_id")
		changed = true
	}
	none := `null`
	if strings.HasPrefix(kind, "message.") {
		none = `""`
	}
	deliveriesHidden, err := frame.hideEach(payload, "deliveries", none, func(map[string]json.RawMessage) bool { return true })
	if err != nil {
		return false, err
	}
	mentionsHidden, err := frame.hideEach(payload, "mentions", `null`, func(mention map[string]json.RawMessage) bool {
		return strings.HasPrefix(jsonText(mention["target"]), "role:")
	})
	return changed || deliveriesHidden || mentionsHidden, err
}

func (frame dispatchProjectableFrame) hideEach(payload map[string]json.RawMessage, field, none string, holds func(map[string]json.RawMessage) bool) (bool, error) {
	var entries []json.RawMessage
	if raw := payload[field]; raw == nil || json.Unmarshal(raw, &entries) != nil {
		return false, nil
	}
	changed := false
	for index, raw := range entries {
		entry, err := exactJSONObject(raw)
		if err != nil {
			return false, err
		}
		if !holds(entry) || !frame.hideDelivery(entry, none) {
			continue
		}
		if entries[index], err = contracts.EncodeInStoredOrder(raw, entry); err != nil {
			return false, err
		}
		changed = true
	}
	if changed {
		payload[field], _ = json.Marshal(entries)
	}
	return changed, nil
}

func (frame dispatchProjectableFrame) hideDelivery(delivery map[string]json.RawMessage, none string) bool {
	if session := jsonText(delivery["session_id"]); session != "" && session == frame.session {
		return false
	}
	changed := false
	hide := func(field, shape string) {
		if raw, held := delivery[field]; held && string(raw) != shape {
			delivery[field] = json.RawMessage(shape)
			changed = true
		}
	}
	hide("session_id", none)
	hide("title", `""`)
	hide("envelope_id", `null`)
	for _, field := range [...]string{"error", "resolve_error"} {
		if jsonText(delivery[field]) != "" {
			hide(field, hiddenDeliveryErrorJSON)
		}
	}
	return changed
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
