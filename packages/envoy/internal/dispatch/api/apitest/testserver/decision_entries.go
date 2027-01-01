//go:build testhooks

package testserver

import (
	"net/http"
	"sort"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func ReadEntries(t *testing.T, handler http.Handler, key string) []issues.DecisionEntryForTest {
	t.Helper()
	return ReadIssueDecisions(t, handler, key).Entries
}

func EntryKey(entry issues.DecisionEntryForTest) string { return entry.Node.Kind + ":" + entry.Node.ID }

func EntriesByNode(entries []issues.DecisionEntryForTest) map[string]issues.DecisionEntryForTest {
	byNode := make(map[string]issues.DecisionEntryForTest, len(entries))
	for _, entry := range entries {
		byNode[EntryKey(entry)] = entry
	}
	return byNode
}

func RequireEntry(t *testing.T, entries []issues.DecisionEntryForTest, what, node string) issues.DecisionEntryForTest {
	t.Helper()
	entry, found := EntriesByNode(entries)[node]
	if !found {
		t.Fatalf("the Decisions read answers no entry for %s (%s); it answered %s", what, node, apitest.AsJSON(t, entries))
	}
	return entry
}

func ShapedTargets(entry issues.DecisionEntryForTest) []string {
	targets := make([]string, 0, len(entry.Shaped))
	for _, link := range entry.Shaped {
		targets = append(targets, link.To.ID)
	}
	sort.Strings(targets)
	return targets
}

func ShapedLink(t *testing.T, entry issues.DecisionEntryForTest, target string) displaymodel.DecisionLink {
	t.Helper()
	for _, link := range entry.Shaped {
		if link.To.ID == target {
			return link
		}
	}
	t.Fatalf("the entry %s answers no link to %s; it answers %v", EntryKey(entry), target, ShapedTargets(entry))
	return displaymodel.DecisionLink{}
}

type StaleFixture struct {
	T       *testing.T
	Handler http.Handler
	Issue   model.Issue
	Spec    apitest.DecisionDocument
	Node    string
}

func (f *StaleFixture) Say(words string) {
	f.T.Helper()
	apitest.AgentUploadAs(f.T, f.Handler, f.Issue.Key, "choices.md",
		":::decision{#d1 shaped=\"dispatch://"+f.Issue.Key+"/spec#b-r1\"}\n"+words+"\n:::\n", nil)
}

func (f *StaleFixture) Reword(words string) {
	f.T.Helper()
	EditSpec(f.T, f.Handler, f.Issue.Key, []map[string]any{{"op": "replace", "find": "One.", "with": words}})
}

func (f *StaleFixture) RequireStale(what string, want bool) {
	f.T.Helper()
	entry := RequireEntry(f.T, ReadEntries(f.T, f.Handler, f.Issue.Key), "the agent's decision", refs.BlockNodeKind+":"+f.Node)
	if link := ShapedLink(f.T, entry, f.Spec.Address("r1")); link.Stale != want {
		f.T.Errorf("%s: the link of %s to %s reads stale %t, want %t: %s", what, f.Node, f.Spec.Address("r1"), link.Stale, want, apitest.AsJSON(f.T, link))
	}
}
