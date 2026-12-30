package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
)

func privateRecordVerdict(scope copyScope, projects []string) (frameVerdict, bool) {
	project, verdict, private := privateRecordFrame(scope)
	if private && verdict.action == framePass {
		if !slices.Contains(projects, project) {
			return frameDrops(withheldPrivateProject), true
		}
		if scope.text.Event != nil && scope.text.Owner != "" {
			return cutFrame(scope.text, func(named string) bool { return slices.Contains(projects, named) }, nil), true
		}
	}
	return verdict, private
}

func privateSubject(subject, origin string) string {
	for _, named := range [...]string{subject, origin} {
		if strings.HasPrefix(named, "private.") {
			return named
		}
	}
	return ""
}

func privateRecordFrame(scope copyScope) (string, frameVerdict, bool) {
	private := privateSubject(scope.subject, scope.origin)
	if private == "" {
		return "", framePasses(), false
	}
	text := scope.text
	for _, err := range []error{text.TopicErr, text.SourceErr, text.RoleErr} {
		if err != nil {
			return "", frameUnread(err), true
		}
	}
	if text.Topic != private && text.Topic != contracts.PublicForm(private) || text.Source != "dispatch" || text.RoleMark != "" {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	if project, issue, wake := contracts.DispatchTaskDependencySubjectParts(private); wake {
		raw, present, err := roleframe.Payload(text.Data)
		if err != nil || !present {
			return "", frameDrops(withheldDispatchProjectUnread), true
		}
		fields, err := roleframe.JSONObject(raw)
		var id int64
		if err != nil || len(fields) != 4 || json.Unmarshal(fields["id"], &id) != nil || id <= 0 ||
			roleframe.JSONText(fields["project"]) != project || roleframe.JSONText(fields["issue_key"]) != issue ||
			roleframe.JSONText(fields["type"]) != contracts.TaskDependencyChangedEvent {
			return "", frameDrops(withheldDispatchProjectUnread), true
		}
		var item contracts.Envelope
		if json.Unmarshal(text.Data, &item) != nil || item.EventID != "dispatch-"+strconv.FormatInt(id, 10) || item.SourceEventID != strconv.FormatInt(id, 10) ||
			item.TraceID != item.EventID || item.DedupeKey != item.EventID+":dependency:"+issue {
			return "", frameDrops(withheldDispatchProjectUnread), true
		}
		return project, framePasses(), true
	}
	if strings.HasSuffix(private, "."+contracts.TaskDependencyChangedEvent) {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	owner, valid := privateEventOwnerOf(private)
	if !valid {
		return "", frameDrops(withheldProjectNotHeld), true
	}
	if text.EventErr != nil && !errors.Is(text.EventErr, frameprojects.ErrDispatchProjectUnread) {
		return "", frameUnread(text.EventErr), true
	}
	if text.Delivery != nil || !owner.owns(text.Event) {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	return owner.project, framePasses(), true
}

type privateEventOwner struct {
	project, issue, kind string
	document             bool
}

func privateEventOwnerOf(subject string) (privateEventOwner, bool) {
	project, issue, kind, valid := contracts.DispatchRecordSubjectParts(subject)
	if !valid {
		project, issue, kind, valid = contracts.PrivateDispatchIssueSubjectParts(subject)
	}
	if valid {
		return privateEventOwner{project: project, issue: issue, kind: kind}, true
	}
	if project, kind, valid = contracts.PrivateDispatchProjectSubjectParts(subject); valid {
		return privateEventOwner{project: project, kind: kind}, true
	}
	project, _, kind, valid = contracts.PrivateDispatchDocumentSubjectParts(subject)
	return privateEventOwner{project: project, kind: kind, document: true}, valid
}

func (o privateEventOwner) owns(event map[string]json.RawMessage) bool {
	if roleframe.JSONText(event["project"]) != o.project || roleframe.JSONText(event["type"]) != o.kind ||
		roleframe.JSONText(event["issue_key"]) != o.issue {
		return false
	}
	return o.issue != "" || (roleframe.JSONText(event["artifact_id"]) != "") == o.document
}
