package api

// 20261223045502 architect-recovery-notices: the daemon queues an architect-stalled notice for
// a root that has not reached its design gate, and a core-obligation-config notice for the owner
// of a step that cannot start because its model is not listed. An older daemon cannot decode these
// notice rows or a start naming recheckFailedLaunch. Before starting an older daemon, run
// store/architect_recheck_way_back.sql for its project to remove the incompatible rows.
// No request or response shape changes.
const architectRecoveryNoticesContract = 20261223045502

func init() {
	registerEntry(contractEntry{id: architectRecoveryNoticesContract, slug: "architect-recovery-notices"})
}
