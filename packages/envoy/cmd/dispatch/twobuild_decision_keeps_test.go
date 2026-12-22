//go:build twobuild

// The decision Keep half of the two-build suite: a person's Keep of an agent's decision whose
// words hold U+FEFF, made on one build at the text sum that build served, and what the other
// build reads of it, on the database both share (twobuild_harness_test.go holds the harness both
// builds start with).

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// keepsSession is the session the shared agent bearer writes this file's documents as: the author
// of every decision the row keeps, so each decision waits for a person's review.
const keepsSession = "ses_two_builds_decision_keeps"

// leadingMarkReferenceRenderer is the first renderer version that writes a U+FEFF at a rendering's
// first byte as the reference `&#xFEFF;` (pmdoc's RendererVersion history); a version before it,
// or a version no renderer stamped, writes the character itself.
const leadingMarkReferenceRenderer = 10

// keepsDocument is the document the row writes through each build, its decision ids opening with
// prefix. It opens with a paragraph whose first character is U+FEFF, written as the reference so
// that no build's upload drops it as a byte order mark, which a renderer writes at the rendering's
// first byte (the row's control). Then three decisions: m, whose words' content opens with U+FEFF;
// n, whose heading, paragraph and list item each open with it; and x, which holds none.
func keepsDocument(prefix string) string {
	return "&#xFEFF;An opening paragraph.\n\n" +
		":::decision{#" + prefix + "m}\n\ufeffWe use HTTP.\n:::\n\n" +
		":::decision{#" + prefix + "n}\n## \ufeffStore\n\n\ufeffPostgres.\n\n- \ufeffEvery service\n:::\n\n" +
		":::decision{#" + prefix + "x}\nWe use gRPC.\n:::\n"
}

// keepsEntry is what the row reads of one entry of GET /api/v1/issues/{key}/decisions.
type keepsEntry struct {
	Text          string  `json:"text"`
	TextSHA256    string  `json:"text_sha256"`
	KeptTextSum   *string `json:"kept_text_sum"`
	WaitingReview bool    `json:"waiting_review"`
	Document      *struct {
		ArtifactID string `json:"artifact_id"`
		BlockID    string `json:"block_id"`
	} `json:"document"`
}

