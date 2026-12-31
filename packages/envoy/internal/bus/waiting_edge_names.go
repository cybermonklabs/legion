package bus

const (
	edgeWaitingPrefix = "envoy.waiting.edge."
	edgeWaitingSuffix = ".v1"
)

// EdgeWaitingSubjects holds the subject of each edge listener (EdgeWaitingSubject), where the listeners in the cluster take
// its requests. A grant alone does not decide who puts a message there: the server delivers a direct get's answer to
// whatever reply address the asker named, with no publish check on it. So a listener takes only a request whose reply
// address is one token under the asking machine's own prefix (EdgeWaitingMachineReplyPrefix), and answers on no other
// address: a reply address can also name a key of the waiting items (WaitingItemsBucket), where an answer would be stored.
const EdgeWaitingSubjects = edgeWaitingPrefix + "*" + edgeWaitingSuffix

// EdgeWaitingQueue shares the requests among the listeners in the cluster.
const EdgeWaitingQueue = "envoy-waiting-edge"

// EdgeWaitingReplyPrefix starts each reply subject of an edge listener, whose machine's token follows
// (EdgeWaitingMachineReplyPrefix). An answer there holds nothing of an item.
const EdgeWaitingReplyPrefix = "_INBOX_envoy._waiting_edge."

// EdgeWaitingSubject is where the edge listener of machineID asks. ListenerSpelling makes the id one token, so no grant
// built from it names another machine's subject.
func EdgeWaitingSubject(machineID string) string {
	return edgeWaitingPrefix + ListenerSpelling(machineID) + edgeWaitingSuffix
}

// EdgeWaitingMachineReplyPrefix starts the reply subjects of the edge listener of machineID, which its grant alone
// subscribes.
func EdgeWaitingMachineReplyPrefix(machineID string) string {
	return EdgeWaitingReplyPrefix + ListenerSpelling(machineID) + "."
}
