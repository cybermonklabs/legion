# Rolling back the release with no idle pod release

The migration's header holds its rollback SQL; this page holds the steps no migration file can.

1. Take `start_paused` out of `legion.yaml` before an earlier daemon boots on it.
   The earlier release does not know the key and refuses the file.

2. Put `runtime.kubernetes.idle_release` back only if the earlier release should release idle pods again.
   This release only warns about the block, so a file that kept it needs no change.

3. Resume the project with the earlier daemon if it was paused for the move.
   The claims this release's pause stopped are suspended by the daemon, and the earlier release's own rules resume them.
