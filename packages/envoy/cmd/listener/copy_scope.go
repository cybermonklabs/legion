package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
)

type copyScope struct {
	reader  string
	session string
	subject string
	origin  string

	form   contracts.PerSessionForm
	isForm bool

	text   frameprojects.Text
	direct bool
}

func copyScopeOf(reader, subject, origin string, data []byte) copyScope {
	scope := copyScope{reader: reader, session: sessionNamedBy(subject), subject: subject, origin: origin, text: frameprojects.Read(data)}
	scope.form, scope.isForm = contracts.PerSessionFormOf(subject)
	if errors.Is(scope.text.EventErr, frameprojects.ErrDispatchProjectUnread) {
		own := scope.ownDirectMessage
		if scope.text.Delivery == nil {
			own = scope.ownConversationFileAnswer
		}
		var err error
		if scope.direct, err = own(); err != nil {
			scope.text.EventErr = err
		}
	}
	return scope
}

func messageScope(reader string, msg bus.SessionMessage) copyScope {
	return copyScopeOf(reader, msg.Subject, bus.KeepOf(msg.Subject, msg.Header).Origin, msg.Data)
}

func scopeDecides(stored bus.SessionMessage, scope string) bool {
	var item contracts.Envelope
	return scope == stored.Subject || json.Unmarshal(stored.Data, &item) != nil || bus.OriginNamesMore(scope, item)
}

func (s copyScope) ownDirectMessage() (bool, error) {
	named, err := directMessageSession(s.text.Event, s.text.Delivery)
	if err != nil || named == "" {
		return false, err
	}
	return named == s.reader || s.subject == contracts.LegacyAgentSubject(s.reader) && named == sessionNamedBy(s.origin), nil
}

// ownConversationFileAnswer reports whether the copy answers an ask the reader wrote on a file an
// agent's conversation holds, compared as ownDirectMessage compares its session. Such a file is in
// no project, so no project places the answer; the reader wrote the question and the answer is for
// it, so the copy may reach it on its own subject, as a direct message does.
func (s copyScope) ownConversationFileAnswer() (bool, error) {
	asker, err := askerOfConversationFileAnswer(s.text.Event)
	if err != nil || asker == "" {
		return false, err
	}
	return asker == s.reader || s.subject == contracts.LegacyAgentSubject(s.reader) && asker == sessionNamedBy(s.origin), nil
}

var conversationFileAnswerEventKeys = append(slices.Clone(directMessageEventKeys), "quiet")

// askerOfConversationFileAnswer is the session that wrote the ask event answers, when event is an
// ask.answered on a file whose event and ask name no project and no issue, and the ask's author is
// a session; otherwise it is empty.
func askerOfConversationFileAnswer(event map[string]json.RawMessage) (string, error) {
	file := roleframe.JSONText(event["artifact_id"])
	if file == "" || roleframe.JSONText(event["project"]) != "" || roleframe.JSONText(event["issue_key"]) != "" ||
		!jsonKeysAmong(event, conversationFileAnswerEventKeys...) || roleframe.JSONText(event["type"]) != "ask.answered" {
		return "", nil
	}
	ask, err := roleframe.JSONObject(event["payload"])
	if err != nil || ask == nil {
		return "", err
	}
	author, err := roleframe.JSONObject(ask["author"])
	if err != nil || author == nil {
		return "", err
	}
	if roleframe.JSONText(ask["issue_key"]) != "" || roleframe.JSONText(ask["artifact_id"]) != file ||
		roleframe.JSONText(author["kind"]) != "session" {
		return "", nil
	}
	return roleframe.JSONText(author["id"]), nil
}

func sessionNamedBy(subject string) string {
	if form, ok := contracts.PerSessionFormOf(subject); ok {
		return form.Session
	}
	rest, agent := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	if !agent {
		return ""
	}
	if _, target, scoped := strings.Cut(rest, "."); scoped {
		return target
	}
	return rest
}

func (s copyScope) ownForm() bool {
	return s.isForm && s.session == s.reader
}

func (s copyScope) ownDispatchForm() bool {
	return s.ownForm() && s.form.Kind == contracts.PerSessionFormDispatch
}

func (s copyScope) ownSubject() bool {
	return (s.session == s.reader && strings.HasPrefix(s.subject, contracts.AgentTopicPrefix)) || s.ownDispatchForm()
}

func (s copyScope) agentSubjectIsOwn(projects []string) bool {
	rest, agent := strings.CutPrefix(s.subject, contracts.AgentTopicPrefix)
	if !agent || s.session != s.reader {
		return false
	}
	project, _, scoped := strings.Cut(rest, ".")
	return !scoped || slices.Contains(projects, project)
}

func (s copyScope) topicIsOwn(projects []string) bool {
	rest, agent := strings.CutPrefix(s.text.Topic, contracts.AgentTopicPrefix)
	if !agent {
		return false
	}
	if rest == s.reader {
		return true
	}
	project, target, scoped := strings.Cut(rest, ".")
	return scoped && target == s.reader && (project == contracts.NoProject && s.ownForm() || slices.Contains(projects, project))
}

func (s copyScope) originVerdict(repositories *edgeRepositories, projects []string) frameVerdict {
	if s.origin == s.subject {
		return framePasses()
	}
	if form, ok := contracts.PerSessionFormOf(s.origin); ok {
		return perSessionFormVerdict(repositories, projects, form.Kind, s.origin, s.text.Data)
	}
	for _, project := range contracts.SubjectProjects(s.origin) {
		if !slices.Contains(projects, project) {
			return frameDrops(withheldProjectNotHeld)
		}
	}
	return framePasses()
}
