package issues

const ChildStartWaitText = " For a Todo child in a listed Legion tree, include=legion also returns start_wait " +
	"alongside the issue's status. It names what keeps the child from starting, " +
	"even if the child or parent has no daemon record: daemon_not_configured, daemon_unreachable, dependency, " +
	"capacity (in the daemon's waiting line), approval (the design gate is closed), held, or awaiting_daemon " +
	"(no start or wait reported yet). start_hold_reason gives the daemon's reason when it reported a hold."
