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
