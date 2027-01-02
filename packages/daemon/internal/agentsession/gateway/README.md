# Harness gateway connections

Use several Agent Client Protocol (ACP) connections when one client follows many busy sessions. Sessions on one connection share its writer. A client that stops reading can delay every session on that connection, but does not block writers for other connections.

The gateway sends the first live text without a batching delay and joins short bursts of later text without changing their order. Pending live updates share a 16 MiB accounting budget across the connection, including their text and bookkeeping. The gateway logs the reason and closes the connection if the next update would exceed that budget. This is a limit on pending live updates, not on the process's resident memory or on durable history.

While the model writes a tool call's arguments, the gateway sends snapshots of them as `tool_call_update` notifications with the call's `toolCallId`, its tool's `name`, `title` and `kind`, and `rawInput`: the whole arguments so far, as JSON. These come before the call's committed `tool_call`, which can arrive with no snapshot before it. Each snapshot replaces the one before; a slow connection can skip some, and the committed `tool_call` carries the final arguments. An attempt that fails part way can leave snapshots of a call that never commits. Snapshots are live only: the log does not hold them, so `session/load` and the history never replay them. The notification's `_meta` names the turn and step, as it does for live text.

After a disconnect, reconnect and read the durable history after the last sequence applied by the client. The log holds committed changes even if the client did not receive their live notifications. Do not treat text seen only in a live delta as a committed reply.
