//go:build testhooks

package inbox

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type InboxScopeFiltersForTest = inboxScopeFilters

var MarkProjectsForTest = markProjects

type MarkStaleV2ForTest = markStaleV2

var ParseInboxScopeFiltersForTest = parseInboxScopeFilters

type UserStateForTest = userState
