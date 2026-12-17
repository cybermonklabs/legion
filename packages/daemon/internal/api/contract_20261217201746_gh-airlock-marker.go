package api

// 20261217201746 gh-airlock-marker: under runtime.kubernetes.agent_secrets.github_airlock, every
// hosts.yml of a pod role whose App the switch names a profile for carries, under github.com and
// after gh's own fields, a legion_airlock mapping of the broker profile and the targets of that
// owner's grant (ghconfig.RenderAirlock), from the role Secret's first write on; and each enrolled
// launch of such a role, never the controller's, is told LEGION_GH_AIRLOCK_DIR, the mirror in its
// own state volume where its keeper keeps those grants, which mainEnvironment owns. Without the
// switch neither appears, and the first refresh of a daemon started without it rewrites every
// hosts.yml without the mapping. A role's environment and its gh files are part of the daemon API
// contract (version.go), so this adds an entry although no HTTP request, answer or settings shape
// changes. gh and a worker image of an earlier release ignore the key and the variable, so a pod
// made by an earlier daemon or running an earlier image breaks under none of this, and
// DaemonAPIFloor does not move.
const ghAirlockMarkerContract = 20261217201746

func init() {
	registerEntry(contractEntry{id: ghAirlockMarkerContract, slug: "gh-airlock-marker"})
}
