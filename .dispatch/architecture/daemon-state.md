---
title: Coordinator state and issue record
parent: daemon
depends_on: [daemon-supervision, daemon-identity]
paths: [packages/daemon/internal/store, packages/daemon/internal/registry]
---

A queued outbox row's payload is JSON that the release before decodes strictly, so a migration that adds a key to a payload kind carries a way back that strips that key from the queued rows (`20261214070919_merge_forward_notice_conflict`, for the conflict a merge forward's checks-red notice carries).
