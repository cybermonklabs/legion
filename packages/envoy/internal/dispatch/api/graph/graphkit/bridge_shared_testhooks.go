//go:build testhooks

package graphkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var DecodeNodeAddressForTest = DecodeNodeAddress

type DefinitionAgentForTest = DefinitionAgent

const DefinitionAgentNoneForTest = DefinitionAgentNone

const DefinitionAgentWaitingForTest = DefinitionAgentWaiting

const DefinitionDefiningForTest = DefinitionDefining

type DefinitionReadForTest = DefinitionRead

const DuplicateNudgeScoreForTest = duplicateNudgeScore

const DuplicateRefuseScoreForTest = duplicateRefuseScore

func FootnoteParseOfForTest(ctx context.Context, markdown, artifactID string, ranged bool) footnoteParse {
	parse, err := footnoteParseOf(ctx, markdown, artifactID, ranged)
	if err != nil {
		panic(err)
	}
	return parse
}

var NestedBlocksForTest = nestedBlocks

type GraphExcerptReadForTest = GraphExcerptRead

var NearCopyCheckNotMadeForTest = nearCopyCheckNotMade

const NearCopyNotMadeBoundForTest = NearCopyNotMadeBound

const NearCopyRecordTimeoutForTest = NearCopyRecordTimeout

func NewStoredEndForTest(f core.StoredEndFieldsForTest) *StoredEnd {
	return &StoredEnd{Id: f.Id, Kind: f.Kind}
}

var NodeNotFoundForTest = NodeNotFound

const ReferenceTargetsMaxForTest = ReferenceTargetsMax

type StateTargetFieldsForTest struct {
	Address string
	End     StoredEnd
	Kind    string
}

func StoredEndIdForTest(v *StoredEnd) string { return v.Id }

func StoredEndKindForTest(v *StoredEnd) string { return v.Kind }

var StoredMarkdownForTest = storedMarkdown

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type LensKindSourceReadForTest = displaymodel.LensKindSourceRead
