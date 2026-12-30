package main

import (
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/natsgrant"
)

type edgeRules struct {
	scope     copyScope
	canonical func(string) string
	list      []session.ExpiryAccessRule
	refused   bool
}

func edgeFrameRules(scope copyScope, canonical func(string) string) (event, place []session.ExpiryAccessRule) {
	rules := edgeRules{scope: scope, canonical: canonical}
	rules.private()
	switch {
	case scope.text.TopicErr != nil:
		rules.refuse(frameUnread(scope.text.TopicErr).reason)
	case bus.IsTaskSubagentAgentTopic(scope.subject) || bus.IsTaskSubagentAgentTopic(scope.text.Topic):
		rules.taskSubagent()
	default:
		rules.dispatch()
		event, rules.list = rules.list, nil
		rules.subject()
		rules.origin()
		return event, rules.list
	}
	return rules.list, nil
}

func (r *edgeRules) add(rule session.ExpiryAccessRule) {
	if !r.refused {
		r.list = append(r.list, rule)
	}
}

func (r *edgeRules) refuse(reason string) {
	r.add(session.ExpiryAccessRule{Reason: reason})
	r.refused = true
}

func (r *edgeRules) need(project string) {
	if project == "" {
		r.refuse(withheldProjectNotHeld)
		return
	}
	r.add(session.ExpiryAccessRule{Project: project})
}

func (r *edgeRules) repository(subject string) {
	if contracts.IsGithubCIKindSubject(subject) {
		subject = r.canonical(subject)
	}
	rule := session.ExpiryAccessRule{ReadRepository: true}
	owner, name, named, err := eventRepository(subject, r.scope.text.Data)
	switch {
	case err != nil:
		rule.Reason = frameUnread(err).reason
	case !named:
		rule.Reason = withheldNotInProject
	default:
		rule.Repository = roleframe.FoldedKey(owner + "/" + name)
	}
	r.add(rule)
	r.refused = r.refused || rule.Reason != ""
}

// private adds the rule of a private record's project before every other rule, under the reason withheldPrivateProject.
// From that reason alone the judge of an expired message knows that its subject was private (privateRulesOf). A listener
// that does not know the reason still asks for the project. The refusal of a record that cannot be read comes before it.
func (r *edgeRules) private() {
	project, verdict, private := privateRecordFrame(r.scope)
	if !private {
		return
	}
	if verdict.action != framePass {
		r.add(session.ExpiryAccessRule{Reason: verdict.reason})
	}
	r.add(session.ExpiryAccessRule{Project: project, Reason: withheldPrivateProject})
	r.refused = verdict.action != framePass
}

func (r *edgeRules) taskSubagent() {
	scope := r.scope
	owner, ok := contracts.TaskSubagentTopicOwner(scope.subject)
	if scope.text.Topic != scope.subject || !ok || owner != scope.reader || !frameIsJSON(scope.text.Data) {
		r.refuse(withheldProjectNotHeld)
		return
	}
	if project, _, concrete := strings.Cut(scope.subject[len(contracts.AgentTopicPrefix):], "."); concrete {
		if project == "*" {
			project = ""
		}
		r.need(project)
	}
	switch {
	case scope.text.SourceErr != nil:
		r.refuse(frameUnread(scope.text.SourceErr).reason)
	case scope.text.RoleErr != nil:
		r.refuse(frameUnread(scope.text.RoleErr).reason)
	case scope.text.Source != "agent" || scope.text.RoleMark != "":
		r.refuse(withheldProjectNotHeld)
	}
}

func (r *edgeRules) dispatch() {
	scope, text := r.scope, r.scope.text
	switch {
	case text.SourceErr != nil:
		r.refuse(frameUnread(text.SourceErr).reason)
	case text.Source != "dispatch":
	case scope.direct && scope.ownSubject():
		if project, scoped := scope.agentSubjectProject(); scoped {
			r.add(session.ExpiryAccessRule{Project: project, Reason: withheldDispatchProjectUnread})
		}
	case text.EventErr != nil:
		r.refuse(frameUnread(text.EventErr).reason)
	default:
		r.need(text.Owner)
		if text.Second != "" {
			r.need(text.Second)
		}
		for _, project := range text.Undelivered {
			r.need(project)
		}
	}
}

