**Outcome:** a person's own token is made at `POST /api/v2/tokens`, and its scopes change at `PATCH /api/v2/tokens/{id}`. Both are Huma operations. The addresses under `/api/v2/me/agent-tokens` stay and answer as before.

**Why:** the final form of `/api/v2` has one address for each kind of thing (INFRA-10470, for INFRA-2946). These two are the first new addresses whose requests Huma reads itself. It builds on #22047, which merges first.

**Change:**

- **The two operations** stand in `packages/envoy/dispatchops/tokens`, each with an input and an output type of its own. Their handlers are in `internal/dispatch/api/access/token_operations.go`. `app/tokens.go` makes them a module, and `app/modules.go` and `app/humadoc/sets.go` name it.
- **Who may call them** is who may call `/api/v2/me/agent-tokens`, with the same scopes. A limited member makes and changes their own tokens.
- **The secret stands in the answer of the `POST` alone.** The answer of the `PATCH` is another type, which has no member for it.
- **A body that does not fit its type is `400 INVALID_INPUT`**, because Huma refuses it before the handler runs. The old addresses answer `AGENT_TOKEN_INPUT` or `TOKEN_SCOPES_INPUT` for some of these. The refusal names the member, except where a required member is absent: then only its words name it.
- **A token that is held to projects gets the `404` of a `PATCH` before the key is read.** A person and their tokens share their `Idempotency-Key`s. At the old address the key of a change tells such a token which token out of its reach was changed. In `caller_answers` it is the cell `restricted` in the two rows of the `PATCH`.
- **What a client can notice, if it moves from the old address to the new one.** The comparison of the two addresses finds two classes of differences beside the codes named above, and no other:
  - The words of `409 KEY_COMMITTED` name the request's key and address, so they name the new address.
  - A `PATCH` that got a `404` and is sent again under its key gets the `404` from the key at the old address, with `Idempotency-Replayed`. The new address looks again and answers the `404` without that header.
- **The old and the new addresses share one mint and one change.** The functions behind them return an error and no longer write it. Each old address keeps its codes: a `PATCH` there whose token is gone between the check and the write still answers `NOT_FOUND`, where the new address answers `AGENT_TOKEN_NOT_FOUND`. No statement in the server deletes a token's row, so no test drives this case.
- **Three existing tests change, and none asserts less.**
  - `tests/access/agent_tokens_p0_test.go` read the status that the function wrote. The function now returns its refusal, so the test reads the code `TOKEN_SCOPES_INPUT` from it, and the status `400` of that code.
  - `tests/routes/broker_token_approve_test.go` gave the body of a token to each route with `agent-tokens` in its path. It now gives it to each route with `tokens`, so to the same routes and to the two new ones. What it asserts is unchanged.
  - `tests/routes/as_of_routes_test.go` puts a recorder in the place of each route's handler. Huma reads the query of these two routes in the handler itself, so the recorder took Huma's place and nothing refused `as_of`. The test now asks the mounted server for such a route: `as_of` is `400 QUERY_KEY_UNKNOWN`, and a query that cannot be read is `400 INVALID_INPUT`. `TestARouteOfHumaThatTakesAsOfIsAFault` is its control. It serves two made-up operations that Huma reads: the check reports the one that takes `as_of`, which answers `200` to it, and does not report the one that takes none.
- **Both addresses have an empty file in `testdata/owner-pool-routes/`**, because they take an `Idempotency-Key`.

`DELETE /api/v2/tokens/{id}` moves to Huma in the next pull request, and `GET /api/v2/tokens` comes in the one after it. The Settings page still uses the old addresses.

**Proven by:** see `## Verification`.

**Not proven:** nobody calls the new addresses yet, so no page and no command was tried against them.

## Contract change census

- **Producer:** two new routes, `POST /api/v2/tokens` and `PATCH /api/v2/tokens/{id}`. No route ends, and the routes under `/api/v2/me/agent-tokens` keep their answers.
- **Consumers:** none yet. The Settings page still calls the old addresses.
- **The published document** of `/api/v2` gains the two operations and the types `NewToken`, `TokenChange`, `Token` and `CreatedToken`.
- **Rollout:** no order is needed, because nothing is taken away.

## Verification

**Runs at this head:** not finished when this pull request was opened. Their results take the place of this line.

`tokens_old_addresses_test.go` sends each request to the old and to the new address, as every kind of caller that the tests know, and compares the status, the code, the words and the members. The request key and the address are left out of the words. `TestAPersonsRequestKeyTellsATokenNothingOfTheOthers` holds the rule on the key of a `PATCH`. Without the check before the key, in a commit made for that one run, it fails: the answer for an id that is no token differs from the answer for a token out of reach.

Checks: `dispatch results --issue INFRA-10470` at `c5817f30b8796289a05031005da31e00d67a8027`
