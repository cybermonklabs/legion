package api

// The daemon no longer inspects worker sandboxes before release or replacement. It sends
// neither workspace-work nor read-unpushed, and launcher hello omits readsWorkspace.
// State and issue records omit podReleaseRecords, whose read and confirmation routes are gone,
// and the claim views' updateHead. Project release reports omit checkout fields and the asked roles,
// and normalize legacy deletion outcomes to deleted. A project release asks no role to push: it
// stops and deletes each pod once its roles are out of their turns and report no background work,
// or at its bound, so ready_for_update answers only a pod-update round; it reads an older plugin's
// head and ignores it. Release authorization and the pod-update round's push request are unchanged.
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
		acceptedByName: []AcceptedField{
			{Route: "POST /legion/v1/claims/ready-for-update", Field: "head", LeftAt: noSandboxCheckContract,
				Ignoring: "a plugin below this entry names the head of its issue branch at origin that it read with jj before answering; " +
					"the daemon stores and shows nothing of it"},
		},
	})
}
