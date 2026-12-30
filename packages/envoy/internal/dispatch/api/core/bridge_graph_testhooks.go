//go:build testhooks

package core

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var GraphTextModeForTest = GraphTextMode

const NoCheckReasonForTest = NoCheckReason

var NodeGoneForTest = NodeGone

var PlanFoundReferencesForTest = PlanFoundReferences

const ReferencesSinceWaitForTest = ReferencesSinceWait
