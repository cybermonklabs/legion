package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/logging"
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

func frameUnread(err error) frameVerdict {
	if failure, failed := errors.AsType[*frameprojects.Failure](err); failed {
		return frameVerdict{action: frameDrop, reason: withheldFrameUnread, failure: failure}
	}
	switch {
	case errors.Is(err, roleframe.ErrPrototypeKey):
		return frameDrops(withheldPrototypeKey)
	case errors.Is(err, roleframe.ErrAmbiguousKey):
		return frameDrops(withheldAmbiguousKey)
	case errors.Is(err, frameprojects.ErrDispatchProjectUnread):
		return frameDrops(withheldDispatchProjectUnread)
	}
	return frameDrops(withheldFrameUnread)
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
	failure       *frameprojects.Failure
}

func (verdict frameVerdict) data(data []byte) []byte {
	if verdict.projected != nil {
		return *verdict.projected
	}
	return data
}

// lastFrameStep takes the bytes that every verdict on a frame has passed, directly before the frame leaves the listener. Where it
// leaves for the session itself (toSession) and not for another listener, which judges it again, what the frame's event holds for the
// servers alone goes (frameprojects.WithoutListenerFields).
func lastFrameStep(verdict frameVerdict, data []byte, toSession bool, sessionID string, logger *logging.Logger) frameVerdict {
	if verdict.action == framePass && toSession {
		passed := verdict.data(data)
		shown, err := frameprojects.WithoutListenerFields(passed)
		if err != nil {
			verdict = frameUnread(err)
		} else if !bytes.Equal(shown, passed) {
			projected := json.RawMessage(shown)
			verdict.projected = &projected
		}
	}
	if failure := verdict.failure; failure != nil {
		logger.Error("listener: the code that cuts a Dispatch event for its reader failed, so the session does not get the event",
			slog.String("session_id", sessionID), slog.String("event_id", failure.EventID), slog.String("event_type", failure.Kind),
			slog.Any("error", failure), slog.String("stack", string(failure.Stack)))
	}
	return verdict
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
	text := scope.text
	if text.TopicErr != nil {
		return frameUnread(text.TopicErr)
	}
	if bus.IsTaskSubagentAgentTopic(scope.subject) || bus.IsTaskSubagentAgentTopic(text.Topic) {
		if text.Topic != scope.subject || !ownTaskSubagentTopic(scope.reader, projects, scope.subject) || !frameIsJSON(text.Data) {
			return frameDrops(withheldProjectNotHeld)
		}
		if text.SourceErr != nil {
			return frameUnread(text.SourceErr)
		}
		if text.RoleErr != nil {
			return frameUnread(text.RoleErr)
		}
		if text.Source != "agent" || text.RoleMark != "" {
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
	subject, topic := scope.subject, scope.text.Topic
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
		if topic != "" && !strings.HasPrefix(topic, contracts.GithubTopicPrefix) {
			return frameDrops(withheldProjectNotHeld)
		}
		if contracts.IsGithubCIKindSubject(subject) && topic != subject {
			return frameDrops(withheldProjectNotHeld)
		}
		if repositories == nil {
			return frameAnswerUnknownVerdict()
		}
		return repositories.relayVerdict(projects, subject, scope.text.Data)
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		if !scope.agentSubjectIsOwn(projects) {
			return frameDrops(withheldProjectNotHeld)
		}
		return ownSubjectFrameVerdict(projects, scope)
	}
	return projectFrameVerdict(projects, subject, topic)
}

func ownSubjectFrameVerdict(projects []string, scope copyScope) frameVerdict {
	text := scope.text
	if text.RoleErr != nil {
		return frameUnread(text.RoleErr)
	}
	if text.Frame.Role != "" {
		if verdict, judged := roleFrameVerdict(text.Frame, projects); judged {
			return verdict
		}
	}
	if text.Topic == "" || !frameIsJSON(text.Data) {
		return frameDrops(withheldProjectNotHeld)
	}
	if scope.topicIsOwn(projects) {
		return framePasses()
	}
	if strings.HasPrefix(text.Topic, contracts.GithubTopicPrefix) || strings.HasPrefix(text.Topic, contracts.AgentTopicPrefix) {
		return frameDrops(withheldProjectNotHeld)
	}
	return projectFrameVerdict(projects, text.Topic, text.Topic)
}

func projectFrameVerdict(projects []string, subject, topic string) frameVerdict {
	project, _, ok := contracts.SubjectProject(subject)
	if !ok || !slices.Contains(projects, project) {
		return frameDrops(withheldProjectNotHeld)
	}
	if topic != "" {
		if topicProject, _, ok := contracts.SubjectProject(topic); !ok || topicProject != project {
			return frameDrops(withheldProjectNotHeld)
		}
	}
	return framePasses()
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

func frameIsJSON(data []byte) bool {
	return json.Valid(roleframe.TrimBOM(data))
}

func dispatchFrameWithheld(scope copyScope, projects []string) (frameVerdict, bool) {
	text := scope.text
	if text.SourceErr != nil {
		return frameUnread(text.SourceErr), true
	}
	if text.Source != "dispatch" {
		return frameDrops(withheldProjectNotHeld), false
	}
	held := func(project string) bool { return project != "" && slices.Contains(projects, project) }
	switch {
	case scope.direct && (scope.agentSubjectIsOwn(projects) || scope.ownDispatchForm()):
		text.EventErr = nil
	case text.EventErr != nil:
		return frameUnread(text.EventErr), true
	case !held(text.Owner) || (text.Second != "" && !held(text.Second)) ||
		slices.ContainsFunc(text.Undelivered, func(project string) bool { return !held(project) }):
		return frameDrops(withheldProjectNotHeld), true
	}
	cut := cutFrame(text, frameprojects.Reader{Session: scope.reader, Sees: held})
	return cut, cut.action != framePass
}

func cutFrame(text frameprojects.Text, reader frameprojects.Reader) frameVerdict {
	shown, err := text.Cut(reader)
	if err != nil {
		return frameUnread(err)
	}
	if bytes.Equal(shown, text.Data) {
		return framePasses()
	}
	projected := json.RawMessage(shown)
	return frameVerdict{action: framePass, projected: &projected}
}

var (
	directMessageEventKeys = []string{"id", "issue_key", "artifact_id", "project", "seq", "type", "actor", "notify", "created_at", "payload"}
	directMessageKeys      = []string{"id", "issue_key", "author", "body", "target", "in_reply_to", "broadcast_id",
		"created_at", "edited_at", "deleted_at", "deleted_by", "deliveries", "reply_block", "body_truncated", "reply_body", "thread_target"}
)

func directMessageSession(event map[string]json.RawMessage, delivery json.RawMessage) (string, error) {
	if roleframe.JSONText(event["project"]) != "" || roleframe.JSONText(event["issue_key"]) != "" ||
		!jsonKeysAmong(event, directMessageEventKeys...) || roleframe.JSONText(event["type"]) != "message.created" ||
		roleframe.JSONText(event["artifact_id"]) != "" {
		return "", nil
	}
	steps, err := roleframe.JSONObject(delivery)
	if err != nil || steps == nil || !jsonKeysAmong(steps, "attempt", "mode") {
		return "", err
	}
	message, err := roleframe.JSONObject(event["payload"])
	if err != nil || message == nil {
		return "", err
	}
	target, thread := roleframe.JSONText(message["target"]), roleframe.JSONText(message["thread_target"])
	session, named := strings.CutPrefix(target, "session:")
	if !named || !jsonKeysAmong(message, directMessageKeys...) || roleframe.JSONText(message["issue_key"]) != "" || (thread != "" && thread != target) {
		return "", nil
	}
	return session, nil
}

var directPostKeys = []string{"id", "issue_key", "artifact_id", "artifact_name", "direct_session_id", "broadcast_id",
	"author", "body", "body_truncated", "reply_to", "answers", "ask_id", "thread_root_id", "created_at", "edited_at",
	"deleted_at", "deleted_by", "mentions", "deliveries", "reply_block"}

func directPostSession(event map[string]json.RawMessage, delivery json.RawMessage) (string, error) {
	if !jsonKeysAmong(event, directMessageEventKeys...) || roleframe.JSONText(event["type"]) != "comment.created" ||
		!jsonNull(event["issue_key"]) || !jsonNull(event["artifact_id"]) {
		return "", nil
	}
	line, err := roleframe.JSONObject(delivery)
	if err != nil || line == nil || !jsonKeysAmong(line, "attempt", "mode", "comment_id", "target") {
		return "", err
	}
	target := roleframe.JSONText(line["target"])
	session, named := strings.CutPrefix(target, "session:")
	if !named || session == "" {
		return "", nil
	}
	post, err := roleframe.JSONObject(event["payload"])
	if err != nil || post == nil {
		return "", err
	}
	if !jsonKeysAmong(post, directPostKeys...) || roleframe.JSONText(post["id"]) == "" || roleframe.JSONText(line["comment_id"]) != roleframe.JSONText(post["id"]) ||
		roleframe.JSONText(post["direct_session_id"]) != session || !jsonNull(post["issue_key"]) || !jsonNull(post["artifact_id"]) ||
		!jsonNull(post["ask_id"]) || !jsonEmptyText(post["artifact_name"]) || !jsonNullOrText(post["broadcast_id"]) {
		return "", nil
	}
	mentions, listed, err := jsonObjectList(post["mentions"])
	if err != nil || !listed || len(mentions) != 1 || roleframe.JSONText(mentions[0]["target"]) != target {
		return "", err
	}
	attempts, listed, err := jsonObjectList(post["deliveries"])
	if err != nil || !listed {
		return "", err
	}
	for _, attempt := range attempts {
		if roleframe.JSONText(attempt["target"]) != target {
			return "", nil
		}
	}
	return session, nil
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
		object, err := roleframe.JSONObject(item)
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
