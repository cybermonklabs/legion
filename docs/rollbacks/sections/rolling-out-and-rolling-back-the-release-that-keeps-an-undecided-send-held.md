# Rolling out and rolling back the release that keeps an undecided Send held

This release changes two parts that deploy apart.
Dispatch stores a session's held reports and the reason a session gives when it cannot tell whether it took a Send.
It also serves the two routes a plugin of this release uses to recover an accepted Send and to post its write receipt.
The worker image carries the Claude Code bridge (`legion claude-bridge`) and the claude-envoy plugin together, so a pod always runs a matching pair.

Deploy Dispatch first, then the Legion release whose worker image carries the bridge and the plugin.

- A plugin of this release answers a Send it cannot decide with an error reply that carries `reason: "transcript_unread"` (`messageReplyInput` in `packages/envoy/internal/dispatch/api/message_delivery.go`).
  A Dispatch of the release before ignores the member (`decodeJSON` in `packages/envoy/internal/dispatch/api/server.go`) and settles the attempt failed, the outcome it gave before this release, and its answer carries no `reply_reason`.
  The person then reads the Send as not delivered where this release would read "cannot tell yet".
  Nothing is handed over twice: the accept answer of either Dispatch reads a failed attempt answered, as does the recover answer of a Dispatch of this release, and a later write receipt still moves the attempt to sent.

- A plugin of this release recovers an accepted Send with `POST /api/v2/messages/{id}/deliveries/{attempt}/recover` and posts its write receipt with `POST /api/v2/messages/{id}/deliveries/{attempt}/write-receipts`.
  A Dispatch of the release before serves neither route, and answers each `404 NO_ROUTE`, as it answers every `/api/v2` path that no route serves (`writeNoRoute` in `packages/envoy/internal/dispatch/routes/router.go`).
  The plugin reads that answer as a plain refusal (`packages/envoy-client/src/dispatch-http.ts`), so these two calls do not get the rolling-release retry that a `/api/v1` route's `404 NOT_FOUND` gets.
  A recovery refused so keeps the Send's reservation, and the write receipt is posted again later.

- The bridge of this release reports held Sends to routes that a Dispatch of the release before does not serve.
  That Dispatch answers each report `404 NO_ROUTE`, the bridge logs the failed report, and the live view shows no held line.
  No delivery waits on a report.

With Dispatch first, every plugin and bridge of this release reaches a Dispatch that stores the reason and the reports and serves the recovery and the write receipt.
In the other order, the costs above last until Dispatch's deploy ends, and while Dispatch's own rolling deploy still serves the release before beside this one.

Roll back in the reverse order: the worker image first, then Dispatch.
A claude-envoy of the release before reads only the turn file's `handled`, `commands` and `rows`, so its next save drops `inbox_holds`, `take_pending` and `late_writes` (`packages/claude-envoy/src/user-turn-state.ts`).
After an upgrade back, the Sends those lists held are no longer waited on: a write receipt posts on its transcript row alone, as on a bridge that takes no receipts, so a Send the bridge later refuses or withdraws can still get one, and a Send answered "cannot tell yet" keeps that reply.
