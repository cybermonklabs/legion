package api

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The input each Keep of this package consumed, which it records beside the decision_keeps row it
// writes, in the same transaction and after that row (store.KeepInput): the bytes the Keep's sum
// covers, the unprojected tree the Keep selected them from, a selector that repeats the selection
// in that tree, and their DecisionContentDigest. The input is the Keep's own read under the
// issue's owner lock, never the version its row names as changed_version, so a later release
// compares the Keep by the content it consumed.

// nodeKeepSelector repeats a node Keep's selection (decisionread.Input): the typed block BlockID
// of BlockType, read off ReadFrom at ReadVersion, and the version and time the walk attributed its
// words to, which the Keep's row records as its changed_version.
type nodeKeepSelector struct {
	Path           string                   `json:"path"`
	BlockID        string                   `json:"block_id"`
	BlockType      string                   `json:"block_type"`
	ReadFrom       decisionread.InputSource `json:"read_from"`
	ReadVersion    int                      `json:"read_version"`
	ChangedVersion int                      `json:"changed_version"`
	ChangedAt      *time.Time               `json:"changed_at,omitempty"`
}

// nodeKeepInput is the input a Keep of decision, an agent's decision node, consumed: consumed is
// what the Keep's read under the lock selected (readDecisionNodeInput), the block as it stands and
// its own words, the decision's Text. The block is its own source and the input DecisionContentDigest
// takes.
func nodeKeepInput(decision string, consumed decisionread.Input) (store.KeepInput, error) {
	if consumed.Block == nil {
		return store.KeepInput{}, fmt.Errorf("the Keep of decision %s read no block", decision)
	}
	return decisionread.NativeKeepInput(consumed.Words, decisionread.InputReader, consumed.Renderer, consumed.Block, consumed.Block,
		nodeKeepSelector{
			Path: "node", BlockID: decision, BlockType: consumed.Block.Type, ReadFrom: consumed.ReadFrom,
			ReadVersion: consumed.ReadVersion, ChangedVersion: consumed.ChangedVersion, ChangedAt: consumed.ChangedAt,
		})
}

// headingKeepSelector repeats a heading Keep's selection (docs.HeadingDecision) in the live tree
// its input's source holds: the section of HeadingBlockID is the tree's top-level blocks TopLevel
// (a half-open range), its text is the bytes Cut of the tree's rendering, cut at BlockIDs, and
// Footnotes are the labels of the definitions outside the section that the input digested with it
// (docs.HeadingDecision.KeepSection).
type headingKeepSelector struct {
	Path           string   `json:"path"`
	HeadingBlockID string   `json:"heading_block_id"`
	TopLevel       [2]int   `json:"top_level"`
	BlockIDs       []string `json:"block_ids"`
	Footnotes      []string `json:"footnotes"`
	Cut            [2]int   `json:"cut"`
}

// headingKeepInput is the input a Keep of the section heading blockID opens consumed, heading
// being the Keep's read of it under the lock: the section's text, the whole live tree as its
// source, and the section with the footnote definitions it calls as the input
// DecisionContentDigest takes.
func headingKeepInput(blockID string, heading docs.HeadingDecision) (store.KeepInput, error) {
	section, footnotes := heading.KeepSection()
	if footnotes == nil {
		footnotes = []string{}
	}
	return decisionread.NativeKeepInput(heading.Text, docs.HeadingInputReader, docs.HeadingInputRenderer(), heading.Tree, section,
		headingKeepSelector{
			Path: "heading", HeadingBlockID: blockID, TopLevel: heading.TopLevel, BlockIDs: heading.BlockIDs,
			Footnotes: footnotes, Cut: heading.Cut,
		})
}

// boundKeepInput is input bound to keep, the decision_keeps row its transaction writes.
func boundKeepInput(input store.KeepInput, keep model.DecisionKeep) store.KeepInput {
	input.ArtifactID, input.BlockID = keep.ArtifactID, keep.BlockID
	input.ChangedVersion, input.KeptBy, input.KeptAt, input.TextSHA256 = keep.ChangedVersion, keep.KeptBy, keep.KeptAt, keep.TextSHA256
	return input
}
