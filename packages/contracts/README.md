# @legion/contracts

This package has no release of its own, so nothing renders its changelog entries: each stays
readable as the fragment file that holds it, under `.changes/unreleased/`. `CHANGELOG.md` is the
history before that and stops where the fragments begin.

## Commands

Run each from this directory.

- `bun test`; one file: `bun test src/dispatch-tools.test.ts`.
- `bun run typecheck` and `bun run lint`.
- `bun run gen:go` rewrites the files `scripts/gen-go.ts` generates; `bun run check:go` names a
  stale one and writes nothing.
- `bun run gen:api` renders `src/dispatch-api.generated.ts` and `src/dispatch-api-v2.generated.ts`
  again; every `bun install` at the repository root already does (the root `package.json`'s
  postinstall).

## Generated files

Change the source and regenerate; never edit these by hand.

- `scripts/gen-go.ts` writes, in `packages/envoy`, `listenerwire/envelope_generated.go` (the
  envelope), `internal/contracts/generated.go` (its aliases and every shared constant),
  `internal/contracts/dispatch_tools_generated.go` (from `src/dispatch-tools.ts`),
  `internal/dispatch/pmdoc/schema_generated.go` (from `schemas/block-schema.schema.json`) and
  `internal/dispatch/text/dashboard-pages.json` (a copy of `src/dashboard-pages.json`, which the
  server embeds), and here `src/block-schema.generated.ts`.
- `src/dashboard-pages.json`, the dashboard's pages file, is written from the dashboard's route
  table by `bun web/src/features/refs/dashboard-pages-file.ts --write` in `packages/dispatch`.
- `schemas/dispatch-openapi.json` (`/api/v1`) and `schemas/dispatch-openapi-v2.json` (`/api/v2`)
  are reflected from Dispatch's Go route table. In `packages/envoy`,
  `go run ./cmd/dispatch openapi --check` compares each with a fresh render and prints the command
  that rewrites it.
- `src/dispatch-api.generated.ts` and `src/dispatch-api-v2.generated.ts` are rendered from those
  documents, one each, by `scripts/gen-api.ts` and are in no commit, so two branches that each add
  a route never edit one generated file. Every `bun install` renders both, and so does the
  `typecheck` script of every package that compiles one, so `bun run typecheck` reads the
  documents the tree holds. A `tsc` run directly, or an editor, reads the last render: run
  `bun run gen:api` after a pull or a branch switch that changes a document. Only type checks read
  the modules: `src/dispatch-api.ts` and `src/dispatch-api-v2.ts` re-export them with
  `export type *`, so a type check in a tree that never ran `bun install` fails naming one.
- `scripts/adopt-api-layout.sh` takes the modules out of a merge of main into a branch made while
  they were committed, with git or jj.

## Approval reader fixtures

`fixtures/approval-readers/` holds what Dispatch's real routes answered about a document's
reviews, its approval and its `artifact.approved` payload, and what the daemon's client sent for
the default read of a document and decoded from its answer. A test writes each file; none is
written by hand.

`TestTheApprovalReaderFixturesAreThisBuildsAnswers`
(`packages/envoy/internal/dispatch/api/approval_reader_fixtures_test.go`) writes the eight route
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

### The issue the capture writes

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

### The files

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

### What the capture normalizes

Only values that two runs of the same writes answer apart are replaced, each by a value of its own
kind, so every reader still parses it:

- each UUID by `00000000-0000-4000-8000-<n>`, `n` its order of first appearance across the
  capture, 12 digits;
- each RFC 3339 time by `2000-01-01T00:00:00Z` plus `n` seconds, `n` the rank of its instant, so
  equal instants stay equal and order is kept;
