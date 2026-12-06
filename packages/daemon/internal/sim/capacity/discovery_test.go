package capacity

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// numericInventoryPage is a later page of cybermonklabs/legion's inventory as GitHub's
// Link names it: under /repositories/<id>/ rather than the owner and name the collector
// asked for (githubrest.PathUnder).
func numericInventoryPage(id string, page int) string {
	return fmt.Sprintf("/repositories/%s/pulls?direction=asc&per_page=100&sort=created&state=all&page=%d", id, page)
}

// inventoryChain is the retained page chain of the requests given, in order: each
// page's next link is the whole URL of the request after it, as GitHub writes it.
func inventoryChain(requests ...string) []DiscoveryPage {
	pages := make([]DiscoveryPage, len(requests))
	for i, request := range requests {
		pages[i] = DiscoveryPage{Repository: "cybermonklabs/legion", Query: request, Page: i + 1,
			RawPath: "capacity/cybermonklabs__legion/inventory.jsonl", SHA256: strings.Repeat("d", 64)}
		if i+1 < len(requests) {
			next := "https://api.github.com" + requests[i+1]
			pages[i].Next = &next
		}
	}
	return pages
}

func discoveryReadings() map[string]*PullRequestDiscovery {
	const repo = "cybermonklabs/legion"
	const query = "/repos/cybermonklabs/legion/pulls?direction=asc&per_page=100&sort=created&state=all"
	const file = "capacity/cybermonklabs__legion/inventory.jsonl"
	next := "https://api.github.com" + query + "&page=2"
	one := DiscoveryPage{Repository: repo, Query: query, Page: 1, RawPath: file, SHA256: strings.Repeat("d", 64), Next: &next}
	two := DiscoveryPage{Repository: repo, Query: query + "&page=2", Page: 2, RawPath: file, SHA256: strings.Repeat("d", 64)}
	empty := one
	empty.Next = nil
	return map[string]*PullRequestDiscovery{
		"complete": {Status: DiscoveryComplete, Repositories: []string{repo}, Pages: []DiscoveryPage{one, two},
			Candidates: []DiscoveryCandidate{{repo, 7}, {repo, 44}}, Reasons: []DiscoveryReason{}},
		"partial": {Status: DiscoveryIncomplete, Repositories: []string{repo}, Pages: []DiscoveryPage{one},
			Candidates: []DiscoveryCandidate{}, Reasons: []DiscoveryReason{{"inventory_page_chain_unfinished", repo, file + "#page=2"}}},
		"absent":         nil,
		"complete empty": {Status: DiscoveryComplete, Repositories: []string{repo}, Pages: []DiscoveryPage{empty}, Candidates: []DiscoveryCandidate{}, Reasons: []DiscoveryReason{}},
		"numeric later pages": {Status: DiscoveryComplete, Repositories: []string{repo},
			Pages:      inventoryChain(query, numericInventoryPage("4107", 2), numericInventoryPage("4107", 3)),
			Candidates: []DiscoveryCandidate{{repo, 7}}, Reasons: []DiscoveryReason{}},
	}
}

func malformedDiscoveryReadings(t *testing.T, in Inputs) map[string][]byte {
	t.Helper()
	readings := discoveryReadings()
	bad := map[string]*PullRequestDiscovery{}
	unknown := *readings["complete"]
	unknown.Status = "uncertain"
	bad["discovery status"] = &unknown
	lie := *readings["partial"]
	lie.Status, lie.Reasons = DiscoveryComplete, []DiscoveryReason{}
	bad["complete flag on partial zero-candidate inventory"] = &lie
	missing := *readings["complete"]
	missing.Pages = nil
	bad["missing discovery pages"] = &missing
	digest := *readings["complete"]
	digest.Pages = append([]DiscoveryPage(nil), digest.Pages...)
	digest.Pages[0].SHA256 = ""
	bad["missing discovery page digest"] = &digest
	duplicate := *readings["complete"]
	duplicate.Candidates = []DiscoveryCandidate{duplicate.Candidates[0], duplicate.Candidates[0]}
	bad["duplicate discovery candidate"] = &duplicate
	reason := *readings["partial"]
	reason.Reasons = []DiscoveryReason{{Repository: "cybermonklabs/legion", Source: "capacity/cybermonklabs__legion/inventory.jsonl#page=2"}}
	bad["discovery reason without code"] = &reason
	texts := map[string][]byte{}
	// Each chain below claims completion that its own pages do not support.
	inventory := "/repos/cybermonklabs/legion/pulls?direction=asc&per_page=100&sort=created&state=all"
	for name, pages := range map[string][]DiscoveryPage{
		"numeric repository id changed":       inventoryChain(inventory, numericInventoryPage("4107", 2), numericInventoryPage("4108", 3)),
		"numeric first page":                  inventoryChain(numericInventoryPage("4107", 1), numericInventoryPage("4107", 2)),
		"numeric page query changed":          inventoryChain(inventory, strings.Replace(numericInventoryPage("4107", 2), "sort=created", "sort=updated", 1)),
		"numeric page number skipped":         inventoryChain(inventory, numericInventoryPage("4107", 3)),
		"numeric page of another listing":     inventoryChain(inventory, strings.Replace(numericInventoryPage("4107", 2), "/pulls?", "/issues?", 1)),
		"numeric page under another API path": inventoryChain(inventory, "/api/v3"+numericInventoryPage("4107", 2)),
	} {
		forged := *readings["numeric later pages"]
		forged.Pages = pages
		bad[name] = &forged
	}
	for name, discovery := range bad {
		value := in
		value.CensusRepository, value.PullRequestDiscovery = "cybermonklabs/legion", discovery
		text, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		texts[name] = text
	}
	// A population belongs to the census repository the input names, and to no other.
	for name, census := range map[string]struct {
		repository string
		discovery  *PullRequestDiscovery
	}{
		"discovery with no census repository":        {"", readings["complete"]},
		"discovery of another repository":            {"acme/other", readings["complete"]},
		"census repository with no discovery record": {"cybermonklabs/legion", notCollectedDiscovery()},
	} {
		value := in
		value.CensusRepository, value.PullRequestDiscovery = census.repository, census.discovery
		text, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		texts[name] = text
	}
	return texts
}

