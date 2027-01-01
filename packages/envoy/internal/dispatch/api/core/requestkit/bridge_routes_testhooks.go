//go:build testhooks

package requestkit

import (
	"io"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ApproveOnlyRefusalForForTest = ApproveOnlyRefusalFor

const AsOfCallerV2RowForTest = AsOfCallerV2Row

const AsOfMemberReadsRowForTest = AsOfMemberReadsRow

const AsOfMemberReadsV2RowForTest = AsOfMemberReadsV2Row

const AsOfUnsetForTest = AsOfUnset

type BoundaryMaskFieldsForTest struct {
	Boundary []byte
	W        io.Writer
}

var BoundaryMaskFlushForTest = (*boundaryMask).flush

var CallerKindNameForTest = CallerKindName

var CallerRuleAlternativeForTest = CallerRuleAlternative

const ContextEndLineForTest = contextEndLine

const KeyedLeaseRenewalForTest = keyedLeaseRenewal

var LinkSuccessorForTest = LinkSuccessor

var MaskedBoundaryForTest = maskedBoundary

func NewBoundaryMaskForTest(f BoundaryMaskFieldsForTest) *boundaryMask {
	return &boundaryMask{boundary: f.Boundary, w: f.W}
}

var PreparedKeyedRequestCloseForTest = (*PreparedKeyedRequest).Close

var ProvesControllerSessionForTest = ProvesControllerSession

var ReportMisnamedAbsentForTest = reportMisnamedAbsent

var RouteIndexV2EntriesForTest = RouteIndexV2Entries

type RouteIndexV2ForTest = RouteIndexV2

func RouteIndexV2PageForTest(v *RouteIndexV2) core.Page[core.RouteIndexV2Entry] { return v.Page }

var ServeAtCutForTest = ServeAtCut

var ShapelessRoutesForTest = ShapelessRoutes

var TagAnswersForTest = TagAnswers

var TakeFilePickerUploadForTest = TakeFilePickerUpload

var TakeSuccessorValuesForTest = TakeSuccessorValues
