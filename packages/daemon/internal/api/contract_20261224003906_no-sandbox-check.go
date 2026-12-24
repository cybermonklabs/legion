package api

// The daemon no longer inspects worker sandboxes before release or replacement. It sends
// neither workspace-work nor read-unpushed, and launcher hello omits readsWorkspace.
// State and issue records omit podReleaseRecords; its read and confirmation routes are
// gone. Project release reports omit checkout fields and normalize legacy deletion outcomes
// to deleted. Release and pod-update authorization and push requests are unchanged.
const noSandboxCheckContract = 20261224003906

func init() {
	registerEntry(contractEntry{
		id: noSandboxCheckContract, slug: "no-sandbox-check",
		removedRoutes: map[string]int{
			"POST /legion/v1/issues/pod-release-confirmation":          noSandboxCheckContract,
			"GET /legion/v1/issues/pod-release-records":                noSandboxCheckContract,
			"POST /legion/v1/operator/issues/pod-release-confirmation": noSandboxCheckContract,
			"GET /legion/v1/operator/issues/pod-release-records":       noSandboxCheckContract,
		},
	})
}
