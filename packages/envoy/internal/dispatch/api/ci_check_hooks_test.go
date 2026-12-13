//go:build testhooks

package api

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// The repository every valid ci_repo of these tests names, as markdown writes it.
const ciRepoWidgets = `ci_repo="acme/widgets"`

// Repository applicability is independent of CI derivation; only the repository grammar
// can make ci_repo invalid.
const ciRepoRuleRepository = "ci_repo names one GitHub repository as owner/repo"

// ciRepoRefusal is the message a write is refused with when check id, carrying the ci_repo repo,
// breaks rule.
func ciRepoRefusal(id, repo, rule string) string {
	return "check " + id + ` (ci_repo "` + repo + `"): ` + rule
}

// ciRepoBreaks is invalid repository applicability, beside otherwise valid CI derivation.
var ciRepoBreaks = []struct {
	name       string
	repo       string
	markdown   string
	attributes map[string]any
	rule       string
}{
	{
		name:       "an owner alone",
		repo:       "acme",
		markdown:   ciCheckKept + ` ci_repo="acme"`,
		attributes: map[string]any{"negative_control": ciCheckNegativeControl, "ci_check": ciCheckRun, "ci_repo": "acme"},
		rule:       ciRepoRuleRepository,
	},
	{
		name:       "a path past the name",
		repo:       "acme/widgets/extra",
		markdown:   ciCheckKept + ` ci_repo="acme/widgets/extra"`,
		attributes: map[string]any{"negative_control": ciCheckNegativeControl, "ci_check": ciCheckRun, "ci_repo": "acme/widgets/extra"},
		rule:       ciRepoRuleRepository,
	},
	{
		name:       "a name of ..",
		repo:       "acme/..",
		markdown:   ciCheckKept + ` ci_repo="acme/.."`,
		attributes: map[string]any{"negative_control": ciCheckNegativeControl, "ci_check": ciCheckRun, "ci_repo": "acme/.."},
		rule:       ciRepoRuleRepository,
	},
}

