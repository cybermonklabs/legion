# Activity

Activity shows recorded agent activity across issue trees, a project, all projects visible to the store reader, or a set of experiments.
Open Timeline to scan activity by issue or experiment.
Expand a row to see its roles, 50 at a time by active effort, and expand a role to see its sessions.
Open Ask from the header, with Cmd/Ctrl+K, or from a row in the Timeline inspector.
Authenticated Activity responses carry `Activity-Revision`, and the app prompts you to reload when the revision changes.

## Build and run

From the repository root:

```sh
bun install --frozen-lockfile --ignore-scripts --filter @legion/activity
cd packages/activity
bun run build
bun run build:server -- ./dist/server
```

To run the package's tests (`bun test` in `packages/activity`), install the whole workspace with `bun install --frozen-lockfile --ignore-scripts` instead: the design tests read Dispatch's styles, which need Dispatch's own packages.

The store tests send SQL to a ClickHouse server kept for tests, and they skip without its HTTP URL.
There are two kinds: cases that read `ACTIVITY_TEST_CLICKHOUSE_URL`, and the store-fixture cases (`storeTest` in `server/sources/store-fixture.test-helper.ts`), which read `ACTIVITY_TEST_STORE_URL`, such as `http://127.0.0.1:8123/`.
A test file that holds either kind is named `*.clickhouse.test.ts`; `scripts/source-names.test.ts` fails a test file that reads either variable or uses `storeTest` under another name.
`bazel test //packages/activity:bun_test_clickhouse` runs every `*.clickhouse.test.ts` file, starts the repository's test server (`//bazel/clickhouse:server`) and gives both variables its URL; CI runs that target.
Its check (`scripts/clickhouse-cases-check.py`) fails the target when a case skips, when no case runs, when a `*.clickhouse.test.ts` file runs no case, or when a case asserts nothing.

The store-fixture cases never read `TRANSCRIPT_STORE_URL` or `ACTIVITY_TRANSCRIPT_STORE_URL`, which name the production store, and they need no credential.
The first of them creates the empty `transcripts` database that the store's reader names, when the test store does not have it.
A URL whose host is not a loopback address is refused unless `ACTIVITY_TEST_STORE_ALLOW_REMOTE=1` is also set.
The store tests (`*.clickhouse.test.ts`) skip unless `ACTIVITY_TEST_CLICKHOUSE_URL` names such a server.
`scripts/test-clickhouse.sh COMMAND...` starts a private server from the repository's test server config (`bazel/clickhouse/`), sets both variables and the `transcripts` database, runs the command here, and removes the server after, for example `scripts/test-clickhouse.sh bun test server/surfaces/experiment/grades.clickhouse.test.ts`.
It runs the `clickhouse` binary on `PATH`, or the one `CLICKHOUSE` names, gives the server 60 s to answer, and passes SIGTERM, SIGINT or SIGHUP to the command as SIGTERM before it removes the server.
That config sets `memory_worker_use_cgroup` to 0; a server without it, in a container shared with other processes, counts their memory against its own limit and refuses every query with code 241.

The server build writes `activity-server.js` and `surface-launcher.js`. Keep them in the same directory: the service runs the second in a worker thread to start each surface child, and it refuses to start without it.

Run `bun ./dist/server/activity-server.js` with the following environment:

- `ACTIVITY_WEB_DIST`: absolute path to the generated `web/dist` directory.
- `ACTIVITY_DB_PATH`: path to a SQLite database in a directory private to the service. Put it on a memory-backed path, such as a directory in `/dev/shm`: reads need its pages in memory, and the kernel can evict a disk file's pages. Do not put it on a network filesystem such as virtiofs: there each page SQLite reads is a round trip, so a publish can run many times longer than on a local disk. A box restart empties a memory-backed path; the service then creates the file again, and its writer fills it on the first refresh. Change effect keeps its Git mirrors in `change-effect-mirrors/` in the same directory; make that a link to a directory on disk, so the mirrors use no memory and are kept, and make the link again before each start, since a box restart removes it too. The service keeps the Experiment comparison's answers beside it, in `<ACTIVITY_DB_PATH>.answers` with its `-wal` and `-shm` files, at most 32 MiB of answers, and empties that file at each start.
- Pair `ACTIVITY_TRANSCRIPT_STORE_URL` with `ACTIVITY_TRANSCRIPT_STORE_TOKEN_FILE` or `ACTIVITY_TRANSCRIPT_STORE_IDENTITY_URL`.
- Pair the deployment’s `TRANSCRIPT_STORE_URL` with `TRANSCRIPT_STORE_TOKEN_FILE` or `TRANSCRIPT_STORE_IDENTITY_URL`.
  A token file holds the credential. An identity URL obtains it from Google metadata.
  Set one credential setting per endpoint that requires authentication.
  When both URLs are set, the service selects the Activity URL and uses its credential.
  If only the other endpoint has a credential, startup reports which settings the selected endpoint needs.
