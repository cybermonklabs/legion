# @legion/contracts

This package has no release of its own, so nothing renders its changelog entries: each stays
readable as the fragment file that holds it, under `.changes/unreleased/`. `CHANGELOG.md` is the
history before that and stops where the fragments begin.

## Commands

Run each from this directory.

- `bun test`; one file: `bun test src/dispatch-tools.test.ts`.
- `bun run typecheck` and `bun run lint`.
- `bun run gen:go` creates missing output directories and rewrites the files `scripts/gen-go.ts` generates.
  `bun run check:go` names a stale one and writes nothing.
- `bun run gen:api` renders `src/dispatch-api.generated.ts` and `src/dispatch-api-v2.generated.ts`
  again; a default developer `bun install` at the repository root runs it through the root
  `package.json`'s postinstall. CI installs pass `--ignore-scripts` and use explicit producers.

## Generated files

Change the source and regenerate; never edit these by hand.

- `scripts/gen-go.ts` writes, in `packages/envoy`, `listenerwire/envelope_generated.go` (the
  envelope), `internal/contracts/generated.go` (its aliases and every shared constant),
  `internal/dispatch/toolspec/dispatch_tool_*_generated.go` (one per `src/dispatch-tools.ts` tool)
  and `dispatch_tools_head_generated.go` (the first tool; each entry links to its successor),
  `internal/dispatch/pmdoc/schema_generated.go` (from `schemas/block-schema.schema.json`),
  `internal/dispatch/text/dashboard-pages.json` (a copy of `src/dashboard-pages.json`, which the
  server embeds) and `internal/dispatch/api/issue_tree_history_fields_generated_test.go` (the
  inventory of the issue tree's members at a stored version, from
  `src/dispatch-api-history-absent.ts`, which only the api package's tests compile), and here
  `src/block-schema.generated.ts`.
- `src/dashboard-pages.json`, the dashboard's pages file, is written from the dashboard's route
  table by `bun web/src/features/refs/dashboard-pages-file.ts --write` in `packages/dispatch`.
- `schemas/dispatch-openapi/` (`/api/v1`) and `schemas/dispatch-openapi-v2/` (`/api/v2`)
  hold one generated file per path and component, plus fixed metadata.
  In `packages/envoy`, `go run ./cmd/dispatch openapi` updates those entries.
  `go run ./cmd/dispatch openapi --check` refuses a changed, missing or extra entry.
  A conflict in an entry resolves by running `go run ./cmd/dispatch openapi` in
  `packages/envoy` after the sources merge and build, never by hand, and CI's
  `//packages/envoy/cmd/dispatch:openapi_check` checks both trees with `--check`.
  The default developer root postinstall and `bun run gen:api` assemble the ignored
  `schemas/dispatch-openapi.json` and `schemas/dispatch-openapi-v2.json` from them.
  The assembled bytes match the Go emitter.
  Bazel's own install (`bazel/bun/repositories.bzl`) skips that postinstall (`--ignore-scripts`)
  on every machine, so `//packages/contracts:api_generated` runs `scripts/gen-api.ts` once, in a
  cached action, and each Bun target that reads an assembled document takes its output as the
  overlay of its copy (`API_GENERATED` in `bazel/bun/defs.bzl`).
  Go contract tests read entries directly through Dispatch's `packages/envoy/internal/dispatch/openapifiles` package.
- `src/dispatch-api.generated.ts` and `src/dispatch-api-v2.generated.ts` are rendered from those
  documents, one each, by `scripts/gen-api.ts` and are in no commit, so two branches that each add
  a route never edit one generated file. The default developer root postinstall renders both;
  CI installs skip lifecycle scripts and use explicit producers. The `typecheck` script of every
  package that compiles one renders them first, so `bun run typecheck` reads the documents the
  tree holds. A `tsc` run directly, or an editor, reads the last render: run `bun run gen:api`
  after a pull or a branch switch that changes a document. Only type checks read the modules:
  `src/dispatch-api.ts` and `src/dispatch-api-v2.ts` re-export them with `export type *`, so a type
  check in a tree where no producer has rendered them fails naming one.
- `scripts/adopt-api-layout.sh` removes the generated aggregates and TypeScript modules
  from a merge of main into an older branch, with git or jj.

## Browser snippet authority and accounts

Both snippet routes keep the JSON `{snippet}` unchanged.
Responses with source also carry `X-Dispatch-Snippet-Repository-ID` and `X-Dispatch-Snippet-Validity-Ms`.
The validity is remaining authority in whole milliseconds, rounded down.
`readGitHubSnippetMetadata` reads those headers with the request's start time.
Missing, non-decimal, unsafe or spent values return null.
Valid metadata holds `repositoryId` and `deadline`, measured from request start.
`GitHubSnippetRead` pairs the unchanged wire answer with that client-only metadata.
A cache hit never restarts the deadline.

`AuthenticatedUser.principal_key` is optional on `/auth/whoami`.
It is an opaque purpose-signed key of the verified issuer and subject, not an email address or an access grant.
A signing-key rotation changes it and discards retained browser answers.
Older clients ignore the added field.
Without a verified principal, the field is absent.

`DELETE /api/v1/me/github-account` and `DELETE /api/v2/me/github-account` answer the existing `GitHubAccountStatus` shape.
They end only the caller's own connection generation and reader proofs.
The v2 route uses the existing keyed-write path.
Both versions require a verified browser principal and a same-origin request.
The GET route's identity refusals also apply to DELETE.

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
| PR opened/closed/merged, or out of the merge queue (a `dequeued` payload has an optional `reason`, GitHub's word for why the pull request left the queue; an `auto_merge_enabled` or `auto_merge_disabled` payload has GitHub's `reason` too) | `notifications.github.{owner}.{repo}.pr.{number}` |
| PR check settlement | `notifications.github.{owner}.{repo}.pr.{number}.checks` |
| PR head conflicts with its base: a copy on each subscribed session's own consumer, not a broadcast | logical `notifications.github.{owner}.{repo}.pr.{number}.merge_state` |
| PR comment | `notifications.github.{owner}.{repo}.pr.{number}.comment` |
| PR review | `notifications.github.{owner}.{repo}.pr.{number}.review` |
| Merge group checks requested or destroyed (a `destroyed` payload has an optional `reason`: `dequeued`, `invalidated` or `merged`) | `notifications.github.{owner}.{repo}.merge_group` |
| Issue event | `notifications.github.{owner}.{repo}.issue.{number}` |
| Issue comment | `notifications.github.{owner}.{repo}.issue.{number}.comment` |
| Mention (repo-level) | `notifications.github.{owner}.{repo}.mention` |
| Mention (resource-level) | `notifications.github.{owner}.{repo}.{type}.{number}.mention` |
| Actions job finished on the default branch, of a run with no PR (`githubJobSubject`) | `notifications.github.{owner}.{repo}.job.{run_id}.completed` |
| Workflow run with no PR (`githubWorkflowSubject`) | `notifications.github.{owner}.{repo}.workflow.{file}.{action}` |
| The same run on the default branch, of the repository's own head (`githubDefaultBranchWorkflowSubject`) | `notifications.github.{owner}.{repo}.default_branch.workflow.{file}.{action}.{event}` |
| Repository lifecycle or visibility | `notifications.github.{owner}.{repo}.repository` |
| Installation deleted or suspended | `notifications.github.unknown.unknown.installation` |
| Repositories removed from an installation | `notifications.github.unknown.unknown.installation_repositories` |
| GitHub App authorization revoked | `notifications.github.unknown.unknown.github_app_authorization` |
| A CI delivery's copy, with `ENVOY_GITHUB_CI_COPIES=on`: `workflow_job`, `workflow_run`, `check_run`, `check_suite`, `merge_group`, `status` (its state in place of the action), and a pull request's `enqueued` and `dequeued` | `notifications.github.{owner}.{repo}.ci.{event}.{action}` |
| A watched pull request's Event Streams event, and cipher's `read` and `unwatched` of it | `notifications.github.{owner}.{repo}.stream.{number}.{type}` |

### GitHub's body on the envelope

With `ENVOY_GITHUB_BODIES=on`, the listener carries GitHub's own body on each envelope of a
non-CI kind (`pull_request`, `pull_request_review`, `pull_request_review_comment`,
`issue_comment`, `issues`, `sub_issues`, `push`, `merge_group` and the four authority kinds),
every mention copy among them, beside the capped `payload`:

- `github_event`: the delivery's `X-GitHub-Event`;
- `github_body`: GitHub's body as GitHub sent it, a JSON text, read whole, or, in its place,
- `github_body_omitted`: the marker of a body the hub cannot take in one message (its envelope
  within 8 KiB of the hub's max payload, or refused as too large), or of a body that holds an
  object of another repository (a cross-repository sub-issue, an issue transferred out): why, the
  body's `body_bytes`, the `event`, `action`, `delivery` and `repository`, and the delivery's
  object, to read once from GitHub: `object_id` and `number` (a pull request, review, comment or
  issue), `head_sha` (the head the object was made at), `object_name` (a push's ref, a merge
  group's head ref), and
  for a push its `before`, `pusher`, `sender` and `head_subject`. A marker keeps the capped
  `payload`.

The CI kinds, a finished Actions job and a workflow run carry neither: their body is the CI
copy's. Go readers take the body through `githubbody.Of` (packages/envoy/githubbody), which
refuses a body of another repository or number than its subject's; an envelope with neither
field comes from a listener with the bodies off, and its reader reads `payload`.

### Subscription granularity

| Want | Subscribe to |
|------|-------------|
| All events for PR #42 | `notifications.github.acme.widgets.pr.42`, `notifications.github.acme.widgets.pr.42.>` |
| All PR events in repo | `notifications.github.acme.widgets.pr.>` |
| Every kind in repo but `ci` and `stream` | `notifications.github.acme.widgets.>` |
| CI copies in repo | `notifications.github.acme.widgets.ci.>` |
| Event Streams events in repo | `notifications.github.acme.widgets.stream.>` |
| Exact resource topic | `notifications.github.acme.widgets.pr.42` |

The `>` wildcard matches one or more following levels.
The `*` wildcard matches exactly one level.
A session's topic reaches `ci` or `stream` subjects only when it names that kind as its kind: a `*` or `>` before the owner position, a `>` at the owner or repository position, or a wildcard at the kind position does not reach them.
A `*` in the owner or repository position does: `notifications.github.acme.*.ci.>` receives the CI copies of every repository of `acme`, and `notifications.github.acme.*.stream.>` its Event Streams events.
The Legion daemon names `stream.>` for each repository it reads and excludes raw CI copies.
Dispatch's narrowed intake filters exclude both kinds.

`{owner}` and `{repo}` are each one level: a dot in either is written `_`, as
`sanitizeSubjectSegment` writes one, so `sjawhar/.github` publishes under
`notifications.github.sjawhar._github`. The spelling is lossy (`a.b` and `a_b`
share one), so a consumer takes the repository from the payload's `repo`.

### Repository authority payloads

These events retain the existing envelope and delivery deduplication key.
Their payload remains a flat JSON object of strings, so existing readers can decode it.
Readers ignore unknown kinds and fields.
The numeric repository id identifies the repository even after a rename or transfer.

- `repository`: `kind`, `action`, `repo`, `repository_id` and optional `installation_id`.
  The actions are `created`, `deleted`, `renamed`, `transferred`, `publicized`, `privatized`, `archived` and `unarchived`.
- `installation`: `kind`, `action`, `installation_id`, optional `account` and optional comma-separated `repository_ids`.
  The actions are `deleted` and `suspend`.
- `installation_repositories`: the same installation fields, with action `removed`.
- `github_app_authorization`: `kind`, action `revoked`, `github_user_id` and optional `sender`.

The listener publishes no unsupported action.
An installation list longer than 2,048 characters becomes `repositories_truncated: "true"` instead of a partial list.
Dispatch then invalidates every repository.
Events can only end authority.
A `publicized` event does not grant public source.

The Dispatch browser stream carries `github_repository.invalidated` in the transaction that applies a repository or installation event that names repositories, or every repository.
Its payload is `{repository_ids: string[], every_repository: boolean}`.
The ids are numeric GitHub ids as decimal strings, matching `X-Dispatch-Snippet-Repository-ID`.
When `every_repository` is true, the array is empty and every repository is affected.
This ownerless event wakes no agent, changes no document and grants no access.
A page built before the type existed reads it as an unknown event and offers a reload.
`GitHubRepositoryInvalidatedPayloadSchema` accepts additional fields for rolling releases.

### CI check settlement

`notifications.github.{owner}.{repo}.pr.{number}.checks` publishes once a commit of the pull request has its recorded checks and suites settle after the quiet period, whether or not that commit is still the head. The payload's `sha` names the commit, and a consumer decides which commit a settlement stands for.

The payload's `check_runs` names the latest run of each check that has a run id, as `{name, id, conclusion, app_id}`, sorted by name. `conclusion` is GitHub's own word for that run (`success`, `failure`, `neutral`, `cancelled`, `skipped`, `timed_out`, `action_required`, `startup_failure` or `stale`), passed on as GitHub gave it, a word GitHub adds later included; `fixtures/checks-settlement/listener-rules.json` holds one, `a_conclusion_github_adds_later`. It is left out where the listener's record holds no word for the run, and a listener of an earlier release sends it for no run. `app_id` is the id of the GitHub App that posted the run, a number, as a base branch's rules name a required check's App (`integration_id`). It is left out where the listener's record names no App for the run, a listener of an earlier release sends it for no run, and the snapshot does not include it. A consumer shows a check by its word and decides by the groups, not by the word: the groups `failed`, `running`, `passed`, `queued`, `cancelled` and `skipped` are the listener's rule, so a word a consumer does not know still lands in one group, and a completed run whose word the listener does not know is in `failed`. `skipped` names each check whose run GitHub concluded `skipped` or `neutral`, neither of which proves a pass: a `skipped` run ran nothing on the commit, and a `neutral` run ran and proved nothing, so a consumer that names them apart reads the word. A listener of an earlier release puts a `neutral` run in `passed`.

The payload's `concluded_runs` names each check whose latest run GitHub concluded exactly `skipped` while an older run of the same name (a lower id) concluded otherwise, as `{name, id, conclusion, group}` of the newest such older run, sorted by name. A workflow run of the `pull_request` event can skip a job that a `workflow_dispatch` run of the same commit runs, and the skipped job's check run can have the higher id, so `check_runs` and the groups name the skipped run and say nothing of the dispatched run's result. `conclusion` is GitHub's word for that older run, and `group` is the group the listener's rule puts that run in: `passed`, `failed`, `cancelled`, or `skipped` for a `neutral` run. A consumer decides by `group`, as it decides by the groups, not by the word. A `neutral` run is not skipped here: a check whose latest run is `neutral` has no entry, and a `neutral` older run under a `skipped` one is an entry in the group `skipped`. `check_runs`, the groups and `failing_checks` are the same with the field and without it. The field is left out when no check has such a run; `fixtures/checks-settlement/failed-run-under-skipped-run.json` holds a settlement with it. A consumer of an earlier release ignores the field and decides as before, and a listener of an earlier release sends it for no check.

The payload's `check_runs_by_app` names the newest run of each check name by each App that the listener's record holds, as `{name, id, conclusion, app_id}`, sorted by name and then by `app_id`, each entry as `check_runs` writes one. A base branch's rules can take a required check from one App alone (`integration_id`), and `check_runs` names a check by its newest run whatever App posted it, so a newer run of the name by another App takes the place there of the run of the App the rules name; a consumer that judges such a rule reads that App's run here. The field is left out where it would name the runs of `check_runs` alone, as on a commit where every check has runs of one App, and a consumer then reads `check_runs` as each App's newest run. `check_runs` still names each check once, by its newest run, since the Legion daemon's decoder refuses a settlement whose `check_runs` names a check twice, and `check_runs`, the groups and `failing_checks` are the same with the field and without it. `fixtures/checks-settlement/runs-of-two-apps.json` holds a settlement with it. A consumer of an earlier release ignores the field and decides as before. A listener of an earlier release sends it for no check: its record keeps one run per name, and its next write of a record drops the runs of other Apps that a later listener kept there.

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
