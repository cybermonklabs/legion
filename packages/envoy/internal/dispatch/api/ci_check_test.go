package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The check run every ci_check of these tests names, and the negative control a check CI proves
// names.
const (
	ciCheckRun             = "go-test"
	ciCheckNegativeControl = "Break the build and watch the run fail."
)

// ciCheckKept is the attributes of a check CI proves that keeps every rule while no result is
// recorded against it, and ciCheckOrdinary those of an ordinary check with the same negative
// control.
const (
	ciCheckKept     = `negative_control="` + ciCheckNegativeControl + `" ci_check="` + ciCheckRun + `"`
	ciCheckOrdinary = `negative_control="` + ciCheckNegativeControl + `"`
)

// ciCheckRecordedRule is the message of the rule a block holding a recorded result breaks.
const ciCheckRecordedRule = "this check already holds a recorded result, so it does not become CI's; write a new check block under a new id and delete this one"

// ciCheckBlock is check block id carrying attributes as markdown writes them.
func ciCheckBlock(id, attributes string) string {
	return ":::check{#" + id + " " + attributes + "}\nThe server builds at the head.\n:::\n"
}

// ciCheckRefusal is the message a write is refused with when check id breaks rule.
func ciCheckRefusal(id, rule string) string {
	return ciCheckRefusalOf(id, ciCheckRun, rule)
}

// ciCheckRefusalOf is the message a write is refused with when check id, carrying the ci_check
// value, breaks rule.
func ciCheckRefusalOf(id, value, rule string) string {
	return "check " + id + ` (ci_check "` + value + `"): ` + rule
}

// ciCheckSelfDependentRule is the message of the rule a ci_check naming merge-bot or merge-window
// breaks.
const ciCheckSelfDependentRule = "ci_check names merge-bot or merge-window, which proves no check: its run waits on the decision it would gate"

// ciCheckSelfDependentBreaks is a check whose ci_check names the merge bot's or the merge window's
// run and that keeps every other rule: its ci_check, and its attributes as markdown writes them and
// as a retype sets them.
var ciCheckSelfDependentBreaks = []struct {
	ciCheck    string
	markdown   string
	attributes map[string]any
}{
	{
		ciCheck:    contracts.MergeBotCheck,
		markdown:   `negative_control="` + ciCheckNegativeControl + `" ci_check="` + contracts.MergeBotCheck + `"`,
		attributes: map[string]any{"negative_control": ciCheckNegativeControl, "ci_check": contracts.MergeBotCheck},
	},
	{
		ciCheck:    contracts.MergeWindowCheck,
		markdown:   `negative_control="` + ciCheckNegativeControl + `" ci_check="` + contracts.MergeWindowCheck + `"`,
		attributes: map[string]any{"negative_control": ciCheckNegativeControl, "ci_check": contracts.MergeWindowCheck},
	},
}

// ciCheckBreaks is each rule a check carrying ci_check can break while no result is recorded
// against it: its attributes as markdown writes them and as a retype sets them, and the rule's
// message.
var ciCheckBreaks = []struct {
	name       string
	markdown   string
	attributes map[string]any
	rule       string
}{
	{
		name:       "a run",
		markdown:   `run="go test ./..." ` + ciCheckKept,
		attributes: map[string]any{"run": "go test ./...", "negative_control": ciCheckNegativeControl, "ci_check": ciCheckRun},
		rule:       "a check proved by CI carries no run",
	},
	{
		name:       "a when of after_merge",
		markdown:   `when="after_merge" ` + ciCheckKept,
		attributes: map[string]any{"when": "after_merge", "negative_control": ciCheckNegativeControl, "ci_check": ciCheckRun},
		rule:       "ci_check takes when of before_merge",
	},
	{
		name:       "no negative control",
		markdown:   `ci_check="` + ciCheckRun + `"`,
		attributes: map[string]any{"ci_check": ciCheckRun},
		rule:       "a check proved by CI names its negative control",
	},
}

// uploadVerification uploads content as the issue's verification.md, naming the token of the
// version it replaces where the issue already holds one, as every replacement does.
func uploadVerification(t *testing.T, handler http.Handler, issueKey, content string) *httptest.ResponseRecorder {
	t.Helper()
	artifacts := "/api/v1/issues/" + issueKey + "/artifacts"
	return dispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": "verification.md", "content": content,
		"precondition": uploadBaseNamed(t, handler, artifacts, "verification.md"),
	}, "alice")
}

