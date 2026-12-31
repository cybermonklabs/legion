# A pod no reader can read

That nothing in an issue's pod can read its workspace is no reason for the daemon to keep the pod.
It reads no workspace before an update round replaces a pod, or before it closes the pod of an issue that left the workflow.
So it records no read that found no reader, tells nobody of one, and asks no person to confirm that such a pod may go.
Work that only the pod's disk holds goes with the pod.
To keep that work, save it before the pod goes ([Carrying unpushed work out of an issue's pod](carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod)).

`legion project release` is the one operation that reads a pod's workspace before it deletes the pod ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)).
It reads through the shim of a running role other than the reviewer.
Where no such role runs, it reads through the pod's launcher (`PodWorkspaceWork`, `internal/runtime/sandbox/launcher.go`).

- **The launcher reads.**
  Its hello says `readsWorkspace`.
  A launcher that answers clean but does not affirm that it counted side heads is asked once more, for its all-head read.
  Where it cannot make that read, the read has failed.

- **The pod has no reader.**
  Each connected, ready launcher of the pod says nothing of reading a workspace (`runtime.ErrNoWorkspaceReader`).

- **The daemon cannot tell.**
  The pod has no connected, ready launcher, so the read has failed.

The release deletes the pod in each of these cases.
Its line for the pod says what the read found, or why there was none.

At its boot, the daemon ends each hold that an earlier release recorded for unpushed work, for a read that failed or for a pod with no reader.
It also deletes each `workspace-kept`, `workspace-taken` and `workspace-no-reader` notice that an earlier release queued and did not send (`RetireObsoleteWorkAtBoot`, `internal/store/retired_outbox.go`).
The routes that recorded a person's confirmation and read a pod's release records answer 404, and no issue carries `podReleaseRecords` (the daemon API contract entry `20261228072956_round-and-close-read-nothing`).
