package contracts

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The four forms that carry a copy for one session, and the session a recorded destination names.
// PerSessionFormOf is the hand-written twin of perSessionForm in packages/contracts'
// subject-project.ts, which writes the forms' rules from the native constants alone; this one reads
// them through the native parsers, and packages/contracts/fixtures/subject-project.json holds both
// to one answer.

// PerSessionFormKind names one of the four per-session forms.
type PerSessionFormKind string

const (
	// PerSessionFormDispatch is Dispatch's form, native.DispatchAgentSubject.
	PerSessionFormDispatch PerSessionFormKind = "dispatch"
	// PerSessionFormMergeState is the merge-state copy, native.MergeStateSubject.
	PerSessionFormMergeState PerSessionFormKind = "merge_state"
	// PerSessionFormBrokerWake is the secrets broker's wake, native.BrokerWakeSubject.
	PerSessionFormBrokerWake PerSessionFormKind = "broker_wake"
	// PerSessionFormNotice is the listener's notice to a session, native.NoticeSubject.
	PerSessionFormNotice PerSessionFormKind = "notice"
)

// PerSessionForm is the form a subject is and the session it names.
type PerSessionForm struct {
	Kind    PerSessionFormKind
	Session string
}

// perSessionFormRule is one form's prefix and the native parser that reads the session out of a
// well-formed subject of it.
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

// PerSessionFormOf is the per-session form subject is and the session it names, ok only where
// subject is well formed, as the form's native builder writes it. Any other subject, one under a
// form's prefix (UnderPerSessionFormPrefix) among them, answers false.
func PerSessionFormOf(subject string) (PerSessionForm, bool) {
	for _, form := range perSessionForms {
		if sid, ok := form.session(subject); ok {
			return PerSessionForm{Kind: form.kind, Session: sid}, true
		}
	}
	return PerSessionForm{}, false
}

// UnderPerSessionFormPrefix reports whether subject is under one of the four per-session forms'
// prefixes, well formed or not. One that PerSessionFormOf answers false for names no session, so no
// session owns it.
func UnderPerSessionFormPrefix(subject string) bool {
	return slices.ContainsFunc(perSessionForms, func(form perSessionFormRule) bool { return strings.HasPrefix(subject, form.prefix) })
}

// AddressedSession is the session a recorded destination names: the session of its agent subject
// in either form (notifications.agent.<sid>, and notifications.agent.<project>.<sid> under a project
// key or NoProject) or of Dispatch's form (native.ParseDispatchAgentSubject). Every other subject
// answers false: a task subagent's agent subject, whose address is no session's, a wildcard, a
// malformed form, an owner topic, a role topic and every other per-session form.
func AddressedSession(subject string) (session string, ok bool) {
	if _, sid, ok := native.ParseDispatchAgentSubject(subject); ok {
		return sid, true
	}
	rest, ok := strings.CutPrefix(subject, AgentTopicPrefix)
	if !ok {
		return "", false
	}
	tokens := strings.Split(rest, ".")
	switch {
	case len(tokens) == 1:
		session = tokens[0]
	case len(tokens) == 2 && (projectKey.MatchString(tokens[0]) || tokens[0] == NoProject):
		session = tokens[1]
	default:
		return "", false
	}
	if !isLiteral(session) || strings.HasPrefix(session, TaskSubagentPrefix) {
		return "", false
	}
	return session, true
}

// AddressedSessionKey is the key of the session a recorded destination names (AddressedSession):
// its agent subject in the old form, LegacyAgentSubject, whichever form recorded it, so each key
// that orders or matches copies reads a copy on Dispatch's form as one on the session's agent
// subject.
func AddressedSessionKey(subject string) (string, bool) {
	session, ok := AddressedSession(subject)
	if !ok {
		return "", false
	}
	return LegacyAgentSubject(session), true
}
