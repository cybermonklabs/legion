# Rolling out and rolling back the release that keeps an undecided Send held

This release changes two parts that deploy apart.
Dispatch stores a session's held reports and the reason a session gives when it cannot tell whether it took a Send.
It also serves the three routes a plugin of this release uses to recover an accepted Send, to record a Send's handoff before the bridge writes it to Claude Code or before Oh My Pi or Codex takes it, and to post its write receipt.
The worker image carries the Claude Code bridge (`legion claude-bridge`) and the claude-envoy plugin together, so a pod always runs a matching pair.

Deploy Dispatch first, then the Legion release whose worker image carries the bridge and the plugin.

- A plugin of this release answers a Send it cannot decide with an error reply that carries `reason: "transcript_unread"` (`messageReplyInput` in `packages/envoy/internal/dispatch/api/message_delivery.go`).
  A Dispatch of the release before ignores the member (`decodeJSON` in `packages/envoy/internal/dispatch/api/server.go`) and settles the attempt failed, the outcome it gave before this release, and its answer carries no `reply_reason`.
  The person then reads the Send as not delivered where this release would read "cannot tell yet".
  Nothing is handed over twice: the accept answer of either Dispatch reads a failed attempt answered, as does the recover answer of a Dispatch of this release, and a later write receipt still moves the attempt to sent.

- A plugin of this release recovers an accepted Send with `POST /api/v2/messages/{id}/deliveries/{attempt}/recover`, records a Send's handoff with `POST /api/v2/messages/{id}/deliveries/{attempt}/handoffs`, and posts its write receipt with `POST /api/v2/messages/{id}/deliveries/{attempt}/write-receipts`.
  A Dispatch of the release before serves none of these routes, and answers each `404 NO_ROUTE`, as it answers every `/api/v2` path that no route serves (`writeNoRoute` in `packages/envoy/internal/dispatch/routes/router.go`).
  The plugin reads that answer as a plain refusal (`packages/envoy-client/src/dispatch-http.ts`), so these calls do not get the rolling-release retry that a `/api/v1` route's `404 NOT_FOUND` gets.
  A recovery refused so keeps the Send's reservation, and the write receipt is posted again later.

- In a pane whose bridge takes receipts, the bridge writes a person's Send that the plugin accepted to Claude Code only once the plugin acknowledges the bridge's handoff line of it, which the plugin does once Dispatch holds the Send's handoff record (`recordHandoff` in `packages/claude-envoy/src/user-turn-router.ts`).
  Where Dispatch's router refuses the record `404 NO_ROUTE`, the answer of a build that serves no handoff route, the plugin falls back: it acknowledges the line with no record, logs once that Dispatch has no route for a Send's handoff record, and for ten minutes after that answer acknowledges each later handoff line with no record and accepts each Send without asking Dispatch to hold its handoff pending; then it asks again with the next Send.
  So against a Dispatch of the release before, each Send and every line behind it is written to Claude Code once and in order, with no handoff record, as before this release, but for a Send that a Dispatch of this release accepted.
  The plugin saves such a Send in the turn file (`handoff_pending`) and reads a `404 NO_ROUTE` for its record as the answer of an older process of a rolling deploy: it asks for the record again, and that Send and every line behind it wait, as for any other refusal below.
  That wait lasts until Dispatch's router has answered handoff records `404 NO_ROUTE` for ten minutes, with no record taken and no Send answered with its handoff pending since, which is longer than a rolling deploy lasts.
  Then the plugin falls back for that Send too: it logs once that Dispatch has no route for a Send's handoff record, naming the Send, and the bridge writes it with no record.
  The plugin keeps the start of those ten minutes in memory, so a restarted plugin waits up to ten minutes again.
  A rollback of Dispatch meets this wait in either order, since a pod keeps the worker image it was launched with for its whole life ([Pinning a release that drops what a running pod still uses](../../kubernetes/pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)).
  So where Dispatch rolls back while such a Send waits for its handoff, behind a running turn for example, that Send and every line behind it wait up to ten minutes; then the Send goes with no record, and the lines behind it follow in order.
  A Send written with no record while Dispatch already serves the route, in the ten minutes after Dispatch's deploy ends or after an older process of Dispatch's rolling deploy answered `404 NO_ROUTE`, has no handoff record there.
  Nor has a Send whose wait ended as above, once Dispatch serves the route again.
  If such a Send's session is gone at Dispatch's gone deadline, Dispatch expires its write receipt, and unless the bridge reported it held `undecided_input` or `awaiting_take`, the person reads it Not delivered, though Claude Code may hold it.
  Dispatch's own `404 MESSAGE_NOT_FOUND` or `403 ACCEPT_FORBIDDEN` refuses the record for good: the plugin gives the Send up and acknowledges the line with `handoff_refused`, and the bridge refuses the line, never writes that Send to Claude Code and goes on with the lines behind it.
  Any other refusal of the record, a 5xx, a timeout or a 404 that is neither `NO_ROUTE` nor Dispatch's own `MESSAGE_NOT_FOUND`, leaves the line unacknowledged on the open receipts connection, and the plugin asks for the record again after a wait that grows to 30 s (`recordHandoff` in `packages/claude-envoy/src/user-turn-router.ts`): that Send stays held, neither lost nor written to Claude Code, and every line behind it waits with it, until Dispatch takes the record.
  Deploying Dispatch first keeps this from happening during a rollout.

