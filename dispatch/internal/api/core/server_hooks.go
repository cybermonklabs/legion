package core

import "github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"

// ServerHooks is what a test runs, switches off and counts inside the server. A subject's hooks
// stand in a type of their own, beside its server state where it has one. Without the tag testhooks
// each of these types is empty.
type ServerHooks struct {
	wirekit.ListReadsTestHooks
	serverTestHooks
	documentsTestHooks
	fenceTestHooks
	issueListTestHooks
	issueMapsTestHooks
	issuesTestHooks
	prioritiesTestHooks
	questionsTestHooks
	readWorkersTestHooks
	resultsTestHooks
	searchTestHooks
	writesTestHooks
}