// keepsEntries is the Decisions read of issue through p, each entry of a document's block by that
// block's id.
func keepsEntries(t *testing.T, p *dispatchProcess, issue string) map[string]keepsEntry {
	t.Helper()
	var read struct {
		Entries []keepsEntry `json:"entries"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/decisions", "", http.StatusOK), &read); err != nil {
		t.Fatalf("decode the Decisions read of %s: %v", issue, err)
	}
	byBlock := map[string]keepsEntry{}
	for _, entry := range read.Entries {
		if entry.Document != nil {
			byBlock[entry.Document.BlockID] = entry
		}
	}
	return byBlock
}

// keepsUpload uploads content as the issue's document name through p, as the agent's session, and
// answers the document's id.
func keepsUpload(t *testing.T, p *dispatchProcess, issue, name, content string) string {
	t.Helper()
	body := map[string]any{"name": name, "content": content, "actor": map[string]string{"kind": "session", "id": keepsSession}}
	answer := p.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", jsonBody(t, body), agentBearer())
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &created) != nil || created.Artifact.ID == "" {
		t.Fatalf("the agent's upload of %s: %s", name, answer)
	}
	return created.Artifact.ID
}

// keepAt posts the test login's Keep of block of document at sum through p.
func keepAt(t *testing.T, p *dispatchProcess, document, block, sum string) httpAnswer {
	t.Helper()
	return p.send(t, http.MethodPost, "/api/v1/artifacts/"+document+"/blocks/"+block+"/keep",
		jsonBody(t, map[string]string{"text_sha256": sum}), asUser(dispatchTestLogin))
}

// TestADecisionWhoseWordsHoldAByteOrderMarkKeptOnOneBuildReadsAsKeptOnTheOther proves that the
// previous build and this tree, serving one database, sum an agent's decision whose words hold
// U+FEFF alike, so a person's Keep made on either build reads as kept on the other. A Keep posts
// the text_sha256 the Decisions read served and the build that takes it compares that sum with
// its own (409 DECISION_CHANGED where they differ); a decision waits for review again where its
// kept_text_sum is not its sum as the reading build counts it. A decision's words are its block
// rendered alone (refs.DecisionWords), which opens with the block's own `:::decision` line, so the
// one renderer change between the builds - a U+FEFF at a rendering's first byte, written as
// `&#xFEFF;` from renderer 10 on - never reaches them.
//
// Through each build's process the agent uploads keepsDocument, the previous build's with the
// decisions pm, pn and px and this tree's with cm, cn and cx. Each document opens with a U+FEFF,
// which each build writes at its version's first byte in its own renderer's spelling: the
// control that the two renderers differ in this pair, read off the stamp the previous build gave
// its version (leadingMarkReferenceRenderer). A pair that spells it alike holds no such
// difference, which the row logs. Then:
//   - both builds read each decision with the same words and the same text_sha256, waiting for
//     review;
//   - a Keep of pm at px's sum is 409 on both builds, the control that the comparison refuses a
//     sum the decision does not hold;
//   - pm, cm, px and cx are each kept through the build that did not serve the sum the Keep
//     posts, as a page that read one process and whose Keep reaches the other, and pn and cn
//     through the build that served it, and both builds read every one of them kept, not waiting
//     for review, its kept_text_sum its sum.
//
// Negative control: were this tree to sum a decision's words with each U+FEFF written as
// `&#xFEFF;`, pm, pn, cm and cn would read with another text and sum on each build, the Keeps of
// pm and cm would be 409 on the build they reach, pn and cn would read as waiting for review on
// the build that did not take their Keep, and px and cx would still read alike and kept.
func TestADecisionWhoseWordsHoldAByteOrderMarkKeptOnOneBuildReadsAsKeptOnTheOther(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	manifest := readManifest(t, build.path("pmdoc", "schema", "blocks.json"))
	if versions, held := manifest.declared()["decision"]; !held {
		t.Skipf("the previous build (%s) reads block schema version %d, which declares no decision block", shortCommit(build.commit), manifest.Version)
	} else if _, creatableSince := versions.numbers(); creatableSince > manifest.Version {
		t.Skipf("the previous build (%s) reads block schema version %d, in which a writer creates no decision block", shortCommit(build.commit), manifest.Version)
	}
	builds := newTwoBuildsOf(t, build)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	ctx := context.Background()

	project := uniqueProjectKey(t, "KEEP")
	current.createProject(t, project, "Decision Keeps two builds read")
	created := current.send(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
		"project": project, "title": "Decisions two builds keep", "spec": "A spec.\n", "force": true,
		"actor": map[string]string{"kind": "session", "id": keepsSession},
	}), agentBearer())
	var issue struct {
		Key string `json:"key"`
	}
	if created.status != http.StatusCreated || json.Unmarshal(created.body, &issue) != nil || issue.Key == "" {
		t.Fatalf("the agent's create of the issue: %s", created)
	}
	previousDocument := keepsUpload(t, previous, issue.Key, "previous.md", keepsDocument("p"))
	currentDocument := keepsUpload(t, current, issue.Key, "current.md", keepsDocument("c"))
	waitForNoSettlementOwed(t, ctx, builds, previousDocument)
	waitForNoSettlementOwed(t, ctx, builds, currentDocument)

	// The control: each build writes the opening U+FEFF in its own renderer's spelling.
	newest := func(document string) (string, *int) {
		t.Helper()
		var markdown string
		var renderer *int
		if err := builds.database.Pool.QueryRow(ctx, `
			select markdown, renderer_version from artifact_versions where artifact_id = $1::uuid order by number desc limit 1
		`, document).Scan(&markdown, &renderer); err != nil {
			t.Fatalf("read the newest version of %s: %v", document, err)
		}
		return markdown, renderer
	}
	const opening = "An opening paragraph."
	currentText, _ := newest(currentDocument)
	if want := "&#xFEFF;" + opening; !strings.HasPrefix(currentText, want) {
		t.Fatalf("the %s's version of current.md opens %q, want %q: this tree writes a U+FEFF at a rendering's first byte as the reference", builds.currentName(), versionOpening(currentText), want)
	}
	previousText, previousRenderer := newest(previousDocument)
	switch {
	case previousRenderer == nil || *previousRenderer < leadingMarkReferenceRenderer:
		if want := "\ufeff" + opening; !strings.HasPrefix(previousText, want) {
			t.Fatalf("the %s's version of previous.md, stamped renderer %v, opens %q, want %q: a renderer before %d writes the character itself, so this pair holds no renderer difference to read decisions across",
				builds.previousName(), orNone(previousRenderer), versionOpening(previousText), want, leadingMarkReferenceRenderer)
		}
		t.Logf("the %s writes the opening U+FEFF as itself (renderer %v) and the %s as the reference: the two renderers differ in this pair",
			builds.previousName(), orNone(previousRenderer), builds.currentName())
	case !strings.HasPrefix(previousText, "&#xFEFF;"+opening):
		t.Fatalf("the %s's version of previous.md, stamped renderer %d, opens %q, want the reference its renderer writes", builds.previousName(), *previousRenderer, versionOpening(previousText))
	default:
		t.Logf("the %s (renderer %d) writes the opening U+FEFF as this tree does: this pair holds no renderer difference, and the row reads the Keep across two processes alone",
			builds.previousName(), *previousRenderer)
	}
	// Each stored version holds the decisions with their U+FEFF, so the row reads decisions whose
	// words hold the mark and not ones a write stripped of it.
	for _, stored := range []struct{ name, text string }{{"previous.md", previousText}, {"current.md", currentText}} {
		if !strings.Contains(stored.text, "\n\ufeffWe use HTTP.\n") || !strings.Contains(stored.text, "\n## \ufeffStore\n") {
			t.Fatalf("%s's newest version holds no decision whose words open with U+FEFF, so this row reads none:\n%q", stored.name, stored.text)
		}
	}

	blocks := []string{"pm", "pn", "px", "cm", "cn", "cx"}
	var onPrevious, onCurrent map[string]keepsEntry
	testwait.Until(t, "both builds' Decisions read to list every decision", func() (string, bool) {
		onPrevious, onCurrent = keepsEntries(t, previous, issue.Key), keepsEntries(t, current, issue.Key)
		listed := 0
		for _, block := range blocks {
			if _, a := onPrevious[block]; a {
				if _, b := onCurrent[block]; b {
					listed++
				}
			}
		}
		return fmt.Sprintf("%d of %d decisions listed by both builds", listed, len(blocks)), listed == len(blocks)
	})
	for _, block := range blocks {
		a, b := onPrevious[block], onCurrent[block]
		if a.Text != b.Text || a.TextSHA256 != b.TextSHA256 {
			t.Errorf("%s reads apart: the %s reads the words %q summed %s, the %s %q summed %s; want one text and one sum",
				block, builds.previousName(), a.Text, a.TextSHA256, builds.currentName(), b.Text, b.TextSHA256)
		}
		if !a.WaitingReview || !b.WaitingReview {
			t.Errorf("%s before any Keep waits for review on the %s %t and on the %s %t, want both", block, builds.previousName(), a.WaitingReview, builds.currentName(), b.WaitingReview)
		}
	}
	if t.Failed() {
		t.Logf("the two builds read the decisions apart; the row goes on to the Keeps, to show what a Keep across them answers")
	}

	// The control: a Keep at a sum the decision does not hold is refused, on each build.
	for _, side := range []*dispatchProcess{previous, current} {
		if answer := keepAt(t, side, previousDocument, "pm", onCurrent["px"].TextSHA256); answer.status != http.StatusConflict {
			t.Errorf("a Keep of pm at px's sum through the %s answered %s, want 409 DECISION_CHANGED", builds.buildName(side), answer)
		}
	}

	keeps := []struct {
		block, document string
		served, through *dispatchProcess
	}{
		{"pm", previousDocument, previous, current},
		{"cm", currentDocument, current, previous},
		{"pn", previousDocument, previous, previous},
		{"cn", currentDocument, current, current},
		{"px", previousDocument, previous, current},
		{"cx", currentDocument, current, previous},
	}
	for _, keep := range keeps {
		sum := onPrevious[keep.block].TextSHA256
		if keep.served == current {
			sum = onCurrent[keep.block].TextSHA256
		}
		if answer := keepAt(t, keep.through, keep.document, keep.block, sum); answer.status != http.StatusOK {
			t.Errorf("a Keep of %s at the sum the %s served, through the %s, answered %s, want 200",
				keep.block, builds.buildName(keep.served), builds.buildName(keep.through), answer)
		}
	}
	onPrevious, onCurrent = keepsEntries(t, previous, issue.Key), keepsEntries(t, current, issue.Key)
	for _, block := range blocks {
		for _, read := range []struct {
			name  string
			entry keepsEntry
		}{{builds.previousName(), onPrevious[block]}, {builds.currentName(), onCurrent[block]}} {
			if read.entry.WaitingReview || read.entry.KeptTextSum == nil || *read.entry.KeptTextSum != read.entry.TextSHA256 {
				t.Errorf("%s after its Keep reads on the %s waiting for review %t, kept_text_sum %s and text_sha256 %s: want it kept at its own sum",
					block, read.name, read.entry.WaitingReview, orNone(read.entry.KeptTextSum), read.entry.TextSHA256)
			}
		}
	}
}

// versionOpening is the first runes of markdown, for a failure that quotes how a version opens.
func versionOpening(markdown string) string {
	runes := []rune(markdown)
	return string(runes[:min(len(runes), 24)])
}

// orNone is *value as text, or "none" for nil.
func orNone[T any](value *T) string {
	if value == nil {
		return "none"
	}
	return fmt.Sprint(*value)
}
