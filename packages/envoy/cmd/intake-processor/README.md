# Webhook intake processor

`envoy-intake-processor` processes each delivery the receiver stored, to its end.
It runs apart from the session listener and from the receiver.
It pulls `envoy-intake-github` and `envoy-intake-slack` apart, so a GitHub backlog never delays a Slack event.
It maps each delivery with the listener's own mappers and publishes each envelope under the listener's publication id.
Valid Slack JSON objects without an exact-case, non-empty string `event_id` use the receiver's body-digest receipt token (`body` plus the first 28 lowercase hex characters of the body SHA-256) with an empty `SenderID`: the processor acknowledges and counts them as `processed` without publishing, holding or writing CI pending copies, and writes one INFO diagnostic per handling for an `event_callback` without that ID.
Stored Slack bodies that are malformed JSON or any non-object root, including `null`, are counted as `malformed` on incoming processing and treated as failed retries on held replay (retaining record, object, tries increment and backoff).
Every log line for a valid receipt with an empty `SenderID` puts the validated receipt token in `delivery`; unreadable messages retain their subject and error without inventing a sender or digest.
It records each CI observation into the CI fold it hosts on `envoy_ci_state`, whose summary loop publishes the settlements.
It publishes each GitHub delivery's CI-lane observation, or keeps a pending copy of it.
It holds a delivery whose envelope NATS refuses for good in `envoy_intake_held`, and reclaims the bodies no delivery names.
If a held delivery maps to CI when retried, including after a restart, it records into the same hosted fold as a new delivery before its held record is deleted.
Once Dispatch hands its three CI loops over, it runs the CI reconcile, the answers to the CI store's verify and read requests, and the sweep of its App's webhook.
`--help` prints its settings without connecting to NATS.

## Settings

The processor reads only these twenty-one rows.
A malformed value stops startup and names the setting, with no fallback.
Secrets, credentials and URLs are not printed.

