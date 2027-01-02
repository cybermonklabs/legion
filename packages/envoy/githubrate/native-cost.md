# Native GitHub cost receipts

`githubreceipts.ReadNativeCost` (`packages/envoy/githubreceipts`) is the one reader of the receipts that Dispatch and the daemon emit.
`cmd/github-native-cost` only parses its flag, calls that reader, writes its JSON and returns its exit status.
There is no second accumulator in the command or in the daemon.

## Build and run

From the pinned checkout root, set `BIN` to an absolute path in scratch that the operator owns.
Set `MANIFEST` to the approved manifest's absolute path.

```sh
BIN=/absolute/owned/scratch/github-native-cost
MANIFEST=/absolute/path/manifest.json
go -C packages/envoy build -o "$BIN" ./cmd/github-native-cost
"$BIN" --manifest "$MANIFEST"
```

Run the binary directly, not through `go run`, which replaces the reader's nonzero exit statuses with exit 1.
The command writes one JSON result to stdout.
Its verdict is `PASS`/exit 0, `FAIL`/exit 3, or `UNKNOWN`/exit 4.
An unreadable or malformed evidence file returns an `UNKNOWN` JSON result, not an empty success.
Invalid command-line arguments exit 2.

The shared fixture manifests are `testdata/native/pass.json`, `testdata/native/fail.json` and `testdata/native/unknown.json`, relative to `packages/envoy/githubreceipts`.
Their paths resolve relative to each manifest, not the command's working directory.
Run the command on each manifest to exercise all three result statuses.
These fixtures use invented inputs and are not production evidence or an approval.

## Units

Keep these quantities distinct:

- Legacy `core_own` and `graphql_own` count accepted answered calls in the established reset window.
  They exclude 304 responses and `/rate_limit`, and can reject conflicting reset headers.
  A daemon reading omits `core_own` when its core tuple describes a different reset window from the own-call ledger.

- `http_attempts` counts sent HTTP attempts, including redirects and attempts without an answer.
  A request held before sending creates no attempt.
  The existing endpoint/repository/installation/status request counters remain counts.

- `rest_requests` counts answered REST requests, one per answer, including a 304, a refusal and `/rate_limit`.
  This is a request-unit budget, not charged REST points or a reconstruction of installation-wide quota consumption.
  An unanswered REST attempt has no bounded amount.
  Only POST paths ending in `/graphql` are classified as GraphQL, including paths with a proxy base.
  GET and PUT paths whose final component is `graphql` remain REST requests.

- `graphql_primary_points` records the explicit nonnegative integer `data.rateLimit.cost` received for each query.
  Zero is a price; an absent, null, fractional or negative value is not.
  A query can cost several points.
  Reset changes do not discard these receipts.

Sampled installation-wide used counts and limits are neither caller charges nor caller budgets.
Never subtract legacy own-call counts from sampled usage to calculate a caller's charge.
The manifest fixes a separate REST request budget and GraphQL point budget for each sending installation and the judged caller.
Other callers and App-JWT requests remain separate in `totals`.

## Published schemas

The full structural schemas are:

- `native-cost.manifest.schema.json`: `github-native-cost-manifest/v1`.

- `native-cost.membership.schema.json`: `github-native-cost-membership/v1`.

- `native-cost.receipt.schema.json`: `github-native-cost-receipt/v1`.

The rules below also define cross-record and interval constraints that JSON Schema cannot express.
All timestamps are RFC 3339 with a time zone; emitters write UTC with subsecond precision.
All amounts and budgets are nonnegative signed 64-bit integers.
Sequences and attempt identifiers are positive unsigned 64-bit integers.
An overflow makes the evidence `UNKNOWN`.
No token, token hash, raw private response, query or URL belongs in a receipt.

### Manifest

Every manifest field is required:

| Field | Meaning |
| --- | --- |
| `schema` | `github-native-cost-manifest/v1` |
| `registration` | Reference to the root-approved prospective registration of these inputs and budgets |
| `approved_at` | Approval time, strictly before `start` |
| `start`, `end` | Fixed half-open interval `[start,end)`, with `start < end` |
| `revision` | Exact deployed source revision expected from each participant |
| `app` | App fixed by the registration |
| `caller` | One judged caller, such as `merge_window` |
| `repositories` | Nonempty fixed repository scope from the registration |
| `installations` | Unique sending installation IDs belonging to the approved App |
| `population` | Fixed description or identifier of the eligible process population |
| `membership` | Path to the independent membership JSON file |
| `receipts` | Nonempty array of receipt-log paths, in per-process sequence order |
| `budgets` | Array of installation/API/unit/limit objects |

