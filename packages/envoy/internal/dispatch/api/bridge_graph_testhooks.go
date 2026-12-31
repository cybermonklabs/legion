//go:build testhooks

package api

import (
	"context"
	"net/http"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ClosureSettingsForTest = closureSettings

const CodeAskHoldsStateForTest = codeAskHoldsState

const CodeInvalidPointerForTest = codeInvalidPointer

const CodeNotProposedForTest = codeNotProposed

const CodeSettleNotPermittedForTest = codeSettleNotPermitted

const CodeStateNotWritableForTest = codeStateNotWritable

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

var IssueProposedQueryForTest = issueProposedQuery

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
	return &lensWalk{ctx: f.Ctx, q: f.Q, rows: f.Rows, viewer: f.Viewer, wholeChain: f.WholeChain}
}

func NewMemberPanicForTest(f MemberPanicFieldsForTest) *memberPanic {
	return &memberPanic{path: f.Path, value: f.Value}
}

func NewNodeSnapshotForTest(f NodeSnapshotFieldsForTest) *nodeSnapshot {
	return &nodeSnapshot{
		state: f.State, text: f.Text, underKind: f.UnderKind, underID: f.UnderID, place: f.Place, revision: f.Revision,
		author: f.Author, fields: f.Fields, serves: f.Serves, informedBy: f.InformedBy,
	}
}

var NoCheckGapForTest = noCheckGap

func NodeActForTest(was *NodeSnapshotFieldsForTest, now NodeSnapshotFieldsForTest, writer model.Actor) string {
	var before *nodeSnapshot
	if was != nil {
		before = NewNodeSnapshotForTest(*was)
	}
	return nodeAct(before, *NewNodeSnapshotForTest(now), writer)
}

type NodeSnapshotFieldsForTest struct {
	Author                                           model.Actor
	Fields                                           map[string]string
	Place, Revision, State, Text, UnderID, UnderKind string
	Serves, InformedBy                               []string
}

func QueueNodeStateChangedForTest(v *server, ctx context.Context, tx pgx.Tx, writer model.Actor, issue, kind, id, previous string) ([]model.Event, error) {
	return v.queueNodeStateChanged(ctx, tx, writer, issue, kind, id, previous)
}

var ReadLensesForTest = readLenses

const ReferenceReadsAtOnceForTest = referenceReadsAtOnce

type ReferenceReadsQueryForTest = referenceReadsQuery

type ReferencedByCountV2ForTest = referencedByCountV2

var ReferencesQueryForForTest = referencesQueryFor

var ServerActingReaderForTest = (*server).ActingReader

var ServerDocumentVersionAtForTest = (*server).DocumentVersionAt

var ServerInSettingsReadForTest = (*server).InSettingsRead

var ServerListReferenceReadsForTest = (*server).listReferenceReads

var ServerReferenceReadForTest = (*server).referenceRead

func ServerReferenceReadsForTest(v *server) **http.ServeMux { return &v.ReferenceReads }

var SetStatementBudgetForTest = setStatementBudget

func WalkedChainIdsForTest(v *walkedChain) []string { return v.ids }
