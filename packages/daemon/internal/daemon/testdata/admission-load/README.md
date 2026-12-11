# Fixtures of the admission-pass load rig

The readers of the admission-pass load rig (`scripts/e2e/admission-pass-load.sh`, `scripts/e2e/docs/admission-pass-load.md`) are tested against these files, each captured from a real system.

The production captures replace the source project with the placeholder project `ACME`.
Their key rule: each distinct issue key of the captured text, in the order of its first appearance in the file, became `ACME-1`, `ACME-2` and so on, and each lower-case form of a key inside a longer name (a claim such as `legion-<project>-<key>-<role>`, a consumer such as `legion-go-<PROJECT>-<kind>`) took the same number.
Every field name, every value's shape and every value that names no issue or project is as captured.
The mapping from a placeholder to its real key is kept nowhere.
The rig itself runs as project `ACME`; its smoke captures retain the generated `ACME-<n>` seed keys without renumbering.
The rig's board stand-in stores each Dispatch event its driver publishes under the next global id, and the event's envelope names it `dispatch-<id>`, the id the daemon reads the event back by before it applies it.
The board answers that read-back inside the driver's process, so no run of the rig measures Dispatch's API time for it; the daemon takes that read before the fact's transaction, outside the fact lock.

## production-lines.jsonl

