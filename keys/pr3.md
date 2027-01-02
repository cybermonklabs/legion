Title: feat(dispatch): an operation answers a repeat with what was written as it is now (INFRA-7486)
Base: main
Branch: INFRA-10470/operation-reread

---

## Outcome

An operation of a module can answer a repeat under one `Idempotency-Key` with the comment or the message as it is now, as its row does. It states this as one more hook of its binding, `Reread`.

## Why

Seven rows of `/api/v2` have this rule, `PATCH` and `DELETE /comments/{id}` among them. Until now no operation could state it, so the server refused an operation at each of these addresses and the row had to stay.

## Change

- **`Hooks.Reread`** in `packages/envoy/internal/dispatch/platform/routing/binding.go`:

  ```go
  Reread func(ctx context.Context, request *Request, id string, status int, stored []byte) (answer any, err error)
  ```

  `id`, `status` and `stored` are of the kept success. The hook returns the value for the new body. The server writes it with the kept status and the kept `write_recipients`. An error refuses the repeat.
- **When the server asks it:** as at a row, only for a kept success with `id` and `body` at its top. Any other kept success goes back as it was kept.
- **The guide** `packages/envoy/ARCHITECTURE.md` says where an operation states the rules of its row for repeated writes.
- **The start refuses** an operation that takes the place of a row with a `Reread` and gives none.
- **The start also refuses** a binding that gives `Reread` beside `AuthorizeStoredSuccess` or `WithholdsStoredSuccess`. The server answers with `Reread` first, so it would never ask the other two.

## Proven by

The tests are in `packages/envoy/internal/dispatch/api/tests/routes/composition_test.go`.

- **The hook:** `TestAnOperationRereadsAKeptAnswerAsARowDoes` sends ten writes to an operation and to a row with the same rule, and compares status, headers and body. Among them are a repeat after the body was emptied, as a deleted comment answers, a repeat that the rule refuses, a repeat of an answer with no body, and a repeat of a refused write. The last two go back as they were kept, and the hook is not asked.
- **The start:** three cases of `TestAnOperationTakesARowsPlaceWithItsRulesForRepeatedWrites`: one starts, two are refused with their exact words.
- **A dry run by its query:** `TestADryRunThatTheQueryNamesLeavesItsKeyFree`, for the `KeyedFor` of the pull request before. At an operation whose request Huma reads, two requests with `dry_run=true` each run, and then the write under the same key runs once.
- **Control:** CONTROL_HERE

## Not proven

- Each operation in the tests is made up. No route moves in this change.
- The kept status is 200 in each write of the test.

## Contract change census

No route, answer, status or member changes, and no client needs a change.

- **Who can meet the refusals:** a developer of this repository who moves a route to an operation. They stop the server's start, so the tests that compose the server fail first.
- **Generated files:** none changes.
- **Changelog:** no fragment, because nobody outside this repository meets the change.

## Order

This merges after the pull request for `WithholdsStoredSuccess` and `KeyedFor` (`INFRA-10470/operation-keys`), whose commits it stands on.

## Verification

Checks: `dispatch results --issue INFRA-10470` at c8fe40b07ff53423b2142d7175c882bd4d11ce49.

- RUN_HERE