- `ACTIVITY_PORT`: loopback port. The default is 8788. Set it to 0 to use a port the operating system selects.
- `ACTIVITY_REVISION`: revision of the deployed artifact. The preview route reports `unversioned` if no revision is set.
- `ACTIVITY_DISPATCH_URL`: Dispatch web origin for issue links, for example `https://dispatch.example.com`. Change effect also uses it to recognize a Dispatch link to a change's record.
- `ACTIVITY_CHANGE_EFFECT_REPOSITORIES`: comma-separated `owner/name` repositories that Change effect mirrors, beside the repositories of its configured cases. Each refresh fetches a treeless mirror of each one into `change-effect-mirrors/` next to `ACTIVITY_DB_PATH`.
- `ACTIVITY_GIT_TOKEN_FILE`: file that holds a GitHub token that can read those repositories' contents. The refresh reads it at each git call and passes it to git over HTTPS. Without it, git uses the host's own credentials.
- `ACTIVITY_REFRESH_HOURS`: number of hours retained in the read model. The default is 192.
- `ACTIVITY_REFRESH_SECONDS`: delay between refreshes, in whole seconds. The default is 300. The most is 2147483 (about 24.8 days), the longest delay a timer holds; the service does not start with a larger value.
- `ACTIVITY_REFRESH_TO`: fixed UTC end time for a replay. Leave it unset for normal operation.
- `ACTIVITY_READ_WORKERS`: number of surface reads that run at the same time. Each read runs in its own worker process. The default is 2; set at least 2 in a deployment, because with 1 a read waits behind a slow read until it ends or passes its deadline. The service starts one more worker, so a worker that it stops at a request deadline has a loaded replacement. Each worker loads the saved generation's activity timestamps, so memory increases with this number. Reads that wait on the transcript store run in `max(1, ACTIVITY_READ_WORKERS - 1) + ACTIVITY_READ_WORKERS` further workers, which do not load them. A worker that stops before it loads the read model starts again after 1 s, and the wait doubles with each further such stop in a row, up to 30 s. The service logs each stop.
- `ACTIVITY_READ_WORKERS`: number of surface reads that run at the same time. Each read runs in its own worker process. The default is 2; set at least 2 in a deployment, because with 1 a read waits behind a slow read until it ends or passes its deadline. The service starts one more worker, so a worker that it stops at a request deadline has a loaded replacement. Each worker loads the saved generation's activity timestamps, so memory increases with this number. A worker that stops before it loads the read model starts again after 1 s, and the wait doubles with each further such stop in a row, up to 30 s. The service logs each stop.
- `ACTIVITY_ISSUE_ROWS_DISPATCH` and `ACTIVITY_ISSUE_ROWS_GH`: the `dispatch` and `gh` commands that `GET /api/issue-rows?issue=KEY` runs, with this host's logins, to read an issue's tree for the Dispatch issue page's chart. Set both or neither; without them, each read of that route fails and names them. Each answer leaves out the issues of projects Activity does not show, with their titles, comments, documents, sessions and pull requests, and the pull requests of repositories it does not show, and counts none of them. A title, document name or slug, session title or host, plan task id, milestone id or missing-record reason that names a project or repository Activity does not show gives way to a fixed word or an id. Such a name is found as an issue key in capitals of any project; as a key in any case after no letter (`priv-2`, `v2priv-2`), or the key alone in capitals, of a project that the read's records name as an issue, or whose own file a comment cites; as a key in any case at the start of a word (`zed-9`) of a project that only the records' words name, in capitals; as `owner/name#n` or a GitHub address of any repository, and as `owner/name` or `name#n` of a repository that the records name; and, in a document's slug, in the slug's own form (`owner-name`, `name-2`, `priv`), where a key of a project that the read's records name as an issue, or whose own file a comment cites, is found after a letter too (`xpriv-2a`). Known limits: a lower-case key of a project that no record names in capitals is not found, and neither is a bare `owner/name` of a repository that no record names. A repository that only a deploy's link names is not looked for in other words: when the reader may not see it, the deploy links to its commit instead, but a title that names that repository as `owner/name` or `name#n` still shows (as `owner/name#n` or a GitHub address, a title names it as it names any repository, and gives way). The slug's own forms are looked for only in a document's slug, so a title such as "Port secret-repo" still shows. In a slug, the key of a project that the records name as an issue, or whose own file a comment cites, gives way right after a letter too, so a slug such as `beta-2-notes` gives way when such a project `A` is not shown. A deploy of a `legion-<project>` program shows only to a reader who sees that project, and a deploy whose link names what Activity does not show links to its commit in the root's repository instead, or is left out when the root names no repository. A session's transcript span counts only its stretches of work on issues shown. `ACTIVITY_ISSUE_ROWS_CACHE` is the directory for the records it keeps, the issues' event logs and the pull requests' records (default: `issue-rows-cache` in the directory of `ACTIVITY_DB_PATH`, which every read worker shares). A read refuses a directory that another account owns or can use, and keeps each file readable by the service's account alone. With the commands set and neither setting, each read of that route fails and names them. `ACTIVITY_ISSUE_ROWS_MILESTONES` names the Dispatch file of a root's milestones, as `ISSUE-1:file-name-{key}`; unset, none is read. Each read worker keeps its own reads, so one tree can be read once per worker.
- `ACTIVITY_LEGACY_EXPERIMENT_HOST` and `ACTIVITY_LEGACY_EXPERIMENT_ROOT`: optional host and absolute trials directory without a trailing slash. Set both or neither.
- `ACTIVITY_SPAN_VIEW`: the store's span view, as `database.view`. The default is `langfuse_views.langfuse_spans`. Each refresh reads from it the experiment pod sessions that carry an `experiment:` tag and that no transcript names, such as a run with one model call, and counts them in the Experiment page, the Experiment chooser and the Timeline. The counts are partial, and the Experiment page, the chooser and the Timeline say why. The view is outside the store's backups, so a restored store lacks it until the store's schema loader makes it again; until then the coverage says which span members the refresh kept. The first refresh after the view returns reads the spans of the whole window once. A change of the setting makes the next refresh read every experiment member of the window again.
- `ACTIVITY_EXPERIMENT_PROJECT`: the Dispatch project key that the Experiment page's scoped merge facts read is asked for. Without it the merge facts are not read, and the page's merges read unknown.