func checkDiscoveryDerivation(t *testing.T) {
	t.Helper()
	const repo = "cybermonklabs/legion"
	const query = "/repos/cybermonklabs/legion/pulls?direction=asc&per_page=100&sort=created&state=all"
	const file = "capacity/cybermonklabs__legion/inventory.jsonl"
	from := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	facts := raw.CapacityFacts{
		Manifest:         raw.RawManifest{From: from, To: from.Add(24 * time.Hour), CensusRepository: repo, Files: map[string]string{file: strings.Repeat("d", 64)}},
		DiscoveryPresent: true,
		DiscoveryScope:   &raw.DiscoveryScope{Repositories: []string{repo}, Reasons: []raw.DiscoveryProblem{}},
		Repositories:     map[string]*raw.CapacityRepository{repo: {Inventory: &raw.CensusInventory{Complete: true}}},
	}
	missing := discoveryFromFacts(facts)
	if missing.Status != DiscoveryIncomplete || len(missing.Candidates) != 0 || len(missing.Reasons) == 0 {
		t.Fatal("a completion flag alone accepted an empty population with no retained page")
	}
	facts.Repositories[repo].Inventory = &raw.CensusInventory{Complete: false, Pages: []raw.CensusPage{{Path: query}}}
	complete := discoveryFromFacts(facts)
	if complete.Status != DiscoveryComplete || complete.validate() != nil {
		t.Fatalf("completion did not come from the retained final-page evidence: %+v", complete)
	}
	// Another repository's pull requests, skips and unreadable files are no part of the census
	// repository's population, though one of its pull requests has the same number.
	facts.Repositories[repo].Pulls = map[int]raw.PullRequest{7: {Number: 7, Created: from}}
	facts.Repositories["acme/other"] = &raw.CapacityRepository{Pulls: map[int]raw.PullRequest{7: {Number: 7, Created: from}}}
	facts.DiscoveryProblems = []raw.DiscoveryProblem{{Code: "inventory_unreadable", Repository: "acme/other", Source: "capacity/acme__other/inventory.jsonl"}}
	facts.DiscoveryScope.Reasons = []raw.DiscoveryProblem{{Code: "repository_skipped", Repository: "acme/skipped", Source: raw.RawManifestFile}}
	scoped := discoveryFromFacts(facts)
	if scoped.Status != DiscoveryComplete || !slices.Equal(scoped.Repositories, []string{repo}) ||
		!slices.Equal(scoped.Candidates, []DiscoveryCandidate{{repo, 7}}) || scoped.validate() != nil {
		t.Fatalf("another repository entered the census repository's population: %+v", scoped)
	}
	// With no census repository named, nothing is the population, whatever the directory holds.
	unscoped := facts
	unscoped.Manifest.CensusRepository = ""
	if none := discoveryFromFacts(unscoped); none.Status != DiscoveryNotCollected || len(none.Repositories) != 0 || len(none.Candidates) != 0 ||
		!slices.Equal(none.Reasons, []DiscoveryReason{{Code: "census_repository_not_collected", Source: raw.RawManifestFile}}) {
		t.Fatalf("a directory with no census repository named a population: %+v", none)
	}
	// The discovery record must be the census repository's own.
	for name, scope := range map[string]*raw.DiscoveryScope{
		"discovery_scope_missing":  nil,
		"discovery_scope_mismatch": {Repositories: []string{"acme/other"}, Reasons: []raw.DiscoveryProblem{}},
	} {
		other := facts
		other.DiscoveryScope = scope
		if got := discoveryFromFacts(other); got.Status != DiscoveryIncomplete || !slices.ContainsFunc(got.Reasons, func(r DiscoveryReason) bool { return r.Code == name }) {
			t.Fatalf("%s left discovery %+v", name, got)
		}
	}
	// GitHub's numeric later page continues the chain; another id does not.
	link := func(request string) string { return "<https://api.github.com" + request + `>; rel="next"` }
	facts.Repositories[repo].Inventory = &raw.CensusInventory{Pages: []raw.CensusPage{
		{Path: query, Link: link(numericInventoryPage("4107", 2))},
		{Path: numericInventoryPage("4107", 2)},
	}}
	if numeric := discoveryFromFacts(facts); numeric.Status != DiscoveryComplete || numeric.validate() != nil || len(numeric.Pages) != 2 || numeric.Pages[1].Query != numericInventoryPage("4107", 2) {
		t.Fatalf("an owner-name first page and GitHub's numeric next page were not one complete chain: %+v", numeric)
	}
	facts.Repositories[repo].Inventory = &raw.CensusInventory{Pages: []raw.CensusPage{
		{Path: query, Link: link(numericInventoryPage("4107", 2))},
		{Path: numericInventoryPage("4107", 2), Link: link(numericInventoryPage("4108", 3))},
		{Path: numericInventoryPage("4108", 3)},
	}}
	changed := discoveryFromFacts(facts)
	if changed.Status != DiscoveryIncomplete || !slices.Contains(changed.Reasons, DiscoveryReason{"inventory_repository_changed", repo, file + "#page=3"}) {
		t.Fatalf("a chain that changed its numeric repository id was complete: %+v", changed)
	}
}
