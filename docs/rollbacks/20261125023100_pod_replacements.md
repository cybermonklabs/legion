20261125023100_pod_replacements adds `pod_replacements`, empty, the record of a pod replacement that may take a disk until the architect's `workspace-taken` notice is queued, and touches none of the six, so the block holds over it.
A rollback past it runs the header's way back using the [rollback order](README.md#rollback-order), which drops the table and deletes its version row ([Rolling back the release that keeps no saved workspace](20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace)).

A rollback of a store that #5285's release migrated also takes the applicable message-wake-pacing, pod-replacements, told-pod and failed-look-backoff ways back.
The pod-replacements and told-pod ways back delete their version rows, as [the saved-workspace section](20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace) describes.