Ask needs a model for questions that no server-owned read answers and for exploratory SQL.
Set `ACTIVITY_MODEL_GATEWAY_URL` to the HTTPS gateway URL and `ACTIVITY_ASK_MODEL` to an available model.
Set one identity: `ACTIVITY_MODEL_GATEWAY_AUDIENCE` for a Google metadata identity, or `ACTIVITY_MODEL_TOKEN_FILE` for a token file.
Ask uses the same store configuration as other Activity reads. Configure a store identity with no broader grants than the team reader.
Set `ACTIVITY_ASK_SCOPE_NAMES` to comma-separated names that Ask refuses as wider scopes, such as the deployment's own company name; the built-in list holds only common words.

The Experiment page shows the record that each experiment writes of itself in MLflow.
The two grader counts come from that record: the change in point theorems and in proved functions over the window.
The work and cost per point theorem and per proved function divide the agent work and model cost by those changes, and a comparison's proof rates divide those changes by the agent work and the model cost.
Without the URL, the experiment name and one of the audience or the token file, the record and both counts read unknown, so those per-proof figures and rates read unknown too, and the page names the missing setting.

- `ACTIVITY_MLFLOW_URL`: HTTPS address of the MLflow server, for example `https://mlflow.example.com`.
- `ACTIVITY_MLFLOW_EXPERIMENT`: name of the MLflow experiment that holds one run for each experiment ID.
- `ACTIVITY_MLFLOW_AUDIENCE`: audience of the Google ID token that the service sends to MLflow, when an identity-aware proxy is in front of it. The service gets the token from its host's metadata server.
- `ACTIVITY_MLFLOW_IMPERSONATE`: email of a service account that the proxy admits, for a host whose own account the proxy refuses. With `ACTIVITY_MLFLOW_AUDIENCE`, the service gets an access token for the host's own account from the metadata server, and with it asks IAM Credentials for an ID token of this account. The host's account needs leave to make ID tokens for that account.
- `ACTIVITY_MLFLOW_TOKEN_FILE`: file that holds a bearer token for MLflow, in place of the audience.

