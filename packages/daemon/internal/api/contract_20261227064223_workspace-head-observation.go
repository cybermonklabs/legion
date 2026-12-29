package api

// 20261227064223 workspace-head-observation: A worker's registration may name workspaceHead, the HEAD of the issue's workspace it read before its first task action, and its completion may name startObservations, the task copies' HEADs `legion working-copy` kept in the claim's pane file; the daemon keeps, once, the first one on the open run's branch at or after the run began as that run's observed start.
const workspaceHeadObservationContract = 20261227064223

func init() {
	registerEntry(contractEntry{id: workspaceHeadObservationContract, slug: "workspace-head-observation"})
}
