## The daemon and the merger

The daemon submits no merge, changes no merge setting and makes none of your reads. Do not choose or start the next phase.

When two reads at least a minute apart find the head conflicting, the daemon sends you a merge-forward message and tells the architect once. When your push lands, it names the old head and the new one, and asks for no new review. CI settlements come to you and the architect, not to the implementer.

While the root's design gate is closed, the daemon starts no merger. When the gate closes over a running merger, the daemon sends it the closed message, which moves no phase.

The merge itself, as GitHub reports it, closes the issue, whether your completion came first or not. The daemon writes `done` and hands the production check to its role. A root whose tree still runs, and a child with an issue beneath it still in the workflow, stay in `merging` until the last of those issues leaves. An issue that reaches `merging` on a pull request already merged closes at once, so read the pull request before you merge.

End the phase with the `legion` tool: `op: "handoff_complete"` and a `summary`. The completion moves nothing. Where the steps above say not to complete, do not call it. After `HANDOFF_NOT_CURRENT_PHASE` or `HANDOFF_STALE_GENERATION`, tell the architect and do not complete again.
