package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestAChildsSpecViewCarriesNoCommentOnABlockMovedUnderTheRequirementAbove holds the read of the
// comments on the text of another issue's node (otherTextCommentsStatement) to that node's own
// text (R8): a block a move of the node route placed under the node (refs.PlacementStored), and a
// finding moved there, which holds no placement value, are no text of it. An issue born converted
// holds in its spec the requirement r1 and a paragraph, and a trade-off lens on r1 holds a finding;
// alice moves both under r1 through PATCH /api/v1/issues/{key}/nodes/{id}. A child born converted
// holds a check that serves r1, so its ?view=spec carries r1 as context. Alice
// comments on r1's text, on the moved paragraph's text through its document anchor, and on the
// moved finding's text through its node anchor, each on the issue above. The child's ?view=spec
// answers r1 as context of the issue above and the comment on its text under it, and neither the
// comment on the paragraph nor the one on the finding: the view returns neither of those nodes, and
// a comment on text comes only with the node it is on.
func TestAChildsSpecViewCarriesNoCommentOnABlockMovedUnderTheRequirementAbove(t *testing.T) {
	t.Parallel()
	rig := newMoveRig(t, "OTEXT")
	above := createDigestIssue(t, rig.handler, rig.database, "OTEXT", "The issue above whose requirement holds moved blocks",
		requirementMarkdown("r1", commentsOnTextAboveRequirement)+"\nThe board keeps a closed ask for a week.\n", false)
	aboveSpec := readDecisionDocument(t, rig.database, above.Key, "spec")
	requirement := aboveSpec.address("r1")
	paragraph, paragraphID := textBlockOf(t, rig.database, aboveSpec.id, "paragraph", "The board keeps a closed ask for a week.")
	lens := rig.tradeOffOn(t, above.Key, "r1", "the trade-off lens on r1", "The board drops an ask its asker closed.")
	if len(lens.Findings) != 1 {
		t.Fatalf("the trade-off lens on %s holds %d findings, want one", requirement, len(lens.Findings))
	}
	finding := lens.Findings[0]
	rig.quiet(t)
	rig.move(t, above.Key, paragraph, requirement, nil)
	rig.move(t, above.Key, finding.ID, requirement, nil)
	rig.quiet(t)
	for _, moved := range []string{paragraph, finding.ID} {
		if parent := rig.partOf(t, moved); parent != refs.BlockNodeKind+"/"+requirement {
			t.Fatalf("%s stands under %s once moved, want %s: this case proves nothing", moved, parent, requirement)
		}
	}
	if placement := moveValueOf(t, rig.database, refsKindOf(paragraph), storeIDOf(paragraph), refs.AttributePlacement); placement != refs.PlacementStored {
		t.Fatalf("the paragraph %s holds the placement %q once moved, want %q: this case proves nothing", paragraph, placement, refs.PlacementStored)
	}
	if placement := moveValueOf(t, rig.database, refsKindOf(finding.ID), storeIDOf(finding.ID), refs.AttributePlacement); placement != "" {
		t.Fatalf("the finding %s holds the placement %q once moved, want none: only the block index states a placement, of a block of a document's text", finding.ID, placement)
	}

	below := createDigestChild(t, rig.handler, rig.database, "OTEXT", "The child whose spec view carries the requirement above", commentsOnTextChildSpec+"\n", above.Key, false)
	uploadDocument(t, rig.handler, "/api/v1/issues/"+below.Key, "verification.md", checkServing("c1", "dispatch://"+above.Key+"/spec#b-r1"))
	onRequirement := commentOnText{name: "the person's comment on the text of the requirement above", on: requirement, quote: "oldest ask", person: true}
	onRequirement.id = createThreadComment(t, rig.handler, above.Key, map[string]any{
		"body": "Oldest by its first post?", "anchor": map[string]any{"artifact": aboveSpec.id, "block_id": "r1", "quote": onRequirement.quote},
	}, "alice").ID
	onParagraph := commentOnText{name: "the person's comment on the text of the paragraph moved under the requirement above", on: paragraph, quote: "for a week", person: true}
	onParagraph.id = createThreadComment(t, rig.handler, above.Key, map[string]any{
		"body": "Why a week?", "anchor": map[string]any{"artifact": aboveSpec.id, "block_id": paragraphID, "quote": onParagraph.quote},
	}, "alice").ID
	onFinding := commentOnText{name: "the person's comment on the text of the finding moved under the requirement above", on: finding.ID, quote: "its asker closed", person: true}
	onFinding.id = createThreadComment(t, rig.handler, above.Key, map[string]any{
		"body": "Closed by whom else?", "anchor": map[string]any{"node": finding.ID, "quote": onFinding.quote},
	}, "alice").ID

	answer, ok := commentsOnTextGet(t, rig.handler, below.Key, "?view=spec", "?view=spec of "+below.Key)
	if !ok {
		return
	}
	answer.requireComments(t, true, []string{requirement}, []commentOnText{onRequirement, onParagraph, onFinding}, "")
	answer.requireIssue(t, []commentOnText{onRequirement}, above.Key)
	answer.requireAbove(t, requirement, above.Key)
}
