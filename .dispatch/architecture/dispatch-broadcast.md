---
title: Multi-agent broadcast
parent: dispatch-api
depends_on: [contracts, dispatch-events, dispatch-model, dispatch-refs, dispatch-store]
paths: [packages/envoy/internal/dispatch/api/broadcasts.go, packages/envoy/internal/dispatch/store/migrations/0050_broadcasts.up.sql, packages/envoy/internal/dispatch/store/migrations/0052_broadcast_recipient_order.up.sql, packages/envoy/internal/dispatch/store/migrations/0055_broadcast_idempotency_keys.up.sql, packages/envoy/internal/dispatch/store/migrations/0141_drop_broadcast_idempotency_keys.up.sql, packages/dispatch/web/src/features/agents]
---
People can send one message to several sessions from the Agents page or the Inbox.
The two surfaces share `features/agents/BroadcastComposer.tsx`, which the Inbox's compose dialog draws for two or more recipients.
Without an issue, it sends `POST /api/v1/broadcasts`, which needs the `person` scope.
With an issue picked in the Inbox, it posts one comment with mentions instead; that write makes no broadcast.
Both modes allow references in the message box.
In a broadcast, those references do not add recipients.
`POST /api/v2/broadcasts` takes the same send, with the same scope, from the first `legion-envoy` release that carries pull request #4274.
`POST /api/v1/broadcasts` is deprecated from that release and answers the same until a deployment ends `/api/v1`.
A broadcast groups Dispatch's targeted messages: one `broadcasts` row and one issue-less message per recipient carrying its `broadcast_id`, written in one transaction.
Each message uses the ordinary delivery path after the request, so its attempts, retries and replies belong to that message alone.
A selected session that is not live or does not advertise the chosen mode is left out and named in the response, rather than switched to another mode.
`GET /api/v1/broadcasts/{id}` and `GET /api/v2/broadcasts/{id}` read each recipient's attempts and replies in the order the send named them.
An id that names no broadcast answers `404 BROADCAST_NOT_FOUND`.
`GET /api/v2/broadcasts` lists the broadcasts newest first in `{items, total, limit, offset}`.
A send may carry an `Idempotency-Key` header, and the dashboard sends one per composed send.
The keyed-write layer (`api/request_keys.go`, table `request_keys`) records the key per person with a digest of the request.
A repeat of the same send returns the broadcast it already made rather than reaching every agent twice (`replayBroadcast`, LEGION-446, INFRA-258).
The broadcast's old key table (`broadcast_idempotency_keys`, migration `0055`) is dropped by `0141_drop_broadcast_idempotency_keys`.

The dashboard's broadcast writes state their method to the write store.
The broadcast itself (`broadcast-queue.ts`, `enqueueBroadcast`) and each retry in another mode (`BroadcastPage.tsx` and `AgentsPage.tsx`) are `POST`s.
The store records each under its key, and a retry of a stopped write uses that key (`retryNote`, `keyed-write.ts`).
The Agents page's Clear is a `PUT` that needs no key: it makes the same change however often it is sent.
