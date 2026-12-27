# Rolling back the release that continues the roles of a pod the cluster ended

A deployment that lowered an issue request under this release puts that request back to its limit **before** it re-pins the earlier daemon image.
An earlier daemon annotates every issue pod `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` whatever its reservation ([Anatomy of a Sandbox pod](../../kubernetes/anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
So a deployment that re-pins the image first has its `Burstable` issue pods annotated again, and on GKE Autopilot each of them then takes a node of its own at the smaller request:
it would pay for a repack of the fleet and save nothing.
Raising each lowered request back to its limit first makes those pods `Guaranteed` again, which is the shape the earlier daemon's annotation was written for.
No update round opens for a changed request, so a running pod keeps the lowered one until it is next made ([The disk dies with its pod](../../kubernetes/the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
So put the request back, restart the daemon on it, and only then replace each issue pod that has the lowered request, in one of two ways, before you pin the earlier image.
The project's controller asks for the replacement with `replace_pod`, whose round asks each role to push first and keeps the pod while it holds unpushed work.
Or the roles push their work, and the issue moves to `backlog` and, once its old pod is gone, to `todo`.

An earlier daemon counts every pod end again as a stop of each role's process, as it did before this release.
One that reads what ended each watched pod still records that reading and writes its line ("What ended the pod" in [The disk dies with its pod](../../kubernetes/the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)); only a daemon from before that reading records none.
The uncharged continue keeps no column of its own in `claims`, so the rollback clears nothing of a claim's row.
