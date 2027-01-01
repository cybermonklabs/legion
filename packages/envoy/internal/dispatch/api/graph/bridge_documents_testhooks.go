//go:build testhooks

package graph

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type GraphNodeReadForTest = GraphNodeRead

const TextRefusalMarkForTest = TextRefusalMark
