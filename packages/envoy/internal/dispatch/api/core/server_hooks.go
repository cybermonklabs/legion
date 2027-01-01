package core

// ServerHooks is what a test runs, switches off and counts inside the server. A subject's hooks
// stand beside its server state, in a type of their own. Without the tag testhooks each of these
// types is empty.
type ServerHooks struct {
	serverTestHooks
	deliveryTestHooks
	documentsTestHooks
	fenceTestHooks
	issueListTestHooks
	issueMapsTestHooks
	prioritiesTestHooks
	questionsTestHooks
	resultsTestHooks
	searchTestHooks
	writesTestHooks
}
