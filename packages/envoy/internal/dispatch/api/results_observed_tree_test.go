package api

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A result's observed text is markdown, and the results read answers the tree a reader is shown
// of it as `observed_tree` under `Dispatch-Trees: 1`, as it answers a check's `text_tree`, so the
// page parses no result's text: the tree holds the text's words without its marks. A read without
// the header carries none. The result's write stores that tree, as every write of a stored text
// does, so the read copies the stored bytes rather than reading the markdown again. Both versions
// of the read answer it alike, each in its own envelope: GET /api/v1/issues/{key}/results, which
// the page reads, and GET /api/v2/issues/{key}/checks both read the checks through readIssueChecks.
func TestTheResultsReadCarriesEachResultsObservedTree(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "OBST", "Observed trees", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	const observed = "Ran `go test`: **pass**."
	recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit,
		map[string]any{"surface": "cli", "observed": observed}))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	if _, held := storedTreeOf(t, database, observed); !held {
		t.Errorf("the result's write stored no display tree of %q", observed)
	}

	for _, read := range []struct{ target, path string }{
		{"/api/v1/issues/" + issue.Key + "/results", "checks.0.results.0.observed_tree"},
		{"/api/v2/issues/" + issue.Key + "/checks", "items.0.results.0.observed_tree"},
	} {
		tree := treeAt(t, handler, read.target, read.path)
		if got, want := treeText(t, tree), "Ran go test: pass."; got != want {
			t.Errorf("GET %s: %s reads %q, want the observed text's words without its marks, %q",
				read.target, read.path, got, want)
		}
		for _, markup := range []string{"**", "`"} {
			if strings.Contains(string(tree), markup) {
				t.Errorf("GET %s: %s holds the markup %q:\n\t%s", read.target, read.path, markup, tree)
			}
		}
		requireAnsweredTree(t, treesRequest(t, handler, read.target, true), read.path, observed)
	}
}

// A derived result's observed text holds the run's output title and summary cut to
// ciObservedOutputRunes runes, so a display formula the cut leaves open, with no closing `$$`
// before the run's URL, is drawn as text by both versions of the read: on a build that creates
// math as on an ordinary one, the tree is the ordinary build's tree of the text, its `$$` and the
// URL after it text and no formula.
func TestADerivedResultsObservedTreeDrawsAFormulaItsCutLeavesOpenAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, _ bool) {
		handler, database, fake := resultsGitHubCheckRuns(t)
		issue := issueInRepository(t, handler, "OBCUT", "acme/widgets", "An open formula")
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
		writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
		run := completedRun(61, ciCheckRun, "success")
		run["output"] = map[string]any{"title": "Tests", "summary": "Ran the suite.\n\n$$\n" + strings.Repeat("x+", ciObservedOutputRunes) + "y\n$$\n"}
		fake.set(headCommit, run)

		results := checkOf(t, readResults(t, handler, issue.Key), "c1").Results
		runURL := ciRunURL(61)
		if len(results) != 1 || strings.Count(results[0].Observed, "$$") != 1 || !strings.HasSuffix(results[0].Observed, "\n"+runURL) {
			t.Fatalf("c1 holds %+v, want its derived result, whose observed text opens a formula its cut leaves open before the run's URL", results)
		}
		want := pmdoc.DisplayRenderingGrammar(false).DisplayJSON(results[0].Observed, pmdoc.DisplayLatest)
		for _, read := range []struct{ target, path string }{
			{"/api/v1/issues/" + issue.Key + "/results", "checks.0.results.0.observed_tree"},
			{"/api/v2/issues/" + issue.Key + "/checks", "items.0.results.0.observed_tree"},
		} {
			tree := treeAt(t, handler, read.target, read.path)
			if formulas := mathCutTreeSources(t, displaymodel.DisplayTree(tree)); len(formulas) != 0 {
				t.Errorf("GET %s: %s draws the formulas %q, want the formula its cut leaves open drawn as text", read.target, read.path, formulas)
			}
			if !bytes.Equal(sameShape(t, tree), sameShape(t, want)) {
				t.Errorf("GET %s: %s is\n\t%s\nwant the ordinary build's tree of the observed text\n\t%s", read.target, read.path, tree, want)
			}
			if text := treeText(t, tree); !strings.Contains(text, "$$") || !strings.HasSuffix(text, runURL) {
				t.Errorf("GET %s: %s holds the text %q, want the formula's `$$` and the run's URL after it as text", read.target, read.path, text)
			}
		}
	})
}
