package bus

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The census of the families the bus carries, each read for its project by a row of
// contracts.SubjectProject. Every subject the stream carries (StreamCarriedSubjects), and every
// role lane, which it does not (roleLaneSubjects), is named here with the families its
// publishers put under it. A subject the stream gains fails until it is named here, and a family
// named here fails until contracts.SubjectProject has a row for it, so a family added to the bus
// later cannot reach the listener's scope check unclassified: SubjectProject would read it as no
// project, which a reader of a private project's message must never be left to.
var subjectProjectCensus = map[string][]string{
	// Each session's own messages: Dispatch's routes, mentions, follower and author copies, and
	// every send, in either form (contracts.AgentSubject, contracts.LegacyAgentSubject).
	"notifications.agent.>": {"notifications.agent.>"},
	// Dispatch's outbox: an issue's, a document's and a project's events, the Legion records of a
	// run of an issue (contracts.DispatchRecordSubject), Dispatch's start, and Dispatch's form of a
	// session's own subject (native.DispatchAgentSubject).
	"notifications.dispatch.>": {
		"notifications.dispatch.issue.>",
		"notifications.dispatch.document.>",
		"notifications.dispatch.project.>",
		"notifications.dispatch.record.>",
		"notifications.dispatch.server.>",
		"notifications.dispatch.agent.>",
	},
	// A repository's webhook events, the CI settlements derived from them and a session's
	// merge-state copies (native.MergeStateSubject).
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
	// copies Dispatch's outbox kept there (KeptExpiredSubject), resume floors, the roles a session
	// took from another, and the receipts of direct sends.
	KeptTopicPrefix + ">": {
		KeptRoleSubjectPrefix + ">",
		KeptTopicPrefix + "cursor.>",
		KeptRoleForPrefix + ">",
		KeptExpiredSubjectPrefix + ">",
	},
	SessionResumeSubjectPrefix + ">": {SessionResumeSubjectPrefix + ">"},
	TakeoverSubjectPrefix + ">":      {TakeoverSubjectPrefix + ">"},
	DirectSendReceiptPrefix + ">":    {DirectSendReceiptPrefix + ">"},
	// Each program's GitHub API use (contracts.GithubRateSubject), which names no project.
	contracts.GithubRateTopicPrefix + ">": {contracts.GithubRateTopicPrefix + ">"},
	// The role lanes and their exception twin, which travel over core NATS (roleLaneSubjects).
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

// declaredDispatchFamilies is the family token of each contracts.SubjectProject row of one token
// under Dispatch's prefix.
func declaredDispatchFamilies(t *testing.T) []string {
	t.Helper()
	var families []string
	for _, row := range contracts.SubjectProjectFamilies() {
		rest, under := strings.CutPrefix(row, DispatchTopicPrefix)
		token, wildcard := strings.CutSuffix(rest, ".>")
		if under && wildcard && !strings.Contains(token, ".") {
			families = append(families, token)
		}
	}
	if len(families) < 6 {
		t.Fatalf("the contracts rows declare the Dispatch families %q, want at least issue, document, project, record, agent and server", families)
	}
	return families
}

// splitCandidates is, for each subject StreamSubjects captures, subjects under it built from
// tails, and under Dispatch's prefix one for each declared family, each tagged with what it is
// under.
func splitCandidates(t *testing.T, tails []string) map[string][]string {
	t.Helper()
	candidates := map[string][]string{}
	for _, captured := range StreamSubjects() {
		prefix, ok := strings.CutSuffix(captured, ">")
		if !ok {
			t.Fatalf("the stream captures %q, which is no literal prefix and `>`", captured)
		}
		if captured == DispatchTopicPrefix+">" {
			for _, family := range declaredDispatchFamilies(t) {
				for _, tail := range tails {
					candidates[DispatchTopicPrefix+family+".>"] = append(candidates[DispatchTopicPrefix+family+".>"], prefix+family+"."+tail)
				}
			}
			continue
		}
		for _, tail := range tails {
			candidates[captured] = append(candidates[captured], prefix+tail)
		}
	}
	return candidates
}

func TestTheSplitCoversEveryCapturedSubjectAndDispatchFamily(t *testing.T) {
	t.Parallel()
	const session = "ses_split"
	lanes := splitAll(theFourFormLanes)
	tails := []string{"x.INFRA.y", "x.y.agent.z", "x.y.team.z", "agent.z", "team.z", "INFRA.y", "x.INFRA", "deploy"}
	candidates := splitCandidates(t, tails)
	exercised := map[string]bool{}
	for _, follow := range []string{
		"notifications.*.*.INFRA.>",
		"notifications.*.*.*.agent.>",
		"notifications.*.*.*.team.>",
	} {
		filters := headFilters(session, []string{follow})
		parts := splitAll(filters)
		for _, part := range filters {
			for i, lane := range theFourFormLanes {
				tokens := strings.Split(part, ".")
				if tokensOverlap(tokens, lanes[i]) && !tokensContain(tokens, lanes[i]) && !tokensContain(lanes[i], tokens) {
					t.Errorf("following %s, the filter %s of %q lies partly in the form lane %s and partly outside it", follow, part, filters, lane)
				}
			}
		}
		followTokens := strings.Split(follow, ".")
		for under, subjects := range candidates {
			for _, subject := range subjects {
				tokens := strings.Split(subject, ".")
				covering := 0
				for _, part := range parts {
					if matchesTokens(part, tokens) {
						covering++
					}
				}
				switch {
				case matchesTokens(followTokens, tokens):
					exercised[under] = true
					if covering != 1 {
						t.Errorf("following %s, %d of the filters %q cover %s, which the follow covers under %s: want exactly one", follow, covering, filters, subject, under)
					}
				case covering != 0 && !slices.ContainsFunc(lanes, func(lane []string) bool { return matchesTokens(lane, tokens) }):
					t.Errorf("following %s, the filters %q cover %s, outside every form lane, which the follow does not", follow, filters, subject)
				}
			}
		}
	}
	for under := range candidates {
		if !exercised[under] {
			t.Errorf("no row's follow covers a subject under %s, so the split is not weighed there", under)
		}
	}

	t.Run("the widest split on a real server", func(t *testing.T) {
		t.Parallel()
		_, consumers := sessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		follows := []string{"notifications.*.*.INFRA.>", "notifications.dispatch.issue.INFRA-1.>", "notifications.dispatch.issue.INFRA.INFRA-2"}
		if _, err := consumers.Ensure(ctx, session, follows, 0); err != nil {
			t.Fatalf("the server refused the consumer of %q: %v", follows, err)
		}
		info, err := consumers.Info(ctx, session)
		if err != nil {
			t.Fatalf("info: %v", err)
		}
		if want := headFilters(session, follows); !slices.Equal(info.Config.FilterSubjects, want) {
			t.Fatalf("the server holds the filters %q, want %q", info.Config.FilterSubjects, want)
		}
	})
}