- each event id, the number of an `"id"` member (an event's id) or of an `"opened_event_id"`
  member (the id of the event that opened an ask), by its rank among the event ids the capture's
  answers hold, from 1, so one event's id has one placeholder whichever member names it;
- each number of a `"seq"` member (an event's and an approval's sequence) by its rank among the
  sequences, from 1.

`events.json` holds six events of the issue's log, so an event id elsewhere, such as the
`opened_event_id` of the open approval request in `write-answers.json`, may name an event that file
does not hold.

Every other byte is the route's, re-indented by `json.Indent`. The content hashes, versions,
actors, reasons and keys are not normalized.

`daemon-approval-reads.json` normalizes nothing: it holds, by the scenario of `v1-artifact.json`,
the request the daemon's client sent (method, path, query, headers and body size, the test's own
bearer and the client's unstamped `User-Agent` among the headers) and the `Approval` it decoded,
with `Stands`, `ApprovedLatest`, `OwesDigest`, `DigestFound` and `ChangesRequestedLatest` of it.

### Who replays them

The readers with a replay test below replay these files, each test over the files it names; the
approval reader inventory's other entries replay none of them.

- `src/approval-readers.test.ts`: the contract parsers over `v1-artifact.json`,
  `v1-artifact-trees.json`, `v2-artifact.json` and `events.json`, and the daemon's captured
  approval read over `daemon-approval-reads.json` and `v1-artifact.json`.
- `packages/envoy/internal/contracts/approval_frame_test.go`: the edge listener's frame check, over
  `events.json`.
- `packages/daemon/internal/dispatch/approval_readers_test.go`: the daemon's approval read over
  `v1-artifact.json`, and its review reads over `v1-reviews.json`.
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

## GitHub Topic Hierarchy

The GitHub receiver publishes per-resource topics. Consumers subscribe at the
granularity they need using wildcard patterns.

### Base subjects

| Helper | Example output |
|--------|---------------|
| `githubSubject(owner, repo, kind)` | `notifications.github.acme.widgets.pr` |
| `githubResourceSubject(owner, repo, type, number)` | `notifications.github.acme.widgets.pr.42` |

### Published topic patterns

| Event type | Published topic |
|-----------|----------------|
| PR opened/closed/merged | `notifications.github.{owner}.{repo}.pr.{number}` |
| PR check settlement | `notifications.github.{owner}.{repo}.pr.{number}.checks` |
| PR comment | `notifications.github.{owner}.{repo}.pr.{number}.comment` |
| PR review | `notifications.github.{owner}.{repo}.pr.{number}.review` |
| Merge group checks requested or destroyed | `notifications.github.{owner}.{repo}.merge_group` |
| Issue event | `notifications.github.{owner}.{repo}.issue.{number}` |
| Issue comment | `notifications.github.{owner}.{repo}.issue.{number}.comment` |
| Mention (repo-level) | `notifications.github.{owner}.{repo}.mention` |
| Mention (resource-level) | `notifications.github.{owner}.{repo}.{type}.{number}.mention` |
| Actions job finished on the default branch, of a run with no PR (`githubJobSubject`) | `notifications.github.{owner}.{repo}.job.{run_id}.completed` |
| Workflow run with no PR (`githubWorkflowSubject`) | `notifications.github.{owner}.{repo}.workflow.{file}.{action}` |
| The same run on the default branch, of the repository's own head (`githubDefaultBranchWorkflowSubject`) | `notifications.github.{owner}.{repo}.default_branch.workflow.{file}.{action}.{event}` |

### Subscription granularity

| Want | Subscribe to |
|------|-------------|
| All events for PR #42 | `notifications.github.acme.widgets.pr.42`, `notifications.github.acme.widgets.pr.42.>` |
| All PR events in repo | `notifications.github.acme.widgets.pr.>` |
| All events in repo | `notifications.github.acme.widgets.>` |
| Exact resource topic | `notifications.github.acme.widgets.pr.42` |

The `>` wildcard matches one or more following levels.
The `*` wildcard matches exactly one level.

`{owner}` and `{repo}` are each one level: a dot in either is written `_`, as
`sanitizeSubjectSegment` writes one, so `sjawhar/.github` publishes under
`notifications.github.sjawhar._github`. The spelling is lossy (`a.b` and `a_b`
share one), so a consumer takes the repository from the payload's `repo`.

### CI check settlement

`notifications.github.{owner}.{repo}.pr.{number}.checks` publishes once a commit of the pull request has its recorded checks and suites settle after the quiet period, whether or not that commit is still the head. The payload's `sha` names the commit, and a consumer decides which commit a settlement stands for.

The payload's `check_runs` names the latest run of each check that has a run id, as `{name, id, conclusion}`, sorted by name. `conclusion` is GitHub's own word for that run (`success`, `failure`, `neutral`, `cancelled`, `skipped`, `timed_out`, `action_required`, `startup_failure` or `stale`), passed on as GitHub gave it, a word GitHub adds later included; `fixtures/checks-settlement/listener-rules.json` holds one, `a_conclusion_github_adds_later`. It is left out where the listener's record holds no word for the run, and a listener of an earlier release sends it for no run. A consumer shows a check by its word and decides by the groups, not by the word: the groups `failed`, `running`, `passed`, `queued`, `cancelled` and `skipped` are the listener's rule, so a word a consumer does not know still lands in one group, and a completed run whose word the listener does not know is in `failed`. `skipped` names each check whose run GitHub concluded `skipped`: that check ran nothing on the commit.

The payload's `statuses` names each commit status the record holds for that commit, as `{context, state, created_at}` in context order, with `state` one of `success`, `failure` and `error` and `created_at` GitHub's RFC 3339 text of when it created the status. The field is left out when the record holds no status. A commit status is no check run: `check_runs`, the status groups and the failing names hold check runs alone, and a status and a check run of one name are two entries. A status has no id, so `created_at` orders two statuses of one context, never `generation`: a settlement that names a context a consumer keeps no status of for that commit, or one with a later `created_at` than the status it keeps of that context, changes those statuses alone where its attempt set is older than the one the consumer keeps, or the same at a `generation` no higher than the kept one, and is newer, and applied whole, only where its attempt set is newer or mixed, or the same at a higher `generation`. A consumer merges the `statuses` of each settlement it applies into the statuses it keeps, one context at a time: the entry with the later `created_at` stands, on an equal one the settlement's where it is applied whole and the kept one where it changes those statuses alone, and a context the settlement leaves out stays as kept (the Legion daemon's `ClassifySettlement` and `mergedStatuses`, `packages/daemon/internal/classify/settlement.go`). Dispatch's CI reconcile records the statuses from GitHub's read of each open head, since GitHub's `status` webhook event names no pull request. `fixtures/checks-settlement/listener-rules.json` holds a settlement with statuses.

