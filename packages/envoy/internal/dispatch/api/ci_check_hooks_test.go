//go:build testhooks

package api

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// The rows of ci_check_test.go that write ci_repo, which only the next release's manifest creates:
// each swaps it in (useTheNextReleasesManifest, pmdoc.UseManifestForTest), which only the
// testhooks build declares.

// The repository every valid ci_repo of these tests names, as markdown writes it.
const ciRepoWidgets = `ci_repo="acme/widgets"`

// The two rules of ci_repo, each as a refusal and a block.invalid name it: a check carrying
// ci_repo carries ci_check, and its ci_repo is one GitHub repository.
const (
	ciRepoRuleCICheck    = "ci_repo names the repository whose CI runs ci_check, so a check carrying ci_repo carries ci_check"
	ciRepoRuleRepository = "ci_repo names one GitHub repository as owner/repo"
)

// ciRepoRefusal is the message a write is refused with when check id, carrying the ci_repo repo,
// breaks rule.
func ciRepoRefusal(id, repo, rule string) string {
	return "check " + id + ` (ci_repo "` + repo + `"): ` + rule
}

// ciRepoBreaks is each way a check carrying ci_repo breaks a rule of ci_repo: its ci_repo, its
// attributes as markdown writes them and as a retype sets them, and the rule's message. The first
// carries no ci_check; each other carries one that keeps every rule beside a ci_repo that is not
// one owner/repo.
var ciRepoBreaks = []struct {
	name       string
	repo       string
	markdown   string
	attributes map[string]any
	rule       string
}{
	{
		name:       "no ci_check",
		repo:       "acme/widgets",
		markdown:   ciCheckOrdinary + " " + ciRepoWidgets,
		attributes: map[string]any{"negative_control": ciCheckNegativeControl, "ci_repo": "acme/widgets"},
		rule:       ciRepoRuleCICheck,
	},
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
// whose ci_check and ci_repo keep every rule is written and reads back with its ci_repo as
// written. The writes run under the next release's manifest, which creates ci_repo, and the read
// after this build's own is put back, so the test holds both builds alike.
func TestEveryDocumentWriteRefusesACIRepoThatBreaksARule(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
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

// This build reads ci_repo and creates it only from the next version, so a write that puts one
// into a document that holds none is refused as markdown it cannot write yet, and nothing is
// stored. A document the next release's build wrote ci_repo into stays editable here: an edit
// elsewhere is written and the check keeps its ci_repo. This build holds the rules of ci_repo in
// such a document: a retype that takes the check's ci_check away and a replacement that makes its
// ci_repo no repository are each refused 400 INVALID_CI_CHECK naming the block and its ci_repo,
// and nothing of them is stored.
func TestThisBuildHoldsTheCIRepoRulesInADocumentThatHoldsOne(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "CIT", "CI repositories", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "Intro.\n\n"+ciCheckBlock("c1", ciCheckKept))
	id := verification.Artifact.ID
	before := documentMarkdown(t, handler, id)
	withRepo := before + "\n" + ciCheckBlock("c2", ciCheckKept+" "+ciRepoWidgets)

	requireMarkdownRefused(t, uploadVerification(t, handler, issue.Key, withRepo), "a replacement adding ci_repo to a document that holds none",
		`this Dispatch build reads attribute "ci_repo" of typed block "check" but cannot write it yet`)
	if after := documentMarkdown(t, handler, id); after != before {
		t.Fatalf("verification.md after the refused replacement = %q, want %q unchanged", after, before)
	}

	restore := useTheNextReleasesManifest(t)
	if response := uploadVerification(t, handler, issue.Key, withRepo); response.Code != http.StatusCreated {
		t.Fatalf("the next release's build adding ci_repo: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	restore()

	if response := applyOp(t, handler, id, map[string]any{"op": "replace", "find": "Intro.", "with": "Introduction."}); response.Code != http.StatusOK {
		t.Fatalf("an edit beside the check carrying ci_repo: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	held := documentMarkdown(t, handler, id)
	if !strings.Contains(held, "Introduction.") || !strings.Contains(held, ciRepoWidgets) {
		t.Fatalf("verification.md after the edit = %q, want the edit beside c2's ci_repo", held)
	}
	requireCheckMember(t, servedCheckMembers(t, handler, issue.Key), "c2", "ci_repo", `"acme/widgets"`)

	expectRefusal(t, "a retype taking the check's ci_check away", applyOp(t, handler, id, map[string]any{
		"op": "retype", "block": "c2", "type": "check",
		"attributes": map[string]any{"negative_control": ciCheckNegativeControl, "ci_repo": "acme/widgets"},
	}), http.StatusBadRequest, "INVALID_CI_CHECK", ciRepoRefusal("c2", "acme/widgets", ciRepoRuleCICheck))
	expectRefusal(t, "a replacement making ci_repo no repository",
		uploadVerification(t, handler, issue.Key, strings.Replace(held, ciRepoWidgets, `ci_repo="acme"`, 1)),
		http.StatusBadRequest, "INVALID_CI_CHECK", ciRepoRefusal("c2", "acme", ciRepoRuleRepository))
	if after := documentMarkdown(t, handler, id); after != held {
		t.Fatalf("verification.md after refused writes = %q, want %q unchanged", after, held)
	}
}

// A browser peer's write is never refused, so the room's settlement holds the checks it writes to
// the rules of ci_repo too: a check carrying ci_repo and no ci_check, and one whose ci_check keeps
// every rule beside a ci_repo that is no repository, each read back without their ci_repo, the
// second keeping its ci_check; a check whose ci_check breaks a rule loses its ci_repo with its
// ci_check, though that ci_repo names one repository. One block.invalid names each block, the
// rule it broke and block_type check. A check whose ci_check and ci_repo keep every rule keeps
// both. The peer writes under the next release's manifest, which creates ci_repo; the reads, and
// the second settlement after the peer edits elsewhere, run under this build's own, and that
// settlement repairs nothing again.
func TestSettlementRefusesEachBrokenCIRepoABrowserPeerWrites(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	documents, handler, _ := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "CIU", "CI repositories", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckOrdinary))
	id := verification.Artifact.ID
	want := []ciCheckRefusalEvent{
		{BlockID: "c1", Reason: ciRepoRuleCICheck, BlockType: "check"},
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
		for _, blockID := range []string{"c1", "c2", "c3"} {
			requireCheckMember(t, checks, blockID, "ci_repo", "")
		}
		requireCheckMember(t, checks, "c1", "ci_check", "")
		requireCheckMember(t, checks, "c2", "ci_check", `"`+ciCheckRun+`"`)
		requireCheckMember(t, checks, "c3", "ci_check", "")
		requireCheckMember(t, checks, "c4", "ci_check", `"`+ciCheckRun+`"`)
		requireCheckMember(t, checks, "c4", "ci_repo", `"acme/widgets"`)
		if text := documentMarkdown(t, handler, id); strings.Count(text, "ci_repo=") != 1 || strings.Count(text, "ci_check=") != 2 {
			t.Fatalf("%s: verification.md = %q, want c4's ci_repo alone, and the ci_check of c2 and c4", stage, text)
		}
	}

	restore := useTheNextReleasesManifest(t)
	writeBrowserDocument(t, documents, id, strings.Join([]string{
		ciCheckBlock("c1", ciCheckOrdinary+" "+ciRepoWidgets),
		ciCheckBlock("c2", ciCheckKept+` ci_repo="acme"`),
		ciCheckBlock("c3", ciCheckBreaks[0].markdown+" "+ciRepoWidgets),
		ciCheckBlock("c4", ciCheckKept+" "+ciRepoWidgets),
	}, "\n"))
	settle("the browser's write")
	restore()
	assertSettled("the browser's write settled")

	writeBrowserDocument(t, documents, id, documentMarkdown(t, handler, id)+"\nLater.\n")
	settle("an edit elsewhere")
	assertSettled("an edit elsewhere settled")
}
