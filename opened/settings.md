**Outcome:** a client reads how a Dispatch is set up with one request, `GET /api/v2/settings`, and changes it with `PATCH /api/v2/settings`. The routes that answer the parts one by one today still answer, and nobody gains or loses a right.

**Why:** clients read each setting at a separate address today, and removing the new-issue defaults is a `DELETE` that answers no body. INFRA-10470 gives the settings their final address on Huma. The `dispatch` command calls them, so they come first.

**Change:**

- `GET /api/v2/settings` answers `new_issue`, `text_model`, `credential_broker` and `push`. Every signed-in caller reads it. `left_out` names each part that the caller's credential may not read, and the answer does not hold that part.
- `PATCH /api/v2/settings` changes `new_issue`, the one part that can change. An object replaces the stored label and session. `null` removes them, so that the values of the server's environment hold again. A body without `new_issue` names nothing to change and is refused with `400 INVALID_INPUT`.
- The `PATCH` takes an `Idempotency-Key`. A repeat writes nothing and answers the settings as its own caller sees them at that time. The reason: a person's own tokens share the person's keys, and a token can read less than the person.
- `credential_broker` is the last answer of the secrets broker, or `null` while the broker has given none. A request waits for the broker at most one second, so that a broker that hangs does not hold the other settings back.
- The `GET` reads the stored settings and the caller's access in one snapshot. The old `GET /api/v2/settings/new-issue` now shares that read.
- The declaration is in `packages/envoy/dispatchops/settings`, the handlers in `internal/dispatch/api/usecases/settings_operations.go`.

## Who may do what

The rule of each old route, and where the same rule holds now:

| Today | Who may | Now |
|---|---|---|
| `GET /api/v2/settings/new-issue` | every signed-in caller; the session is empty for one who may not see it | `new_issue` of the `GET` |
| `GET /api/v2/settings/text-model` | every signed-in caller | `text_model` of the `GET` |
| `GET /api/v2/settings/credential-broker` | a credential with the person scope | `credential_broker` of the `GET`, or named in `left_out` |
| `GET /api/v2/me/push` | a person's browser | `push` of the `GET`, or named in `left_out` |
| `PUT /api/v2/settings/new-issue` | the settings scope, and no limited member | `PATCH` with an object |
| `DELETE /api/v2/settings/new-issue` | the same | `PATCH` with `null` |

Two things differ for a caller that moves to the new address:

- Invalid new-issue input is refused with `400 INVALID_INPUT` at the new address. For example, `PUT /api/v2/settings/new-issue` with `{"label":"","session":"no session"}` answers `400 INVALID_BODY`; `PATCH /api/v2/settings` with `{"new_issue":{"label":"","session":"no session"}}` answers `400 INVALID_INPUT`. Both leave the settings unchanged. Missing, null and wrongly typed label/session members use the same new code.
- A removal answers 200 and the settings, where the old `DELETE` answers 204 and no body.

A body member that the type does not know is passed over, as at every address on Huma. A body with such members alone names nothing to change, so a misspelt `new_issue` is refused.

**Proven by:** the server builds and the published document is generated at `88d6845b5294`. `go vet` passed there for the packages of the server, the test server and the sight tests, and found one fault, in a test file of the routes: it took a fixture from the package where `main` no longer keeps it. `01cd89d911f2` repairs that, and `2b0704a375c4` commits the generated document. Neither has been compiled yet. The full test run on `2b0704a375c4` is still open, and this description gets its result.

**Not proven:** no caller uses the new addresses yet. The command moves in a pull request of its own.

## Contract change census

The contract is the published document of `/api/v2`. Two operations and seven schemas are new. Existing addresses keep their request and answer forms.

- **Producer:** the Huma declaration in `dispatchops/settings`, mounted by `app/settings.go`. `cmd/dispatch openapi` writes the published schemas.
- **Readers of old GET/PUT/DELETE `/api/v2/settings/new-issue`:** `dispatch config`, through the `read` and `write` entries of `DISPATCH_SETTINGS["new-issue"]` in `packages/contracts/src/dispatch-api-core.ts`, and the page's read in `packages/dispatch/web/src/api/client.ts:2884`. The command moves separately: GET reads `.new_issue`; set and unset send a keyed PATCH.
- **Other page reads:** `client.ts:2786` reads `/api/v2/me/push`, and `client.ts:2880` reads `/api/v2/settings/credential-broker`. Both move to GET `/api/v2/settings`, taking `.push` and `.credential_broker` and checking `left_out`. The broker part can be null.
- **Plugins and daemon:** the search found no runtime call to these old addresses. Plugin scenario fixtures name text-model and credential-broker; they are test inputs. No runtime caller was found for GET `/api/v2/settings/text-model`.
- **Read and write types:** operation input and answer types are in `packages/envoy/dispatchops/settings`. Other clients need no Go type from them.

- **Order of the rollout:** the server first, then the command, then the page. The old routes stay until all three are out.

## Verification

| Run | Head | Result |
|---|---|---|
| build, document, vet | `88d6845b5294` | build and document exit 0; vet exits 1 for the one test file, repaired since |
| all reached targets, vet among them | `2b0704a375c4` | PENDING |
| each rule broken on purpose, to see its test fail | `2b0704a375c4` | PENDING |
| `settings/v4`, 127 targets | `dd7e1aaea3d8` | 121 passed, 6 failed |
| `settings/v5`, the repairs | `fd3a52da7ff4` | stopped, no pass: see below |

- **The six failures of v4 had three causes,** and this branch repairs each: a refusal that the `PATCH` did not declare, a helper whose new name the access timer did not know, and a test address that the new `PATCH` also used.
- **v5 is not a pass.** Its test filter replaced each target's own selection, so it could not succeed, and I stopped it. All tests of the settings passed in the targets that had a database. Three long walks over all routes failed in seven such targets, on waits near the time limit, and no failed row was a settings row. The full run decides those three.

**Order of the merge:** after #22047, whose commits this branch holds.

Checks: `dispatch results --issue INFRA-10470` at `2b0704a375c438257ccc32fec8029bc2caf31735`