## Slack Topic Hierarchy

The Slack receiver publishes channel-level and thread-level topics. Consumers
subscribe at the granularity they need using wildcard patterns.

### Base subjects

| Helper | Example output |
|--------|---------------|
| `slackSubject(team, channel, kind)` | `notifications.slack.T01234567.C0A0DHVU8HE.message` |
| `slackThreadSubject(team, channel, threadTs, kind)` | `notifications.slack.T01234567.C0A0DHVU8HE.thread.1234567890_123456.message` |

### Published topic patterns

| Event type | Published topic(s) |
|-----------|-------------------|
| Channel message | `notifications.slack.{team}.{channel}.message` |
| Channel mention (`app_mention`) | `notifications.slack.{team}.{channel}.mention` |
| Thread reply (message) | Channel topic + `notifications.slack.{team}.{channel}.thread.{normalized_ts}.message` |
| Thread mention (`app_mention` in thread) | Channel topic + `notifications.slack.{team}.{channel}.thread.{normalized_ts}.mention` |
| Standalone message (no `thread_ts`) | Channel topic only (no thread envelope) |

**Thread timestamp normalization:** Slack `thread_ts` values contain dots
(e.g., `1234567890.123456`) which conflict with NATS segment separators. The
`slackThreadSubject` helper normalizes by replacing `.` with `_`
(→ `1234567890_123456`), making the thread identifier a single NATS segment.

### Subscription granularity

| Want | Subscribe to |
|------|-------------|
| All events in channel | `notifications.slack.T.C.>` |
| All messages in channel | `notifications.slack.T.C.message` |
| All mentions in channel | `notifications.slack.T.C.mention` |
| All events in specific thread | `notifications.slack.T.C.thread.1234567890_123456.>` |
| Only messages in thread | `notifications.slack.T.C.thread.1234567890_123456.message` |
| Only mentions in thread | `notifications.slack.T.C.thread.1234567890_123456.mention` |
| All threads in channel | `notifications.slack.T.C.thread.>` |

### Deduplication

A session subscribed to both `notifications.slack.T.C.>` and a specific thread
topic receives each event **once** (not duplicated), because both envelopes
share the same `dedupe_key` and the listener deduplicates by
`(dedupe_key, session_id)`.
