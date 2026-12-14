# Probe replay at b52ba240f876a0676b1504fc0db664b7a895ed12

All 18 staged tester payloads ran as builds Jobs at the head; logs are at `gs://theorem-build-io/out/legion/<run>/pod.log` and copied under `/legion/scratch/tmp/i8590/r3-8590-zfo4tr90/<key>-b52ba240f876.log`.

| Payload | Run | Exit | Outcome |
| --- | --- | --- | --- |
| send | 20261214T070145Z-b52ba240f876-3e67 | 0 | every normal passes; every control fails, including the issue-key-when-granted probe |
| sendrows (committed rows) | -4332 | 0 | both Dispatch hint rows pass; granted-only inference fails them |
| edge | -8ac0 | 0 | committed and B-follows-A process tests pass; 4 distinct-executable controls fail |
| plain | -f519 | 0 | plain listener 404 socket and relay pass; route control fails |
| onecopy | -e9dd | 0 | rows 1-4 one copy, 5a/5b two; base/head EQUAL; renamed code/field DIFFERENT |
| followup | -bd51 | 0 | bus whole package fails with recovery cleanup dropped (open-stop row); FromStop cleanup omitted fails 10 of 10 (held-helper row included); reader ignoring caller releases fails 3 rows |
| callerrow | 20261214T070152Z-b52ba240f876-b026 | 0 | row passes, control fails |
| readers2 | -8336 | 0 | rows 40, records 5, controls 20; 3 reader copies and the manifest control fail |
| records2 | -9b60 | 0 | as before |
| records3 | -18ff | 0 | Check.Conclusion and DedupeKey renames fail after five-tag recapture; hash control fails |
| records4 | -24d9 | 0 | ClaimID rename now fails both directions after five-tag recapture |
| inventory3 | -783b | 0 | cutover clean; every alias/re-export/copy control fails |
| common-d | 20261214T070145Z-b52ba240f876-88ca | 0 | see note 1 |
| common-e | -8ae2 | 1 | see note 1 |
| common-a | -69d0 | 1 | see note 2 |
| deadnotes | 20261214T070152Z-b52ba240f876-10cf | 1 | same two rows as at 6fdacd4d; see note 3 |
| rules2 | 20261214T070153Z-b52ba240f876-90db | 1 | same three rows as at 6fdacd4d (alias, second implementation, cutover); inventory3 is the corrected driver and passes |
| ownership | 20261214T070152Z-b52ba240f876-1d8b | 1 | same as at 6fdacd4d: no repository test refuses a project-list copy in listenerwire (your "not a finding" note) |

Note 1, the settings-row Bazel data: common-d's Bazel controls b1-b4 end on a sandbox setup error (`Could not copy inputs into sandbox: ... .bazelrc (File exists)`), not on the checker, so they are no evidence either way. common-e's b1 (`files_all...` alone removed) passes because `//packages/envoy:tree` still supplies `cmd/dispatch`; that is the masked case the architect's decision says to disclose, not a control. The decision's separate-root controls ran in isolated output bases: builds Job 20261214T064301Z-8593fde91cd9-6837 at the candidate (tree equal to the head but for 17 cistore fixtures): removing every supplier of `cmd/dispatch` fails with `walk ../../cmd/dispatch`, of `internal/dispatch` with `walk ../dispatch`, and of both; each single row-specific entry alone passes (masked).

Note 2, envoy-infra's second-signal rows: one run in 30 (`INT+TERM rep 3`) reported "the first signal did not cancel the boot dial within 30 s". The harness takes the silent server seeing the connection close as the sign of cancellation. When the first signal lands while net/http is still finishing the dial, the request is cancelled but the transport keeps the new connection in its idle pool, so the server sees no close while stderr (the full pipe) holds the process. Probe `/legion/scratch/tmp/i8590/r3-8590-zfo4tr90/race.py` (log `race-40.log`) repeats the second-signal setup with the head's envoy-infra binary and, when no hang-up comes within 5 s, drains the held stderr: 5 of 40 runs (11 of 80 in a first run) showed no hang-up, and in every one of them the program had written `refused: describe-secret example/envoy/boot-seed failed: canceled` and exited 2 once stderr drained. The first signal cancelled every time; the hang-up is not a reliable sign of it. (The probe's printed `eample` is its own drain stripping the pipe's filler `x` bytes.) Every other envoy-infra and dispatch-seed signal row and control of common-a held.

Note 3, deadnotes' code-to-note comparison still reads against `9e78cb99`: its dispatch-lib `projectkeys` edge is the lint-rule edge you accepted at 6fdacd4d, and `proof-editor` is main's own new note. `restored-kvrecords-import-inventory` does not fail (the import build fails instead), as before.
