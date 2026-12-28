---
title: Keyed writes
---
## Keyed writes

A keyed write takes an optional `Idempotency-Key` header that names the intent behind the write, the same on every retry of it until Dispatch stores a refusal, which only a new key gets past, and new for every new one.
On `/api/v1` a `PUT` and a `DELETE` take no key, being idempotent already.
A repeat that is answered from a stored answer does not run the handler again.
A refusal that the route's caller gate gives comes before the key is claimed, so Dispatch keeps nothing for it and judges a repeat under the same key again.
What a repeat answers on most routes, and when a kept answer is not replayed, is `IDEMPOTENCY_KEY_HEADER`'s description in [`dispatch-api-constants.ts`](https://github.com/cybermonklabs/legion/blob/main/packages/contracts/src/dispatch-api-constants.ts).

The privacy acknowledgement, `PUT /api/v2/projects/{key}/privacy-state/acks/{store}`, runs unkeyed: each retry must check again whether the revision it names is still the project's open privacy preparation, and a stored answer would skip that check.
A replay of a stored success of a command run's plan review or reversal checks ownership and visibility again and answers `GOING_PLAN_NOT_FOUND` or `GOING_RUN_NOT_FOUND` where a part has become hidden, because the stored answer could show it.
A `/api/v2` `PUT` that would change nothing is still held to the scopes and authorities of the write, so that it cannot tell a caller without them what the object holds.
Results-token keys belong to the CI job rather than the person its result entry names, because that person did not send the write.

Keep recipient-negotiation metadata outside a keyed array or `204`'s public stored answer because an older server replays the public columns verbatim.
An untouched legacy row of an array or a `204` has no saved audience, so a preferred replay must report that audience as unknown rather than invent recipients.
A session's comment create keeps the thread that the write made it follow (`joined_thread`) in its recovery point, so that a replay names the thread even where the first answer was lost.

After pushing a committed checkout, build the pinned rollback input and run `TestKeyedWriteRepresentationsSurviveTwoBuildsAndRollback` on the remote-test runner, not in an issue pod:

```sh
packages/envoy/scripts/build-dispatch-build.sh --commit 6cece6d2631cdcae657df24b08c873a9acc6e08d --out "$TMPDIR/dispatch-retry-rollback"
cd packages/envoy
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_RETRY_ROLLBACK_BUILD="$TMPDIR/dispatch-retry-rollback" go test -tags twobuild ./cmd/dispatch -run '^TestKeyedWriteRepresentationsSurviveTwoBuildsAndRollback$' -count=1 -v -timeout=15m
```

The runner needs that exact old Git object and the build script's release-floor tag, the pushed checkout and its Bun dependencies, Go, Bun, and an isolated test Postgres server with Dispatch's extensions.
A shallow checkout must fetch the history joining its head to the rollback commit and release-floor tag; fetching those two objects alone does not establish their ancestry.
Set `TMPDIR` to the runner's scratch directory and `LEGION_TEST_PG_DSN` to that test server; the command passes it through Dispatch's `DISPATCH_TEST_DATABASE_URL`.
Never use the sessions database or a production database.
Expected successful verbose output includes `rollback 6cece6d2631cdcae657df24b08c873a9acc6e08d: 20 intents retained exact 204/array bytes` and the named test's `PASS`.
This test does not race migration installation or simulate an older envelope writer settling after the newer process stops.
It runs no unfixed newer build as a negative control.

Drain an early answer's unread body within the route's body limit because browsers such as WebKit and Firefox can send the whole upload before reading the answer and otherwise see a connection reset.
The drain does not wrap the outer service-token refusal.
A client that sends `Expect: 100-continue` can wait for permission before sending its body, so an early answer must leave a body unread that no layer has begun to read.

`403 ISSUE_CREATE_SCOPE_REQUIRED` is not stored because it writes nothing and the missing issue-create grant can change while the key is retained.
Keep `Dispatch-Token-Expires` out of a stored answer: a repeat can come from another of the person's credentials, and its answer must name the expiry of the personal token that sent it.

To retry a stored `503 CHECK_STATES_UNSETTLED` verdict during the key's retention window (`IdempotencyKeyTTL`), use a new key: replaying the verdict must not write the handoff after its check states settle.

A document that is no longer a project's owns no receipt, so the settle of an owed delivery attempt on it fails and logs an ERROR line: the attempt stays pending, and is never sent, until an operator deletes its rows or restores its document in time (`model.IntentMaxRetryAge` for an attempt with a delivery intent).

Do not remove the `Idempotency-Key` echo from a judged answer: the agents' client needs the exact key to settle an uncertain write's success or final refusal.

`PUT /api/v2/issues/{key}/state` refuses a `reason` longer than an event carries whole instead of cutting it, as a message's body is cut in its event: a reader can fetch a whole message by its id, but the event's `reason` names no message to fetch.
Where the write moves another issue too, that issue's event names in `cause` the issue that the reason was given on, and a reader who may not see that issue gets neither.

## Named invocations

A command that makes several writes can name them as one invocation, so that a rerun finds what the first run did.
The [HTTP API reference](/legion/dispatch/reference/api/) describes the invocation headers and the read, `GET /api/v2/me/invocations/{id}`.

An invocation and all its steps expire together, 24 hours after its first step, so a rerun finds either every step or none.
The key rows behind the steps outlive that moment, so that a handler that was admitted late, and the delivery it owes, can still finish.
An id used again after that starts a new invocation, which cannot reach the steps of the old one.

Set `DISPATCH_INVOCATIONS=on` only once every replica handles invocations, because a replica that ignores the headers runs each step as a plain key.
The setting changes only what the served OpenAPI document declares: this build handles the headers while it is off.
A client reads that declaration before its first write and keeps the mode it chose for the whole call, retries included, because a plain key and a step key with the same text are two requests.
Once clients send invocations, the rollback floor must leave out every build that ignores the headers.