One line of each of these, from a production daemon's JSON log, at 2026-12-09T15:35:42Z: `intake: a durable consumer is behind its stream`, `idle release: the Envoy listener's newest report is too old…`, `api: handoff completion answered`, and `admission waits for what this issue waits on`.

```sh
kubectl -n legion logs <the pod of app=legion-<project>-daemon> -c legion --since=15m
```

The first line of each kind in that output was taken.

## state-consumers.json

The `consumers` member of the daemon's state route, at 2026-12-09T15:36:02Z:

```sh
curl -s "$LEGION_DAEMON_URL/legion/v1/state" | jq '.consumers'
```

The first three consumer objects are that production reading; none carried `unavailable`.
The fourth object is a separate reading from the head arm of smoke Job `admission-pass-load-sd5w9` at 2026-12-09T22:14:03Z.
The driver sent SIGTERM only to that smoke's own nats-server at 22:14:01Z, kept the daemon running, and repeated the state request above until the consumer reported its failed read.
It saved the complete reading as `smoke/head/unavailable-consumers.json`; the first object with a nonempty `unavailable` was appended unchanged here.
No production server was stopped.

## event-mix.json

The mix of one hour of the project's Dispatch issue events, 2026-12-09T14:36:02Z (included) to 15:36:02Z (excluded), by `created_at`, classed by the state route read at 15:36:02Z.
It holds the class shares, the event-type shares, the hour's rate and the event types left out, and no key.

The events were read from the global event log, 1,000 a page, starting from an event id about 7 minutes before the hour (read off a recent issue's `GET /api/v1/issues/<KEY>/events`), until the log's end:

```sh
dispatch api --path '/api/v1/events/log?after=<id>&limit=1000'
```

Each page is a JSON array, oldest first by id, and the next page starts after the last event's `id`.
An event was kept where its `issue_key` names an issue of the project.
Its issue was classed by the state route's reading: `line-root` for a key in `.admission.waiting`, `slot-holder` for one in `.admission.active`, `recorded-other` for any other key of `.issues`; for a key the daemon records not, the issue's own status and labels at the reading's time (`dispatch api --path '/api/v1/issues/<KEY>?as_of=<time>'`) gave `unrecorded-out-of-todo` (any status but `todo`), `unrecorded-todo-unlabelled` (`todo` without the `legion` label) or `new-labelled-root` (`todo` with the label and no parent).
The hour held no `new-labelled-root` event, so that class has no share.

## Smoke source

The smoke ran both real daemon binaries against PostgreSQL 18.7 and JetStream as Job `admission-pass-load-sd5w9`, and printed `VERDICT pass`.
The head snapshot was `c71d239eedd130fff7a6e2431a25aa1c8d1ca30d`; the base was `f6e969538d9747d457ad3cf40e39593b7e7e07c6`.
Only refresh-timing instrumentation was applied to the base, as patch SHA256 `863217d1c1e9e1331ac7e115aced3a97f5785ce2306ebd7c5beb23bdb37137ee`.
The Job's `run.tgz` retains the raw `smoke/head/` and `smoke/base/` files named below.

```sh
gcloud storage cp "$OUTPUT_PREFIX/run.tgz" "$CAPTURE/run.tgz"
tar -xzf "$CAPTURE/run.tgz" -C "$CAPTURE"
```

## head-lines.jsonl

Selected from the head arm's `smoke/head/daemon.log`, whose selected lines span 2026-12-09T22:10:08.717549041Z through 22:12:17.065095831Z.
For each distinct `fact` on an `admission: pass` line, the first such line was kept.
The first owed-pass failure Warn line, the first status-200 completion line naming `started: implementer` with positive `took`, and the first successful refresh timing line were also kept.
The driver actually ended the backend running the live-records query at 22:11:44.184146541Z and observed its failure and retry.
No line was synthesized.

```sh
jq -c 'select(.msg == "admission: pass")' "$CAPTURE/smoke/head/daemon.log"
jq -c 'select(.msg == "admission: the owed pass failed; the pass stays owed")' "$CAPTURE/smoke/head/daemon.log"
jq -c 'select(.msg == "api: handoff completion answered" and .status == 200 and .started == "implementer" and .took > 0)' "$CAPTURE/smoke/head/daemon.log"
jq -c 'select(.msg == "daemon: live records refresh timing (temporary)" and .failed == false and .read > 0)' "$CAPTURE/smoke/head/daemon.log"
```

The capture helper selected the original lines returned by those predicates, not jq's re-encoded output.
The file retains the rig's `ACME` project and seed keys.

## boot-lines.jsonl

Three lines of a base daemon's boot, from two calibration runs of the rig at no delay, each the base arm's `calibration/0ms/base/daemon.log`.
The first two are from the Job `admission-pass-load-zd4sv` (run `infra-8673/rig-calibration-9b39481d`, object `0ms-base.tgz`), whose seed held no `step_starts` row and no record of the cutover merger repair: its boot opened 3,090 runs at 2026-12-10T00:00:34.147564132Z and ran the repair at 00:00:53.351630488Z.
The third is from the Job `admission-pass-load-zqjdf` (run `infra-8673/rig-fix-fad72403/calibration`, object `0ms-base.tgz`), whose seed applied the repair once: its boot took the repair as a duplicate at 01:18:27.678706612Z.
No line was synthesized.

```sh
grep -m1 -F '"msg":"opened the runs a start of an earlier release began"' "$CAPTURE_A/daemon.log"
grep -m1 -F '"msg":"cutover merger repair: owed a start to 0 mergers","count"' "$CAPTURE_A/daemon.log"
grep -m1 -F '"msg":"cutover merger repair: owed a start to 0 mergers; the repair ran at an earlier boot"' "$CAPTURE_B/daemon.log"
```

## turn-lines.jsonl

Five `intake: a fact held the fact turn (temporary)` lines, which the rig's temporary turn patch (`scripts/e2e/admission-pass-load-turn-holder.patch`, sha256 `d6b72ac657f0ab86c7d775aabe86249e62f92e8ca153877a3133fcbfad0eeb8f`) writes, from the two-arm smoke of the Job `admission-pass-load-k4z8h` (run `infra-8673/rig-e51c5f0b/smoke-base-head`, head `e51c5f0bad45bf2f81995feb5ba6075182755b36`, base `b989e76d937d51eca866286031f578c1ac000505`), whose turn threshold was the smoke's 50 ms.
The first three are from the head arm's `smoke/head/daemon.log` (object `smoke-head.tgz`): its first boot, the restart's first controller tick, and a Dispatch issue fact that waited on the fact lock.
The last two are from the base arm's `smoke/base/daemon.log` (object `smoke-base.tgz`): its first boot and the repair of the owners' acceptances that follows it.
The head's Dispatch issue fact keeps the `event_id` that smoke's driver published, `dispatch-ACME-223-1`; the reader takes an event id of any form.
No line was synthesized.

```sh
m='"msg":"intake: a fact held the fact turn (temporary)"'
grep -F "$m" "$CAPTURE/smoke/head/daemon.log" | grep -m1 -F '"event_id":"boot:ACME:1"'
grep -F "$m" "$CAPTURE/smoke/head/daemon.log" | grep -m1 -F '"event_id":"controller-tick:ACME:1796897316326308655:1796897379035784098"'
grep -F "$m" "$CAPTURE/smoke/head/daemon.log" | grep -m1 -F '"event_id":"dispatch-ACME-223-1"'
grep -F "$m" "$CAPTURE/smoke/base/daemon.log" | grep -m1 -F '"event_id":"boot:ACME:1"'
grep -F "$m" "$CAPTURE/smoke/base/daemon.log" | grep -m1 -F '"event_id":"owners-acceptance-repair:ACME:1"'
```

## confirm-lines.jsonl

Two `apply the confirmation of a task` lines, each a completion planner's task confirmation that failed on its context's deadline while it waited for the fact turn, from the measured Job `admission-pass-load-8f6z2` at `8988ce4cd912513b262043a0e0a9bbe25db17ce4`: the head arm's `c-same-decisions/head/daemon.log` (object `c-same-decisions-head.tgz`), at its second boot, which started at 2026-12-10T12:25:08.692875077Z.
No line was synthesized.

```sh
m='"msg":"apply the confirmation of a task"'
grep -F "$m" "$CAPTURE/c-same-decisions/head/daemon.log" | grep -m1 -F '"time":"2026-12-10T12:25:51.351195454Z"'
grep -F "$m" "$CAPTURE/c-same-decisions/head/daemon.log" | grep -m1 -F '"time":"2026-12-10T12:25:51.369703925Z"'
```

## rank-lines.jsonl

Six `delivery rank: a read (temporary)` lines, which the rig's temporary rank patch (`scripts/e2e/admission-pass-load-rank-reader.patch`, sha256 `d8d4eb6317665ae5609ecdb203fcde7598bcc77ecbb44448fee1edbf78d3876c`) writes, from the measured `c-same-decisions` run of the Job `admission-pass-load-nv9p6` (run `infra-8673/same-f92b4e7a/x-1.5s-y-0.158s`, head `f92b4e7a0c3a10c67e81bf7379590ee4108eba4c` on `7f4344079fbe63ed629b87dde13298bd10efb511`, base `b989e76d937d51eca866286031f578c1ac000505`).
The first three are from the head arm's `c-same-decisions/head/daemon.log` (object `c-same-decisions-head.tgz`): an answered read admission did not take (ask 5, failures 1, backoff 826 ms), its taken retry (ask 8), and a taken read (ask 14).
The last three are from the base arm's `c-same-decisions/base/daemon.log` (object `c-same-decisions-base.tgz`): an answered read admission did not take (ask 5, failures 1, backoff 790 ms), an unread read interrupted on stop (ask 32, failures 1, backoff 885 ms), and a taken read after the restart (ask 4).
No line was synthesized.

```sh
m='"msg":"delivery rank: a read (temporary)"'
grep -F "$m" "$CAPTURE/c-same-decisions/head/daemon.log" | grep -m1 -F '"time":"2026-12-10T17:46:26.272658496Z"'
grep -F "$m" "$CAPTURE/c-same-decisions/head/daemon.log" | grep -m1 -F '"time":"2026-12-10T17:46:31.265586731Z"'
grep -F "$m" "$CAPTURE/c-same-decisions/head/daemon.log" | grep -m1 -F '"time":"2026-12-10T17:47:12.742339981Z"'
grep -F "$m" "$CAPTURE/c-same-decisions/base/daemon.log" | grep -m1 -F '"time":"2026-12-10T17:32:44.482139884Z"'
grep -F "$m" "$CAPTURE/c-same-decisions/base/daemon.log" | grep -m1 -F '"time":"2026-12-10T17:35:30.51243681Z"'
grep -F "$m" "$CAPTURE/c-same-decisions/base/daemon.log" | grep -m1 -F '"time":"2026-12-10T17:36:40.265404213Z"'
```

## catch-up-lines.jsonl

Every `admission reconcile: holding roots for the Dispatch consumer to reach a stream position` and `admission: the Dispatch consumer has caught up; releasing held roots` line of both arms of the measured `c-same-decisions` run of the Job `admission-pass-load-xflf5` (driver `64983843cc1683a37550f8acb9b6246e3c463d68`, head `d9e3727b933de4801cbfe7f418c1a4ff1d7106b2`, base `db3dc1a40c24cf7cae401d611683e515de2ca8ad`, X = 1.5 s, Y = 0.158 s), the base's lines first, each log's in its order.
The first four are from the base arm's `c-same-decisions/base/daemon.log` (object `c-same-decisions-base.tgz`): its second boot held 401 roots at target 5 at 2026-12-11T02:14:16.681073402Z and released them at 02:16:06.76625851Z, and a later hold of 400 roots at target 6 at 02:16:17.171445874Z was released at 02:16:31.276424576Z.
The last three are from the head arm's `c-same-decisions/head/daemon.log` (object `c-same-decisions-head.tgz`): its second boot logged its hold of 401 roots at target 5 at 02:29:40.253816355Z and again at 02:29:59.074063765Z, and released them at 02:31:29.115776912Z.
That run's driver dumped its catch-up step at 02:16:00.363219344Z on the base and 02:31:24.981044787Z on the head, each before its arm's release.
No line was synthesized.

```sh
grep -h -F -e '"msg":"admission reconcile: holding roots for the Dispatch consumer to reach a stream position"' \
  -e '"msg":"admission: the Dispatch consumer has caught up; releasing held roots"' \
  "$CAPTURE/c-same-decisions/base/daemon.log" "$CAPTURE/c-same-decisions/head/daemon.log"