Each budget has `installation`, `api` (`rest` or `graphql`), `unit` (`rest_requests` or `graphql_primary_points`, respectively) and `limit`.
Every sending installation needs both budgets, including when it sent no request of one API.
A zero budget is valid; a missing or null budget is not.
A duplicate budget, mismatched unit, or judged-caller installation without its applicable budget makes the result `UNKNOWN`.
The reader sums the caller's receipts across all processes; it does not filter or guess repository names from private URLs.
Review the registration's repository configuration and installation-to-App mapping against independent deployment evidence.

### Independent membership

The membership object has `schema`, `evidence`, `population`, `start`, `end` and `participants`.
`evidence` references independent deployment/process evidence, not a list derived from whichever processes emitted cost logs.
Its `population` must match the manifest, and its coverage must enclose the entire approved interval.

Each participant has `program`, `process`, `instance`, `revision`, `joined` and `left`.
`left` is a timestamp or null when the participant remained present through the interval.
List every eligible execution that overlaps the interval, including zero-request processes, joins, leaves and restarts.
`instance` identifies an execution, never just a host name that a restart reuses.
A restart gets a new instance even if `program`, `process` and `revision` stay the same.

The reader checks every listed participant against its stream, opening and closing coverage, sequence continuity and attempt pairing.
An already-running participant needs an opening receipt at or before the interval starts.
A participant that joins within the interval opens its stream before any sending client exists.
Closing coverage is a checkpoint at or after `min(end,left)`, or the stream's `close` no more than one minute before it.
After its `close`, no attempt of a client on the counter goes to GitHub without a receipt, but for one daemon exception.
Dispatch closes its stream when `main` returns, without waiting for its GitHub loops; the clients that it builds with `githubapp` stay on the counter, so an attempt that one of them makes after the `close` is refused.
Two senders of Dispatch are not on the counter and leave no receipt: the account link's client (`internal/dispatch/githuboauth`) and the broker's probe (`internal/dispatch/brokertokens`).
Dispatch's webhook redelivery sweep calls with the App's JWT alone, which GitHub charges to no installation, so the receipts of the attempts that carry that JWT have the credential `app` and no installation.
An attempt that follows a redirect away from the API's origin carries no JWT, and its receipt has the credential `none`.
The daemon closes its stream last in its stop, after it takes the counter off its REST transport.
The exception: a daemon API handler that outlives the API drain's deadline (8 s of the 10 s stop budget) can reach GitHub through the default client after the stop, until the process exits, with no receipt.
After the `close` the process exits within the 30 s a pod gets between SIGTERM and SIGKILL, so a `left` measured at the exit follows the `close` by less than that, and one minute leaves room for the census's own clock.
A `close` further before `min(end,left)` disagrees with the census, as a missed restart does, and is no closing coverage.
The residual risk: a restart the census missed in the last minute before `min(end,left)`, with the replacement's receipts absent, still passes.
A participant that emits after its claimed leave, changes identity or revision, lacks receipts, or lacks closing coverage makes the result `UNKNOWN`.
An unlisted stream overlapping the interval also makes it `UNKNOWN`.
Do not remove an absent process from membership to make the reader pass.

The reader checks consistency of the supplied evidence; it does not authenticate a census or prove that an arbitrary file includes every real-world sender.
Prospective approval, independently complete membership, source provenance and the fixed App/repository configuration remain reviewable proof inputs.
The reader does not approve ruleset changes or change the proof basis of any historical hour.
Reading-only historical inputs remain `UNKNOWN`.

### Receipt stream

Dispatch opens one stream before constructing its installation-sending clients.
The daemon opens one stream before its owned token manager sends, and uses that stream through the process-wide REST transport.
Both emit JSON records to stderr in production without an opt-in setting.
Dispatch sends its receipt records through the same bounded diagnostic queue as its other request-time diagnostics, without counting them as access lines.
A full queue can drop a receipt, so a blocked log pipe does not hold a GitHub request or the receipt mutex.
The daemon's `githubrest` GraphQL path and Dispatch's `Client.GraphQL` both pass the body already read to the shared pricing hook.
The token-command viewer lookup (`tokencommand.viewerLogin`) has no pricing hook and is recorded unpriced; it supplies no hidden charge.
The conflict-merge account query requests `rateLimit{cost}` in its existing request.
No extra GitHub read supplies a price.