func (r *edgeRules) subject() {
	scope := r.scope
	switch {
	case contracts.UnderPerSessionFormPrefix(scope.subject):
		if !scope.ownForm() {
			r.refuse(withheldAnotherSessionForm)
			return
		}
		r.form(scope.form.Kind, scope.subject)
		r.ownSubject()
	case strings.HasPrefix(scope.subject, contracts.GithubTopicPrefix):
		if (scope.text.Topic != "" && !strings.HasPrefix(scope.text.Topic, contracts.GithubTopicPrefix)) ||
			(contracts.IsGithubCIKindSubject(scope.subject) && scope.text.Topic != scope.subject) {
			r.refuse(withheldProjectNotHeld)
			return
		}
		r.repository(scope.subject)
	case strings.HasPrefix(scope.subject, contracts.AgentTopicPrefix):
		if !scope.ownSubject() {
			r.refuse(withheldProjectNotHeld)
			return
		}
		if project, scoped := scope.agentSubjectProject(); scoped {
			r.need(project)
		}
		r.ownSubject()
	default:
		r.projectOf(scope.subject)
	}
}

func (r *edgeRules) form(kind contracts.PerSessionFormKind, subject string) {
	switch kind {
	case contracts.PerSessionFormBrokerWake:
	case contracts.PerSessionFormMergeState:
		r.repository(subject)
	default:
		if project, _, _ := contracts.SubjectProject(subject); project != contracts.NoProject {
			r.need(project)
		}
	}
}

func (r *edgeRules) ownSubject() {
	scope := r.scope
	if scope.text.RoleErr != nil {
		r.refuse(frameUnread(scope.text.RoleErr).reason)
		return
	}
	if scope.text.Frame.Role != "" && r.role(scope.text.Frame) {
		return
	}
	if scope.text.Topic == "" || !frameIsJSON(scope.text.Data) {
		r.refuse(withheldProjectNotHeld)
		return
	}
	if project, own := scope.ownTopicProject(); own {
		if project != "" {
			r.need(project)
		}
		return
	}
	if strings.HasPrefix(scope.text.Topic, contracts.GithubTopicPrefix) || strings.HasPrefix(scope.text.Topic, contracts.AgentTopicPrefix) {
		r.refuse(withheldProjectNotHeld)
		return
	}
	r.projectOf(scope.text.Topic)
}

func (r *edgeRules) role(frame roleframe.Frame) (judged bool) {
	if mark, _ := roleframe.FieldText("role", frame.Mark); mark != "" {
		if role := store.RoleClaimKeyOf(mark); role != "" {
			project, _ := contracts.ParseRoleClaimKey(role)
			r.need(project)
		}
	}
	topic, _ := roleframe.FieldText("topic", frame.Topic)
	if _, lane := roleframe.RoleOfTopic(topic); !lane && !r.scope.topicIsFormersOwn() {
		rest, agent := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
		project, target, scoped := strings.Cut(rest, ".")
		if !scoped {
			target = project
		}
		if !agent || !natsgrant.SessionToken(target) || (scoped && project == contracts.NoProject) {
			return false
		}
		if scoped {
			r.need(project)
		}
	}
	project, _ := contracts.ParseRoleClaimKey(frame.Role)
	r.need(project)
	return true
}

func (r *edgeRules) projectOf(subject string) {
	project, _, ok := contracts.SubjectProject(subject)
	if !ok {
		r.refuse(withheldProjectNotHeld)
		return
	}
	r.need(project)
	if r.scope.text.Topic != "" {
		if topicProject, _, ok := contracts.SubjectProject(r.scope.text.Topic); !ok || topicProject != project {
			r.refuse(withheldProjectNotHeld)
		}
	}
}

func (r *edgeRules) origin() {
	scope := r.scope
	if scope.origin == scope.subject {
		return
	}
	if form, ok := contracts.PerSessionFormOf(scope.origin); ok {
		r.form(form.Kind, scope.origin)
		return
	}
	for _, project := range contracts.SubjectProjects(scope.origin) {
		r.need(project)
	}
}
