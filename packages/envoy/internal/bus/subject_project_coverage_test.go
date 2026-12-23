package bus

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

var subjectProjectCensus = map[string][]string{
	"notifications.agent.>": {"notifications.agent.>"},
	"notifications.dispatch.>": {
		"notifications.dispatch.issue.>",
		"notifications.dispatch.document.>",
		"notifications.dispatch.project.>",
		"notifications.dispatch.record.>",
		"notifications.dispatch.server.>",
	},
	"notifications.github.>":                               {"notifications.github.>"},
	"notifications.slack.>":                                {"notifications.slack.>"},
	"notifications.legion.>":                               {"notifications.legion.>"},
	"notifications.ghostwispr.>":                           {"notifications.ghostwispr.>"},
	"notifications.whatsapp.>":                             {"notifications.whatsapp.>"},
	"notifications.team.>":                                 {"notifications.team.>"},
	"notifications.envoy.exceptions.notifications.agent.>": {"notifications.envoy.exceptions.notifications.agent.>"},
	"notifications.envoy.exceptions.notifications.team.>":  {"notifications.envoy.exceptions.notifications.team.>"},
	KeptTopicPrefix + ">": {
		KeptRoleSubjectPrefix + ">",
		KeptTopicPrefix + "cursor.>",
		KeptRoleForPrefix + ">",
		KeptExpiredSubjectPrefix + ">",
	},
	SessionResumeSubjectPrefix + ">":                       {SessionResumeSubjectPrefix + ">"},
	TakeoverSubjectPrefix + ">":                            {TakeoverSubjectPrefix + ">"},
	contracts.RoleTopicPrefix + ">":                        {contracts.RoleTopicPrefix + ">"},
	ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">": {ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">"},
}

func TestEveryFamilyTheBusCarriesHasASubjectProjectRow(t *testing.T) {
	t.Parallel()
	carried := slices.Concat(StreamCarriedSubjects(), roleLaneSubjects)
	if len(carried) < 14 {
		t.Fatalf("the bus carries %d subjects, want at least 14: a census over a handful covers nothing", len(carried))
	}
	for _, subject := range carried {
		if _, named := subjectProjectCensus[subject]; !named {
			t.Errorf("the bus carries %q, which the census does not name: name the families its publishers put under it", subject)
		}
	}
	for subject := range subjectProjectCensus {
		if !slices.Contains(carried, subject) {
			t.Errorf("the census names %q, which the bus does not carry", subject)
		}
	}
	rows := contracts.SubjectProjectFamilies()
	for subject, families := range subjectProjectCensus {
		for _, family := range families {
			if !SubjectContains(subject, family) {
				t.Errorf("the census puts family %q under %q, which does not contain it", family, subject)
			}
			if !slices.ContainsFunc(rows, func(row string) bool { return SubjectContains(row, family) }) {
				t.Errorf("family %q has no contracts.SubjectProject row, so every name of it reads as no project", family)
			}
		}
	}
}

// The private-projects record (K7) is read by the listener and written by Dispatch through the
// auth service's grants alone: no static grant may reach it, so it is in no list of the buckets
// the listener opens and every static user is granted (ListenerBuckets).
func TestThePrivateProjectsBucketIsInNoListOfStaticBuckets(t *testing.T) {
	t.Parallel()
	if PrivateProjectsBucket != "envoy_private_projects" {
		t.Fatalf("PrivateProjectsBucket = %q, want envoy_private_projects", PrivateProjectsBucket)
	}
	if slices.Contains(ListenerBuckets(), PrivateProjectsBucket) {
		t.Fatalf("ListenerBuckets names %s, which a static grant would then reach", PrivateProjectsBucket)
	}
}
