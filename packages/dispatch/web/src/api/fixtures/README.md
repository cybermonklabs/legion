# The API's recorded fixtures

The compatibility unit test (`../issue-status-compatibility.test.ts`) validates four complete captured answers against the OpenAPI response schemas that generated an older web client's types.
The generated client has no runtime response parser, so the test checks old-schema validation alone: Ajv validates each answer against those schemas.

## The four recorded answers

`inbox-with-issue-status.json` and `my-replies-with-issue-status.json` are default reads of `GET /api/v1/inbox` and `GET /api/v1/me/replies` as `alice`, without a query string or `Dispatch-Trees` header.
The corresponding `*-trees.json` files are the same reads with `Dispatch-Trees: 1`, as the dashboard reads them.
Each answer has two rows: one on issue `TEST-1`, whose `issue.status` is `triage`, and one on a project document (`Design notes` in the Inbox, `Runbook` in Replies), which carries no issue.
The Inbox rows are open questions; the Replies rows are comment threads a session replied in.

The responses without the header are the first counted reads of `TestInboxCarriesTheIssueStatus` (`packages/envoy/internal/dispatch/api/inbox_test.go`) and `TestMyRepliesCarryTheIssueStatus` (`replies_test.go`).
Temporary instrumentation captured each response and made another read of the same route with the header, against the same test database.
The capture used the API source at `8339a5215e29fb895622f60cc9fa63ce78e95767` against a real Postgres.
That snapshot is the resolved forward-merge source over main at `605c67fb7612b3a945ad2430da92443a65069e6e`.
The instrumentation is not part of the repository.
Each header response carries the Inbox's `question_tree`, or Replies' `subject_tree` and `reply.first_line_tree`.
The test checks these fields and refuses any tree member in a response without the header, so one recording cannot stand in for the other.
Their ids, times and session id are the test database's.

Each file keeps every member, value and member order of its body as the server wrote it.
Only JSON whitespace is added.

## `inbox-before-issue-status.schema.json` and `my-replies-before-issue-status.schema.json`

These are the routes' 200 response schemas from `packages/contracts/schemas/dispatch-openapi.json` at `3602398c6760cb5077f1ef74e8eec0e31fa669af`, before either issue schema named `status`.
`scripts/gen-api.ts` in `packages/contracts` uses that document to generate the web client's TypeScript types.
The test uses the same schemas rather than inventing an older response shape.

Each file holds that response schema and every schema it names through `$ref`, 28 for the Inbox and 10 for Replies, moved from `#/components/schemas/` to `#/$defs/`, each otherwise as the document holds it.
`git show 3602398c6760cb5077f1ef74e8eec0e31fa669af:packages/contracts/schemas/dispatch-openapi.json | jq '.components.schemas.InboxIssue'` prints the schema `$defs.InboxIssue` holds here, and so for each other entry, its `$ref`s aside.
Neither file names `status` on `InboxIssue` or `OpenAskIssue`, and neither closes any of its objects to the members it does not name, as the document closes none of them.
