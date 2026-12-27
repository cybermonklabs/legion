package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/session"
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
	canonical := func(subject string) string { return subject }
	if repositories != nil {
		canonical = repositories.renames.CanonicalTopic
	}
	rules, issue := edgeFrameRules(sessionID, subject, data, canonical)
	verdict := edgeRulesVerdict(repositories, projects, rules)
	if verdict.action != framePass {
		return verdict
	}
	projected := issue.project(data, func(project string) bool { return slices.Contains(projects, project) }, nil)
	if projected.action != framePass {
		return projected
	}
	verdict.projected = projected.projected
	return verdict
}

func edgeFrameRules(sessionID, subject string, data []byte, canonical func(string) string) (rules []session.ExpiryAccessRule, issue dispatchProjectableFrame) {
	refuse := func(reason string) ([]session.ExpiryAccessRule, dispatchProjectableFrame) {
		return append(rules, session.ExpiryAccessRule{Reason: reason}), issue
	}
	need := func(project string) {
		rule := session.ExpiryAccessRule{Project: project}
		if project == "" {
			rule.Reason = withheldProjectNotHeld
		}
		rules = append(rules, rule)
	}
	topic, named, err := exactFrameTopic(data)
	if err != nil {
		return refuse(frameKeyWithheld(err).reason)
	}
	if bus.IsTaskSubagentAgentTopic(subject) || bus.IsTaskSubagentAgentTopic(topic) {
		owner, ok := contracts.TaskSubagentTopicOwner(subject)
		if topic != subject || !ok || owner != sessionID || !frameIsJSON(data) {
			return refuse(withheldProjectNotHeld)
		}
		if project, _, concrete := strings.Cut(subject[len(contracts.AgentTopicPrefix):], "."); concrete {
			if project == "*" {
				return refuse(withheldProjectNotHeld)
			}
			need(project)
		}
		source, _, err := exactFrameField(data, "source")
		if err != nil {
			return refuse(frameKeyWithheld(err).reason)
		}
		role, _, err := exactFrameField(data, "role")
		if err != nil {
			return refuse(frameKeyWithheld(err).reason)
		}
		if source != "agent" || role != "" {
			return refuse(withheldProjectNotHeld)
		}
		return rules, issue
	}
	source, _, err := exactFrameField(data, "source")
	if err != nil {
		return refuse(frameKeyWithheld(err).reason)
	}
	if source == "dispatch" {
		event, delivery, err := dispatchFrameEvent(data)
		if err != nil {
			return refuse(frameKeyWithheld(err).reason)
		}
		if event == nil {
			return refuse(withheldDispatchProjectUnread)
		}
		project, child, placed, err := dispatchEventProjects(event)
		if err != nil {
			return refuse(frameKeyWithheld(err).reason)
		}
		switch {
		case project != "":
			need(project)
			if child != "" {
				need(child)
			}
			issue = dispatchProjectableFrame{event: event, delivery: delivery}
		case placed || delivery == nil:
			return refuse(withheldDispatchProjectUnread)
		default:
			direct, err := dispatchDirectMessage(event, delivery, sessionID)
			if err != nil {
				return refuse(frameKeyWithheld(err).reason)
			}
			project, own := ownAgentProject(sessionID, subject)
			if !direct || !own {
				return refuse(withheldDispatchProjectUnread)
			}
			if project != "" {
				rules = append(rules, session.ExpiryAccessRule{Project: project, Reason: withheldDispatchProjectUnread})
			}
		}
	}
	if strings.HasPrefix(subject, contracts.GithubTopicPrefix) {
		ci := contracts.IsGithubCIKindSubject(subject)
		if (named && !strings.HasPrefix(topic, contracts.GithubTopicPrefix)) || (ci && topic != subject) {
			return refuse(withheldProjectNotHeld)
		}
		if ci {
			subject = canonical(subject)
		}
		rule := session.ExpiryAccessRule{ReadRepository: true}
		owner, name, placed, err := eventRepository(subject, data)
		switch {
		case err != nil:
			rule.Reason = frameKeyWithheld(err).reason
		case !placed:
			rule.Reason = withheldNotInProject
		default:
			rule.Repository = foldedKey(owner + "/" + name)
		}
		return append(rules, rule), issue
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		project, own := ownAgentProject(sessionID, subject)
		if !own {
			return refuse(withheldProjectNotHeld)
		}
		if project != "" {
			need(project)
		}
		if _, _, err := exactFrameField(data, "role"); err != nil {
			return refuse(frameKeyWithheld(err).reason)
		}
		if frame, err := roleframe.Read(data); err == nil && frame.Role != "" {
			needed, judged := roleFrameProjects(frame)
			for _, project := range needed {
				need(project)
			}
			if judged {
				return rules, issue
			}
		}
		if !named || !frameIsJSON(data) {
			return refuse(withheldProjectNotHeld)
		}
		if project, own := ownAgentProject(sessionID, topic); own {
			if project != "" {
				need(project)
			}
			return rules, issue
		}
		if strings.HasPrefix(topic, contracts.GithubTopicPrefix) || strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
			return refuse(withheldProjectNotHeld)
		}
		subject = topic
	}
	project, _, ok := contracts.SubjectProject(subject)
	if !ok {
		return refuse(withheldProjectNotHeld)
	}
	need(project)
	if named {
		if topicProject, _, ok := contracts.SubjectProject(topic); !ok || topicProject != project {
			return refuse(withheldProjectNotHeld)
		}
	}
	return rules, issue
}

