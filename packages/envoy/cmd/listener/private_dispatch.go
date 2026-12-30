package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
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
		if err != nil || json.Unmarshal(fields["id"], &id) != nil || id <= 0 {
			return "", frameDrops(withheldDispatchProjectUnread), true
		}
		// A byte more than the wake that names only its target could name a project the reader cannot see.
		exact, err := json.Marshal(report.NewTaskDependencyWake(id, issue, project))
		if err != nil || !bytes.Equal(raw, exact) {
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
	project, issue, kind, valid := contracts.DispatchRecordSubjectParts(private)
	if !valid {
		project, issue, kind, valid = contracts.PrivateDispatchIssueSubjectParts(private)
	}
	if !valid {
		return "", frameDrops(withheldProjectNotHeld), true
	}
	if text.EventErr != nil && !errors.Is(text.EventErr, frameprojects.ErrDispatchProjectUnread) {
		return "", frameUnread(text.EventErr), true
	}
	if text.Delivery != nil || roleframe.JSONText(text.Event["project"]) != project ||
		roleframe.JSONText(text.Event["issue_key"]) != issue || roleframe.JSONText(text.Event["type"]) != kind {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	return project, framePasses(), true
}
