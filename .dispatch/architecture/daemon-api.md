---
title: Coordinator API and CLI
parent: daemon
depends_on: [daemon-state, daemon-supervision, daemon-identity, daemon-workflow, envoy]
paths: [packages/daemon/cmd/legion, packages/daemon/internal/api, packages/daemon/internal/config, packages/daemon/internal/daemon]
---

The read scheduler reads an issue in merging once after a push to its base or at the daemon's start (`classify.MergeStateReadOnce`), because a head in the merge queue answers `unknown` for as long as it is queued.
An `unknown` answer to that one read hands the head to its base's follow reads, whose waits double to ten minutes, so a conflict GitHub computes after it is still read and confirmed.
The notice executor keeps a merge forward's checks-red notice through every refusal of the listener while the conflict it tells is owed (`workflow.MergeConflictNoticeAt`), because in accepting before a later planner that notice alone tells the architect; it ends the notice unread once the conflict is no longer owed, and ends any other architect notice that the holder refuses or the grant denies.
