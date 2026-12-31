//go:build testhooks

package apitest

// RoutedListTargets are the reads whose stages share a snapshot, of the first issue that RoutedIssueKey
// creates in a database.
var RoutedListTargets = []string{
	"/api/v1/inbox?project=TEST",
	"/api/v2/asks?project=TEST&state=open&include=thread",
	"/api/v2/issues/TEST-1/ask-threads?include=thread",
}