// Each rule of ci_repo is refused on every route that writes a document, as each rule of a check
// CI proves is (TestEveryDocumentWriteRefusesACICheckThatBreaksARule): 400 INVALID_CI_CHECK
// naming the block, its ci_repo and the rule. Nothing of a refused write is stored, and a check
// whose ci_check and ci_repo keep every rule reads back under the real staged manifest.
// The next-release fixture permits native writer-rule inputs while ci_repo creation is staged.
func TestEveryDocumentWriteRefusesACIRepoThatBreaksARule(t *testing.T) {
	// Not parallel: the writer-rule fixture swaps the process-global schema manifest.
	handler, _, broken := newBrokenTestServer(t)
	issue := createInteractionIssue(t, handler, "CIP", "CI repositories", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckOrdinary))
	id := verification.Artifact.ID
	before := documentMarkdown(t, handler, id)

	restore := useTheNextReleasesManifest(t)
	for _, test := range ciRepoBreaks {
		t.Run(test.name, func(t *testing.T) {
			added := before + "\n" + ciCheckBlock("c2", test.markdown)
			want := ciRepoRefusal("c2", test.repo, test.rule)
			expectRefusal(t, "an issue whose spec holds it", createIssueRequest(t, handler, map[string]any{
				"project": "CIP", "title": "Refused", "spec": ciCheckBlock("c2", test.markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			expectRefusal(t, "a new document holding it", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "other.md", "content": ciCheckBlock("c2", test.markdown),
			}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			expectRefusal(t, "a replacement adding it", uploadVerification(t, handler, issue.Key, added),
				http.StatusBadRequest, "INVALID_CI_CHECK", want)
			expectRefusal(t, "an inserted block", applyOp(t, handler, id, map[string]any{
				"op": "insert", "after": "end", "markdown": ciCheckBlock("c2", test.markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			expectRefusal(t, "a retype setting its attributes", applyOp(t, handler, id, map[string]any{
				"op": "retype", "block": "c1", "type": "check", "attributes": test.attributes,
			}), http.StatusBadRequest, "INVALID_CI_CHECK", ciRepoRefusal("c1", test.repo, test.rule))
			broken.failNextLoad(id)
			expectRefusal(t, "a rebuild from markdown", dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
				map[string]any{"markdown": added}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			if after := documentMarkdown(t, handler, id); after != before {
				t.Fatalf("verification.md after refused writes = %q, want %q unchanged", after, before)
			}
		})
	}

	if response := applyOp(t, handler, id, map[string]any{
		"op": "insert", "after": "end", "markdown": ciCheckBlock("c2", ciCheckKept+" "+ciRepoWidgets),
	}); response.Code != http.StatusOK {
		t.Fatalf("insert a check whose ci_check and ci_repo keep every rule: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	restore()

	checks := servedCheckMembers(t, handler, issue.Key)
	requireCheckMember(t, checks, "c2", "ci_repo", `"acme/widgets"`)
	requireCheckMember(t, checks, "c2", "ci_check", `"`+ciCheckRun+`"`)
	requireCheckMember(t, checks, "c1", "ci_repo", "")
}

// Existing applicability survives edits beside the check and removal of CI derivation.
// The future-field seed is restored before this build's own reader and write-retention checks.
func TestThisBuildHoldsTheCIRepoRulesInADocumentThatHoldsOne(t *testing.T) {
	// Not parallel: seeding temporarily swaps the process-global schema manifest.
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "CIT", "Check repositories", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		"Intro.\n\n"+ciCheckBlock("c1", ciCheckKept))
	id := verification.Artifact.ID
	before := documentMarkdown(t, handler, id)
	withRepo := before + "\n" + ciCheckBlock("c2", ciCheckKept+" "+ciRepoWidgets)
	requireMarkdownRefused(t, uploadVerification(t, handler, issue.Key, withRepo),
		"a replacement adding ci_repo to a document that holds none",
		`this Dispatch build reads attribute "ci_repo" of typed block "check" but cannot write it yet`)
	if after := documentMarkdown(t, handler, id); after != before {
		t.Fatalf("verification.md after the refused replacement = %q, want %q unchanged", after, before)
	}
	seedRepositoryApplicability(t, func() {
		if response := uploadVerification(t, handler, issue.Key, withRepo); response.Code != http.StatusCreated {
			t.Fatalf("seed future ci_repo: status=%d body=%s, want 201", response.Code, response.Body.String())
		}
	})
	if response := applyOp(t, handler, id, map[string]any{"op": "replace", "find": "Intro.", "with": "Introduction."}); response.Code != http.StatusOK {
		t.Fatalf("edit beside scoped check: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := applyOp(t, handler, id, map[string]any{
		"op": "retype", "block": "c2", "type": "check",
		"attributes": map[string]any{"run": "Read the source head.", "negative_control": ciCheckNegativeControl, "ci_repo": "acme/widgets"},
	}); response.Code != http.StatusOK {
		t.Fatalf("remove CI derivation while retaining applicability: status=%d body=%s", response.Code, response.Body.String())
	}
	held := documentMarkdown(t, handler, id)
	if !strings.Contains(held, "Introduction.") {
		t.Fatalf("the unrelated edit was lost: %s", held)
	}
	requireCheckMember(t, servedCheckMembers(t, handler, issue.Key), "c2", "ci_repo", `"acme/widgets"`)
	requireCheckMember(t, servedCheckMembers(t, handler, issue.Key), "c2", "ci_check", "")
	expectRefusal(t, "a replacement making ci_repo no repository",
		uploadVerification(t, handler, issue.Key, strings.Replace(held, ciRepoWidgets, `ci_repo="acme"`, 1)),
		http.StatusBadRequest, "INVALID_CI_CHECK", ciRepoRefusal("c2", "acme", ciRepoRuleRepository))
	if after := documentMarkdown(t, handler, id); after != held {
		t.Fatalf("a refused write changed the document: %q, want %q", after, held)
	}
}

// Settlement validates repository scope independently: an ordinary check keeps its valid
// scope, a malformed repository is removed, and removing broken CI derivation leaves
// valid scope intact. A second settlement repairs nothing again.
func TestSettlementRefusesEachBrokenCIRepoABrowserPeerWrites(t *testing.T) {
	// Not parallel: browser-document seeding temporarily swaps the process-global schema manifest.
	documents, handler, _ := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "CIU", "CI repositories", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckOrdinary))
	id := verification.Artifact.ID
	want := []ciCheckRefusalEvent{
		{BlockID: "c2", Reason: ciRepoRuleRepository, BlockType: "check"},
		{BlockID: "c3", Reason: ciCheckBreaks[0].rule, BlockType: "check"},
	}
	settle := func(stage string) {
		t.Helper()
		if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
			t.Fatalf("%s: settle the issue's documents: %v", stage, err)
		}
	}
	assertSettled := func(stage string) {
		t.Helper()
		if got := ciCheckRefusalEvents(t, handler, issue.Key); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: block.invalid events = %+v, want %+v", stage, got, want)
		}
		checks := servedCheckMembers(t, handler, issue.Key)
		requireCheckMember(t, checks, "c2", "ci_repo", "")
		for _, blockID := range []string{"c1", "c3"} {
			requireCheckMember(t, checks, blockID, "ci_repo", `"acme/widgets"`)
		}
		requireCheckMember(t, checks, "c1", "ci_check", "")
		requireCheckMember(t, checks, "c2", "ci_check", `"`+ciCheckRun+`"`)
		requireCheckMember(t, checks, "c3", "ci_check", "")
		requireCheckMember(t, checks, "c4", "ci_check", `"`+ciCheckRun+`"`)
		requireCheckMember(t, checks, "c4", "ci_repo", `"acme/widgets"`)
		if text := documentMarkdown(t, handler, id); strings.Count(text, "ci_repo=") != 3 || strings.Count(text, "ci_check=") != 2 {
			t.Fatalf("%s: verification.md = %q, want c1, c3 and c4 scoped, and c2 and c4 CI-derived", stage, text)
		}
	}

	seedRepositoryApplicability(t, func() {
		writeBrowserDocument(t, documents, id, strings.Join([]string{
			ciCheckBlock("c1", ciCheckOrdinary+" "+ciRepoWidgets),
			ciCheckBlock("c2", ciCheckKept+` ci_repo="acme"`),
			ciCheckBlock("c3", ciCheckBreaks[0].markdown+" "+ciRepoWidgets),
			ciCheckBlock("c4", ciCheckKept+" "+ciRepoWidgets),
		}, "\n"))
	})
	settle("the browser's write")
	assertSettled("the browser's write settled")

	writeBrowserDocument(t, documents, id, documentMarkdown(t, handler, id)+"\nLater.\n")
	settle("an edit elsewhere")
	assertSettled("an edit elsewhere settled")
}
