//go:build testhooks

package graph

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CommentEndsTheCutForTest = commentEndsTheCut

var DrawExcerptCommentsForTest = drawExcerptComments

func ExcerptDrawingCommentsForTest(v *excerptDrawing) int { return v.comments }

func ExcerptDrawingHiddenForTest(v *excerptDrawing) []int { return v.hidden }

func ExcerptDrawingHiddenOfForTest(v excerptDrawing) []int { return v.hidden }

func ExcerptDrawingMissesForTest(v *excerptDrawing) map[string]int { return v.misses }

type ExcerptWholeFieldsForTest struct {
	Cause string
	Sum   string
	Text  string
}

type ExcerptWholeForTest = excerptWhole

const GraphExcerptCommentEventForTest = graphExcerptCommentEvent

const GraphExcerptMissEventForTest = graphExcerptMissEvent

const GraphExcerptMissGoneForTest = graphExcerptMissGone

const GraphExcerptMissGuardForTest = graphExcerptMissGuard

const GraphExcerptMissNoProofForTest = graphExcerptMissNoProof

var LensAddressesForTest = lensAddresses

const LensChainDepthForTest = lensChainDepth

var LensChainQueryForTest = lensChainQuery

var LensFindingsQueryForTest = lensFindingsQuery

type LensKindsReadForTest = lensKindsRead

const LensReadBatchForTest = lensReadBatch

var LensRisksQueryForTest = lensRisksQuery

type LensRowForTest = lensRow

var LensWalkChainsForTest = (*lensWalk).chains

type LensWalkFieldsForTest struct {
	Ctx        context.Context
	Q          store.Queryer
	Rows       map[string]*lensRow
	Viewer     any
	Reader     []byte
	WholeChain bool
}

var LensWalkLoadForTest = (*lensWalk).load

var LensesByIDQueryForTest = lensesByIDQuery

var LogExcerptCommentsForTest = logExcerptComments

type MemberPanicFieldsForTest struct {
	Path  string
	Value any
}

type MemberPanicForTest = memberPanic

var MemberPanicHoldInForTest = (*memberPanic).holdIn

func MemberPanicPathForTest(v *memberPanic) string { return v.path }

func MemberPanicValueForTest(v *memberPanic) any { return v.value }

func NewExcerptWholeForTest(f ExcerptWholeFieldsForTest) *excerptWhole {
	return &excerptWhole{cause: f.Cause, sum: f.Sum, text: f.Text}
}

func NewLensWalkForTest(f LensWalkFieldsForTest) *lensWalk {
	return &lensWalk{ctx: f.Ctx, q: f.Q, rows: f.Rows, viewer: f.Viewer, reader: f.Reader, wholeChain: f.WholeChain}
}

func NewMemberPanicForTest(f MemberPanicFieldsForTest) *memberPanic {
	return &memberPanic{path: f.Path, value: f.Value}
}

var ReadLensesForTest = readLenses

const ReferenceReadsAtOnceForTest = referenceReadsAtOnce

type ReferenceReadsQueryForTest = referenceReadsQuery

type ReferencedByCountV2ForTest = referencedByCountV2

var ReferencesQueryForForTest = referencesQueryFor

func WalkedChainIdsForTest(v *walkedChain) []string { return v.ids }
