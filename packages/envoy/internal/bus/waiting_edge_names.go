package bus

const (
	edgeWaitingPrefix = "envoy.waiting.edge."
	edgeWaitingSuffix = ".v1"
)

// EdgeWaitingSubjects holds the subject of each edge listener (EdgeWaitingSubject), where the listeners in the cluster take
// its requests.
const EdgeWaitingSubjects = edgeWaitingPrefix + "*" + edgeWaitingSuffix

// EdgeWaitingQueue shares the requests among the listeners in the cluster.
const EdgeWaitingQueue = "envoy-waiting-edge"

// EdgeWaitingReplyPrefix starts each reply subject of an edge listener, whose machine's token follows
// (EdgeWaitingMachineReplyPrefix). An answer there holds nothing of an item.
const EdgeWaitingReplyPrefix = "_INBOX_envoy._waiting_edge."

// EdgeWaitingSubject is where the edge listener of machineID asks, which its grant alone publishes. ListenerSpelling makes
// the id one token, so no id reaches another machine's subject.
func EdgeWaitingSubject(machineID string) string {
	return edgeWaitingPrefix + ListenerSpelling(machineID) + edgeWaitingSuffix
}

// EdgeWaitingMachineReplyPrefix starts the reply subjects of the edge listener of machineID, which its grant alone
// subscribes.
func EdgeWaitingMachineReplyPrefix(machineID string) string {
	return EdgeWaitingReplyPrefix + ListenerSpelling(machineID) + "."
}
