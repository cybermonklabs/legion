package api

// 20261223045502 core-obligation-config-notice: the daemon queues a core-obligation-config notice
// for the owner of a step that cannot start because its model is not listed. An older daemon
// cannot decode that notice. Before starting an older daemon, run
// store/core_obligation_config_way_back.sql for its project to remove those rows.
// No request or response shape changes.
const coreObligationConfigNoticeContract = 20261223045502

func init() {
	registerEntry(contractEntry{id: coreObligationConfigNoticeContract, slug: "core-obligation-config-notice"})
}
