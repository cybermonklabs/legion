# Approval reader fixtures

This directory holds what Dispatch's real routes answered about a document's reviews, its
approval and its `artifact.approved` payload, and what the daemon's client sent for the default
read of a document and decoded from its answer. A test writes each file; none is written by hand.

`TestTheApprovalReaderFixturesAreThisBuildsAnswers`
(`packages/envoy/internal/dispatch/api/approval_reader_fixtures_test.go`) writes the nine route
files. It drives the real routes over a real Postgres, and without `-update` it requires each file
to be this build's answer byte for byte. Run it from `packages/envoy`, with the test database in
`DISPATCH_TEST_DATABASE_URL`, then once more without `-update`:

```bash
go test -count=1 -run '^TestTheApprovalReaderFixturesAreThisBuildsAnswers$' ./internal/dispatch/api -update
```

`TestBaselineApprovalReadReplaysTheCapturedAnswers`
(`packages/daemon/internal/dispatch/approval_readers_test.go`) writes `daemon-approval-reads.json`
from `v1-artifact.json`: the request the daemon's `HTTPClient.Approval` sends, and what it decodes
from each answer. Run it from `packages/daemon` with `-update` after the route files, and only
where the change is this client's own.

## The issue the capture writes

One issue, `READER-1`, holds a document in each approval state a reader is given:

- `own`: the spec, which alice approves through `POST /api/v1/artifacts/{id}/reviews`.
- `stale` and `carried`: `notes.md`, which alice approves at version 1 through
  `POST /api/v1/artifacts/{id}/versions/1/reviews`. The agent's edit makes version 2 (`stale`),
  and its edit back to the approved text makes version 3, to which Dispatch carries her approval
  with the reason `Carried forward from the approval of version 1: ...` (`carried`).
- `plan_review`: `plan.md`, which a plan review approves at version 1 through `/api/v1` and, after
  a second upload, at version 2 through `/api/v2`.
- `changes_requested`: `changes.md`, of which alice asks changes through
  `POST /api/v2/artifacts/{id}/reviews`.
- `awaiting`: `awaiting.md`, whose approval the agent requests.
- `draft`: `draft.md`, which nobody reviewed.
- `person_typed_approved`: an additional `person-typed.md` document, approved through
  `POST /api/v1/artifacts/{id}/reviews` with `Dispatch-Person-Typed: 1` after all the existing
  reads and event selections. Only its stored `artifact.approved` event is captured, in a
  separate file so the existing scenarios and normalized values stay unchanged.

## The files

Each route file is one JSON object of the answers by scenario, in the order the capture took them.

| File | Route | Scenarios |
| --- | --- | --- |
| `v1-artifact.json` | `GET /api/v1/artifacts/{id}`, no header and no query: the read `HTTPClient.Approval` makes | `stale`, `own`, `carried`, `plan_review`, `changes_requested`, `awaiting`, `draft` |
| `v1-artifact-trees.json` | the same read with `Dispatch-Trees: 1`, as the dashboard asks | as above |
| `v2-artifact.json` | `GET /api/v2/artifacts/{id}` | as above |
| `v1-reviews.json` | `GET /api/v1/artifacts/{id}/reviews` | `own`, `carried`, `plan_review`, `changes_requested` |
| `v1-reviews-trees.json` | the same read with `Dispatch-Trees: 1` | as above |
| `v2-reviews.json` | `GET /api/v2/artifacts/{id}/reviews`, a page | as above |
| `write-answers.json` | each review route's 201, and both answers of `POST /api/v1/artifacts/{id}/approval-requests` | `v1_reviews`, `v1_approval_requests_standing` (200 on the approved spec), `v1_version_reviews`, `v1_plan_reviews`, `v2_plan_reviews`, `v2_reviews`, `v1_approval_requests_open` (201 on `awaiting.md`) |
| `events.json` | events of `GET /api/v1/issues/{key}/events`, the shape the daemon's catch-up decodes | `own_approved`, `carried_approved`, `plan_review_approved`, `changes_requested`, `carried_version` (`artifact.version` of notes version 3), `draft_created` (`artifact.created`) |
| `events-person-typed.json` | the stored `artifact.approved` event of `GET /api/v1/issues/{key}/events` for the review sent with `Dispatch-Person-Typed: 1` | `person_typed_approved`, whose payload carries `person_typed: true` |

## What the capture normalizes

The capture replaces each value that two runs of the same writes answer apart with a value of its
own kind. `readerNormalizer` and the patterns above it in
`packages/envoy/internal/dispatch/api/approval_reader_fixtures_test.go` state which values and what
replaces each.

`events.json` holds six events of the issue's log, so an event id elsewhere, such as the
`opened_event_id` of the open approval request in `write-answers.json`, may name an event that file
does not hold.

`daemon-approval-reads.json` normalizes nothing: it holds, by the scenario of `v1-artifact.json`,
the request the daemon's client sent (method, path, query, headers and body size, the test's own
bearer and the client's unstamped `User-Agent` among the headers) and the `Approval` it decoded,
with `Stands`, `ApprovedLatest`, `OwesDigest`, `DigestFound` and `ChangesRequestedLatest` of it.

## Who replays them

The readers with a replay test below replay these files, each test over the files it names; the
approval reader inventory's other entries replay none of them.

- `packages/contracts/src/approval-readers.test.ts`: the contract parsers over `v1-artifact.json`,
  `v1-artifact-trees.json`, `v2-artifact.json`, `events.json` and `events-person-typed.json`.
  The typed event is replayed by the strict producer and tolerant bus review-payload parsers;
  the listener and daemon replays still read only the untyped `events.json` scenarios.
- `packages/envoy/internal/contracts/approval_frame_test.go`: the edge listener's frame check, over
  `events.json`.
- `packages/daemon/internal/dispatch/approval_readers_test.go`: the daemon's approval read over
  `v1-artifact.json`, held to `daemon-approval-reads.json`, and its review reads over
  `v1-reviews.json`.
- `packages/daemon/internal/intake/approval_readers_test.go`: the daemon's event decoder, over
  `events.json`.
- `packages/envoy-client/src/__tests__/approval-readers.test.ts`: envoy-client's document and
  event reads over `v1-artifact.json` and `events.json`, and both OpenAPI documents, read by a JSON
  Schema validator, over `v1-artifact.json`, `v1-artifact-trees.json`, `v1-reviews.json`,
  `v2-artifact.json`, `v2-reviews.json`, `events.json` and the review routes' answers in
  `write-answers.json`.
- `packages/envoy-client/src/__tests__/dispatch-write-rows.test.ts`: the keyed write rows over the
  `v1_version_reviews`, `v1_plan_reviews`, `v1_approval_requests_open` and
  `v1_approval_requests_standing` answers of `write-answers.json`.
- `packages/envoy-client/src/__tests__/delivery.test.ts`: the inbound renderer over the
  `own_approved`, `carried_approved` and `changes_requested` events of `events.json`.
- `packages/dispatch/web/src/api/approval-readers.test.ts`: the web app's client over
  `v1-artifact-trees.json`, `v1-reviews-trees.json` and the `v1_reviews` answer of
  `write-answers.json`.
