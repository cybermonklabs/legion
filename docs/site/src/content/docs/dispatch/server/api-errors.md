---
title: API errors
---

A Dispatch API refusal holds `code`, which identifies it, and `error`, which describes it for a person.
Under `/api/v2`, and under `/api/internal`, which holds the calls of Dispatch's own programs, it is a problem (RFC 9457), served as `application/problem+json`: `type`, `title`, `status` and `detail` come before its `code`, its `error` and its other members.
Its `detail` equals its `error`, and its `type` names the code's entry in [Problem types](/legion/dispatch/reference/problems/).
Some refusals keep `{code, error}` under `application/json`: each refusal outside these two, and those that [What a route keeps](/legion/dispatch/reference/api/#what-a-route-keeps) names.

Clients should branch on `code`, not the message in `error`, except for `DOCUMENT_LIVE` and `INSERT_DOES_NOT_FIT` (below) and at a path outside `/api/v1`, `/api/v2` and `/api/internal`, whose missing route answers `404 NOT_FOUND` with the message prefix `no route for `.
A missing route answers `404 NO_ROUTE` under `/api/v2` and `/api/internal`, and `410 API_V1_ENDED` under `/api/v1`.
A route that `/api/v2` had and has no longer answers `410 API_ROUTE_ENDED`: its `hint` is the route that took its place, or `GET /api/v2` where none did.
For a request of the web app, `hint` holds the whole text that `error` holds for every other caller, and `error` tells the person to reload the page.
The `/api/v1` addresses that [`routes.AwaitedAPIV1Routes`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/routes/router.go) names, which a released client calls before any build serves them, keep `404 NOT_FOUND` with that prefix.
A `404` can also stand for an item that the caller cannot see, and a short ID never lists a candidate from a project the caller cannot see.

For the API's refusal codes and their comments, read [`apicode`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/api/apicode) or, from `packages/envoy`, run `go doc -all ./internal/dispatch/api/apicode`.
[Problem types](/legion/dispatch/reference/problems/) lists each code that `/api/v2` answers, with its status, its meaning and the conditions the routes declare for it.
For a v2 operation's declared refusal codes and statuses, read `x-refusal-codes`, or where it has none its description, in its file under [`dispatch-openapi-v2/paths/`](https://github.com/cybermonklabs/legion/tree/main/packages/contracts/schemas/dispatch-openapi-v2/paths).

Never change the name or the status that a code answers under `/api/v1`, because clients of that version read both.
The Legion daemon ends some outbox rows by status and code together, for example on `STEP_WRITER` at 403 and on `STEP_OTHER_ISSUE` or `PLAN_OTHER_ISSUE` at 409 (`recordRefused` in `packages/daemon/internal/daemon/outbox.go`).
It shares the names as constants but not the statuses, so a changed status breaks the daemon.

A `410 ARTIFACT_DELETED` answer carries `Cache-Control: no-store`, because HTTP lets a browser cache a `410` that carries no cache header.
The answer for a missing route carries it too.

`429 OVERLOADED` and `503 DATABASE_BUSY` say that the server had no database connection for the request in time.
Wait for `Retry-After`, 1 to 3 seconds, and send the request again, a keyed write under the same key.
After `OVERLOADED` nothing of the request ran, so a write without a key can be sent again too.
After `DATABASE_BUSY` Dispatch stored nothing that the request writes, but the request can have called another service.

For `BLOCK_INDEX_OWED`, wait for `Retry-After` and start a new request under a new key, since the old key replays its refusal.
On the graph writes, whose key keeps no 4xx (see the [keyed-write layer](/legion/dispatch/server/keyed-writes/)), the same key runs the request again.
The wait is the reconciliation period, not a promise that the index finishes by then.
For `REQUEST_BODIES_BUSY`, wait for `Retry-After` and send the same request again, a keyed write under the same key: the refused write did not run.
For `ID_AMBIGUOUS`, supply more of the ID before retrying.
After a comment-body `PRECONDITION_FAILED`, read `GET /api/v2/comments/{id}/body` again and edit that body so a stale editor does not overwrite another save.
For `428 PRECONDITION_REQUIRED` on a document edit, read the document again, check the block that the edit removes or rewrites, and send the token of that read in `precondition`.
`GET /api/v2/artifacts/{id}?include=text,blocks` gives the text and the token of each block in one read; `include=blocks` alone does not show the text that a block token guards.
A token that you did not read yourself, such as one that a refusal shows, does not prove that you saw the text.

## Document repair

For `DOC_NEWER_CONTENT`, retry in one minute, a keyed write under a new key; replacing or rebuilding the document can lose an element that a newer build wrote.
Where a rebuild itself gives `DOC_NEWER_CONTENT`, the document can be rebuilt once a build that knows the element serves again: after a rollback, no retry helps until then.
Retry `DOC_SERVICE_UNAVAILABLE` before you consider a rebuild: an unavailable room or store does not establish that the stored history needs repair.
A rebuild of a `DOCUMENT_UNLOADABLE` document with no new text keeps every edit that Dispatch could add to its text, if its stored updates still give a document that Dispatch can read and store.
If not, it restores the latest saved version and discards every later edit, and its `source` is `saved_version`.
A person decides whether to rebuild.
Try an ordinary edit of a `409 DOC_SCHEMA` document first: it repairs one whose only fault is a typed block with no id.
The other repair of the present document, which mends no read at a past time, uploads Markdown under the same document name and discards everything that Markdown omits, so a person decides whether to replace it.
A replacement, and a rebuild from the latest saved version or from given Markdown, also take every open comment, suggestion and ask out of its place, even where the text stays, and the replacement can delete an element that a newer build wrote, which `DOC_SCHEMA` can hide.
That Markdown must keep the block of every open ask, and each of its ask blocks must meet the rules for a new document, or Dispatch refuses the upload.
An agent without `person` scope must keep each answered ask's block too: `409 ANSWERED_ASK_KEPT` refuses an upload that drops one, unless the block index no longer holds that block.
On `/api/v1`, do not replace the document for a `500 DOC_SCHEMA`.
For `DOCUMENT_LOADS`, stop and ask a person what to do rather than trying another rebuild.
For `DOCUMENT_LIVE` because a room still holds the document, stop and ask a person whether to rebuild after two minutes.
For `DOCUMENT_LIVE` because a process of another build may hold it, ask again after the deploy, in a few minutes.
If the refusal instead says the head moved, read again first because another rebuild may have repaired it.
While a rebuild is in progress, start no second one, and read the document again after it: it can fail.

When an `INSERT_DOES_NOT_FIT` refusal offers no anchor because block IDs are missing or duplicated, read the document again after it settles those IDs.
A document at its item limit gets its IDs only once it has room again.
Deleting text makes no room at once: the document keeps the deleted items, and a later compaction only merges neighbouring ones.
Close it in every browser, wait two minutes, then edit it through the API: an edit that would pass the limit rebuilds the document's history without the deleted items and gives each block its ID.
Dispatch itself opens such a document every ten minutes to try again, so if the edit is refused because the document is open, wait the two minutes that the refusal names and send the edit again.

## Closing issues with merged work

For `409 ISSUE_CHECKS_NOT_PASSING`, read the checks named in the refusal with `dispatch results --issue <KEY>`.
Retry the close after `503 ISSUE_CHECKS_UNREADABLE` or `503 ISSUE_CHECKS_CHANGED`.
If the refusal asks you to save the issue's links, repository, or parent separately, save that change before you retry.
`409 PARENT_CONTENDED` means that the issues the close would change moved at every attempt, and that nothing was written.
Read the issue and retry; with an `Idempotency-Key`, keep the same key.
`503 WRITE_CONFLICT` means that other writes changed the parents or the dependencies that the close reads at every attempt, or that the close met another write in the database and Dispatch could not finish it in a new run.
Wait for the seconds of `Retry-After` and send the same request again.
A close of one issue wrote nothing.
A status change with `include_children` goes issue by issue: the changes that its answer lists stand, and the same request goes on after them.
If that request has an `expected_sequence` and no `Idempotency-Key`, read the issue first and send its new `last_seq`.

For a close sent with an `Idempotency-Key`, retry a `503` or `409 KEY_IN_FLIGHT` with the same key.
After `409 KEY_COMMITTED` the close was made and only its answer was lost, so read the issue instead of sending the close again.
Any other `409` that refuses the close itself can be replayed under that key; after you fix the cause, send the close with a new key.
See [Statuses](/legion/dispatch/issues-and-projects/#statuses).