Set one identity: `ACTIVITY_MLFLOW_TOKEN_FILE`, or `ACTIVITY_MLFLOW_AUDIENCE` with an optional `ACTIVITY_MLFLOW_IMPERSONATE`.

Set `ACTIVITY_DISPATCH_URL` in a browser deployment so issue links open Dispatch on the web.

The listener binds to `127.0.0.1`.
Put an authenticated edge in front of it.
The edge must remove any caller-supplied `Tailscale-User-Login` header and set it to the verified login.
Only grant access to callers who can see the store reader's full data.
Do not expose the SQLite file or its journal files.

For browser development with synthetic data, run the fixture and Vite in separate terminals from `packages/activity`:

```sh
bun web/test/timeline-fixture.ts 8789
ACTIVITY_PORT=8789 bunx --no-install vite --host 127.0.0.1
```

Use the URL Vite prints. The fixture does not read the store.
To use real data in a browser, run the built service behind the authenticated edge.

## Read with an agent

Get `/api` from the authenticated preview for the [agent guide](server/agent-guide.md).
Get `/api/openapi.json` for the routes and schemas in that build, and `/api/v2/openapi` for its routes under `/api/v2`.
A root and any `related` keys select the named issues and their descendants.
Do not combine roots with a project, `scope=all`, or experiments.

For example, use `/api/timeline?root=DEMO-17&related=DEMO-25&hours=24` to read one day for two roots.
`hours=24` (the default) or `hours=168` ends at the current generation's data cut, not at the caller's clock.
Use explicit UTC `from` (inclusive) and `to` (exclusive) to request a fixed historical window.
`receipt.window` reports the bounds actually read. If retention covers only part of the requested window, the receipt reports partial read-model coverage.

Use `experiment=trial-one&experiment=trial-two` to select experiments instead of issues.
The Timeline response has an `experiments` page for this selection. For role, session, and transcript detail, pass `experimentId` instead of `issue`.
Experiments have transcript evidence, not Dispatch issue events.
Ask counts sessions or reads a named session's transcript in the selected experiments.
Other questions can explore their sessions and activity with SQL.
An empty answer says whether the snapshot has none of the selected IDs or the selected experiments have no sessions in the window.
If no experiment refresh has finished, Ask reports that the result is unknown.

Ask reads working and waiting time through `session_time`, which holds each session's measured time once over the selection. For issue selections, `issue_session_time` holds each session's measured time inside one issue's belonging periods. Both use the Timeline's measurements, including any measured portion of an open session and any earlier period kept during remeasurement. Ask opens with the Timeline's coverage notes for the sessions in the answer. If Ask cannot identify those sessions, it labels the notes as coverage for the entire selection. Ask reports an empty or zero time result as unknown when there are no work measurements, work coverage is incomplete, some time has unknown classification, or the snapshot cannot confirm how many sessions are unmeasured. `session_activity` records moments of activity. Ask requires a measured duration or recorded span endpoints for a duration query.

1. Read `/api/timeline/summary` for totals or `/api/timeline` for buckets and the first issue page. Issues (and experiments) come in order of their active effort in the window, highest first, then by key.
2. Read `receipt.coverage` before interpreting a zero or an empty list.
3. Use the returned continuation as `cursor`. Repeat the same scope and window selector. A later page has only its rows and the receipt: the totals and the density are on the first page.
4. For detail, repeat the same selection and pass `receipt.generation` as `generation`. On a conflict, reload Timeline before you continue.

