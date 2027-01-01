//go:build testhooks

package going

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BuildGoingCatalogueWithForTest = BuildGoingCatalogueWith

var BuildGoingCatalogueOfForTest = buildGoingCatalogueOf

var RequireAbsentReversalBodyForTest = requireAbsentReversalBody

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AgentListenerServeForTest = (*AgentListener).serve

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
