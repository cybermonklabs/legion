//go:build testhooks

package speckit

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AskReadersForTest = askReaders

var SpecFormAnswerForForTest = SpecFormAnswerFor

type SpecFormListForTest = SpecFormList

var SpecFormRefusalHeldToForTest = (*SpecFormRefusal).heldTo

var SpecFormResultSummaryForForTest = SpecFormResult.SummaryFor
