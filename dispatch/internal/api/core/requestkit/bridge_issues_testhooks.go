//go:build testhooks

package requestkit

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ControllerRuleFaultsForTest = ControllerRuleFaults

const ConversationViewForTest = ConversationView
