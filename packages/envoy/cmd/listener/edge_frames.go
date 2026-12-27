package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/natsgrant"
)

const withheldProjectNotHeld = "project_not_held"

const withheldAmbiguousKey = "ambiguous_key"

const withheldPrototypeKey = "prototype_key"

const withheldDispatchProjectUnread = "dispatch_project_unread"

func frameUnread(err error) frameVerdict {
	switch {
	case errors.Is(err, frameprojects.ErrPrototypeKey):
		return frameDrops(withheldPrototypeKey)
	case errors.Is(err, frameprojects.ErrDispatchProjectUnread):
		return frameDrops(withheldDispatchProjectUnread)
	case errors.Is(err, roleframe.ErrUnreadable):
		return frameDrops(withheldFrameUnread)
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
	topic, named, err := frameprojects.Field(data, "topic")
	if err != nil {
		return frameUnread(err)
	}
	if bus.IsTaskSubagentAgentTopic(subject) || bus.IsTaskSubagentAgentTopic(topic) {
		if topic != subject || !ownTaskSubagentTopic(sessionID, projects, subject) || !frameIsJSON(data) {
			return frameDrops(withheldProjectNotHeld)
		}
		source, _, err := frameprojects.Field(data, "source")
		if err != nil {
			return frameUnread(err)
		}
		role, _, err := frameprojects.Field(data, "role")
		if err != nil {
			return frameUnread(err)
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
		if _, _, err := frameprojects.Field(data, "role"); err != nil {
			return frameUnread(err)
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

func dispatchFrameWithheld(data []byte, sessionID string, projects []string, subject string) (frameVerdict, bool) {
	source, _, err := frameprojects.Field(data, "source")
	if err != nil {
		return frameUnread(err), true
	}
	if source != "dispatch" {
		return frameDrops(withheldProjectNotHeld), false
	}
	event, found, err := frameprojects.ReadEvent(data)
	if err != nil {
		return frameUnread(err), true
	}
	if !found {
		return frameDrops(withheldDispatchProjectUnread), true
	}
	switch {
	case event.Project != "" && slices.Contains(projects, event.Project) && (event.Child == "" || slices.Contains(projects, event.Child)):
		projected := cutFrame(event, data, func(project string) bool { return slices.Contains(projects, project) }, nil)
		return projected, projected.action != framePass
	case event.Project != "":
		return frameDrops(withheldProjectNotHeld), true
	}
	direct, err := event.DirectMessageTo(sessionID)
	switch {
	case err != nil:
		return frameUnread(err), true
	case direct && ownFrameAgentSubject(sessionID, projects, subject):
		return frameDrops(withheldProjectNotHeld), false
	}
	return frameDrops(withheldDispatchProjectUnread), true
}

func cutFrame(event frameprojects.Event, data []byte, sees func(string) bool, seesUnknownReplySource func() bool) frameVerdict {
	cut, err := event.Cut(data, sees, seesUnknownReplySource)
	if err != nil {
		return frameUnread(err)
	}
	if cut == nil {
		return framePasses()
	}
	projected := json.RawMessage(cut)
	return frameVerdict{action: framePass, projected: &projected}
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
