package bus

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The census of the families the bus carries, each read for its project by a row of
// contracts.SubjectProject. Every subject the stream carries (StreamCarriedSubjects), and every
// role lane, which it does not (roleLaneSubjects), is named here with the families its
// publishers put under it, each with the publisher that does; the private form of each
// (private.*.<subject>, D13) is named by withPrivateFamilies, with the private form of each of its
// families, which SubjectProject reads as the project the name carries. A subject the stream
// gains fails until it is named here, and a family named here fails until
// contracts.SubjectProject has a row for it, so a family added to the bus later cannot reach the
// listener's scope check unclassified: SubjectProject would read it as no project, which a reader
// of a private project's message must never be left to.
//
// Negative control, run when this was written: delete the notifications.dispatch.document.> row
// from subjectProjectRows (internal/contracts/subject_project.go) and this test fails naming
// notifications.dispatch.document.>; add "notifications.newfamily.>" to streamSubjects and it
// fails naming that subject.
var subjectProjectCensus = map[string][]string{
	// Each session's own messages: Dispatch's routes, mentions, follower and author copies, and
	// every send, in either form (contracts.AgentSubject, contracts.LegacyAgentSubject, which
	// cmd/listener sendHandler calls).
	"notifications.agent.>": {"notifications.agent.>"},
	// Dispatch's outbox (internal/dispatch/outbox envelope): an issue's, a document's and a
	// project's events; and Dispatch's start (internal/dispatch/startup Subject).
	"notifications.dispatch.>": {
		"notifications.dispatch.issue.>",
		"notifications.dispatch.document.>",
		"notifications.dispatch.project.>",
		"notifications.dispatch.server.>",
	},
	// A repository's webhook events and the CI settlements derived from them.
	"notifications.github.>": {"notifications.github.>"},
	"notifications.slack.>":  {"notifications.slack.>"},
	// The Legion daemon's controller and issue notices, and the listener's wake lane.
	"notifications.legion.>":     {"notifications.legion.>"},
	"notifications.ghostwispr.>": {"notifications.ghostwispr.>"},
	"notifications.whatsapp.>":   {"notifications.whatsapp.>"},
	"notifications.team.>":       {"notifications.team.>"},
	// A failed delivery's report on an agent subject and on a team topic.
	"notifications.envoy.exceptions.notifications.agent.>": {"notifications.envoy.exceptions.notifications.agent.>"},
	"notifications.envoy.exceptions.notifications.team.>":  {"notifications.envoy.exceptions.notifications.team.>"},
	// The listener's own lanes: kept role messages, their cursors and the expiry notices of the
	// copies Dispatch's outbox kept there (KeptExpiredSubject), resume floors, and the roles a
	// session took from another.
	KeptTopicPrefix + ">":            {KeptRoleSubjectPrefix + ">", KeptTopicPrefix + "cursor.>", KeptExpiredSubjectPrefix + ">"},
	SessionResumeSubjectPrefix + ">": {SessionResumeSubjectPrefix + ">"},
	TakeoverSubjectPrefix + ">":      {TakeoverSubjectPrefix + ">"},
	// The role lanes and their exception twin, which travel over core NATS (roleLaneSubjects).
	contracts.RoleTopicPrefix + ">":                        {contracts.RoleTopicPrefix + ">"},
	ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">": {ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">"},
}

// withPrivateFamilies is census with the private form of each subject it names
// (private.*.<subject>, D13) beside it, naming the private form of each of that subject's
// families: a private project's message of a family is put there by the same publisher, writing
// the form of its message's project (D8).
func withPrivateFamilies(census map[string][]string) map[string][]string {
	both := maps.Clone(census)
	for subject, families := range census {
		private := make([]string, len(families))
		for i, family := range families {
			private[i] = privateStreamFormPrefix + family
		}
		both[privateStreamFormPrefix+subject] = private
	}
	return both
}

func TestEveryFamilyTheBusCarriesHasASubjectProjectRow(t *testing.T) {
	t.Parallel()
	carried := slices.Concat(StreamCarriedSubjects(), roleLaneSubjects)
	if len(carried) < 28 {
		t.Fatalf("the bus carries %d subjects, want at least 28, each family in both forms: a census over a handful covers nothing", len(carried))
	}
	census := withPrivateFamilies(subjectProjectCensus)
	for _, subject := range carried {
		if _, named := census[subject]; !named {
			t.Errorf("the bus carries %q, which the census does not name: name the families its publishers put under it", subject)
		}
	}
	for subject := range census {
		if !slices.Contains(carried, subject) {
			t.Errorf("the census names %q, which the bus does not carry", subject)
		}
	}
	rows := contracts.SubjectProjectFamilies()
	for subject, families := range census {
		for _, family := range families {
			if !SubjectContains(subject, family) {
				t.Errorf("the census puts family %q under %q, which does not contain it", family, subject)
			}
			// A name in the private form reads as its project, whatever the subject it wraps
			// reads as, and with that subject's row for the rest (contracts.SubjectProject reads
			// contracts.SplitPrivate first): so the family it wraps needs the row.
			wrapped, private := strings.CutPrefix(family, privateStreamFormPrefix)
			if !slices.ContainsFunc(rows, func(row string) bool { return SubjectContains(row, wrapped) }) {
				t.Errorf("family %q has no contracts.SubjectProject row, so every name of it reads as no project", wrapped)
			}
			if !private {
				continue
			}
			name := contracts.PrivateSubject("PRIV", strings.TrimSuffix(wrapped, ">")+"x")
			if project, _, ok := contracts.SubjectProject(name); !ok || project != "PRIV" {
				t.Errorf("contracts.SubjectProject(%q) = %q, %t; want PRIV, the project its private form names", name, project, ok)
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
