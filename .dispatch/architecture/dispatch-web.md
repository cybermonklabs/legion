---
title: Dispatch web
parent: legion
depends_on: [dispatch-server, contracts]
paths: [packages/dispatch]
---

Writing boxes share the list-editing pipeline in `packages/dispatch/web/src/features/conversation/`.
The source reader owns container boundaries; the newline planner names an operation before the intent checker accepts any result.
Keeping that check outside the field components prevents a split or lift from bypassing item identity, list grouping or outside-block preservation.