- Oh My Pi and Codex ask Dispatch to hold every Send's handoff pending, and record it before they take the Send where Dispatch answered so (`handoffRecords` in `packages/pi-shared/src/handoff-records.ts`): Oh My Pi before it writes the Send to its transcript or runs it as a shell command, Codex before it queues the Send to Codex.
  A Dispatch of the release before ignores the request and answers no accept with a handoff pending, so behind it neither host asks for a record and each Send goes as before this release.
  A Send that a Dispatch of this release accepted with its handoff pending and whose record a `404 NO_ROUTE` refuses waits, with every Send behind it, until Dispatch's router has answered handoff records so for ten minutes, then goes with no record, and its record is asked again until Dispatch takes it, as in a Claude Code pane above.
  Dispatch's own `404 MESSAGE_NOT_FOUND` or `403 ACCEPT_FORBIDDEN` gives the Send up unwritten; any other refusal holds it, with the Sends behind it, until Dispatch takes the record.
  Such a Send that went with no record reads "Not delivered" once its session is gone, though the host may hold it.

- The bridge of this release reports held Sends to routes that a Dispatch of the release before does not serve.
  That Dispatch answers each report `404 NO_ROUTE`, the bridge logs the failed report, and the live view shows no held line.
  No delivery waits on a report.

With Dispatch first, every plugin and bridge of this release reaches a Dispatch that stores the reason and the reports and serves the recovery, the handoff record and the write receipt.
In the other order, the costs above last until Dispatch's deploy ends, and while Dispatch's own rolling deploy still serves the release before beside this one; a plugin that met the release before's answer to a handoff record writes its Sends with no record for up to ten minutes more.

Roll back in the reverse order: the worker image first, then Dispatch.
A pod launched before the worker image's rollback keeps this release's bridge and plugin, so once Dispatch rolls back, that pod meets the fallback above: its Sends go with no record, and a Send that waits for its handoff record waits up to ten minutes first, with every line behind it.
Under tmux the daemon and the claude-envoy plugin are installed apart, so a tmux daemon rolled back to the release before needs its plugin rolled back too: that daemon refuses this release's plugin at registration, since the plugin states a newer contract than the daemon's.
A claude-envoy of the release before reads only the turn file's `handled`, `commands` and `rows` (`packages/claude-envoy/src/user-turn-state.ts`), so its next save drops every other list this release writes there.
After an upgrade back, each dropped list costs this:

