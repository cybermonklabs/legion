//go:build testhooks

package graph

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerQuestionMapAADForTest = (*Server).questionMapAAD

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var PersonNodeTitleTreesForTest = PersonNodeTitleTrees

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
