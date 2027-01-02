//go:build testhooks

package core

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CallerKindFactsBrowserLateOfForTest(v CallerKindFacts) bool { return v.BrowserLate }

var ProjectKeptIssueKeysForTest = ProjectKeptIssueKeys

var ServerLookUpPersonalTokenForTest = (*Server).lookUpPersonalToken

var ServerRecordSessionTokenForTest = (*Server).recordSessionToken

var ServerRecordNamedSessionForTest = (*Server).recordNamedSession

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
