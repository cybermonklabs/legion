package core

import (
	"slices"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// RequiredDenySubjects are the subjects every static user of a hub must be refused: the barriers of
// the notification stream and of the session mailboxes' stream, both flow-control forms of the
// store that every login level's record denies (natsgrant.FlowControlDenyForms) and the barrier of
// each stream of role mail (natsgrant.RoleMailBarriers). Only the held operator publishes a barrier.
// Each call returns a list of its own.
func RequiredDenySubjects() []string {
	return slices.Concat([]string{bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier}, natsgrant.FlowControlDenyForms(), natsgrant.RoleMailBarriers())
}

// AdmittedRequiredDenySubjects is each required subject (RequiredDenySubjects) that publish admits,
// in that order, and nil when it admits none (AdmittedSubjects).
func AdmittedRequiredDenySubjects(publish *Rules) []string {
	return AdmittedSubjects(publish, RequiredDenySubjects())
}

// AdmittedSubjects is each of subjects that publish admits, in that order, and nil when it admits
// none. A subject is admitted when an allow entry overlaps it (natsgrant.SubjectsOverlap), or the
// allow list is empty or the rules absent, either of which nats-server reads as every subject, and
// no deny entry covers it whole (server.SubjectMatchesFilter): a deny that refuses only part of a
// subject leaves the rest of it admitted. The hub's assembly, both reads and the snapshot
// comparison judge a user's rules by this one rule.
func AdmittedSubjects(publish *Rules, subjects []string) []string {
	var admitted []string
	for _, subject := range subjects {
		if admitsRequired(publish, subject) {
			admitted = append(admitted, subject)
		}
	}
	return admitted
}

func admitsRequired(publish *Rules, subject string) bool {
	if publish == nil {
		return true
	}
	if len(publish.Allow) > 0 && !slices.ContainsFunc(publish.Allow, func(allow string) bool { return natsgrant.SubjectsOverlap(allow, subject) }) {
		return false
	}
	return !slices.ContainsFunc(publish.Deny, func(deny string) bool { return server.SubjectMatchesFilter(subject, deny) })
}