`receipt.publishedAt` is when the generation was published. `receipt.refreshError` is set when the last refresh failed; the data is then the last good generation.
`receipt.dataThrough` is the exclusive end of the generation's read window. `receipt.window` is the part of the selection actually read, and a source's `receipt.coverage` entry says, in its `state`, whether that source is complete, partial or unknown. A rolling refresh moves `dataThrough` to the refresh's start; a fixed replay (`ACTIVITY_REFRESH_TO`) keeps it, also days before `publishedAt`. `receipt.ageLimitSeconds`, when present, is how old the data gets in normal running, in seconds after `dataThrough`: the configured wait between refreshes (`ACTIVITY_REFRESH_SECONDS`) plus twice the median time, from observation to publication, of up to the last 9 successful refreshes, rounded up to whole seconds. That covers the refresh that made the data and the refresh that replaces it. A refresh slower than usual can pass it. After a service restart, if the writer can reuse its saved generation, it waits out any remaining part of the refresh interval. Otherwise it starts its refresh after its setup.
After a restart on an empty read model, reads answer 503 `warming` with the first build's stage and `Retry-After` until the first generation is published; wait that many seconds and read again. A read can also answer 503 `model_building`, which means the same.
If the first build's refresh failed, reads answer 503 `model_unavailable` with the reason and when the next try runs, and `/healthz` answers 503 `unavailable`.

A route outside `/api/v2` answers HTTP 400 and names the field in `error.field` when it rejects an undeclared query parameter; a route under `/api/v2` answers 400 `QUERY_KEY_UNKNOWN` with the parameter in `key` and the parameters it reads in `declared`.

Session identity includes the host and session ID.
A membership link alone does not prove activity on that issue at a given time.
Use classified work time only where interval coverage supports it.
`timeByState` gives milliseconds for each classifier state, not total active work.
`timeByPart` groups measured milliseconds into work, waiting, stalled, interrupted, residual gaps, outside the classifier, and unknown.
Work includes model and tool time only. Both fields are `null` if no time is measured.
The receipt lists the classifier versions for hosts in the selected population.
`receipt.workRule` states in plain text when a session's work counts toward a row and a total.
`partialWorkSessions` counts sessions whose own work in the window may be missing.
It includes sessions with no certified time and sessions whose available earlier measurement does not cover their work in the selected window.
A session may also be incomplete when its last record is within an hour of its certified frontier and the window extends past that frontier.
The import's lag alone marks no session. `activityThrough` reports it.
A host is idle when its newest record and import time are both more than half a day before the window's end.
An idle host does not bound `activityThrough`. Its `transcripts` coverage line says when it received its last record.
When every host is idle, `activityThrough` is the window's end.
A row's `marks` hold at most one event per bucket, with a pull request event taking priority over an alert for a compaction, a failure or a request for changes.
`/api/timeline/markers` lists the events Activity can show for the selection.
If a project loses visibility proof, the receipt reports `visibility_proof_lost` for affected selections and the response withholds that project's stage and pull marks until a certified refresh restores them.
The receipt reports a missing coverage record as `no_coverage_record` and a missing clock bound for the observation as `utc_unbound`.
The receipt reports hours that still use an earlier measurement and how many sessions contribute those hours.
On a session row, `workBeingMeasuredAgain` marks work that may change when the store measures the session again.
A project receipt compares sessions in both refreshes on each closed UTC day.
It warns when recorded working hours decrease by more than 0.1% or a session loses all its recorded work that day, even if gains from other sessions offset that loss.
The warning gives the previous hours of affected sessions still waiting for a new measurement.
A transcript's last recorded timestamp does not establish when the session stopped.
A session row's `startedAt` and `endedAt` bound the session's recorded time in the generation, with `endedAt` exclusive; they are not when the session began or stopped outside the generation.
`activityThrough` gives the earliest confirmed transcript import time for the row, or `null` if a participating host has no confirmed cutoff.

## Reproduce the comparison calibration

The calibration scores observed pairs of different periods in each experiment: an unchanged score, and a doubled score with the compared values doubled.
The unchanged case uses the recorded period as observed, including ordinary changes and incidents in that period.
Pairs can share hours, so their counts are not independent samples.

The share pairs come from the archived study. Its readers load an experiment pool configuration and input manifest, check the configuration digest, verify each recorded input against the manifest, and refuse unlisted input paths:

