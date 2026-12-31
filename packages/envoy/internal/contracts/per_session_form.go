package contracts

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// PerSessionFormKind names one of the four per-session forms.
type PerSessionFormKind string

const (
	// PerSessionFormDispatch is Dispatch's form, native.DispatchAgentSubject.
	PerSessionFormDispatch PerSessionFormKind = "dispatch"
	// PerSessionFormMergeState is the merge-state copy, native.MergeStateSubject.
	PerSessionFormMergeState PerSessionFormKind = "merge_state"
	// PerSessionFormBrokerWake is the secrets broker's wake, native.BrokerWakeSubject.
	PerSessionFormBrokerWake PerSessionFormKind = "broker_wake"
	// PerSessionFormNotice is Envoy's notice to a session, native.NoticeSubject.
	PerSessionFormNotice PerSessionFormKind = "notice"
)

// PerSessionForm is the form a subject is and the session it names.
type PerSessionForm struct {
	Kind    PerSessionFormKind
	Session string
}

type perSessionFormRule struct {
	kind    PerSessionFormKind
	prefix  string
	session func(subject string) (string, bool)
}

var perSessionForms = []perSessionFormRule{
	{PerSessionFormDispatch, native.DispatchAgentPrefix, func(subject string) (string, bool) {
		_, sid, ok := native.ParseDispatchAgentSubject(subject)
		return sid, ok
	}},
	{PerSessionFormMergeState, native.GithubMergeStatePrefix, func(subject string) (string, bool) {
		_, _, _, sid, ok := native.ParseMergeStateSubject(subject)
		return sid, ok
	}},
	{PerSessionFormBrokerWake, native.BrokerWakePrefix, native.ParseBrokerWakeSubject},
	{PerSessionFormNotice, native.NoticePrefix, func(subject string) (string, bool) {
		_, sid, ok := native.ParseNoticeSubject(subject)
		return sid, ok
	}},
}

// PerSessionFormOf reports which of the four per-session forms subject is and the session it
// names. It reports false for every other subject, including one under a form's prefix that is
// not well formed.
func PerSessionFormOf(subject string) (PerSessionForm, bool) {
	for _, form := range perSessionForms {
		if sid, ok := form.session(subject); ok {
			return PerSessionForm{Kind: form.kind, Session: sid}, true
		}
	}
	return PerSessionForm{}, false
}

// DispatchFormFor reports whether subject is Dispatch's form for session, under any project.
func DispatchFormFor(subject, session string) bool {
	form, ok := PerSessionFormOf(subject)
	return ok && form.Kind == PerSessionFormDispatch && form.Session == session
}

// DispatchSessionCopyNames chooses the stored subject and envelope topic of a copy that Dispatch
// addresses to one session. With an empty project, both are the session's three-token agent
// subject. With a project (or NoProject for an event of none), subject is Dispatch's per-session
// form (native.DispatchAgentSubject) and topic is the project-keyed agent subject; a session or
// project that the form cannot name keeps the three-token agent subject for both and returns the
// error that says why.
func DispatchSessionCopyNames(project, session string) (subject, topic string, err error) {
	agent := LegacyAgentSubject(session)
	if project == "" {
		return agent, agent, nil
	}
	form, err := native.DispatchAgentSubject(project, session)
	if err != nil {
		return agent, agent, err
	}
	return form, AgentSubject(project, session), nil
}

// SubjectSession returns the session that an agent subject or a per-session form names, and "" for every
// other subject.
func SubjectSession(subject string) string {
	if form, ok := PerSessionFormOf(subject); ok {
		return form.Session
	}
	rest, agent := strings.CutPrefix(subject, AgentTopicPrefix)
	if !agent {
		return ""
	}
	if _, target, scoped := strings.Cut(rest, "."); scoped {
		return target
	}
	return rest
}

// PerSessionFormPrefixes is the prefix of each per-session form. A subject under one can still be
// malformed: PerSessionFormOf decides.
func PerSessionFormPrefixes() []string {
	prefixes := make([]string, 0, len(perSessionForms))
	for _, form := range perSessionForms {
		prefixes = append(prefixes, form.prefix)
	}
	return prefixes
}

// UnderPerSessionFormPrefix reports whether subject is under a form's prefix, well formed or not;
// one that PerSessionFormOf refuses names no session, so no session owns it.
func UnderPerSessionFormPrefix(subject string) bool {
	return slices.ContainsFunc(perSessionForms, func(form perSessionFormRule) bool { return strings.HasPrefix(subject, form.prefix) })
}
