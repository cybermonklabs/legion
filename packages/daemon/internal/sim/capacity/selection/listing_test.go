package selection

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// TestPreparedFactsListTheWorkflowsOfEachProvenRevision prepares a repository's facts over a
// scratch clone whose first commit holds ci.yaml and dequeued.yaml, and whose second, the final
// head, deletes dequeued.yaml and adds merge-group-removed.yaml, as #6266 did: each exact workflow
// revision and the final head is listed once, by path and blob, a run the clone cannot prove is
// listed not at all, and a commit the clone lacks lists nothing.
func TestPreparedFactsListTheWorkflowsOfEachProvenRevision(t *testing.T) {
	s := newScratch(t)
	const ci, dequeued, removed = "name: CI\non: push\njobs:\n  cancel-started:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo started\n",
		"name: Dequeued\non: pull_request_target\njobs:\n  cancel-dequeued:\n    runs-on: ubuntu-24.04-arm\n    steps:\n      - run: echo dequeued\n",
		"name: Removed\non: delete\njobs:\n  cancel-removed-group:\n    runs-on: ubuntu-24.04-arm\n    steps:\n      - run: echo removed\n"
	before := s.commit("", map[string]string{".github/workflows/ci.yaml": ci, ".github/workflows/dequeued.yaml": dequeued, "README.md": "scratch\n"}, at("10:00:00"))
	after := s.commit(before, map[string]string{".github/workflows/dequeued.yaml": "", ".github/workflows/merge-group-removed.yaml": removed,
		".github/workflows/nested/not-a-workflow.yaml": ci}, at("11:00:00"))
	s.branch("main", after)
	push := func(id int64, head string) raw.Run {
		return raw.Run{ID: id, Name: "CI", Event: "push", Path: ".github/workflows/ci.yaml", HeadBranch: "main", HeadSHA: head, Status: "completed",
			Conclusion: "success", Attempt: 1, Created: at("12:00:00"), Updated: at("12:01:00")}
	}
	lacked := strings.Repeat("d", 40)
	r := &raw.CapacityRepository{DefaultBranch: "main", Runs: []raw.Run{push(1, before), push(2, after), push(3, lacked)}, Jobs: map[int64][]raw.Job{}}
	facts := PrepareFacts("acme/repo-1", r, s.git, nil, after, at("13:00:00"))

	// Hand-worked: each listing holds the files directly in .github/workflows/, by git's blob of
	// their bytes; the nested file is no workflow, and run 3's head is not in the clone, so its
	// revision is unproven and unlisted.
	want := []WorkflowListing{
		{Revision: before, Files: []TreeFile{{Blob: raw.BlobSHA([]byte(ci)), Path: ".github/workflows/ci.yaml"},
			{Blob: raw.BlobSHA([]byte(dequeued)), Path: ".github/workflows/dequeued.yaml"}}},
		{Revision: after, Files: []TreeFile{{Blob: raw.BlobSHA([]byte(ci)), Path: ".github/workflows/ci.yaml"},
			{Blob: raw.BlobSHA([]byte(removed)), Path: ".github/workflows/merge-group-removed.yaml"}}},
	}
	slices.SortFunc(want, func(a, b WorkflowListing) int { return strings.Compare(a.Revision, b.Revision) })
	if !reflect.DeepEqual(facts.WorkflowListings, want) {
		t.Fatalf("workflow listings\n  %+v\nwant\n  %+v", facts.WorkflowListings, want)
	}
	if facts.Provenance[2].Status == Exact {
		t.Fatal("a run whose head the clone lacks was proven")
	}
	for _, listing := range facts.WorkflowListings {
		if err := listing.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	if digest, err := facts.Digest(); err != nil || digest != facts.WorkflowInputDigest {
		t.Fatalf("the facts' digest does not cover their listings: %s, %v", digest, err)
	}
	if files, held, err := s.git.ListTree(lacked, WorkflowsDir); err != nil || held || files != nil {
		t.Fatalf("a commit the clone lacks listed %v, %t, %v", files, held, err)
	}

	// A listing whose file is not directly in the directory, out of order, or of an unread
	// revision that holds files, is refused.
	reversed := slices.Clone(want[0].Files)
	slices.Reverse(reversed)
	for name, listing := range map[string]WorkflowListing{
		"a nested file":         {Revision: after, Files: []TreeFile{{Blob: raw.BlobSHA([]byte(ci)), Path: ".github/workflows/nested/ci.yaml"}}},
		"files out of order":    {Revision: after, Files: reversed},
		"an unread with files":  {Revision: after, Files: want[0].Files, Unavailable: "the clone holds no " + after},
		"no whole revision":     {Revision: "main", Files: []TreeFile{}},
		"a file of no blob id":  {Revision: after, Files: []TreeFile{{Blob: "", Path: ".github/workflows/ci.yaml"}}},
		"a file of no workflow": {Revision: after, Files: []TreeFile{{Blob: raw.BlobSHA([]byte(ci)), Path: "README.md"}}},
	} {
		if err := listing.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