|Setting|Default|Rule|
|---|---|---|
|`ENVOY_INTAKE_HOOK_LIST`|Required|Readable hook list file, one JSON object `{"hooks": [...]}` (`internal/intake/hooks`); the key `hooks.json` of the ConfigMap `envoy-intake-processor-hooks` ([The hook list](#the-hook-list)).|
|`ENVOY_INTAKE_FAULT_REPOSITORIES`|None|Comma-separated `<owner>/<name>`, blank naming none: the repositories the fault point may be armed for.|
|`ENVOY_INTAKE_ADMIN_LISTEN`|`127.0.0.1:9091`|Loopback host (`127.0.0.1`, `::1` or `localhost`) and decimal port, from 1 to 65535.|
|`ENVOY_INTAKE_METRICS_LISTEN`|`:9090`|Metrics and health HTTP host and decimal port, from 1 to 65535.|
|`NATS_URLS`|Required|Comma-separated NATS server URLs, whose reach the processor explicitly authorizes as its operator's.|
|`NATS_NKEY_SEED`|Unset|Valid user nkey seed.|
|`NATS_NKEY_SEED_FILE`|Unset|Readable file holding a user nkey seed; wins over the direct seed.|
|`NATS_SERVICE_TOKEN_FILE`|Unset|Readable nonblank service token, presented to the NATS auth callout as the processor's identity.|
|`NATS_SERVICE_GOOGLE_AUDIENCE`|Unset|Nonblank audience for the Google service identity token.|
|`ENVOY_VERDICT_APP_ID`|Required|The verdict App's id, as the listener names it: a whole number above 0 with no leading zero.|
|`ENVOY_GITHUB_MENTION_TRIGGER`|`@legion`|The mention trigger, as the listener names it; trimmed, and blank is the default.|
|`ENVOY_GITHUB_REPOSITORY_RENAMES`|None|Comma-separated `<former owner>/<name>=<current owner>/<name>`, as the listener reads it.|
|`ENVOY_CI_VERIFY`|`off`|`on` or `off`: whether a settlement waits for Dispatch's read of its head, as the listener names it.|
|`AGENT_SECRETS_URL`|Required|Absolute `http` or `https` URL of the secrets broker the processor asks its grants of.|
|`AGENT_SECRETS_MACHINE_IDENTITY`|Required|An identity the Cipher client proves, with the rows it needs: the processor's identity at the broker's token exchange, which it trades for its Dispatch credential.|
|`AGENT_SECRETS_MACHINE_TOKEN_FILE`|Unset|Nonblank path of the pod's projected token for the broker's exchange audience (`BROKER_EXCHANGE_K8S_AUDIENCE`), which the `kubernetes` identity trades; that identity needs it.|
|`AGENT_SECRETS_MACHINE_AUDIENCE`|Unset|Nonblank audience; the `metadata` identity needs it.|
|`ENVOY_INTAKE_GITHUB_READ_PROFILE`|Required|Nonblank name of the Cipher profile entry the processor asks its GitHub read grants of ([GitHub calls and grants](#github-calls-and-grants)).|
|`DISPATCH_URL`|Required|Absolute `http` or `https` URL of Dispatch, whose covered-repositories route, `/api/v2/covered-repositories`, the processor reads ([The reconcile and the read answers](#the-reconcile-and-the-read-answers)).|
|`ENVOY_MERGE_WINDOW_APP_ID`|None|The App that posts the merge window's `merge-window` runs, as the listener reads it: trimmed, blank is none, else a whole number above 0 with no leading zero.|
|`AGENT_SECRETS_POD_TOKEN_FILE`|Required|Readable file holding the pod's nonblank projected token for the broker's pod audience (`BROKER_K8S_OIDC_AUDIENCE`), which the processor enrolls and renews its enrollment with; a missing, unreadable or blank file stops startup, naming the setting and never the file's contents.|

Use one NATS credential mechanism: a seed (direct or file), a service token file, or a Google audience.
With none, the connection carries no credential; this is useful only for a local test server.
The processor's reply inbox prefix is its own, apart from every session's and the receiver's.
With `ENVOY_MERGE_WINDOW_APP_ID` set, the fold marks that App's new `merge-window` runs as the merge window's own, as the listener does (`cistore.WithMergeWindowApp`).
Unset, it marks no run.

## The hook list

The file `ENVOY_INTAKE_HOOK_LIST` names is one JSON object, `{"hooks": [...]}`, whose entries hold these members and no other (`hooks.Parse`):

|Member|Value|
|---|---|
|`kind`|`app`, `repository` or `organization`.|
|`owner`|The App's slug, the repository's `<owner>/<name>`, or the organization's login.|
|`id`|GitHub's webhook id, as `X-GitHub-Hook-ID` carries it, 1 to 32 bytes (opaque nonempty string).|
|`app_id`|The App's id, as `X-GitHub-Hook-Installation-Target-ID` carries it; required for an App's entry, and empty for any other.|
|`profile`|The Cipher profile entry whose grant sweeps the hook; required for an App's entry.|
|`installations`|Required and nonempty for an App's entry: each account's login, as GitHub spells it, to its positive `int64` installation id (1 through 9223372036854775807).|

A deployment keeps the file in the key `hooks.json` of the ConfigMap `envoy-intake-processor-hooks` in namespace `envoy`, which `envoy-infra:gcp:Intake` mounts read-only at `/etc/envoy-intake/hooks.json` (`infra/README.md`, "gcp:Intake").
`cmd/intake-hooks` lists the repository and organization hooks that deliver to intake in this format ([its README](../intake-hooks/README.md)).
The App, its id, its installations and its profile entry are the installation's own, and no code names them: `legion-envoy` below is one deployment's profile entry, an example and no default.
An entry of a kind the list does not name, an omitted, empty or over-32-byte webhook id, an App's entry with no `app_id`, no `profile`, or missing, null or empty `installations`, or an installation id that is not a positive `int64` stops startup, naming the entry.

```json
{
  "hooks": [
    {
      "kind": "app",
      "owner": "example-app",
      "id": "123456789",
      "app_id": "1234567",
      "profile": "legion-envoy",
      "installations": {"example": 12345678}
    }
  ]
}
```

## Stores

The provisioning process makes every store before startup: `ENVOY_INTAKE_DELIVERIES` with its durables `envoy-intake-github` and `envoy-intake-slack`, `envoy_intake_bodies`, `envoy_intake_held`, `ENVOY_INTAKE_CI_PENDING` with its durable `envoy-intake-ci-pending`, `envoy_intake_ci_pending_bodies`, `envoy_intake_state`, `envoy_webhook_redelivery` and `envoy_ci_state`.
The processor checks their settings, logs and counts each difference, and refuses to start, naming it, while a store or a durable is absent.
It creates no stream, bucket or durable consumer.
Its only consumers are the ephemeral ordered ones of a key-value watch and of either body store's listing.

## Held retries and index calibration

The held bucket's gob records remain the source of the complete delivery, original reason and sender-id bytes.
The scheduler retains one pointer-free index of binary receipt tokens (including the Slack body-token tag inside existing slot padding), exact due times, revisions, closed reason classes and claim/scan state.
Due times retain nanosecond ordering, including zero and dates outside UnixNano's range.
Lookup slots and the two heaps of slot handles belong to that same index.
Hash shards grow individually, deleted slots close their probe chains, and sparse shards/heaps shrink; no deleted-key journal or whole-population scheduling snapshot is kept.
The four production reason labels are `refused`, `publish_denied`, `too_large` and `invalid_subject`.
An arbitrary older reason stays exact in storage, logs and admin records, and uses `refused` for the bounded in-memory reason class.

Each route has one due-ordered start dispatcher, eight publication workers and an independent refresh.
Each refresh enumerates its route's messages from the leader (the first located alone through the subject index, then at most 16 leader-read workers over chunks of the stream's sequences, then the sequences written during the scan), and reads any index entry it did not visit before erasing it.
Incoming deliveries and held retries use separate per-route materialization admission bounds (`internal/intake/admission`), selective JSON decoding (`internal/intake/selective`), and streamed CI-lane projection (`internal/intake/cilane`) without retaining whole generic JSON trees.
Retry leader reads use the existing held-retry materialization admission, separate from the refresh worker limit.
A claimed record waiting at admission or for its leader read stays not started for waiting, lag and late reporting until publication begins, and releasing the materialization slot after mapping lets all eight route workers publish concurrently.
Every attempt rereads the complete record from the KV leader, validates its key with the shared route-aware receipt identity, and honors a removed record or a postponed next try.
All held readers, including reclaim and calibration, require a matching receipt identity and lowercase SHA-256 digest, a printable ASCII attempt subject token of 1–22 bytes, and a nonzero received time.
Inline size must match the body length and stay within the existing inline limit; an object record must be bodyless, above that limit, and name the object derived from its identity, digest and attempt.
A processor reader returns a corrupt record as an error and logs `intake held record invalid` at ERROR; the record remains in KV and never authorizes a retry deletion or object reclaim.
These checks validate metadata, not JSON content: structurally valid Slack non-object or malformed JSON bodies still take the failed-retry path.
The revision from that read, captured before publication, fences the retry update or delete.
A failed compare-and-swap keeps the successor and does not delete its object.
An ended lease joins its reads, refreshers and workers before releasing claims.
Failed or cancelled scans cancel and join all refresh workers before discarding unverifiable metadata, not durable retry data.
The admin listing streams one complete leader-read record at a time without populating the index or holding its refresh lock.
Each record is flushed with a fresh 30-second write deadline; a failed or cancelled listing stops reading and leaves its JSON array incomplete.
An empty listing returns `[]`, and a read failure before the first record returns 503.
This does not establish a full-process memory-fit claim.

The memory proof charges its single synchronous listing from the held store's accepted record-size limit, not the largest sampled inline record.
The term includes the leader reply, decoded value, gob decoder copy and materialized fields, plus active JSON encoding and idle encoder buffers across both pool generations on the proof's two CPUs.
One listing in this workload is not a production HTTP concurrency maximum.
Adding the warmed calibration baseline restores only that process's excluded heap; production-only state and caches remain unmeasured.

`internal/intake/held/memory.go` supplies the shared layout derivation.
It counts actual slot/heap capacities, the fixed shard directory, epochs, claims, locks, wake channels, timer and gauge registrations, allocator rounding and old storage during growth.
Page terms include raw response bytes, name strings, sorting storage and its growth, and the retained last subject.
The page decoder streams subject names instead of retaining a second `Subjects` map; that map term is zero.
Under pinned Go 1.27.3 `encoding/gob`, the smallest accepted complete streams are 166 bytes for inline records and 299 bytes for bodyless object records, including empty-sender Slack receipts.
These minima include required descriptors and framing while allowing field-name matching of trimmed or renamed wire structs, without assuming the writer's complete descriptors or process-global gob type registrations.
For headerless KV Put through pinned nats.go v1.55.0, nats-server v2.15.1 FileStorage adds the shortest accepted 60-byte KV subject and 30-byte message overhead, giving stored minima of 256 and 389 bytes.
Create/CAS headers add bytes, so the reader-wide denominator uses headerless Put.
The 2,500 MiB (2,621,440,000-byte) held bucket therefore has a derived upper count of 10,240,000 records: floor(2,621,440,000 / 256).
These lower bounds do not depend on corpus means or sender lengths, and prove no memory or serving fit.
The fixed running-pool term includes channel buffers, closures, contexts and timers once; runtime stacks, client/cache and non-heap accounting must still be combined with measured decode peaks and compiled-processor cgroup readings for the resident proof.
No resource default, accepted body size, receiver rule or durable key changes here.

Run calibration from an immutable source copy on the builds/CI executor, not alongside an issue pod's other work:

```sh
cd packages/envoy
go test -p=1 ./internal/intake/held -run '^(TestTheCompactHeldIndexPreservesSchedulingAndFences|TestTheHeldIndexBoundsFailedScanChurn)$' -count=1 -timeout=60m -v
```

The test driver owns the existing `testnats` server fixture and generator; the measured component runs in a separate helper process.
At both 1,024 and 2,048 live records, the minimal, 512-KiB-inline, object-backed and long-sender shapes use the identical populated bucket and warmed leader/client state for their no-held baseline.
No held store, index, timer or queues exist in that baseline.
The object-backed calibration also stores each complete matching body externally, just above the inline boundary.
The later resident workload supplies each route's maximum accepted object size.
The aggregate post-GC held-state delta must be covered by the actual-layout sum within 32 bytes per record.
Derived/observed growth and equal-population shape comparisons use that same allowance.
The refresh row pauses after every decode of an already populated index and measures both the complete live peak and its excess over the same-population no-held decode peak.
The churn row uses ten rounds of 1,000 writes, an external lease holder's removals, failed scans and durable recovery.
Its only retention threshold is the derived upper bound at independently observed live records plus this round's 1,000 changes; zero live records does not require zero cache allocation.

The tagged `TestSmallestAcceptedRecordBucketFill` must validate this count by filling a real 2,500 MiB FileStorage held bucket with distinct 166-byte records until the server refuses at its byte limit.
It must compare acknowledged bytes and messages and a scalar visited-key count with stream state.
Run it and the tagged `TestHeldRefreshThroughputAtCandidateLimits` only on a builds/CI executor, never in an issue pod.
The throughput test's full-bucket projections are not pass criteria.

Plant controls only in disposable immutable copies, run the same named tests and retain their output:

- Retain each callback key as a prefix slice of a string containing that key followed by its complete encoded record.
  The aggregate/equal-population comparison must fail, even though the visible key is short.

- Keep a deep copy of all shard slot arrays and both heap arrays alive throughout refresh.
  The paused-decode single-index bound must fail.
  A slice-header copy alone is not this fault.

- Disable failed-scan discard in `refreshRoute`, retaining deleted entries across the ten rounds.
  `TestTheHeldIndexBoundsFailedScanChurn` must fail its live-plus-current-round upper bound.

- Retain an omitted pointer-free sorted snapshot of at least 96 bytes per record.
  Both aggregate calibration and its growth comparison must fail, even though that snapshot has no named derivation term.

- Delete at a revision reread after publication instead of the captured pre-publication revision.
  The concurrent successor rows must fail.

Keep `TestAProcessStartedAsAHeldHelperStartsNoCopy` and `TestACopyStartedAsAHeldHelperRunsAsTheHelper` untagged.
They test the copy refusal itself and a marked `-h` copy, respectively.
The untagged `TestMain` routes every helper role before the testing package can run tests.

## Hooks and the sweep

The processor refuses to start on a hook list that names a kind of hook it has no sweep for, which at this head is every kind but an App's webhook, or more than one App, naming the extra entry (`sweep.Plan`).
It looks up each stored GitHub delivery's `X-GitHub-Hook-ID`, which the receiver stores with the delivery, on the list.
A delivery whose hook is not on the list writes `intake delivery from an unlisted hook` at ERROR, with `hook`, `delivery` (the sender's id) and `event`, and counts once in `envoy_intake_unlisted_hook_deliveries_total{hook}`; it is processed as any other.

Once the hand-over lets it (`internal/intake/handover`: the stopped marker in `envoy_webhook_redelivery`, then the record `handover.taken` in `envoy_intake_state`), the processor runs the sweep of its App's webhook (`internal/intake/sweep`).
The sweep calls GitHub only through the transport the processor is given, Cipher's proxy under the App's profile entry, and only `GET /app/hook/deliveries` and `POST /app/hook/deliveries/<id>/attempts`, refusing HTTP redirects (`internal/redirects.Refused`).
A processor given no such transport sweeps no hook, and writes `intake sweep: no GitHub transport, so no hook of the hook list is swept` at WARN as it starts.
One process at a time runs the sweep, under the lease `lease.sweep.app.<webhook id>` of `envoy_intake_state`, with a one-minute term.
The loop waits two minutes after each pass, then lists the App's attempts newest first and asks GitHub again for each failed delivery that is due, until GitHub records an OK attempt or three days have passed since its first failed attempt.
The next request for a delivery is due nine tenths of 2, 4, 8, 16 and 32 minutes after the one before, then of 60 minutes each time; every answer but a 202 and a rate limit is a refusal, asked again on the same schedule.
The processor sends at most one sweep request a second, counting listing GETs and redelivery POSTs together.
With at most ten requests a second from the reads and two from the reconcile, all three callers together send at most thirteen, including at the start of a sweep.
The sweep keeps its records, their index and its cursor in `envoy_webhook_redelivery` in the format Dispatch's sweep keeps them, written through the processor's marked handle, and writes no Dispatch table.
A 429, a 403 that names a rate limit, a Retry-After, or an answer that leaves no request before `X-RateLimit-Reset` holds `backoff.app` of `envoy_intake_state`, `{"until": <time>}`, which every caller of the App's token reads before it calls GitHub.

The durable `cursor` is the **start of the last complete pass**, not its end, its last delivery time or GitHub's page cursor.
With a cursor, discovery stops at the first attempt strictly older than that cursor minus two minutes; equality is included and no following page is requested.
With no cursor, it reads the full 72 hours GitHub retains.
After a gap, it resumes from the old cursor minus the same overlap within retained history, never a short window relative to now.
The two-minute overlap covers clock skew between holders.
The at-most-twice bound in continuous successful operation applies to examining and acting on attempts, not page transfers: a whole boundary page can contain older attempts that are not examined, and an incomplete pass can transfer earlier pages again.

`TestTheAppSweepListsOnlyItsCursorWindow` records actual URLs, transferred page ids, examined ids and POSTs.
Its 66-minute fixture has 660 attempts on seven real 100-item pages (the last has 60).
The next pass, one scheduled interval later, transfers one whole 100-item boundary page, examines 21 attempts including equality at the cutoff, and requests no following page.
The sparse-boundary row transfers 100 then one item and examines only the first 100.
The incomplete-listing row counts two failed-pass GETs plus all three replay GETs; page one really transfers twice.
These are deterministic fake-GitHub request counts, not production measurements.

Before advancing the cursor, the sweep stores a later listed result in the existing `guid.<GUID>` record, even when its next retry is not due.
An OK result closes the pending retry durably; an older overlapping failure cannot reopen it.
A later failed attempt replaces the retained attempt without changing request counters, the original three-day lifetime or the stored backoff.
A 202 means the POST was accepted, not that the receiver took the delivery.
A durably recorded transient POST refusal keeps its retry and does not alone make a complete listing incomplete.
The `pending.<YYYYMMDD>.<HH>.<MM>.<GUID>` due index retries records independently of discovery's cutoff.

Complete GUID-record recovery repairs records from older writers that have no pending entry; its scan keeps only those records, not every open indexed one.
It runs on a new sweeper, for a cursor without `indexed`, or when the existing `index` recovery marker is stale (the maximum retry wait plus three loop intervals).
The marker and record/index/cursor members keep Dispatch's bucket format; this recovery interval never widens the GitHub listing.
A live legacy claim gets an entry at claim end without changing the claimant's record revision.
Other repairs keep the crash-safe order: new index entry, GUID compare-and-swap, old-entry deletion.
A refused required write or lost record compare-and-swap leaves the pass incomplete rather than assuming a successor stored its outcome.
A GUID record that does not decode, wherever the pass meets it, writes an ERROR line naming the GUID and is left as it is; complete recovery treats an open record whose delivery names another GUID the same way.
The pass still decides every other delivery, but stays incomplete and keeps the exact old cursor until that record is rewritten or its 72-hour TTL removes it.
Failed/partial listing or recovery, cancellation (including just before an empty commit), lost lease and required state-write failures keep the exact old cursor; earlier completed record writes remain.
A complete empty pass may advance to its start, under the original cursor revision and live lease context.

Each pass under the lease writes one `intake sweep pass` line at INFO with these fields:

|Field|Value|
|---|---|
|`hook`|The App's webhook id.|
|`started_at`|When the pass started, RFC 3339 with nanoseconds.|
|`since`|How far back the listing read; absent for a pass with no cursor, which reads every page GitHub keeps.|
|`listed`|The failed attempts the listing returned.|
|`asked`|Each delivery asked for again: `id` (the attempt's), `guid` (the sender's id) and `next_attempt_at`, the time its record said it was due, absent for its first request.|
|`refused`|Each redelivery request refused: `id`, `guid`, GitHub's `status` and, for a refusal of Cipher's proxy, its `code` (`APP_TOKEN_REFUSED` at this head).|
|`left`|Each delivery left for a later pass: `id`, `guid` and `due_at`, that pass's due time.|
|`gave_up`|How many deliveries the pass gave up.|
|`complete`|Whether the pass decided every delivery owed; only a complete pass moves the cursor.|
|`wait_until`|Present when a rate limit or `backoff.app` held the pass: when the sweep may call GitHub again.|
|`error`|Present when the pass failed.|

Each delivery given up at three days writes one `intake gave up` line at ERROR, with `hook`, `sender_id`, `delivered_at` (its first failed attempt), `delivery_id`, `event`, `action`, `requests` and `reason`.
Each refused redelivery request writes `intake sweep redelivery refused` at ERROR, with `hook`, `sender_id`, `delivery_id`, `status`, `code`, `next_attempt_at` and GitHub's `message` or the call's `error`.
A rate limit writes `intake sweep rate-limited by GitHub` at WARN, with `method`, `path`, `status`, `until` and `message`.

## The CI lane

For each GitHub delivery of `workflow_job`, `workflow_run` or `check_run`, of any action and from any repository, the processor publishes one compact CI observation to the stream `ENVOY_CI_EVENTS`, on `notifications.ci.<owner>.<repo>.<kind>` (`internal/intake/cilane`).
`<owner>` and `<repo>` are each one subject token, made as the GitHub lane makes them (`contracts.SanitizeSubjectSegment`), and `<kind>` is the event.
The envelope's source is `github`, its `source_event_id` the delivery's GUID and its `dedupe_key` `github.<GUID>`.
The CI publication's message id is that dedupe key alone, with no topic, so a live delivery and its pending copies share one stored message within the CI stream's duplicate window.
If the GUID has leading or trailing whitespace, contains CR or LF, or would make the full NATS header block exceed 65,535 bytes, the id is `github:token:<bus.SenderToken(GUID)>`, with no topic.
The envelope keeps the raw GUID and dedupe key in either case.
`ENVOY_NOTIFICATIONS` keeps the listener's topic-bearing publication ids.
The CI envelope's payload holds `schema_version` 1, `kind`, `action`, `repo`, `repository_id`, `delivery_guid` and the one object of its kind, with the members `cilane` names and no other member of the body.
No other program publishes on these subjects, and the processor does not make `ENVOY_CI_EVENTS`: each publish names it as the stream it expects.

The lane fails on a full `ENVOY_CI_EVENTS`, on a publish the grant denies and on a publish nothing answered, and writes `intake ci lane failed` at ERROR, with `delivery` (the sender's id), `hook`, `kind` and `error`.
From then on each such delivery is copied, with no try of the lane, into `ENVOY_INTAKE_CI_PENDING` on `envoy.intake.ci-pending.github.<token>.<attempt>.<copy>`, with its body above 512 KiB in `envoy_intake_ci_pending_bodies`, before its durable acknowledges it.
The durable `envoy-intake-ci-pending` tries one copy at most once every 10 seconds until one is published, then publishes the copies in their stored order, deleting each pending body after its copy's acknowledgement.
While it drains, each pull takes at most 32 copies within a byte budget of eight stream-maximum copies (`pending.DrainBatch`, `pending.DrainBytes`), keeps every copy it holds in progress so none is given again, and publishes and acknowledges them one at a time.
The pull waits at most five seconds or one third of the durable's acknowledgement wait, whichever is shorter (rounded up to one nanosecond when division would give zero).
This bounds the time a copy arriving during an empty pull waits before the batch's progress keeper starts; at the production thirty-second acknowledgement wait the pull still waits up to five seconds.
Once the copies have drained, the GitHub durable tries the lane again, and the processor writes `intake ci lane restored` with `durable`.
A pull that finds the pending durable gone writes `intake ci pending durable absent` at ERROR, with `durable`, `stream` and `action`, and makes no more copies.
`envoy_intake_ci_published_total{kind}` counts each publication `ENVOY_CI_EVENTS` acknowledged, from the GitHub durable or from a pending copy, and `envoy_intake_ci_pending_copies` is the copies the pending durable has not acknowledged.

A delivery whose CI-lane publication will never be published is a gap.
It counts once in `envoy_intake_ci_gaps_total{hook,reason}` and writes `intake ci gap`, with `delivery`, `hook`, `kind`, `reason` and `error`, at ERROR, but at WARN for the second and later delivery of a run of pending writes that failed.
No gap writes the held bucket, and no failure of the lane holds a delivery in its durable for more than one publish.

|Reason|The delivery|
|---|---|
|`too_large`|Its publication is too large for NATS.|
|`bad_subject`|Its subject is one NATS does not accept.|
|`projection_refused`|The mapper refuses its projection, a malformed body of a CI kind among them.|
|`body_absent`|Its pending copy's body is gone.|
|`pending_full`|A full `ENVOY_INTAKE_CI_PENDING` refused its copy.|
|`pending_body_full`|A full `envoy_intake_ci_pending_bodies` refused its body.|
|`pending_unstored`|`ENVOY_INTAKE_CI_PENDING` did not store its copy within 5 seconds, for another reason.|
|`pending_body_unstored`|`envoy_intake_ci_pending_bodies` did not store its body within 5 seconds, for another reason.|
|`durable_absent`|It needed a copy once a pull had found the pending durable gone.|

## Copies sent again

Each envelope's publication id is the listener's, keyed on the sender's id and the topic, so a copy that the processor processes within `ENVOY_NOTIFICATIONS`' 72-hour duplicate window publishes no envelope again.
A copy that the processor processes more than 72 hours after the receiver stored it counts in `envoy_intake_late_copies_total{hook}` and writes `intake late copy` at WARN, with `route`, `delivery` (the sender's id, or the receipt token when `SenderID` is empty), `hook` and `age`: its envelopes can publish again.
That count is no count of every copy that publishes again.
A younger redelivery, one the receiver stored less than 72 hours before the processor took it, can publish again uncounted, when the delay of its redelivery and the delay of its processing add up to more than 72 hours.
The processor keeps no store of seen ids.

## GitHub calls and grants

The processor holds no App key and no GitHub token.
Each GitHub call goes through Cipher's airlock proxy, under a grant of one of two profile entries (`internal/intake/github`).
The read entry, which `ENVOY_INTAKE_GITHUB_READ_PROFILE` names, serves check runs, check suites, commit statuses, pull requests, filtered workflow lookups, identified workflow runs and explicit current-attempt jobs.
Its installation token needs read access to checks, commit statuses, pull requests, metadata and Actions.
The App's entry, the `profile` of the hook list's App, serves the App's JSON Web Token for the sweep's and the admin port's calls on the App's webhook deliveries.
The processor asks Cipher for each grant under its pod enrollment, waits for it to be served before the loop that needs it calls GitHub, asks again before the grant's end, and stops using a grant that Cipher ended or that a read of its live grants no longer lists.
It asks for one read grant for each at most 100 covered repositories of one account whose installation the hook list names, never for a whole account, and asks again when Dispatch's covered list changes.
Before deployment, the live read-profile policy must authorize Actions read, and the deployment must prove all three Actions routes return 200 under the real tracked-repository grant.
A control grant without Actions read must refuse them with 403.
These are deployment prerequisites, not code-merge or release gates; fake-server tests prove neither.
No wider repository target, App-JWT fallback, second App or runtime switch is used.
A repository is read only while a live grant names it.
When a group is removed or the processor stops, its Keeper clears coverage and its transport without revoking the broker grant or reporting a refusal or an early end.
All removed groups are cancelled before the processor waits for any of them to exit.
Coverage and transport lookups for unchanged groups keep answering during that wait.

Pod enrollment retries wait at least the broker's `503` `Retry-After` header (capped at 1 minute) alongside the 5-second doubling backoff.
Refused requests and unusable served grants keep the same retry wait: 5 seconds at first, doubling to a 5-minute cap.
Each refused or unserved answer is counted and, once until a usable grant is served, logged at ERROR; the cases below decide only when the next request goes and what becomes of the held grant.
A `GRANT_REQUIRES_LIFETIME` refusal whose `max_lifetime_seconds` is below the lifetime asked for is asked again at once within that bound, and each later request but a successor asks for that bound.
One that names no bound, from a broker from before the field, waits the retry wait; no lifetime is read from its words or guessed.
Only serving a usable grant resets that wait and the first-refusal ERROR log.
From a grant's renewal moment to its end, each request is its successor: it names the grant in `replaces` and asks for the grant's lifetime as Cipher stated it.
A served successor takes the grant's place once its transport is usable, the grant is not revoked, and the live grants are read at once.
Apart from the answers the lines below name, Cipher's decision refusing a renewal (a `4xx` answer the broker itself gives, with its answer id, other than `408` and `429`, or a request it decided and did not grant) drops the grant as `refused` at that answer.
A renewal that no decision answers (an unreachable broker, a cut-off answer or a `5xx`), or that serves an unusable grant, leaves the previous grant in use until its stated end.
So does `409 SUCCESSOR_NOT_LATER`: the successor is asked again after the same retry wait, each wait ending before the grant's end.
After `400 GRANT_NEVER_ENDS` no successor of the grant is asked.
A successor refused `GRANT_REQUIRES_LIFETIME` with a bound below the grant's lifetime is asked again at once as a request of its own at that bound, the grant staying in use until the new one is served.
A successor refused `404 NOT_FOUND` drops the grant as `revoked`, and a request of its own is asked at once.
A grant whose stated end passes, or that a refused call or a live read ends, leaves its repositories uncovered at that moment, also while a request for the next grant waits for Cipher's answer, and no call goes through it after.
Before using an answer that arrived after the previous grant's end, the Keeper reports that elapsed end even if its expiry timer has not run.

The shared Cipher client reads a pending request's status immediately, asking the broker to hold each read for its existing 20-second limit.
Only a pending reply returned before that hold gets the CLI's 2, 4, 8, then 10-second capped wait before the next read.
Terminal replies and fully held pending replies add no wait; cancellation during the wait withdraws the pending request.
Every answer id is retained, so a request that stays pending forever has no fixed memory bound.

Each call writes one `intake github call` line at INFO, with the field names of the merge-group canceller's request line, and counts in `envoy_intake_github_calls_total{call,answer}`:

|Field|Value|
|---|---|
|`app_id`|The hook list's App id, as a number.|
|`installation`|The installation the call went under, as a number; `"unknown"` for a call under the App's JSON Web Token.|
|`auth`|`app_jwt` or `installation_token`.|
|`call`|The caller: `reconcile`, `read`, `sweep` or `admin`.|
|`method`|The HTTP method.|
|`template`|The route with each id by its name, `"unknown"` for a route outside the list below.|
|`answer`|GitHub's status as a number, or `"unknown"` for a call that got no answer.|
|`rate_resource`|`X-RateLimit-Resource`, or `"unknown"`.|
|`rate_limit`, `rate_remaining`, `rate_used`, `rate_reset`|`X-RateLimit-Limit`, `X-RateLimit-Remaining`, `X-RateLimit-Used` and `X-RateLimit-Reset`, each as a number, or `"unknown"` where the answer carried none.|

The templates are `/repos/{owner}/{repo}`, `/repos/{owner}/{repo}/commits/{ref}/check-runs`, `/repos/{owner}/{repo}/commits/{ref}/check-suites`, `/repos/{owner}/{repo}/commits/{ref}/status`, `/repos/{owner}/{repo}/commits/{ref}/statuses`, `/repos/{owner}/{repo}/check-suites/{check_suite_id}/check-runs`, `/repos/{owner}/{repo}/pulls`, `/repos/{owner}/{repo}/pulls/{pull_number}`, the same lists under `/repositories/{repository_id}/` that GitHub's next-page links name, `/app/hook/deliveries`, `/app/hook/deliveries/{delivery_id}` and `/app/hook/deliveries/{delivery_id}/attempts`.
Verify-only Actions calls add `/repos/{owner}/{repo}/actions/runs`, `/repos/{owner}/{repo}/actions/runs/{run_id}` and `/repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt_number}/jobs`.
Every lookup page includes both `check_suite_id` and `head_sha`, `per_page=100` and its explicit page number.
The processor never uses unfiltered workflow history or the default latest-attempt jobs route.

For each installation it calls under, the processor writes a `github_rate_reading` line at INFO (`githubrate.Write`), at the first answer that names the installation's core counter, at most every 5 minutes after, and once in the last minute before that counter resets:

|Field|Value|
|---|---|
|`program`|`intake-processor`.|
|`process`|The pod's name.|
|`project`, `app_slug`|Empty.|
|`app_id`|The hook list's App id.|
|`owner`|The installation's account.|
|`installation_id`|The installation's id.|
|`installations`|How many installations the hook list names.|
|`permissions`|`{}`: the processor reads no installation's permissions.|
|`before_reset`|Whether the reading is the one in the last minute before the reset.|
|`core_used`, `core_limit`, `core_reset`|The core counter as GitHub's answer named it, its reset in RFC 3339.|
|`core_own`|The processor's own calls on the installation since it started, by caller.|
|`graphql_used`, `graphql_limit`, `graphql_reset`, `graphql_own`|`0`, `0`, `0001-01-01T00:00:00Z` and `{}`: the processor makes no GraphQL call.|

Each answer to a grant request writes one `intake grant` line of the kind `answer`, at INFO for a served grant and at WARN for a refusal:

|Field|Value|
|---|---|
|`kind`|`answer`.|
|`instance`|`{"pod": <the pod's name>, "pid": <the process id>}`.|
|`profile`|The profile entry asked for.|
|`enrollment`|The pod enrollment's id.|
|`target`|`{"account": <the account>, "repositories": [<owner>/<name>, ...]}` for a read grant, and `null` for the App's grant.|
|`correlation`|`{"request": <the processor's own id of the request>, "request_id": <Cipher's request id, or null>, "answer_ids": [<each X-Broker-Answer-Id, in order>]}`.|
|`lifetime_seconds`|The lifetime asked for, or `null` for none.|
|`replaces`|The id of the grant the request is the successor of, or `null` for a request that names none.|
|`code`|The request's state, or the refusal's code, or `"unknown"`.|
|`max_lifetime_seconds`|The lifetime bound in seconds a `GRANT_REQUIRES_LIFETIME` refusal names; `null` for every other answer, and for that refusal from a broker that names none.|
|`grant_id`|The served grant's id; `null` for a refusal.|
|`expires_at`|The served grant's end as Cipher's release states it, RFC 3339 with nanoseconds; `null` for a refusal or for a grant with no stated end.|
|`grant_lifetime_seconds`|The lifetime in seconds Cipher states for the served grant's request; `null` for a refusal or for a grant that lasts until its session ends.|
|`error`|Present for a refusal.|

Each read of the live grants (`GET /v1/enrollments/self`), at once after each grant is served and at least once a minute while the processor holds one, writes one `intake grant` line of the kind `live`, at INFO:

|Field|Value|
|---|---|
|`kind`|`live`.|
|`instance`|As in the answer line.|
|`enrollment`|As in the answer line.|
|`correlation`|`{"answer_id": <the read's X-Broker-Answer-Id>}`.|
|`targets`|One object for each target: `profile`, absent for a grant this process was not served; `target`, as in the answer line, or `"unknown"` for a grant an earlier process of the same enrollment asked for; and `grants`, each `{"grant_id", "request_id", "expires_at"}`.|
|`ended_early`|The id of each still-held grant, already held when the read began, that the read no longer lists before its stated end; the processor stops using it at once and asks again for it.|

Neither line holds a credential: no placeholder, proxy password or value.
The processor tracks only running Keepers, but keeps target labels for old grants the broker still lists, including grants of removed groups.
A label is removed only when a successful listing begun after it was recorded omits the grant and no running Keeper holds it.
A failed listing removes no labels, so labels can accumulate during an outage; there is no fixed bound through an indefinitely failing listing.

|Line|Level|Fields|
|---|---|---|
|`intake grant refused; the loops that need it wait, and it is asked again`|ERROR, once until a usable grant is served|`entry`, `target`, `error`|
|`intake grant: the served grant cannot be used; asked again`|WARN|`entry`, `grant_id`, `error`|
|`intake grant: no live grant; its repositories are uncovered and a new grant is asked for`|WARN|`entry`, `target`, `grant_id`, `reason`|
|`intake grant: the live grants could not be read; read again at the next read's time`|WARN|`error`|
|`intake github: the covered repositories could not be read; the read grants stay as they were`|WARN|`error`|
|`intake github: covered repositories of an account the hook list's installations do not name get no read grant; Dispatch keeps them`|ERROR|`entry`, `account`, `reason`|
|`intake github: the App's backoff does not read; read as none`|WARN|`key`, `error`|
|`intake github: the processor's Dispatch credential renewal stopped`|ERROR|`error`|

Each grant that Cipher refused or has not served counts in `envoy_intake_grant_refusals_total{entry}`, each lifetime-bound refusal, each successor that would not end later and each unusable grant it served among them.
Each event that leaves a repository without a live read grant counts in `envoy_intake_github_grant_refusals_total{reason}`: `refused` (Cipher refused the request, a renewal among them), `ended` (a grant ended with no new one served), `revoked` (a call failed on a grant Cipher ended before its stated end, or Cipher answered a successor of it `404 NOT_FOUND`), `ended_early` (a read of the live grants no longer lists a grant before its stated end) or `no_installation` (a covered repository of an account the hook list's installations do not name).
Dispatch reconciles and answers each repository the processor does not cover.

## The hand-over

Dispatch's three CI loops, the CI reconcile pass, the CI verify loop and the webhook redelivery sweep, pass to the processor through two keys (`internal/intake/handover`).
A Dispatch replica under `DISPATCH_CI_LOOPS=intake` writes the stopped marker, the key `stopped` of `envoy_webhook_redelivery`, once it holds the three loops' locks and no live process runs them (`cmd/dispatch/README.md`, "The hand-over to intake").
Until then the processor's reconcile, its verify and read answers and its App-hook sweep wait: every 5 seconds it reads the key `handover.taken` of `envoy_intake_state` and, where that is absent, the marker.
The first time it reads the marker, it writes `handover.taken`, `{"at": <RFC 3339>}`, which has no age limit, and writes `intake handover: read the stopped marker and wrote the taken-over record; the processor's reconcile, its answers and its sweep start` at INFO, with `record`.
From then on it starts those loops from the record and never waits for the marker again: not after a restart, a rollout, the marker's expiry or the removal of the Dispatch setting.
A read that fails writes `intake handover: the hand-over could not be read; the loops wait` at WARN, with `error`.
The processor reads the two keys only as it starts its loops, so with `handover.taken` deleted (`nats kv del envoy_intake_state handover.taken`) and no marker in `envoy_webhook_redelivery`, its next start waits for the marker again.

Once the record is present, the hand-over's reader reads every change of `envoy_ci_state` and `envoy_webhook_redelivery`, once a second, from its cursor of each, the key `handover.cursor.<bucket>` of `envoy_intake_state`.
A change that carries neither the processor's mark, `Envoy-Writer: intake-processor`, nor a Dispatch fallback's, `Envoy-Writer: dispatch-fallback`, the marker's own rewrite excepted, is a Dispatch replica that runs a CI loop.
The foreign changes of one bucket within a minute of one another are one run, which counts once in `envoy_intake_handover_conflicts_total{bucket}`.
Each saved cursor holds its bucket's last accounted stream sequence, the actual last-read time `at`, and the last foreign change's stream timestamp `last_foreign`, so a restart or rebuilt reader continues the same run.
The first cursor is created only where none exists; a delayed initializer never replaces a cursor another reader advanced.
An older cursor without `last_foreign` remains readable and starts with no open run.
A crash after a count but before its cursor save may count that run again.

|Line|Level|Fields|
|---|---|---|
|`intake handover reader: a change no intake processor or Dispatch fallback marked while the taken-over record is present: a Dispatch replica runs a CI loop; stop the replica that runs loops (DISPATCH_CI_LOOPS unset or dispatch)`|ERROR, at the first change of a run|`bucket`, `key`, `operation`, `sequence`, `writer`|
|`intake handover reader: a further change of the run of unmarked changes counted above`|WARN|`bucket`, `key`, `operation`, `sequence`, `writer`|
|`intake handover reader: a start more than 72 hours after the reader's last read; changes of that span may be uncounted, since each bucket removes a change past its age`|ERROR, counted in `envoy_intake_handover_blind_starts_total`|`bucket`, `last_read`, `stopped_for`|
|`intake handover reader: cannot read; no write waits on it, and it catches up from its cursors once it can`|ERROR, at most once a minute|`error`|

## The reconcile and the read answers

Once the hand-over lets it, one process at a time reconciles, under the lease `lease.reconcile` of `envoy_intake_state`, with a one-minute term (`internal/intake/reconcile`).
A pass, 5 minutes after the one before ends, reads Dispatch's covered-repositories route, `/api/v2/covered-repositories` of `DISPATCH_URL`, page by page to its total, with the Dispatch credential the processor's identity at the broker's exchange trades for.
It reconciles each listed repository that a live read grant names.
For each it lists the open pull requests and those closed in the last 7 days, the CI record's expiry, and takes up each of their heads.
A head whose record carries it on by itself costs no GitHub call, and any other is read whole, its check runs, check suites and commit statuses each to its last page, and written through the fold.
A head whose read leaves a record that still carries nothing is read again 10 minutes later, the wait doubling up to 6 hours, and one whose read failed 1 minute later, the wait doubling up to 8 minutes.
The pass's progress through a repository is the key `reconcile.<owner>.<repo>` of `envoy_intake_state`.

A repository is covered once a reconcile of it under its live grant has finished, for as long as that grant stays live and Dispatch's list names it.
Coverage is held in memory alone, so after a restart nothing is covered until its first reconcile finishes.
A Dispatch replica under `DISPATCH_CI_LOOPS=intake` asks which repositories the processor covers with a core NATS publish on `envoy.intake.coverage.ask`, whose reply subject is `envoy.intake.coverage.reply.<ENVOY_MACHINE_ID>.<nonce>`.
The process that holds the reconcile lease answers each ask at once on its reply subject with the coverage answer, one JSON object `{"covered": [...], "ended": [...]}`: each `<owner>/<repository>` it covers as it answers, and each whose coverage it ended in the 2 minutes before, both lists always present.
A process that does not hold the lease sends no answer, and Dispatch reconciles and answers each repository no answer names covered.
An answer that cannot be sent writes `intake handover answerer: could not send an answer` at WARN, with `error`.

Once the hand-over lets it and its read grant is served, one process at a time, under the lease `lease.reads`, answers the CI store's verify requests and read requests, `verify.<key>` and `read.<key>` of `envoy_ci_state`, as Dispatch's verify loop answers them, for any head of a repository the processor covers, open, closed or merged, at any age (`internal/intake/reads`).
It reads the head whole and writes what it read through the fold: a verify answer writes the request's revision as the record's verified revision and deletes the request, and a read answer deletes the request.
It answers the requests of open heads before those of closed and merged heads, and reads at most 8 heads at once, one of them kept for a closed or merged head.
A head counts as open where the processor's record of pull requests names its pull request open at the head's commit, or where no row names its pull request at all: a head no source names is taken as open.
A row that names the pull request closed or merged, or open at another commit, makes the head not open.
That record is the reconcile's last listing of each repository and each `pull_request` delivery processed since, held in memory alone, so after a restart every head is open until a listing or a delivery names its pull request.
A verify request held because GitHub still runs a check suite of its head is retired only where that record holds a readable row of its pull request, and a read of the pull request by its number, made at most once each 30 minutes for one request in this process, answers 200 with the same number, a state and a head SHA, closed or open at another commit.
Its episode then ends with one stop of the record, and the request is deleted only once that stop is recorded or the episode had ended.

The reads send at most 10 GitHub requests a second, the reconcile at most 2 and the sweep at most 1.
Reads and reconcile calls take their final pace slot after reading the installation's shared backoff, so delayed NATS replies cannot collect calls into a burst.
A call that waits for a pace slot reads the shared backoff again before admission and is counted in the minute it starts, not the minute it began waiting.
The reconcile's calls stay within a fifth of each installation's hourly limit and the processor's within half of it over any rolling hour.
Their minute buckets retain the partially overlapping oldest minute; on a lease transfer, recent unwritten calls are charged through the previous holder's deadline, newest minutes first.
The keys `calls.<installation>.reads` and `calls.<installation>.reconcile` preserve the time GitHub's limit was observed (`limit_at`) separately from the snapshot's `written_at`.
Legacy limits with no observation time can only narrow an overlapping observation's budget; their original time bound (`limit_before`) survives later snapshot writes until a newer GitHub answer replaces it.
A limit that any caller of an installation meets holds every caller of it until the time `backoff.<installation>` of `envoy_intake_state` names, `{"until": <RFC 3339>}`.
An answer showing at least 80% of the limit used also writes that shared hold until its reset, with `"stop": true`, so other callers and restarted processes stay stopped.
A successful answer that first shows 80% used keeps its body; the hold stops subsequent calls.

Each line below names its head by `repository`, `pr` and `sha`; a request's line adds `request`, the request's revision; a retirement's line adds `episode` and `stream`; a restore's line adds `generation` and `stream`; and a line that carries a pull request's read adds `pull_read_at`, `pull_status`, `pull_number`, `pull_state` and `pull_head_sha`.

|Line|Level|Fields|
|---|---|---|
|`intake reconcile: the lease could not be held; the reconcile waits for it`|WARN|`error`|
|`intake reconcile: the lease not released; another process takes it at its deadline`|WARN|`error`|
|`intake reconcile: the covered repositories could not be read; the pass reconciles nothing`|WARN|`error`|
|`intake reconcile: the covered list names no repository GitHub allows`|WARN|`repository`|
|`intake reconcile: the covered repository exceeds GitHub's owner or name byte limit`|ERROR|`owner`, `name`|
|`intake reconcile: a repository waits for its installation's budget`|INFO|`repository`, `until`, `reason`|
|`intake reconcile: a repository was not reconciled`|WARN|`repository`, `error`|
|`intake reconcile: a repository's progress does not read; the pass starts afresh`|WARN|`key`, `error`|
|`intake reconcile: a repository's progress not written`|WARN|`key`, `error`|
|`intake reconcile did not read whether a head's CI record carries it`|WARN|the head's, `error`|
|`intake reconcile did not read a head`|WARN|the head's, `retry_in`, `error`|
|`intake reconcile gave up a head: no later read of it mends its failure`|WARN|the head's, `error`|
|`intake reconcile reads a head again later: its record carries nothing on by itself`|INFO|the head's, `retry_in`|
|`intake reads: the lease could not be held; the reads wait for it`|WARN|`error`|
|`intake reads: the lease not released; another process takes it at its deadline`|WARN|`error`|
|`intake reads did not list the verify requests`, `intake reads did not list the read requests`|WARN|`error`|
|`intake reads: an installation's backoff not written; another caller of it may call GitHub before it ends`|ERROR|`installation`, `until`, `error`|
|`intake reads: an installation's backoff does not read; read as none`|WARN|`key`, `error`|
|`intake reads: a loop's calls not written; the next write carries them`|WARN|`key`, `error`|
|`intake reads: the other loop's calls not read; they count at its rate since their last read`|WARN|`key`, `error`|
|`intake reads read no commit status of a head`|WARN|the head's, `error`|
|`intake reads did not record the check runs of a head`|WARN|`runs`, the head's, `error`|
|`intake reads did not record a check suite`|WARN|`suite`, the head's, `error`|
|`intake reads did not record a commit status`|WARN|`context`, the head's, `error`|
|`intake reads dropped a verdict check: ENVOY_VERDICT_APP_ID is not set`|WARN|`check`, `app_id`, `repository`, `pr`|
|`intake reads ignored a verdict check another App created`|WARN|`check`, `app_id`, `expected_app_id`, `repository`, `pr`|
|`intake reads held a verify answer: GitHub still runs a check suite of the head`|INFO|the request's, `suite`|
|`intake reads answered past a non-completed Actions suite`|INFO, only after an authorized comparison|the request's, `episode`, `stream`, `claim_id`, `suite`, `run`, `attempt`, `newest_change`, `quiet_interval`; one per still-non-completed suite|
|`intake reads kept an Actions running-suite hold`|WARN|the request's, `suite`, `error`; no verification or deletion authorization|
|`intake reads did not answer a verify request: <what failed>`, `intake reads did not answer a read request: <what failed>`|WARN|the request's, `failures`, `retry_in`, `error`|
|`intake reads gave up a verify episode: no later read of the head mends its failure`, `intake reads gave up a read request: no later read of the head mends its failure`|ERROR|the request's, `reason`, `failures`, `error`|
|`intake reads read a held head from GitHub`|INFO|the request's|
|`intake reads did not delete a verify request`, `intake reads did not delete a read request`|WARN|the request's, `error`|
|`intake reads kept a running-suite hold: its pull request's row could not be read`|WARN|the retirement's, `error`|
|`intake reads kept a running-suite hold: its pull request's read was inconclusive`|WARN|the retirement's, the pull request's read, `error`|
|`intake reads retired an obsolete verify episode`|INFO|the retirement's, the pull request's read, `stop_revision`|
|`intake reads did not retire an obsolete verify episode`|WARN|the retirement's, `error`|
|`intake reads restored a stopped head`|INFO|the restore's, the pull request's read|
|`intake reads kept a verify stop: its pull request's read was inconclusive`|WARN|the restore's, the pull request's read, `error`|
|`intake reads did not restore a stopped head`|WARN|the restore's, `error`|
|`intake processor: the coverage asks are not answered`|ERROR|`error`|

### Verify-only Actions quiet comparison

The existing suite hold starts only for a nonempty status other than `completed`, with `latest_check_runs_count` greater than zero.
Zero-count suites start no Actions GET, and only positive App id 15368 identifies GitHub Actions.
A known hold from another or unidentified App, or an unconcluded check run of the candidate suite, needs no Actions probe.
Ordinary legacy and contract reads, reconcile and restoration acquire no Actions dependency.

For each candidate the verify path reads the filtered workflow lookup, exactly one identified run and every jobs page of its positive current attempt.
Queued, waiting, requested, pending and unknown workflows hold without jobs GETs.
An in-progress run with a complete empty jobs list stays held.
Every required check and job must be completed with a conclusion and readable provider completion time.
A skipped completion before creation or start remains valid evidence.
Missing, partial, ambiguous or mismatched repository/head/suite/run/attempt evidence holds the request.
Wrappers and stable `total_count` must agree with all returned items; a lookup at the provider's 1,000-result search cap proves no complete search.
The new listings refuse a next page beyond 100 before sending request 101.

Quiet means two minutes since the newest provider suite `updated_at`, check-run `completed_at` or job `completed_at`.
This is a policy margin spanning two existing one-minute held retries, not a measured upper bound on GitHub's dependent-job delay.
Future or unreadable provider times hold.
No local-first-read time, sleep in an answer worker or extra pool is used; days-old provider times need no new local wait.
At quiet, the same answer attempt rereads the head whole, all pinned-attempt jobs, and finally the identified run.
It repeats no lookup.
Changed check/job membership, unconcluded added work or a changed current attempt holds.
A restart discards unfinished comparisons and requires a fresh pair.
The fold records only real observations, never a forged completed suite.
The comparison mutation checks the captured claim id and generation inside every record CAS, retains the stream guard and writes only the captured request revision.
Refusal cannot delete the request or emit success evidence; an authorized replay is a separate durable outcome.
Deletion is exact at that captured revision, never the latest request.

One-page request totals are three GETs for a whole head, six for a held pass reaching a queued job, and eleven for a quiet release while the suite remains non-completed.
The release sequence is `base × 3 → lookup → run → attempt jobs → base × 3 → same-attempt jobs → final run`.
Each extra page adds exactly one GET.
A due Repair-C named-pull read adds one; its thirty-minute memo counts failed reads too.
Repair-C tests declare each path's probe count independently: `3*whole + 3*probes + pulls`.
Restoration and ordinary whole reads contribute no probe.
Every Actions call uses the existing `read` caller, scoped installation transport, logs, pace, budget and shared backoff.

Every new workflow/job failure, including 403, 404, 410, decode, cancellation, page exhaustion or incomplete identity, is a running-suite hold rather than a permanent verify failure.
It does not delete the request or suppress Repair-C currentness when due.
Only Repair C's existing captured claim/generation/stream/revision fences can authorize an obsolete episode's retirement.
Failed deletes retry through `RetireVerify`, never a remembered stop.
Restoration keeps its independent whole/fresh-currentness reads and exact-stop guards.

**Actions memory account.**
There are still at most eight answer workers, with no retained comparison state between attempts.
Each candidate retains selected run identity, two SHA-256 fingerprints of sorted unique check/job IDs and the newest provider time, not entire workflow/job trees.
Each listing has at most 100 pages of at most 100 entries; job IDs are compacted to one fingerprint before the next suite.
Charge both candidate-summary slices, the candidate-ID set, one reusable check-ID slice, one job-ID slice reserved from the validated total, and one typed entry of selected fields.
Summary capacity is the whole-head suite count; each ID slice has exactly its validated list count as capacity, at most 10,000, with no append growth or retained old ID arrays.
The wrapper borrows validated response spans rather than copying `RawMessage` arrays; charge the overlapping 8-MiB HTTP response, the standard decoder's buffer and growth, selected string allocations, decoder temporaries, transport/header buffers and worker stacks.
The first and second generic whole-head answers and their fold projections can overlap until collection; the Actions terms do not replace that existing account.
All eight workers' overlapping terms belong in the complete process derivation beside CI/evidence populations, incoming/held/pending work, refresh, runtime and non-heap reserves.
This describes memory shape only: it proves neither fit within the existing limit nor the combined 70%-of-2-GiB resident bound.

## Observations

The metrics port serves:

- `GET /metrics` in Prometheus text format.

- `GET /healthz`: 200 while starting, healthy or degraded; its body is `listenerwire.Health`.

- `GET /readyz`: 503 while starting or degraded, 200 when healthy.

A starting health body names NATS and the stores and durables the processor waits for.
A lost NATS connection degrades readiness with the required gate `nats` failing.
A hand-over reader that cannot read degrades it with the gate `handover_reader` failing, naming why.
From the first stop signal, the required `accepting` gate fails.
The admin port listens on loopback alone, with no Service publishing it.
See [Admin requests](#admin-requests) for access and the three requests.

|Metric|Labels|
|---|---|
|`envoy_intake_processed_total`|`route`, `outcome` (`processed`, `malformed`, `held`, `body_absent`)|
|`envoy_intake_held_deliveries`|`route`, `reason`|
|`envoy_intake_held_retry_lag_seconds`|`route`|
|`envoy_intake_late_copies_total`|`hook`|
|`envoy_intake_unlisted_hook_deliveries_total`|`hook`|
|`envoy_intake_store_full_refusals_total`|`store`|
|`envoy_intake_ci_gaps_total`|`hook`, `reason`|
|`envoy_intake_ci_published_total`|`kind`|
|`envoy_intake_ci_pending_copies`|none|
|`envoy_intake_store_differences_total`|`store`, `setting`|
|`envoy_intake_github_calls_total`|`call` (`reconcile`, `read`, `sweep`, `admin`), `answer` (GitHub's status, or `unknown`)|
|`envoy_intake_grant_refusals_total`|`entry`|
|`envoy_intake_github_grant_refusals_total`|`reason` (`refused`, `ended`, `revoked`, `ended_early`, `no_installation`)|
|`envoy_intake_handover_conflicts_total`|`bucket` (`envoy_ci_state`, `envoy_webhook_redelivery`)|
|`envoy_intake_handover_blind_starts_total`|none|
|`envoy_ci_legacy_records_held`|none; the listener's name|

The sections above say what each of `envoy_intake_late_copies_total`, the CI lane's three, the GitHub calls' and grants' three and the hand-over's two counts.

All logs are JSON through `slog`, including dependency logs bridged from the standard logger.
Each run writes `intake processor started` once its metrics port listens, with `metrics_listen`, `intake processor ready` once it runs, and `intake processor stopped` after a successful drain.

|Line|Level|Fields|
|---|---|---|
|`github published`|INFO, one for each topic of a GitHub envelope, as the listener writes it|`delivery`, `event`, `action`, `topic`, `key`, `hook`, `result` (`stored` or `duplicate`), `resent`, and for a `merge_group` envelope `head_sha`, `head_ref`, `base_sha`, `base_ref` and `reason`|
|`github publish`, `github ci record`, `github ci suite record` or `slack publish`, then `refused`, `failed` or `in process`|ERROR the first time a delivery is refused or fails, WARN after and for `in process`|`error`, `delivery`, `route`|
|`intake delivery malformed`|WARN|`route`, `event`, `subject`, `error`, and `delivery` when the receipt validated (sender's id or receipt token)|
|`intake slack callback without event id`|INFO, once per handling of an `event_callback` without an exact-case string `event_id`|`route`, `delivery` (receipt token)|
|`intake delivery body absent`|ERROR|`delivery` (sender's id or receipt token), `route`, `object`|
|`intake delivery read failed`|WARN|`route`, `subject`, `error`|
|`intake pull failed`|WARN|`route`, `durable`, `error`, `retry_in`|
|`intake hold failed`|WARN|`route`, `delivery` (sender's id or receipt token), `reason`, `error`|
|`intake acknowledgement failed`|WARN|`route`, `subject`, `error`, and `delivery` when the receipt validated (sender's id or receipt token)|
|`intake object delete failed`|WARN|`route`, `delivery` (sender's id or receipt token), `object`, `error`|
|`intake store full`|ERROR, once for each store in a process|`store`, `error`, and for `envoy_intake_held` `route`, `action` and `unacknowledged_bound`|
|`intake route stopped: held bucket full`|WARN|`store`, `route`, `unacknowledged_bound`|
|`intake held try`|INFO|`delivery`, `route`, `reason`, `tries`|
|`intake held body absent`|ERROR|`delivery`, `route`, `object`|
|`intake held record invalid`|ERROR, at each processor read of a corrupt held record ("Held retries and index calibration")|`key`, `error`|
|`held retry late`|ERROR, for a held backlog past a minute|`route`, `lag_seconds`, `waiting`|
|`intake reclaim failed`|WARN|`error`|
|`intake fault fired after settlement publish before mark`|ERROR|`repository`, `sha`|
|`processor settings refused`, `processor arguments refused`, `processor listen failed`, `processor start failed`, `processor stopped by itself`, `processor HTTP listener failed`, `processor stop failed`|ERROR|`error`|
|`processor Cipher enrollment unavailable`|ERROR|`error`|

## Admin requests

Reach the processor's pod without a GitHub credential of your own, through a port-forward to the pod: no Service publishes the admin port.
Each request below starts with the port-forward it needs, to the Deployment `envoy-intake-processor` in namespace `envoy` as `envoy-infra:gcp:Intake` names it, or to `pod/<processor-pod>`.
Use two terminals for each example.
Keep the port-forward in the foreground in terminal 1; run the request in terminal 2 only after it prints `Forwarding from 127.0.0.1:9091`.
When the request finishes, stop that port-forward with Ctrl-C in terminal 1 before starting another example on port 9091.

The default address inside the pod is `127.0.0.1:9091`.
`ENVOY_INTAKE_ADMIN_LISTEN` accepts only a loopback address.
The port closes at shutdown before the processor drains.

- `GET http://127.0.0.1:9091/admin/held` returns every held record as a JSON array.
  Each record has `delivery` (including `Route` and `SenderID`), `reason`, `tries` and `next_try`.
  It uses the processor's complete leader-answered listing, with no consumer, and never lists the reclaim fence.

  ```sh
  # Terminal 1
  kubectl -n envoy port-forward --address 127.0.0.1 deploy/envoy-intake-processor 9091:9091
  ```

  ```sh
  # Terminal 2, once the port-forward is ready
  curl -fsS http://127.0.0.1:9091/admin/held
  ```

- `GET http://127.0.0.1:9091/admin/hooks/<webhook-id>/deliveries?per_page=100&cursor=<cursor>` requests one page through Cipher under that listed hook's profile entry, using the processor's own pod enrollment.
  Omit `cursor` for the first page.
  The status, body bytes (including `repository_id`) and `Link` header are GitHub's unchanged answer.
  Follow the next link's `cursor` and `per_page` through this same admin route.
  An unlisted webhook id gets 404; an unavailable grant gets 503.
  The processor never follows a redirect or fetches a second page for this request.

  ```sh
  # Terminal 1
  kubectl -n envoy port-forward --address 127.0.0.1 deploy/envoy-intake-processor 9091:9091
  ```

  ```sh
  # Terminal 2, once the port-forward is ready
  curl -fsS -D - 'http://127.0.0.1:9091/admin/hooks/<webhook-id>/deliveries?per_page=100'
  ```

- `POST http://127.0.0.1:9091/admin/fault`, with JSON `{"repository":"<owner>/<repo>","sha":"<full-head-sha>"}`, arms one planted crash.
  Success is 204; a refused target is 403.
  The repository must be on `ENVOY_INTAKE_FAULT_REPOSITORIES`, and must not be named by a readable `envoy_private_projects` entry.
  Until that bucket has a deployed writer, its provisional values may be repository arrays or objects with a `repositories` array.
  Repository matching is case-insensitive.
  An absent or inaccessible bucket names no private project; the explicit allow-list is still required.
  No setting arms the fault, and every process starts unarmed.
  The next successful settlement publication of that repository and SHA exits with code 3 before its mark.
  Another repository or SHA neither fires nor disarms it.

  ```sh
  # Terminal 1
  kubectl -n envoy port-forward --address 127.0.0.1 deploy/envoy-intake-processor 9091:9091
  ```

  ```sh
  # Terminal 2, once the port-forward is ready
  curl -fsS -X POST -H 'Content-Type: application/json' \
    -d '{"repository":"<owner>/<repo>","sha":"<full-head-sha>"}' http://127.0.0.1:9091/admin/fault
  ```

Cipher enrollment and renewal run independently of receipt processing.
The enrollment and each renewal present the token `AGENT_SECRETS_POD_TOKEN_FILE` names, read again before each, as the kubelet rewrites it in place.
The Dispatch credential trades the other token, the one `AGENT_SECRETS_MACHINE_TOKEN_FILE` names: the broker refuses one token at both audiences.
Until enrollment and the App grant are served, the hook listing answers 503.
The enrollment key stays in memory, not on disk.
A container restart in the same pod creates a new key; the broker can refuse it with `ALREADY_ENROLLED` until the old enrollment's lease expires.
Held-record listing and stored-delivery processing remain available during that wait.

## Shutdown

The program registers its signal context before boot.
The first SIGINT or SIGTERM degrades readiness at once.
The stop closes the admin listener, drains the processor, then shuts down the metrics HTTP server, in that order.
It attempts every stage even if an earlier one fails, within the same thirty-second bound, and returns all cleanup failures.
During the processor drain, it stops pulling from its three durables, processes each delivery and pending copy in hand to its acknowledgement, stops its summary loop and the fold's watch, gives up its leases, and drains NATS.
A failed CI lane is the exception: its next try waits on the probe's pace, so it releases the pending copies it holds, in stored order (a negative acknowledgement each), for a replacement processor to take at once.
A pending copy whose take fails during the drain, such as a pending-body read or an acknowledgement that failed, is released the same way with every copy behind it.
A delivery it has not acknowledged by the limit comes back after its durable's thirty-second wait.
The whole drain is bounded by thirty seconds (`processor.DrainLimit`) through `serviceboot.Run`.
A successful drain exits zero; a deadline or drain error exits nonzero without another wait.
It logs `intake processor stopped` only when all cleanup stages succeed.
A second signal during boot or drain restores the operating system's immediate termination behavior.
Give the deployment at least thirty-five seconds of termination grace.
