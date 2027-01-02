//go:build testhooks

package requestkit

import "io"

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ApproveOnlyRefusalForForTest = ApproveOnlyRefusalFor

const AsOfCallerV2RowForTest = AsOfCallerV2Row

const AsOfMemberReadsRowForTest = AsOfMemberReadsRow

const AsOfMemberReadsV2RowForTest = AsOfMemberReadsV2Row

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
	return newBoundaryMask(f.W, string(f.Boundary))
}

var PreparedKeyedRequestCloseForTest = (*PreparedKeyedRequest).Close

var ProvesControllerSessionForTest = ProvesControllerSession

var ReportMisnamedAbsentForTest = reportMisnamedAbsent

var RouteIndexV2EntriesForTest = RouteIndexV2Entries

var ServeAtCutForTest = ServeAtCut

var ShapelessRoutesForTest = ShapelessRoutes

var TagAnswersForTest = TagAnswers

var TakeFilePickerUploadForTest = TakeFilePickerUpload

var TakeSuccessorValuesForTest = TakeSuccessorValues