```bash
set -o pipefail
bun scripts/prepare-comparison-calibration.ts \
  "$STUDY_DIR" "$POOL_CONFIG" "$POOL_CONFIG_SHA256" "$POOL_MANIFEST" \
  | bun scripts/calibrate-comparison.ts --with-folds
```

The study's inputs are no longer kept. `server/compare/share-pairs.fixture.ndjson.gz` holds its scored pairs, with each experiment renamed in the same sort order and its windows moved to a made-up epoch (00:00Z on the first of month k + 1 of 2001 for the k-th experiment, lengths and order unchanged), and `server/compare/calibration-records.test.ts` fits the shipped share records from it.

The merge-rate pairs come from each experiment's hourly table (`hour`, `work_ms`, `merges`), named in a manifest with its size and SHA-256. `work_ms` must be the agent work and `merges` the merged pull requests that the item route gives for that clock hour (`total.parts.work` and `merged_pulls.merges` of a one-hour window), so that the pairs score the same numbers a verdict reads. Each pair is scored by the comparison itself, as its merge rate's |difference| / spread:

```bash
set -o pipefail
bun scripts/prepare-merge-rate-calibration.ts "$MANIFEST" | bun scripts/calibrate-comparison.ts --with-folds
```

The hourly tables stay out of this repository. `server/compare/merge-rate-pairs.fixture.ndjson.gz` holds the scored pairs as the preparation writes them: each experiment renamed in the same sort order, its run moved to a made-up epoch (00:00Z on the first of month k + 1 of 2000 for the manifest's k-th row), and one generic reason for a pair without a score. The same test fits the shipped merge-rate records from it.

The detailed report includes detection across all recorded pairs, counting every pair without a verdict in the denominator: a pair without a doubled score, and every pair of a held-out experiment that does not count.
Omit `--with-folds` to produce the aggregate records in `server/compare/calibration-records.json`, from the share pairs and the merge-rate pairs in one stream. From the two fixtures, this reproduces the file byte for byte:

```bash
set -o pipefail
gunzip -c server/compare/share-pairs.fixture.ndjson.gz server/compare/merge-rate-pairs.fixture.ndjson.gz \
  | bun scripts/calibrate-comparison.ts > server/compare/calibration-records.json
```

The fit holds out each experiment in turn. The multiplier bounds a new experiment's false alarms: an experiment has at most 5% false alarms exactly when the multiplier is at least its own 95% limit (the smallest of its unchanged scores with at most 5% of them above it), so the multiplier is the one-sided 95% upper prediction bound for one more experiment's own limit, from the experiments' own limits on a log scale with Student's t, and at least 1. A floor of 1e-6 before the log keeps an own limit of 0 finite, but for such a limit the floor's value sets the multiplier: own limits 0.98, 1, 1.05, 0.95 and 0 give 338 with a floor of 1e-3 and 1.3e10 with a floor of 1e-12, against 1.11 without the 0. It does not happen with the recorded pairs: no score is exactly 0, and the smallest own limit that enters a fit is 0.258. The bound needs two experiments, so a held-out fit needs three.
The fit uses only the experiments with at least 20 judged pairs: with fewer, an experiment has no measured own limit (one false alarm is already over 5%), and a single pair near 0 could move the multiplier by orders of magnitude.
A held-out experiment counts only when it has at least 20 judged pairs and at least two other experiments have them too; an experiment that does not count is neither a pass nor a fail.
The answer shows the largest measured false-alarm rate across the counted held-out experiments and their pooled measured detection rate, and `unjudged_experiments` names each held-out experiment that does not count, with its judged pairs, in each record and in each comparison answer.
It gives a multiplier only if at least three held-out experiments count, each of them meets the 5% false-alarm limit, their fits detect at least half of the doubled values, and at least 20 doubled values are judged.
With the same noise in every experiment (half-normal scores at scales 3 and 0.5, 10,000 simulated studies for each number of experiments from 3 to 9), a held-out experiment goes over 5% in 3.7-5.1% of folds at 100 pairs per experiment, and in 3.1-5.1% at 21-42 pairs, a conservative size: the counted held-out experiments have 20-909 judged pairs (median 190), and small experiments go over more under heavy tails and ties. So a cell meets the false-alarm limit in 85-89% of cases with 3 experiments and 57% with 9 at 100 pairs, and in 85-91% and 57-61% at 21-42 pairs.
The bound assumes log-normal own limits, so it covers less under heavy tails and ties, most at small folds. At 21-42 pairs, 5.8-7.4% of folds go over 5% with absolute Cauchy scores, 5.7-6.8% with absolute t (2 degrees of freedom), 5.8-7.4% with Pareto (shape 1) and 5.3-6.1% with log-normal (log standard deviation 2) scores, and 5.1-6.4% for all four at 100 pairs. These are the rates at 1,000 times the simulated scales, where the final minimum of 1 does not apply; at smaller scales it raises the multiplier and lowers them.
At 21-42 pairs, with 3 experiments whose scores are mostly ties (whole numbers) or 96% zeros, 7.5-12.0% go over (2.3-7.1% with 4 to 9) at the simulated scales. At 1,000 times those scales, more go over with 3 experiments. With the 96% zeros, 13.3-15.1% go over: when both other experiments' own limits are 0, the bound is the final minimum of 1, and almost every score that is not 0 is above it. With the ties, 28.0-33.3% go over: the bound of equal own limits x is exp(log x), which floating point can put just below x, so held-out scores equal to x count as false alarms (10.3-11.9% when a score must pass the bound by a relative 1e-9). The recorded pairs have no score of 0, no two fit experiments with the same own limit, and no held-out score within a relative 1e-9 of its fold's multiplier.
An experiment with twice the noise of four others fails its fold in 99.9% of studies at 100 pairs each, in 94.8% when only it has 20 pairs, and in 77.4% when all five have 20.
A share's threshold verdict concerns time assigned to individual issues; the merge rate's compares its difference with the multiplier times its spread.
The answer shows the whole selection values and the spread across the four equal periods separately.

### Why no record qualifies

`scripts/calibration-diagnosis.ts` reads the same pairs. For each cell, and for each measure and form over every length, it gives the oracle detection: each experiment is held to its own limit, the lowest threshold that keeps it at 5% false alarms, so no calibration of these scores, pooled or hierarchical, can detect more. It also gives the pairs whose doubled score equals or is below the unchanged one, the number of experiments like these at which the prediction bound would detect half of the doubled values (null when no number up to 1,000 does), and the held-out result after each experiment's scores are divided by its median unchanged score.

```bash
set -o pipefail
gunzip -c server/compare/share-pairs.fixture.ndjson.gz server/compare/merge-rate-pairs.fixture.ndjson.gz \
  | bun scripts/calibration-diagnosis.ts
```

The scores limit detection in six of the seven cells that meet the false-alarm limit. In those six cells, the oracle detects 10-28% of the doubled values for three issue shares and 1-4% for the merge rate. The eval tool share at 4 hours is the only cell of the seven where the oracle reaches half (53%). The merge rate's two-selection spread grows with the compared merges, so at 4 to 24 hours doubling leaves 34-79% of its scores as they were and lowers 13-51%. No number of experiments up to 1,000 reaches half in any cell, and scaling each experiment qualifies none.

Tests aimed at the two causes found here, drift over an experiment's hours and a spread that grows with the compared merges, were also calibrated on the merge rate's hourly tables, with the plan written before the results: the log ratio of the two rates, the same ratio less the linear drift from the window before the baseline, and a Poisson z score of the compared merges against their share of the work. Each ran on every pair and on the pairs with no change point in the hours before the compared window, with the same held-out experiments and limits. None meets both limits in any of the 12 merge-rate cells. On simulated hours of the same sizes with no drift, fewer than 1% of tries qualify, so removing drift is not enough: the experiment with the fewest merges gives the largest share of the judged pairs, its windows often hold no merge, and a doubling of none is none. Two of the checks in that plan failed, once each. With the compared merges multiplied by 1,000, the Poisson z score at each experiment's own limit still detected under half in the two-selection cell with eight-hour periods, on the pairs whose windows lie in one segment of the whole run (a bound, not a test that can qualify a cell): most of those pairs come from one experiment whose compared windows hold no merge. And on one simulated run whose rate moves fourfold, the drift-removed ratio before and after at 4 hours failed the false-alarm limit in one held-out experiment, though it met the limit with no drift; it met it on 19 of 20 such runs. On this data, no test tried meets both limits.