```

## catch-up-steps.json

The `a-catch-up-hold-and-its-release` step of each arm's `c-same-decisions/<arm>/c-same-decisions.json` in the same run and objects, under `base` and `head`.
Each row keeps its name, its times, its rank wait, whether that wait reached its bound, and its note, the root the step published, as the report holds them.
Its dump is cut to the issue lines of the roots the steps minted (keys above `ACME-4000`), the admission block's `rank` and `waiting` members, and the notices.
The whole dumps of the two arms are equal, and each equals its arm's dump of the step before, `a-p0-root-at-the-bound`; the root, `ACME-4005`, is in no member of either.
The rows carry no `catchUp` member, since that run's driver read no catch-up evidence.
Nothing was synthesized.

```sh
f='.steps[] | select(.name == "a-catch-up-hold-and-its-release") | {name, began, rankSettled, rankBound, dumped,
  dump: {issues: [.dump.issues[] | select((split(" ")[0] | ltrimstr("ACME-") | tonumber) > 4000)],
    admission: {rank: .dump.admission.rank, waiting: .dump.admission.waiting}, notices: .dump.notices}, note}'
printf '{\n  "base": %s,\n  "head": %s\n}\n' "$(jq -c "$f" "$CAPTURE/c-same-decisions/base/c-same-decisions.json")" \
  "$(jq -c "$f" "$CAPTURE/c-same-decisions/head/c-same-decisions.json")"
