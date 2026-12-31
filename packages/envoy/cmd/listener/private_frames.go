package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/visible"
)

const withheldPrivateProject = "private_project_not_named"

const withheldFrameUnread = "frame_unread"

const mailProjectCheckLifetime = 9 * time.Minute

func newPrivateWithheldCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_private_frames_withheld_total",
		"Frames the listener acknowledged undelivered to a session, by reason: private_project_not_named, a frame of a private project the token the session registered with does not name; project_not_held, a frame under a private subject that is no record's subject; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name, and at any time a frame under a private subject that is no valid record of its project; another_session_form, a copy on a per-session form that names another session or none; session_list, a session's list of topics and rights, the session's own included; forged_topic, a frame whose topic or role mark names what the subject it is stored on does not, or cannot be read, or whose envelope holds a doubled field; dispatch_project_unread too, a role.undelivered of an event whose projects it does not say or that token does not name")
}

func (m *sessionRelays) privateCheckedWithholds(sessionID, origin string, frame copyrules.StoredFrame) frameVerdict {
	if refusal := frame.Refusal(); refusal != "" {
		return frameDrops(refusal)
	}
	if m.private == nil && privateSubject(frame.Subject(), origin) == "" {
		return framePasses()
	}
	held := m.privateScope(sessionID)
	scope := checkedCopyScope(sessionID, origin, frame)
	if verdict, record := privateRecordVerdict(scope, held.receives); record {
		return m.privateRecordAccess(held, verdict, func(private visible.PrivateList) frameVerdict {
			return privateFrameVerdict(held, private, scope)
		})
	}
	return privateFrameVerdict(held, m.private.visibilityList(), scope)
}

func privateFrameVerdict(held mailAccess, private visible.PrivateList, scope copyScope) frameVerdict {
	verdict := visible.Judge(privateReader(scope.reader, held), private, scope.copied)
	if verdict.Answer == visible.Cut || verdict.Answer == visible.NotNow && verdict.Data != nil && private.State == visible.ListWhole {
		projected := json.RawMessage(verdict.Data)
		return frameVerdict{action: framePass, projected: &projected}
	}
	return privateAnswerVerdict(verdict.Answer, verdict.Err)
}

func privateReader(sessionID string, held mailAccess) visible.Reader {
	return visible.Reader{Session: sessionID, Projects: held.receives, RightsKnown: held.known, Member: visible.FullMember, ScopeOpensMail: true}
}

func privateAnswerVerdict(answer visible.Answer, err error) frameVerdict {
	switch {
	case answer == visible.Whole, answer == visible.Cut:
		return framePasses()
	case err != nil:
		return frameUnread(err)
	case answer == visible.NotNow:
		return frameGivesBack()
	}
	return frameDrops(withheldPrivateProject)
}

func (m *sessionRelays) privateScope(sessionID string) mailAccess {
	if m.sessions == nil {
		return mailAccess{}
	}
	entry, err := m.sessions.Get(sessionID)
	if err != nil {
		return mailAccess{}
	}
	now := time.Now
	if m.private != nil {
		now = m.private.now
	}
	return mailScope(entry, now())
}

func mailScope(entry session.SessionEntry, now time.Time) mailAccess {
	if !entry.BrokerToken {
		return mailAccess{known: entry.CredentialRecorded(), noToken: true}
	}
	if entry.ProjectsCheckedAt <= 0 || now.Sub(time.UnixMilli(entry.ProjectsCheckedAt)) >= mailProjectCheckLifetime {
		return mailAccess{named: entry.Projects, stale: true}
	}
	return entryScope(entry).mail()
}

func (m *sessionRelays) privateRecordAccess(held mailAccess, verdict frameVerdict, judge func(visible.PrivateList) frameVerdict) frameVerdict {
	switch {
	case verdict.action != framePass && verdict.reason != withheldPrivateProject:
		return verdict
	case verdict.action != framePass && !held.known:
		return frameGivesBack()
	case verdict.action != framePass || m.private == nil:
		return verdict
	}
	return judge(m.private.visibilityList())
}

func privateRecordVerdict(scope copyScope, projects []string) (frameVerdict, bool) {
	project, verdict, record := privateRecordFrame(scope)
	if record && verdict.action == framePass && !slices.Contains(projects, project) {
		verdict = frameDrops(withheldPrivateProject)
	}
	return verdict, record
}

func privateSubject(subject, origin string) string {
	for _, named := range [...]string{subject, origin} {
		if strings.HasPrefix(named, contracts.PrivatePrefix) {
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
	project, issue, typ, valid := contracts.DispatchRecordSubjectParts(private)
	if !valid {
		return "", frameDrops(withheldProjectNotHeld), true
	}
	text := scope.text
	for _, err := range []error{text.TopicErr, text.SourceErr, text.RoleErr} {
		if err != nil {
			return "", frameUnread(err), true
		}
	}
	if (text.Topic != private && text.Topic != contracts.PublicForm(private)) || text.Source != "dispatch" || text.RoleMark != "" {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	if text.EventErr != nil && !errors.Is(text.EventErr, frameprojects.ErrDispatchProjectUnread) {
		return "", frameUnread(text.EventErr), true
	}
	if text.Delivery != nil || roleframe.JSONText(text.Event["project"]) != project ||
		roleframe.JSONText(text.Event["issue_key"]) != issue || roleframe.JSONText(text.Event["type"]) != typ {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	return project, framePasses(), true
}