func edgeRulesVerdict(repositories *edgeRepositories, projects []string, rules []session.ExpiryAccessRule) frameVerdict {
	for _, rule := range rules {
		switch {
		case rule.ReadRepository:
			return repositories.ruleVerdict(projects, rule)
		case rule.Project == "":
			return frameDrops(rule.Reason)
		case !slices.Contains(projects, rule.Project):
			return frameDrops(cmp.Or(rule.Reason, withheldProjectNotHeld))
		}
	}
	return framePasses()
}

func exactFrameTopic(data []byte) (string, bool, error) {
	return exactFrameField(data, "topic")
}

func roleFrameProjects(frame roleframe.Frame) (needed []string, judged bool) {
	topic, _ := roleframe.FieldText("topic", frame.Topic)
	if mark, _ := roleframe.FieldText("role", frame.Mark); mark != "" {
		if role := store.RoleClaimKeyOf(mark); role != "" {
			project, _ := contracts.ParseRoleClaimKey(role)
			needed = append(needed, project)
		}
	}
	if _, lane := roleframe.RoleOfTopic(topic); !lane {
		rest, agent := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
		project, target, scoped := strings.Cut(rest, ".")
		if !scoped {
			target = project
		}
		if !agent || !natsgrant.SessionToken(target) {
			return needed, false
		}
		if scoped {
			needed = append(needed, project)
		}
	}
	project, _ := contracts.ParseRoleClaimKey(frame.Role)
	return append(needed, project), true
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

type dispatchProjectableFrame struct {
	event    map[string]json.RawMessage
	delivery json.RawMessage
}

func (frame dispatchProjectableFrame) references() (projects []string, unread string) {
	if frame.event == nil {
		return nil, ""
	}
	projection := contracts.ProjectableDispatchEvent(jsonText(frame.event["type"]))
	if !projection.Needed() {
		return nil, ""
	}
	payload, err := exactJSONObject(frame.event["payload"])
	if err != nil {
		return nil, frameKeyWithheld(err).reason
	}
	if payload == nil {
		return nil, ""
	}
	if _, err := projection.Apply(payload, func(project string) bool {
		projects = append(projects, project)
		return true
	}, func() bool { return true }); err != nil {
		return nil, withheldDispatchProjectUnread
	}
	return slices.Compact(slices.Sorted(slices.Values(projects))), ""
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
	frame.event["payload"] = projected
	event, err := json.Marshal(frame.event)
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

func ownAgentProject(sessionID, subject string) (project string, own bool) {
	if subject == contracts.LegacyAgentSubject(sessionID) {
		return "", true
	}
	rest, found := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	project, target, scoped := strings.Cut(rest, ".")
	return project, found && scoped && target == sessionID && project != "" && project != "*"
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