The stream keeps only its sequence and number of open attempts, not an in-memory history.
It emits an `open`, each attempt and its terminal records, a checkpoint every minute, and a `close` at orderly shutdown, after which no client on the counter sends without a receipt, but for the daemon exception under Independent membership.
A failed receipt write still consumes its sequence, so a later record exposes the loss.
A queue drop also consumes its sequence; a gap or missing closing coverage makes the reader's verdict `UNKNOWN`.
Dispatch emits the stream's close before draining its diagnostic queue, but a full queue, a write failure or a forced exit can still lose that record.
An attempt still open at close stays unfinished in that stream; a later answer or price emits no receipt.
An abrupt exit can leave no close; retain the first checkpoint after the interval end to establish closing coverage for a process that is still running.
An unfinished attempt cannot become a zero merely because the process stopped.

Every record has these fields:

| Field | Meaning |
| --- | --- |
| `schema` | `github-native-cost-receipt/v1` |
| `program`, `process`, `instance`, `revision` | Immutable process identity, repeated on every record |
| `sequence` | Contiguous stream sequence, beginning at 1 |
| `kind` | Event kind from the table below |
| `at` | Event time, with the distinct meanings below |

The log handler that writes a record adds its own envelope: `logging.NewCloudHandler`, which Dispatch writes receipts through, adds `time`, `severity` and `message`, and slog's JSON handler, which the daemon writes them through, adds `time`, `level` and `msg`.
The reader takes either envelope, and neither affects the calculation.
`time`, `level` and `msg` are each optional: a `time` that is present must be an RFC 3339 string, a `level` a string, and a `msg` exactly `github_native_cost_receipt`.
A record with `severity` or `message` needs the whole Cloud envelope: a `time` in UTC, a `severity` of `DEBUG`, `INFO`, `WARNING` or `ERROR`, a `message` that is exactly `github_native_cost_receipt`, and neither `level` nor `msg`.
The receipt schema holds a record to the same envelope rules, but the two can differ on a time spelled as neither handler writes it, such as a leap second or a comma before the fraction.
The reader also refuses a record that names a member twice, which JSON Schema cannot express.
A build with no source revision can emit receipts but cannot prove a manifest's deployed revision.
Release binaries pass their stamped source commit; a clean unstamped checkout can use Go's VCS revision.
A dirty unstamped build names no revision.

| Kind | Additional fields and meaning |
| --- | --- |
| `open` | `sequence:1`, `open:0`; precedes all sending clients |
| `attempt` | `attempt` equals this record's sequence; `caller`, `credential`, `api`, and `installation` when known; `at` is request start |
| `answer` | Matching `attempt`, `status`, optional GitHub `resource`; `at` is response-header arrival, captured before receipt-writer lock contention; REST also has `amount:1` and terminates here |
| `price` | Matching answered GraphQL `attempt`; `outcome:priced` and `amount`, or `outcome:unpriced` without `amount`; `at` is the later price-record time and terminates the attempt |
| `price` with `outcome:timeout` | Retains any received `amount`, but GitHub's additional timeout penalty is unbounded |
| `unanswered` | Matching `attempt`, `outcome` of `timeout`, `canceled` or `transport`; `at` is when the client gave up; no amount or response-header time is invented |
| `checkpoint`, `close` | `open` is the exact number of attempts not yet terminal; `at` is coverage time, and a `close` also covers a boundary (`min(end,left)`) up to one minute after it, as Independent membership says; no record may follow `close` |

`credential` is `installation`, `app`, `user`, `unknown` or `none`.
`user` is a linked person's user access token: its call spends that person's GitHub budget, no installation's, so it names no installation and is no installation's cost.
The counter registers App JWTs and user access tokens explicitly rather than guessing their type from a token's text.
An unregistered bearer remains `unknown`, with no installation silently assigned to it.
A response body lost before pricing yields an unpriced or unfinished attempt, not zero.
A received price is recorded before a cancellable pacing sleep and before an early error return.
The reconcile's `queries` and `requests` logs remain counts; its `points` retains that same received charge even when pacing is canceled.