// applyOp edits the document with one operation.
func applyOp(t *testing.T, handler http.Handler, artifactID string, op map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return editDocument(t, handler, artifactID, map[string]any{"ops": []map[string]any{op}})
}

// Each rule a check carrying ci_check keeps is refused on every route that writes a document, 400
// INVALID_CI_CHECK naming the block and the rule, never INVALID_OP on the edit route: an issue
// whose spec holds it, a new document, a replacement, an inserted block, a retype setting its
// attributes and a rebuild from markdown. A ci_check naming merge-bot or merge-window is refused
// the same way. Nothing of a refused write is stored, and a check that keeps every rule is written
// and reads back with its ci_check.
func TestEveryDocumentWriteRefusesACICheckThatBreaksARule(t *testing.T) {
	t.Parallel()
	handler, _, broken := newBrokenTestServer(t)
	issue := createInteractionIssue(t, handler, "CIC", "CI checks", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckOrdinary))
	id := verification.Artifact.ID
	before := documentMarkdown(t, handler, id)

	refusesEveryWrite := func(t *testing.T, markdown string, attributes map[string]any, refusal func(blockID string) string) {
		t.Helper()
		added := before + "\n" + ciCheckBlock("c2", markdown)
		want := refusal("c2")
		expectRefusal(t, "an issue whose spec holds it", createIssueRequest(t, handler, map[string]any{
			"project": "CIC", "title": "Refused", "spec": ciCheckBlock("c2", markdown),
		}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
		expectRefusal(t, "a new document holding it", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": "other.md", "content": ciCheckBlock("c2", markdown),
		}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
		expectRefusal(t, "a replacement adding it", uploadVerification(t, handler, issue.Key, added),
			http.StatusBadRequest, "INVALID_CI_CHECK", want)
		expectRefusal(t, "an inserted block", applyOp(t, handler, id, map[string]any{
			"op": "insert", "after": "end", "markdown": ciCheckBlock("c2", markdown),
		}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
		expectRefusal(t, "a retype setting its attributes", applyOp(t, handler, id, map[string]any{
			"op": "retype", "block": "c1", "type": "check", "attributes": attributes,
		}), http.StatusBadRequest, "INVALID_CI_CHECK", refusal("c1"))
		broken.failNextLoad(id)
		expectRefusal(t, "a rebuild from markdown", dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
			map[string]any{"markdown": added}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
		if after := documentMarkdown(t, handler, id); after != before {
			t.Fatalf("verification.md after refused writes = %q, want %q unchanged", after, before)
		}
	}
	for _, test := range ciCheckBreaks {
		t.Run(test.name, func(t *testing.T) {
			refusesEveryWrite(t, test.markdown, test.attributes, func(blockID string) string { return ciCheckRefusal(blockID, test.rule) })
		})
	}
	for _, test := range ciCheckSelfDependentBreaks {
		t.Run("a ci_check of "+test.ciCheck, func(t *testing.T) {
			refusesEveryWrite(t, test.markdown, test.attributes, func(blockID string) string {
				return ciCheckRefusalOf(blockID, test.ciCheck, ciCheckSelfDependentRule)
			})
		})
	}

	if response := applyOp(t, handler, id, map[string]any{
		"op": "insert", "after": "end", "markdown": ciCheckBlock("c2", ciCheckKept),
	}); response.Code != http.StatusOK {
		t.Fatalf("insert a check that keeps every rule: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if check := checkOf(t, readResults(t, handler, issue.Key), "c2"); check.CICheck != ciCheckRun {
		t.Fatalf("the written check reads back %+v, want ci_check %q", check, ciCheckRun)
	}
}

// A check whose ci_check names ci-ok, the verdict over every job of a run, is refused on every
// route that writes a document, 400 INVALID_CI_CHECK naming the block and the rule, and nothing of
// the refused write is stored: the same routes as TestEveryDocumentWriteRefusesACICheckThatBreaksARule.
func TestEveryDocumentWriteRefusesACICheckNamingCIOK(t *testing.T) {
	t.Parallel()
	handler, _, broken := newBrokenTestServer(t)
	issue := createInteractionIssue(t, handler, "CIOK", "CI checks naming ci-ok", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckOrdinary))
	id := verification.Artifact.ID
	before := documentMarkdown(t, handler, id)
	const rule = "ci_check names the job that runs the check, never ci-ok, which judges every job of a run and passes on a run that tested nothing"
	for _, ciOK := range []string{"ci-ok", "ci-ok (dispatch)"} {
		t.Run(ciOK, func(t *testing.T) {
			markdown := `negative_control="` + ciCheckNegativeControl + `" ci_check="` + ciOK + `"`
			added := before + "\n" + ciCheckBlock("c2", markdown)
			refusal := func(block string) string { return "check " + block + ` (ci_check "` + ciOK + `"): ` + rule }
			want := refusal("c2")
			expectRefusal(t, "an issue whose spec holds it", createIssueRequest(t, handler, map[string]any{
				"project": "CIOK", "title": "Refused", "spec": ciCheckBlock("c2", markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			expectRefusal(t, "a new document holding it", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "other.md", "content": ciCheckBlock("c2", markdown),
			}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			expectRefusal(t, "a replacement adding it", uploadVerification(t, handler, issue.Key, added),
				http.StatusBadRequest, "INVALID_CI_CHECK", want)
			expectRefusal(t, "an inserted block", applyOp(t, handler, id, map[string]any{
				"op": "insert", "after": "end", "markdown": ciCheckBlock("c2", markdown),
			}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			expectRefusal(t, "a retype setting its attributes", applyOp(t, handler, id, map[string]any{
				"op": "retype", "block": "c1", "type": "check",
				"attributes": map[string]any{"negative_control": ciCheckNegativeControl, "ci_check": ciOK},
			}), http.StatusBadRequest, "INVALID_CI_CHECK", refusal("c1"))
			broken.failNextLoad(id)
			expectRefusal(t, "a rebuild from markdown", dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
				map[string]any{"markdown": added}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
			if after := documentMarkdown(t, handler, id); after != before {
				t.Fatalf("verification.md after refused writes = %q, want %q unchanged", after, before)
			}
		})
	}
}

// A check holding a recorded result does not become CI's: giving it a ci_check is refused with the
// fourth rule through a replacement, a retype and a rebuild, and so is a new block written under
// its id once it is deleted, since the results still stand against that id. A ci_check on a fresh
// block id of the same document is written.
func TestACICheckOnACheckHoldingAResultIsRefused(t *testing.T) {
	t.Parallel()
	handler, _, broken := newBrokenTestServer(t)
	issue := createInteractionIssue(t, handler, "CIR", "CI checks", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckOrdinary))
	id := verification.Artifact.ID
	if recorded := recordResult(t, handler, issue.Key, resultBody("c1", "pass", headCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("record a result against c1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	before := documentMarkdown(t, handler, id)
	want := ciCheckRefusal("c1", ciCheckRecordedRule)

	expectRefusal(t, "a replacement giving it a ci_check", uploadVerification(t, handler, issue.Key, ciCheckBlock("c1", ciCheckKept)),
		http.StatusBadRequest, "INVALID_CI_CHECK", want)
	expectRefusal(t, "a retype giving it a ci_check", applyOp(t, handler, id, map[string]any{
		"op": "retype", "block": "c1", "type": "check",
		"attributes": map[string]any{"negative_control": ciCheckNegativeControl, "ci_check": ciCheckRun},
	}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
	broken.failNextLoad(id)
	expectRefusal(t, "a rebuild giving it a ci_check", dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
		map[string]any{"markdown": ciCheckBlock("c1", ciCheckKept)}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", want)
	if after := documentMarkdown(t, handler, id); after != before {
		t.Fatalf("verification.md after refused writes = %q, want %q unchanged", after, before)
	}

	if response := applyOp(t, handler, id, map[string]any{
		"op": "insert", "after": "end", "markdown": ciCheckBlock("c3", ciCheckKept),
	}); response.Code != http.StatusOK {
		t.Fatalf("a ci_check on a fresh block id: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if check := checkOf(t, readResults(t, handler, issue.Key), "c3"); check.CICheck != ciCheckRun || len(check.Results) != 0 {
		t.Fatalf("the fresh check reads %+v, want ci_check %q and no result", check, ciCheckRun)
	}

	if response := applyOp(t, handler, id, map[string]any{"op": "delete", "block": "c1"}); response.Code != http.StatusOK {
		t.Fatalf("delete c1: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	expectRefusal(t, "a new block under the old id", applyOp(t, handler, id, map[string]any{
		"op": "insert", "after": "end", "markdown": ciCheckBlock("c1", ciCheckKept),
	}), http.StatusBadRequest, "INVALID_CI_CHECK", want)
}

// A block another writer left breaking a rule - a browser's, which settlement repairs - refuses no
// write that leaves it as it is: an edit of another block and a replacement that carries it on
// unchanged are both written. A write that changes it is held to the rules.
func TestAnEditBesideABrokenCICheckIsNotRefused(t *testing.T) {
	t.Parallel()
	documents, handler, _ := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "CIB", "CI checks", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "Intro.\n\n"+ciCheckBlock("c1", ciCheckOrdinary))
	id := verification.Artifact.ID
	writeBrowserDocument(t, documents, id, "Intro.\n\n"+ciCheckBlock("c1", ciCheckBreaks[0].markdown))

	if response := applyOp(t, handler, id, map[string]any{"op": "replace", "find": "Intro.", "with": "Introduction."}); response.Code != http.StatusOK {
		t.Fatalf("an edit beside the broken check: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	current := documentMarkdown(t, handler, id)
	if !strings.Contains(current, `ci_check="`+ciCheckRun+`"`) || !strings.Contains(current, "Introduction.") {
		t.Fatalf("verification.md after the edit = %q, want the edit beside the broken check", current)
	}
	if response := uploadVerification(t, handler, issue.Key, strings.Replace(current, "Introduction.", "Intro again.", 1)); response.Code != http.StatusCreated {
		t.Fatalf("a replacement carrying the broken check on: status=%d body=%s, want 201", response.Code, response.Body.String())
	}

	// The control: a write that changes the broken block meets the rule it breaks.
	expectRefusal(t, "a retype changing the broken check's run", applyOp(t, handler, id, map[string]any{
		"op": "retype", "block": "c1", "type": "check",
		"attributes": map[string]any{"run": "go test ./internal/...", "negative_control": ciCheckNegativeControl, "ci_check": ciCheckRun},
	}), http.StatusBadRequest, "INVALID_CI_CHECK", ciCheckRefusal("c1", ciCheckBreaks[0].rule))
}

// A check carrying neither ci_check nor a run, one whose ci_check is blank, which names no
// check run, and one whose run and negative control carry spaces around them store and take a
// result as every check did before ci_check: the spaces the rules trim from what they read stay
// in what the results read shows (spec R7). None of them carries ci_repo, and the results read
// serves none for any of them.
func TestACheckWithNeitherCICheckNorRunStoresAsToday(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "CIN", "Ordinary checks", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#c1}\nThe server builds at the head.\n:::\n\n"+ciCheckBlock("c2", `run="go test ./..." ci_check=" "`)+"\n"+
			ciCheckBlock("c3", `run="  go test ./...  " negative_control=" Break it. "`))
	read := readResults(t, handler, issue.Key)
	if check := checkOf(t, read, "c1"); check.CICheck != "" || check.Run != "" || check.NegativeControl != "" || check.When != "before_merge" {
		t.Fatalf("the bare check reads %+v, want no ci_check, run or negative control, when before_merge", check)
	}
	if check := checkOf(t, read, "c2"); strings.TrimSpace(check.CICheck) != "" || check.Run != "go test ./..." {
		t.Fatalf("the check with a blank ci_check reads %+v, want its run and a blank ci_check", check)
	}
	if check := checkOf(t, read, "c3"); check.Run != "  go test ./...  " || check.NegativeControl != " Break it. " {
		t.Fatalf("the check with spaced attributes reads %+v, want its run and negative control as written", check)
	}
	served := servedCheckMembers(t, handler, issue.Key)
	for _, id := range []string{"c1", "c2", "c3"} {
		requireCheckMember(t, served, id, "ci_repo", "")
	}
	for _, id := range []string{"c1", "c2", "c3"} {
		if recorded := recordResult(t, handler, issue.Key, resultBody(id, "pass", headCommit, nil)); recorded.Code != http.StatusCreated {
			t.Fatalf("record a result against %s: status=%d body=%s, want 201", id, recorded.Code, recorded.Body.String())
		}
	}
}

// ciCheckRefusalEvent is one block.invalid event of an issue, the members a check's refusal fills
// in.
type ciCheckRefusalEvent struct {
	BlockID   string `json:"block_id"`
	Reason    string `json:"reason"`
	BlockType string `json:"block_type"`
}

// ciCheckRefusalEvents is every block.invalid event of the issue, oldest first.
func ciCheckRefusalEvents(t *testing.T, handler http.Handler, issueKey string) []ciCheckRefusalEvent {
	t.Helper()
	var found []ciCheckRefusalEvent
	for _, event := range issueEventsOfType(t, handler, issueKey, "block.invalid") {
		var payload ciCheckRefusalEvent
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode block.invalid payload %s: %v", event.Payload, err)
		}
		found = append(found, payload)
	}
	return found
}

// A browser peer's write is never refused, so the room's settlement refuses it: each check block
// the peer wrote with a ci_check that breaks a rule - a run, a when of after_merge, no negative
// control, a result already recorded against it, and a ci_check naming merge-bot or merge-window -
// reads back without its ci_check, and one block.invalid names the block, the rule and block_type
// check. A check keeping every rule keeps its ci_check. A second settlement, after the peer edits
// elsewhere, repairs nothing again.
func TestSettlementRefusesEachBrokenCICheckABrowserPeerWrites(t *testing.T) {
	t.Parallel()
	documents, handler, _ := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "CIS", "CI checks", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckOrdinary))
	id := verification.Artifact.ID
	if recorded := recordResult(t, handler, issue.Key, resultBody("c1", "pass", headCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("record a result against c1: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	written := []string{ciCheckBlock("c1", ciCheckKept)}
	want := []ciCheckRefusalEvent{{BlockID: "c1", Reason: ciCheckRecordedRule, BlockType: "check"}}
	for index, test := range ciCheckBreaks {
		blockID := "c" + string(rune('2'+index))
		written = append(written, ciCheckBlock(blockID, test.markdown))
		want = append(want, ciCheckRefusalEvent{BlockID: blockID, Reason: test.rule, BlockType: "check"})
	}
	for index, test := range ciCheckSelfDependentBreaks {
		blockID := "c" + string(rune('6'+index))
		written = append(written, ciCheckBlock(blockID, test.markdown))
		want = append(want, ciCheckRefusalEvent{BlockID: blockID, Reason: ciCheckSelfDependentRule, BlockType: "check"})
	}
	written = append(written, ciCheckBlock("c5", ciCheckKept))
	writeBrowserDocument(t, documents, id, strings.Join(written, "\n"))

	assertSettled := func(stage string) {
		t.Helper()
		if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
			t.Fatalf("%s: settle the issue's documents: %v", stage, err)
		}
		if got := ciCheckRefusalEvents(t, handler, issue.Key); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: block.invalid events = %+v, want %+v", stage, got, want)
		}
		read := readResults(t, handler, issue.Key)
		for _, blockID := range []string{"c1", "c2", "c3", "c4", "c6", "c7"} {
			if check := checkOf(t, read, blockID); check.CICheck != "" {
				t.Fatalf("%s: %s reads %+v, want it without its ci_check", stage, blockID, check)
			}
		}
		if check := checkOf(t, read, "c5"); check.CICheck != ciCheckRun {
			t.Fatalf("%s: c5 reads %+v, want its ci_check %q kept", stage, check, ciCheckRun)
		}
		if text := documentMarkdown(t, handler, id); strings.Count(text, "ci_check=") != 1 {
			t.Fatalf("%s: verification.md = %q, want c5's ci_check alone", stage, text)
		}
	}
	assertSettled("the browser's write settled")

	writeBrowserDocument(t, documents, id, documentMarkdown(t, handler, id)+"\nLater.\n")
	assertSettled("an edit elsewhere settled")
}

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
// whose ci_check and ci_repo keep every rule reads back under this build's own manifest.
func TestEveryDocumentWriteRefusesACIRepoThatBreaksARule(t *testing.T) {
	t.Parallel()
	handler, _, broken := newBrokenTestServer(t)
	issue := createInteractionIssue(t, handler, "CIP", "CI repositories", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckOrdinary))
	id := verification.Artifact.ID
	before := documentMarkdown(t, handler, id)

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

	checks := servedCheckMembers(t, handler, issue.Key)
	requireCheckMember(t, checks, "c2", "ci_repo", `"acme/widgets"`)
	requireCheckMember(t, checks, "c2", "ci_check", `"`+ciCheckRun+`"`)
	requireCheckMember(t, checks, "c1", "ci_repo", "")
}

// This build creates ci_repo in a document that holds none. The repository scope survives edits
// beside the check and removal of CI derivation, while a malformed repository stays refused.
func TestThisBuildHoldsTheCIRepoRulesInADocumentThatHoldsOne(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "CIT", "Check repositories", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		"Intro.\n\n"+ciCheckBlock("c1", ciCheckKept))
	id := verification.Artifact.ID
	before := documentMarkdown(t, handler, id)
	withRepo := before + "\n" + ciCheckBlock("c2", ciCheckKept+" "+ciRepoWidgets)
	if response := uploadVerification(t, handler, issue.Key, withRepo); response.Code != http.StatusCreated {
		t.Fatalf("this build adding ci_repo to a document that holds none: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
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
	t.Parallel()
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

	writeBrowserDocument(t, documents, id, strings.Join([]string{
		ciCheckBlock("c1", ciCheckOrdinary+" "+ciRepoWidgets),
		ciCheckBlock("c2", ciCheckKept+` ci_repo="acme"`),
		ciCheckBlock("c3", ciCheckBreaks[0].markdown+" "+ciRepoWidgets),
		ciCheckBlock("c4", ciCheckKept+" "+ciRepoWidgets),
	}, "\n"))
	settle("the browser's write")
	assertSettled("the browser's write settled")

	writeBrowserDocument(t, documents, id, documentMarkdown(t, handler, id)+"\nLater.\n")
	settle("an edit elsewhere")
	assertSettled("an edit elsewhere settled")
}

// Each selector combination a check proved by a Bazel target cannot carry is refused on every
// route that writes a document, 400 INVALID_CI_CHECK naming the block and the selector it reads,
// and the refused write leaves the document as it was. A check holding a recorded result does not
// become a target's through a replacement, a retype, a rebuild or a new block under its id, while
// the same selectors are written under a fresh id.
func TestEveryDocumentWriteRefusesABrokenTargetCheck(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest sets the process-wide permission to create staged elements.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	const target = `ci_target="//example:checks_test"`
	const kept = target + ` negative_control="Fail the target."`
	for _, row := range []struct {
		name, markdown, attribute, value string
		attributes                       map[string]any
	}{
		{"case without target", `ci_test="TestA/sub"`, "ci_test", "TestA/sub", map[string]any{"ci_test": "TestA/sub"}},
		{"configuration without target", `ci_config="race"`, "ci_config", "race", map[string]any{"ci_config": "race"}},
		{"job cannot carry configuration", ciCheckKept + ` ci_config="race"`, "ci_config", "race", map[string]any{"ci_check": ciCheckRun, "ci_config": "race", "negative_control": ciCheckNegativeControl}},
		{"target and job", kept + ` ci_check="go-test"`, "ci_target", "//example:checks_test", map[string]any{"ci_target": "//example:checks_test", "ci_check": "go-test", "negative_control": "Fail the target."}},
		{"target pattern", `ci_target="//example/..." negative_control="Fail."`, "ci_target", "//example/...", map[string]any{"ci_target": "//example/...", "negative_control": "Fail."}},
		{"target wildcard", `ci_target="//example:*" negative_control="Fail."`, "ci_target", "//example:*", map[string]any{"ci_target": "//example:*", "negative_control": "Fail."}},
		{"relative target", `ci_target=":checks_test" negative_control="Fail."`, "ci_target", ":checks_test", map[string]any{"ci_target": ":checks_test", "negative_control": "Fail."}},
		{"manual run", kept + ` run="bazel test //example:checks_test"`, "ci_target", "//example:checks_test", map[string]any{"ci_target": "//example:checks_test", "run": "bazel test //example:checks_test", "negative_control": "Fail the target."}},
		{"after merge", kept + ` when="after_merge"`, "ci_target", "//example:checks_test", map[string]any{"ci_target": "//example:checks_test", "when": "after_merge", "negative_control": "Fail the target."}},
		{"no negative control", target, "ci_target", "//example:checks_test", map[string]any{"ci_target": "//example:checks_test"}},
		{"common configuration alone", kept + ` ci_config="ci"`, "ci_config", "ci", map[string]any{"ci_target": "//example:checks_test", "ci_config": "ci", "negative_control": "Fail the target."}},
		{"configured manual run", kept + ` ci_config="race" run="bazel test"`, "ci_target", "//example:checks_test", map[string]any{"ci_target": "//example:checks_test", "ci_config": "race", "run": "bazel test", "negative_control": "Fail the target."}},
		{"configured after merge", kept + ` ci_config="race" when="after_merge"`, "ci_target", "//example:checks_test", map[string]any{"ci_target": "//example:checks_test", "ci_config": "race", "when": "after_merge", "negative_control": "Fail the target."}},
		{"configured no negative control", target + ` ci_config="race"`, "ci_target", "//example:checks_test", map[string]any{"ci_target": "//example:checks_test", "ci_config": "race"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, _, broken := newBrokenTestServer(t)
			issue := createInteractionIssue(t, handler, "TCW", "Target check write rules", "A spec\n")
			document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckOrdinary))
			id := document.Artifact.ID
			before := documentMarkdown(t, handler, id)
			added := before + "\n" + ciCheckBlock("c2", row.markdown)
			for _, route := range []struct {
				name string
				call func() *httptest.ResponseRecorder
			}{
				{"issue spec", func() *httptest.ResponseRecorder {
					return createIssueRequest(t, handler, map[string]any{"project": "TCW", "title": "Refused", "spec": ciCheckBlock("c2", row.markdown)})
				}},
				{"new document", func() *httptest.ResponseRecorder {
					return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "other.md", "content": ciCheckBlock("c2", row.markdown)}, "alice")
				}},
				{"replacement", func() *httptest.ResponseRecorder { return uploadVerification(t, handler, issue.Key, added) }},
				{"insert", func() *httptest.ResponseRecorder {
					return applyOp(t, handler, id, map[string]any{"op": "insert", "after": "end", "markdown": ciCheckBlock("c2", row.markdown)})
				}},
				{"rebuild", func() *httptest.ResponseRecorder {
					broken.failNextLoad(id)
					return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild", map[string]any{"markdown": added}, "alice")
				}},
			} {
				t.Run(route.name, func(t *testing.T) {
					expectRefusal(t, route.name, route.call(), http.StatusBadRequest, "INVALID_CI_CHECK", "c2", row.attribute, row.value)
				})
			}
			expectRefusal(t, "retype", applyOp(t, handler, id, map[string]any{
				"op": "retype", "block": "c1", "type": "check", "attributes": row.attributes,
			}), http.StatusBadRequest, "INVALID_CI_CHECK", "c1", row.attribute, row.value)
			if after := documentMarkdown(t, handler, id); after != before {
				t.Fatalf("refused write changed the document: %q, want %q", after, before)
			}
		})
	}
	t.Run("a recorded result cannot become target evidence", func(t *testing.T) {
		handler, _, broken := newBrokenTestServer(t)
		issue := createInteractionIssue(t, handler, "TCO", "Existing manual evidence", "A spec\n")
		document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckOrdinary))
		id := document.Artifact.ID
		if response := recordResult(t, handler, issue.Key, resultBody("c1", "pass", headCommit, nil)); response.Code != http.StatusCreated {
			t.Fatalf("record ordinary result: %d %s", response.Code, response.Body.String())
		}
		before := documentMarkdown(t, handler, id)
		identity := []string{"c1", "ci_target", "//example:checks_test"}
		expectRefusal(t, "replacement adopting a manual result", uploadVerification(t, handler, issue.Key, ciCheckBlock("c1", kept)), http.StatusBadRequest, "INVALID_CI_CHECK", identity...)
		expectRefusal(t, "retype adopting a manual result", applyOp(t, handler, id, map[string]any{"op": "retype", "block": "c1", "type": "check", "attributes": map[string]any{"ci_target": "//example:checks_test", "negative_control": "Fail the target."}}), http.StatusBadRequest, "INVALID_CI_CHECK", identity...)
		broken.failNextLoad(id)
		expectRefusal(t, "rebuild adopting a manual result", dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild", map[string]any{"markdown": ciCheckBlock("c1", kept)}, "alice"), http.StatusBadRequest, "INVALID_CI_CHECK", identity...)
		if after := documentMarkdown(t, handler, id); after != before {
			t.Fatalf("manual-evidence adoption changed the document: %q, want %q", after, before)
		}
		if response := applyOp(t, handler, id, map[string]any{"op": "insert", "after": "end", "markdown": ciCheckBlock("c3", kept)}); response.Code != http.StatusOK {
			t.Fatalf("the same selectors under a fresh block id: %d %s", response.Code, response.Body.String())
		}
		if check := checkOf(t, readResults(t, handler, issue.Key), "c3"); check.CITarget != "//example:checks_test" || len(check.Results) != 0 {
			t.Fatalf("the fresh target check reads %+v, want its target and no result", check)
		}
		if response := applyOp(t, handler, id, map[string]any{"op": "delete", "block": "c1"}); response.Code != http.StatusOK {
			t.Fatalf("delete recorded block: %d %s", response.Code, response.Body.String())
		}
		expectRefusal(t, "reusing the recorded block id", applyOp(t, handler, id, map[string]any{"op": "insert", "after": "end", "markdown": ciCheckBlock("c1", kept)}), http.StatusBadRequest, "INVALID_CI_CHECK", identity...)
	})
}

// A check's target selectors round trip as written through a retype, a replacement and a rebuild;
// each v1 and v2 manual-result route and dry run refuses the target check with 409
// CHECK_PROVED_BY_CI naming its Bazel target and stores no evidence, and a job-only check is still
// written beside it.
func TestTargetSelectorsRoundTripAndRefuseEveryManualResult(t *testing.T) {
	// Not parallel: pmdoc.CreateStagedForTest sets the process-wide permission to create staged elements.
	restore := pmdoc.CreateStagedForTest()
	defer restore()
	handler, database, broken := newBrokenTestServer(t)
	issue := createInteractionIssue(t, handler, "TCR", "Target selectors round trip", "A spec\n")
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "Intro.\n\n"+ciCheckBlock("target", ciCheckOrdinary))
	id := document.Artifact.ID
	attributes := map[string]any{"ci_target": "@@//example:checks_test", "ci_test": "TestA/sub", "ci_config": "race natslive", "negative_control": "Fail the target."}
	markdown := `ci_target="@@//example:checks_test" ci_test="TestA/sub" ci_config="race natslive" negative_control="Fail the target."`
	if response := applyOp(t, handler, id, map[string]any{"op": "retype", "block": "target", "type": "check", "attributes": attributes}); response.Code != http.StatusOK {
		t.Fatalf("valid retype: %d %s", response.Code, response.Body.String())
	}
	if response := uploadVerification(t, handler, issue.Key, "Intro.\n\n"+ciCheckBlock("target", markdown)); response.Code != http.StatusCreated {
		t.Fatalf("valid replacement: %d %s", response.Code, response.Body.String())
	}
	broken.failNextLoad(id)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild", map[string]any{"markdown": "Intro.\n\n" + ciCheckBlock("target", markdown)}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("valid rebuild: %d %s", response.Code, response.Body.String())
	}
	check := checkOf(t, readResults(t, handler, issue.Key), "target")
	if check.CITarget != "@@//example:checks_test" || check.CITest != "TestA/sub" || check.CIConfig != "race natslive" {
		t.Fatalf("selectors did not round trip as written: %+v", check)
	}
	for _, version := range []string{"v1", "v2"} {
		for _, suffix := range []string{"", "/dry-run"} {
			for _, role := range []string{"tester", "implementer"} {
				t.Run(version+suffix+"/"+role, func(t *testing.T) {
					response := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+issue.Key+"/results"+suffix, resultBody("target", "pass", headCommit, map[string]any{"role": role}), "alice")
					if code, text := refusalOf(t, response); response.Code != http.StatusConflict || code != "CHECK_PROVED_BY_CI" || !strings.Contains(text, `Bazel target "//example:checks_test"`) {
						t.Fatalf("manual result accepted: %d %s", response.Code, response.Body.String())
					}
				})
			}
		}
	}
	if check := checkOf(t, readResults(t, handler, issue.Key), "target"); len(check.Results) != 0 || resultEventsOn(t, database, issue.Key) != 0 {
		t.Fatalf("refused manual results left stored evidence: %+v", check.Results)
	}
	if response := applyOp(t, handler, id, map[string]any{"op": "insert", "after": "end", "markdown": ciCheckBlock("legacy", ciCheckKept)}); response.Code != http.StatusOK {
		t.Fatalf("legacy job-only check: %d %s", response.Code, response.Body.String())
	}
	if check := checkOf(t, readResults(t, handler, issue.Key), "legacy"); check.CICheck != ciCheckRun || check.CITarget != "" {
		t.Fatalf("job-only check changed: %+v", check)
	}
}
