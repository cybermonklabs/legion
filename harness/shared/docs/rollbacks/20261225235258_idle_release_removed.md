# Rolling back the release with no idle pod release

The migration's header holds its rollback SQL; this page holds the steps no migration file can.

1. Put `runtime.kubernetes.idle_release` back only if the earlier release should release idle pods again.
   This release only warns about the block, so a file that kept it needs no change.

2. Resume the project with the earlier daemon if it was paused for the move.
