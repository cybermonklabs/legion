---
title: Answering a question
---
## Answering a question

A question takes two requests, `POST /api/v2/going-requests` to record its run and `GET /api/v2/going-requests/{id}/stream` to read its answer, because the server wraps that keyed `POST` in its [idempotency layer](/legion/dispatch/server/keyed-writes/) and that layer holds a whole answer rather than streaming it, and because a deployment of more than one pod spreads two requests across pods:
the run's frames are rows of `going_events`, so any pod serves any reader, and a reader that drops resumes with `Last-Event-ID` after the last sequence it saw.

Every word a renderer would link on its own
— a `www.` host, a scheme's `://`, a `mailto:` or `xmpp:`, an address
— is dropped from the answer whole, not escaped as the rest of a text frame's punctuation is, since a renderer decodes an escape before it looks for such a link.

To stop your answer, send `PUT /api/v2/going-requests/{id}/cancellation`, omitting `reason` or setting it to `stopped`.
Use `reason: superseded` when another question replaces it.
Send the cancellation even when another server runs the answer; repeating it returns the original cancellation time and keeps the first ending.
The [HTTP API reference](/legion/dispatch/reference/api/) gives the request and stream contracts.

An answer's prose can name an item the model was given before citing it, or without citing it at all.
Withdrawing an answer after its reader loses access therefore covers every item given to the model, not only its citations, and withholds both prose and links ([source-access check](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/going_card_sources.go)).

The maintenance sweep takes a run's interaction node row first and then its `going_requests` row, the order every frame takes them in.
A frame of a run that has no node yet writes the node under the run's `going_requests` row; where another write committed the node first and another transaction holds it, the frame lets its transaction go and begins again, taking the node's row first (`lockGoingRun`), so no frame waits on a node's row while it holds the run's.
The sweep, which holds a run's node row and then deletes the run's row, waits on the frame's hold of that row, so a frame that waited for the node there would wait on the sweep as the sweep waits on it; the restart is what keeps that from happening, and it costs the frame one more transaction.

