//go:build testhooks

package issues

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type DecisionDeciderForTest = decisionDecider

type DecisionEntryNodeForTest = decisionEntryNode