- `handled_before_receipts`: each attempt the file holds handled reads as one an earlier release handled, so a frame of any of them that comes back asks Dispatch what became of its attempt (`handledTurn` in `packages/pi-shared/src/accept-user-turn.ts`).
  Where Dispatch holds the attempt accepted with a write receipt, which a plugin of this release asks for at every accept, the frame runs in no form: Claude Code gets nothing from it, no card shows and nothing is posted.
  The frame becomes the person's turn where the attempt is this session's, not withdrawn or failed, and the transcript holds no row of its words, in two cases.
  One is an attempt Dispatch holds accepted with no write receipt and answered by nothing or by this session's moved-Send reply.
  The other is an attempt Dispatch never accepted and nothing answered: the plugin accepts it then, stating that an earlier release handled it, and Dispatch takes that accept past the minute it otherwise allows a first accept (`unacceptedHandledTurn`).
  Where a row holds its words, or Dispatch holds the reply reason `transcript_unread`, the frame hands Claude Code nothing and the attempt gets the cannot-tell reply.
  While the transcript cannot be read, or Dispatch cannot be read or cannot tell what became of the attempt, the frame stays undecided: it hands Claude Code nothing and shows no card, and the plugin asks again each time the frame comes back.
  The frame stays a card only where Dispatch holds the acceptance as no user turn, where the words check can match nothing of the Send, where the session has no Dispatch, or where Dispatch refuses that late accept for good, unless the refusal shows that the attempt failed or that another attempt of the Send is accepted or newer.
  Every other frame runs in no form: one whose attempt Dispatch holds withdrawn, failed, answered otherwise or as another session's, or of which Dispatch answers that another attempt of the Send is accepted or that the Send does not exist.

- `receipt_states`, `unknown_writes`, `take_pending`, `take_confirmed`, `late_accepts`, `handoff_pending`, `inbox_holds`, `host_queued`, `sync_failed` and `row_sync_failures`: the plugin holds no reservation any more, so it recovers none of those Sends and posts no write receipt for them, a saved take's write-receipt retry included.
  Each keeps the answer Dispatch already holds, and a frame of one that comes back is handled as above.
  A Send whose handoff Dispatch holds pending, which the bridge still holds, has its handoff record asked for as any other's, so during a rollout a `404 NO_ROUTE` for it starts the ten-minute fallback, and the bridge writes it with no record.

- `late_writes`: a Send answered "cannot tell yet" keeps that reply.

- `inbox_held`: no saved line counts as held by the bridge any more, so a frame that waited behind the bridge's hold before the rollback states no hold on its late first accept, Dispatch refuses that accept `ACCEPT_STALE`, and the Send stays a card (`waitedBehindBridge` in `packages/pi-shared/src/accept-user-turn.ts`).
  A hold counts again once the bridge holds a line and a new held span covers a frame's wait.

- `withdrawn`, `withdrawn_recorded_at` and `withdrawn_after_write`: the plugin forgets each Stop's withdrawal, so it never posts an error reply the withdrawal still owed.
  A frame of a withdrawn Send that comes back is handled as above, so Claude Code gets the Send after its Stop where the Stop's answer never reached Dispatch.

- `given_up` and `card_replies`: a give-up's or a card's error reply that was still owed is never posted, so the Send reads as Dispatch last showed it.

- `row_uuids`: a restart no longer finds a Send's row by the row id the bridge handed its line over again under, and only a row recorded in `rows` keeps its tag on the live view.

A slash command whose result a restart left unknown is saved as `started` in `commands`, so the release before answers a returned frame of it with nothing and no reply claims it was not sent.
Under the release before, that command's attempt stays unanswered until this release runs the session again and posts the reply that its result is unknown.

The bridge of the release before keeps no journal, so a rollback leaves this release's journal file unread and in place, and the release before decides no hand-over from it.
A roll-forward reads the file again, with the records written before the rollback, so a Send that the release before ran during the rollback can run again after the roll-forward.
