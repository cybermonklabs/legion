package api

// 20261229105047 root-stall-recovery-report: POST /legion/v1/claims/activity
// accepts an optional stallRecovery report from a held root architect.
// The daemon queues one operational alert for the launch and Bash call and
// leaves the usual activity record alone. Upgrade the daemon before the plug-in
// sends this field. An earlier daemon refuses the unknown field with HTTP 400.
const rootStallRecoveryReportContract = 20261229105047

func init() {
	registerEntry(contractEntry{id: rootStallRecoveryReportContract, slug: "root-stall-recovery-report"})
}
