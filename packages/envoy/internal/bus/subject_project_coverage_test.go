package bus

import (
	"slices"
	"strings"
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
		"notifications.dispatch.agent.>",
	},
	contracts.PrivateDispatchIssueSubjects:                 {contracts.PrivateDispatchIssueSubjects},
	contracts.PrivateDispatchProjectSubjects:               {contracts.PrivateDispatchProjectSubjects},
	contracts.PrivateDispatchDocumentSubjects:              {contracts.PrivateDispatchDocumentSubjects},
	"private.*.notifications.dispatch.record.>":            {"private.*.notifications.dispatch.record.>"},
	"private.*.notifications.legion.wake":                  {"private.*.notifications.legion.wake"},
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
		KeptDaemonSubject("*", ">"),
	},
	SessionResumeSubjectPrefix + ">":                       {SessionResumeSubjectPrefix + ">"},
	TakeoverSubjectPrefix + ">":                            {TakeoverSubjectPrefix + ">"},
	DirectSendReceiptPrefix + ">":                          {DirectSendReceiptPrefix + ">"},
	contracts.GithubRateTopicPrefix + ">":                  {contracts.GithubRateTopicPrefix + ">"},
	contracts.RoleTopicPrefix + ">":                        {contracts.RoleTopicPrefix + ">"},
	ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">": {ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">"},
}

// TestEveryFamilyTheBusCarriesHasASubjectProjectRow holds the census of the families the bus
// carries: each subject the stream or the role lanes carry is named with the families its publishers
// put under it, and each family has a row of contracts.SubjectProject. A family with no row would
// read as no project, which a reader of a private project's message must never be left to.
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
			public := strings.TrimPrefix(family, "private.*.")
			if !slices.ContainsFunc(rows, func(row string) bool { return SubjectContains(row, public) }) {
				t.Errorf("family %q has no contracts.SubjectProject row, so every name of it reads as no project", family)
			}
		}
	}
	for _, built := range []struct{ subject, project string }{
		{KeptDaemonSubject("INFRA", "legion-infra-infra-12-architect"), "INFRA"},
		{KeptDaemonSubject("PRIV", "legion-infra-controller"), "PRIV"},
		{KeptDaemonSubject(contracts.NoProject, "legion-infra-controller"), contracts.NoProject},
		{KeptDaemonSubject("*", "legion-infra-controller"), contracts.NoProject},
	} {
		if project, _, ok := contracts.SubjectProject(built.subject); !ok || project != built.project {
			t.Errorf("contracts.SubjectProject(%q) = %q, %v; want %q, true", built.subject, project, ok, built.project)
		}
	}
}
