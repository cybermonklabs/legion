---
title: Keyed writes
---
## Keyed writes

The privacy acknowledgement, `PUT /api/v2/projects/{key}/privacy-state/acks/{store}`, runs unkeyed: each retry must check again whether the revision it names is still the project's open privacy preparation, and a stored answer would skip that check.

For keyed arrays and `204`s, the public stored answer is always the unnegotiated one, whichever `Prefer` header the first caller sent.
The write's audience (`write_recipients`) is kept separately in the private header metadata namespace and re-resolved from its stored event ids for a preferred replay.
An older build ignores the preference and that metadata and replays the compatible public columns.

After pushing a committed checkout, build the pinned rollback input and run `TestKeyedWriteRepresentationsSurviveTwoBuildsAndRollback` on the remote-test runner, not in an issue pod:

```sh
packages/envoy/scripts/build-dispatch-build.sh --commit 6cece6d2631cdcae657df24b08c873a9acc6e08d --out "$TMPDIR/dispatch-retry-rollback"
cd packages/envoy
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_RETRY_ROLLBACK_BUILD="$TMPDIR/dispatch-retry-rollback" go test -tags twobuild ./cmd/dispatch -run '^TestKeyedWriteRepresentationsSurviveTwoBuildsAndRollback$' -count=1 -v -timeout=15m
```

The runner needs that exact old Git object and the build script's release-floor tag, the pushed checkout and its Bun dependencies, Go, Bun, NATS, and an isolated test Postgres server with Dispatch's extensions.
A shallow checkout must fetch the history joining its head to the rollback commit and release-floor tag; fetching those two objects alone does not establish their ancestry.
Set `TMPDIR` to the runner's scratch directory and `LEGION_TEST_PG_DSN` to that test server; the command passes it through Dispatch's `DISPATCH_TEST_DATABASE_URL`.
Never use the sessions database or a production database.
Expected successful verbose output includes `rollback 6cece6d2631cdcae657df24b08c873a9acc6e08d: 20 intents retained exact 204/array bytes` and the named test's `PASS`.

On a non-GET API-table route, an early answer to a request not waiting for `100 Continue` first drains the unread body to `io.Discard`, up to the route's remaining limit plus one byte.
A read failure or the drain deadline can stop it sooner; an over-limit body replaces the early answer with the route's size refusal, except that a `401` stands.
A browser that sends a whole upload before it reads the answer (WebKit, Firefox) would otherwise meet the connection's close as a reset and never see the answer.
A client that sends `Expect: 100-continue` waits for permission before sending its body, so an early answer must leave that body unread.

A `403 ISSUE_CREATE_SCOPE_REQUIRED` wrote nothing, and the grant it lacked can be turned on while the key is kept, so a repeat under the same key creates the issue once the credential or the project's outage grant allows it.
`503 CHECK_STATES_UNSETTLED` is stored by the keyed layer (`storedAnswer` in `api/request_keys.go`), for a release whose `test` handoff waits for its issue's check states.
This build's handoffs wait for no check states, so none answers that refusal (`recordHandoff` in `api/handoffs.go`, and `POST /api/v1/issues/{key}/handoffs/{phase}` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
In a release whose `test` handoff waits, a handoff whose wait ran out records nothing, and its refusal is Dispatch's verdict rather than an outage.
While the key is within its [retention window](/legion/dispatch/reference/limits/), a repeat of the same request, such as one the client sends after its attempt fell silent, receives that refusal again and does not write the handoff after the states settle.
To retry the handoff during that window, the caller uses a new key.
Reusing the key after expiry starts a new attempt.

A document that is no longer a project's owns no receipt, so the maintenance pass's settle of an owed delivery attempt on it fails: the pass logs `level=ERROR msg="dispatch: settle an owed delivery nothing can send"` for the attempt, and the attempt stays pending and out of every send batch until an operator restores its document or deletes its rows.

The agents' client reads no `/healthz`: every Dispatch at or above the rollback floor (`91be99d7ce57`, [Running more than one process](/legion/dispatch/server/processes/)) runs this layer on keyed routes, so it sends a failed keyed write again under its key and asks nothing first, whatever the `Idempotency-Key` echo says.

