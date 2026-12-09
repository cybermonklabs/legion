---
title: Dispatch web
parent: legion
depends_on: [dispatch-server, contracts]
paths: [packages/dispatch]
---
The page treats `503 BODY_TOO_SLOW` as a refusal that ends the write, not as an answer to retry under its key.
`pageRetriesUnderKey` in `@legion/contracts/dispatch-api-limits` defines this exception to the command's retry rule.
If no earlier attempt may have committed unseen, `refusedByDispatch` ends the write's optimistic hold without waiting for an event.
Such a refusal committed nothing and publishes no event, so a bulk snooze waits for no event from an ask refused this way.
If an earlier attempt may have committed unseen, the hold still waits for its event.
`503 BODY_STALLED` remains retryable under the write's key.
