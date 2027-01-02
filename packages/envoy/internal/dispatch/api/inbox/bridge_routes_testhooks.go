//go:build testhooks

package inbox

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type InboxScopeFiltersForTest = markops.InboxScopeFilters

var MarkProjectsForTest = markProjects

type MarkStaleV2ForTest = markops.MarkStaleV2

var ParseInboxScopeFiltersForTest = parseInboxScopeFilters

type UserStateForTest = userState
