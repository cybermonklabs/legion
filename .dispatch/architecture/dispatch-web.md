---
title: Dispatch web
parent: legion
depends_on: [dispatch-server, contracts]
paths: [packages/dispatch]
---

Conversation and the issue margin share the unfiltered non-ask comment activity pages owned by `features/conversation/conversation-comments.ts`.
The margin projects complete root and reply records as pages arrive, but reports completion only after a terminal page with no owner read error.
It never publishes that projection as the raw complete issue comment list, whose other consumers also need ask replies.
Issue ask activity comes from the ask list's `last_reply`; standalone-document comments keep their flat artifact query.
Issue-margin optimistic actions update and roll back the paged owner while preserving page metadata and corrected-post marks.
Stored comment pins outside the completed walk use separate bounded comment-detail reads only while Pinned is open, and foreign-issue results are not displayed.
Pinned shows pending and failed detail reads without claiming there are no pinned items; a missing or foreign comment is a definitive omission.
