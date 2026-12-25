# Releasing a pod nothing uses

The daemon ends no issue pod for idle time: the pod of an issue in the workflow stands from the issue's first role start until one of the ends in [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), whether or not a claim of the issue is live, and no timer reads how long it has been quiet.
No pass of the daemon reads how quiet a pod is, and the daemon records no hold of a pod it keeps.
The pod of a child that left the workflow goes with that child's own close, and no other pod is closed for the work it is not doing.
A `legion.yaml` that still sets `runtime.kubernetes.idle_release` loads with a warning that the setting changes nothing, and the daemon reads nothing from the block.

**The close of a left pod.**
When a child leaves the workflow, its close stops or closes its claims and deletes its Sandbox, which takes the pod and the disk.
Its running tree does not close that child a second time.
A pod built again for that child, which an operator's task or retry, or the controller's fresh session, can make after the close, stands until the child's next close fact.
That fact queues the close of the child's claims and the suspension of its issue together (`supervise:issue_close`, `issue_suspend`), the same durable suspend any issue takes when it leaves the workflow, so each role in the pod stops before the Sandbox goes with the pod and the disk.
No turn, delivery or background work of the child holds the pod for a later pass, because there is no later pass.
When a tree starts lingering, it keeps a verifying member's production-check worker and any agent doing that member's retro.
The member's last open check or retro queues teardown of its Sandbox when it ends and neither kind of work remains open.
The pod does not wait for the tree's linger to end or for an idle timer.

On an ephemeral disk nothing else is kept: `$TMPDIR`, every ignored file, every file jj does not snapshot, each role's home with its Oh My Pi state, a test Postgres and the workspace's CodeGraph index go with the pod, and a kept volume keeps those of them that are on it.
For a manual copy while a pod is still available, follow [Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod).