```

## base-stage-lines.jsonl

Three `intake: fact stage timing` lines for applied `intake.DispatchIssue` facts from the base arm's `c-keeps-up` load window in the measured Job `admission-pass-load-zskmb` (head `7f4344079fbe63ed629b87dde13298bd10efb511`, base `b989e76d937d51eca866286031f578c1ac000505`, X = 1.5 s, Y = 0.158 s, object `c-keeps-up-base.tgz`, lines 1, 34 and 68 of its 68 applied Dispatch stage lines).
The head removes the #7901 stage sample; the rig reads these lines only on the base arm so each `RESULT` names the base's median `handler` at X.
No line was synthesized.

```sh
grep -F '"msg":"intake: fact stage timing"' "$CAPTURE/c-keeps-up/base/daemon.log" \
  | grep -F '"consumer":"legion-go-ACME-dispatch"' \
  | grep -F '"fact":"intake.DispatchIssue"' \
  | grep -F '"outcome":"applied"' \
  | sed -n '1p;34p;68p'
```

## not-stored-lines.jsonl

One `intake: a Dispatch event that Dispatch does not store was dropped` line, from the measured Job `admission-pass-load-tjbms` (run `infra-8673/measure-76e2038a-on-db3dc1a4/x-1.5s-y-0.158s`, head `76e2038a5732a4fbf96886353839d486b4bea35a`, base `db3dc1a40c24cf7cae401d611683e515de2ca8ad`, X = 1.5 s, Y = 0.158 s): the first such line of the base arm's `c-keeps-up/base/daemon.log` (object `c-keeps-up-base.tgz`), at 2026-12-10T21:41:23.668323772Z.
That run's driver named each Dispatch event's envelope `dispatch-<KEY>-<seq>`, which names no event Dispatch stores, so its daemon dropped every Dispatch event unread with this line.
The line's issue, `ACME-15`, is the rig's own seed key, as captured.
No line was synthesized.

```sh
grep -m1 -F '"msg":"intake: a Dispatch event that Dispatch does not store was dropped"' "$CAPTURE/c-keeps-up/base/daemon.log"
```

## pg-stat-statements.csv and pg-stat-statements-base.csv

The head CSV was captured at 2026-12-09T22:14:04Z; the base CSV at 22:09:53Z.
Each is the unchanged output of this command against that arm's PostgreSQL 18, after its smoke and before its server stopped:

```sh
psql "$ARM_ADMIN_DSN" -At --csv -c "select calls, total_exec_time, rows, query from pg_stat_statements where query like '%from issues%' order by calls desc"
```

The head output is `pg-stat-statements.csv`; the base output is `pg-stat-statements-base.csv`.
These are raw CSV files with no header; multiline SQL fields remain quoted as PostgreSQL wrote them, with normalized constants named `$n`.
No key or project is present in their statement text.
