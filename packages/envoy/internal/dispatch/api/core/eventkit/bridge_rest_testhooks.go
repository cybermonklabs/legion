//go:build testhooks

package eventkit

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ChildEventIssueKeyPatternForTest = childEventIssueKeyPattern

var EventPageForTest = EventPage

var InboxCountRowWaitsOnForTest = InboxCountRow.WaitsOn

var ParseEventListOptionsForTest = ParseEventListOptions

var UnreadDirectRepliesCTEForTest = UnreadDirectRepliesCTE("")

var UnreadDirectRepliesCTEOfForTest = UnreadDirectRepliesCTE