Supply every participant's complete stream from its opening receipt, even if it opened before the approved interval.
Receipt files can split or interleave streams, but must preserve sequence order within each instance.
Keep boundary-spanning attempts and their later prices, not just answers whose finish time falls in the interval.
A checkpoint is closing coverage, not permission to omit the preceding stream.
The reader holds open attempts and grouped totals while reading; it does not load a process's full receipt history into memory.
The reader accepts raw stderr and ignores lines without `github-native-cost-receipt/`, including oversized ordinary log lines.
A receipt line must be shorter than 64 KiB before its terminating LF; any CR counts toward that bound.
The same bound applies to a final line without an LF.
The reader drains oversized lines with bounded memory and detects receipt markers split across buffer chunks.
An oversized line containing the marker, or a malformed receipt line, makes the evidence incomplete and the verdict `UNKNOWN`.
Reading continues after that line so later observed charges remain in `totals`.

## Bounds and verdicts

A priced attempt's charge can occur between request start and response-header arrival.
It contributes its amount to both bounds when that whole range lies inside the approved interval.
It contributes only to the upper bound when that range crosses a boundary.
A response at the exclusive end is a boundary case, not an exact in-interval charge.
A later price-record time does not move an earlier received charge out of the interval.

An unanswered or unfinished attempt has no finite server-charge-time or amount bound inferred from the client's timeout.
In particular, the client's request timeout is not a bound on GitHub's later timeout penalty.
A known timeout can retain a received amount as lower evidence, but its upper amount remains null.
The judged caller's unanswered, unfinished, unpriced or timeout attempts prevent a passing budget verdict.
An unknown installation prevents completeness, whatever caller reported it.
Other known callers' unpriced or unanswered attempts remain visible separately with `status:UNKNOWN` and are not added to the judged caller's budgets.
They do not alone prevent the judged caller from passing.
An untagged `other` caller on a judged installation is unknown attribution, not proof that the attempt belongs outside the judged caller.
Missing process membership, sequence, coverage or attempt-pairing evidence affects the whole proof, including an unfinished attempt from a different caller.

The result schema is `github-native-cost-result/v1`.
It has `verdict`, `complete`, `start`, `end`, `app`, `caller`, `totals`, `budgets` and `problems`.
`totals` is grouped by installation, credential, caller and API, with the native `unit`, `status` (`PRICED` or `UNKNOWN`), `http_attempts`, `answered`, `unanswered`, `unpriced`, `unfinished`, `lower` and `upper`.
These totals describe observed receipts; without complete coverage they are not a population upper bound.
Each budget result repeats `installation`, `api`, `unit` and `limit`, then gives `lower`, nullable `upper` and `verdict`.
`problems` lists missing, conflicting or unbounded evidence.
An incomplete proof has `complete:false`, an overall `UNKNOWN`, null budget upper bounds and no passing budget verdict.

With complete priced evidence, `PASS` requires every applicable upper amount to be within its budget.
`FAIL` also requires complete priced evidence and a lower amount above an applicable budget.
An unpriced judged-caller attempt keeps the interval `UNKNOWN` even when another received lower amount already exceeds its budget.
A crossing range whose lower amount fits but upper amount exceeds the budget is `UNKNOWN`, not an exact exceeded total.
`complete:true` means the supplied records and membership assertion are sufficient for those bounds, not that the reader authenticated their real-world origin.

## Shared controls

The fixtures are in `packages/envoy/githubreceipts/testdata/native`.
`complete.jsonl` contains a REST request, a seven-point GraphQL answer, another caller's eleven-point answer, an explicit zero price and a quiet second process.
`membership.json` independently lists both executions.
`pass.json` and `fail.json` differ only in the fixed GraphQL budget.
`incomplete.jsonl` retains an unpriced answer and omits the membership-listed quiet process; `unknown.json` cannot pass.
`old-reading.jsonl` remains incomplete native evidence.

The grouped native tests of `packages/envoy/githubreceipts` derive missing-answer, timeout, unpriced, unfinished, unknown-installation, absent-participant, missing-close, sequence, reset-drift, join/leave, restart and boundary cases from this one fixture set.
Emitter tests feed actual shared receipts to the canonical reader.
The Dispatch smoke boots the actual server and runs the built command on its emitted stream.
External consumers use the built canonical reader directly as documented above, preserving its JSON result and exit status.

`absent-participant.json` uses `membership-with-join.json` to list an additional eligible joining process but supplies none of its receipts.
`no-closing.json` supplies that process's opening record in `no-closing.jsonl` but no closing coverage.
Both return UNKNOWN without changing the complete processes' observed native totals.
