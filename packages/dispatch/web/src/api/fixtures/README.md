# The API's recorded fixtures

The compatibility unit test (`../issue-status-compatibility.test.ts`) validates two complete captured answers, of the Inbox read and of the Replies read, against the OpenAPI response schemas that generated an older web client's types.
The generated client has no runtime response parser, so the test checks old-schema validation alone: Ajv validates each answer against those schemas.

## `inbox-with-issue-status.json` and `my-replies-with-issue-status.json`

The answers of `GET /api/v1/inbox` and of `GET /api/v1/me/replies`, each a default read as `alice`, with no query string and no `Dispatch-Trees` header.
Each answer has two rows: one on issue `TEST-1`, whose `issue.status` is `triage`, and one on a project document (`Design notes` in the Inbox, `Runbook` in Replies), which carries no issue.
The Inbox rows are open questions; the Replies rows are comment threads a session replied in.

They are the first reads of `TestInboxCarriesTheIssueStatus` (`packages/envoy/internal/dispatch/api/inbox_test.go`) and `TestMyRepliesCarryTheIssueStatus` (`replies_test.go`), the reads those tests count with `countedGet`.
Builds Job `infra-6758-e2e-i20-status-api-capture-xdrgq` ran both tests against a real Postgres at source snapshot `e39e4740bda2ff3b131070f656559ffcbe658c96`, whose parent is `b78322c87b1dfee1ef3d771b865b2052eedf42ed`.
A temporary log line in that run printed each body; the line is not part of this repository.
The Inbox body was 1,919 bytes, SHA-256 `3eb2f08e51d87a126000fe2f0a237fe1be2d8523706eaf2e5df5d3cd953d4183`, and the Replies body 1,389 bytes, SHA-256 `bae509e139e44b47dad387182ae4820d31bd29656eb7485f36ef30973c4e90e9`.
Their ids, times and session id are the test database's.

Each file keeps every member, value and member order of its body as the server wrote it.
Only JSON whitespace is added.

## `inbox-before-issue-status.schema.json` and `my-replies-before-issue-status.schema.json`

The 200 response schema of each route in `packages/contracts/schemas/dispatch-openapi.json` at `3602398c6760cb5077f1ef74e8eec0e31fa669af`, main's commit under the change that adds the status, where neither answer carries it.
`scripts/gen-api.ts` in `packages/contracts` uses that document to generate the web client's TypeScript types.
The test uses the same schemas rather than inventing an older response shape.

Each file holds that response schema and every schema it names through `$ref`, 28 for the Inbox and 10 for Replies, moved from `#/components/schemas/` to `#/$defs/`, each otherwise as the document holds it.
`git show 3602398c6760cb5077f1ef74e8eec0e31fa669af:packages/contracts/schemas/dispatch-openapi.json | jq '.components.schemas.InboxIssue'` prints the schema `$defs.InboxIssue` holds here, and so for each other entry, its `$ref`s aside.
Neither file names `status` on `InboxIssue` or `OpenAskIssue`, and neither closes any of its objects to the members it does not name, as the document closes none of them.
