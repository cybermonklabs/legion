# Report: block mm-vcopy, worker VCopyA (cases (1) to (14))

Status: STOPPED at the request budget (~11:55Z). Cases (1)–(14) are all written; (1)–(9) ran once scaled on the remote route; (10)–(14) are written and not yet compiled. No control written or run yet. See "Where to resume".
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit and no jj/git write there.
Scratch worktree: `/legion/scratch/tmp/vcopya.919e/tree` (from e4c1642c). Pushes to `refs/heads/scratch/INFRA-9512-vcopya`:
- 0bc1d175 = e4c1642c + case (1) (first draft; its crash helper hung, run killed).
- **3bf74098** = e4c1642c + `marks_vcopy_live_test.go` with (1)–(9) + `judgerule.go` + `judgerule_test.go`. Vetted in the pod (`natslive,markcheck_scaled`), rc 0.

## Files (shared tree)
- `packages/envoy/internal/fanout/markcheck/marks_vcopy_live_test.go` (natslive): `TestMarksVCopy1` … `TestMarksVCopy14`, helpers all prefixed `vcopy`. It calls MmVstorageB's `registered`, `markApplied`, `fanoutKey`, `awaitRecord`, `endedBy`, `restoreMarks` (marks_vstorage_live_test.go) and MmVmailC's `livenessSubject` is NOT used (takeover closes the deposed owner's storage connection instead).
- `packages/envoy/internal/fanout/markcheck/judgerule.go` (untagged): `Sample{Series, At, Value}`, `JudgeRule(rule alertrules.Rule, hold time.Duration, samples []Sample) (bool, error)`.
- `packages/envoy/internal/fanout/markcheck/judgerule_test.go` (untagged): `TestJudgeRuleFiresAfterItsHold`.
- No control patch written yet. No BUILD file (Gazelle is the caller's): markcheck's Bazel `markcheck_test` needs `@promtool_linux_amd64//:promtool` as data, `PROMTOOL_RUNFILE` in env, tag `x86_64`, and `//packages/envoy/alerts:delivery.rules.yaml` as data — that file's `exports_files` visibility (alerts/BUILD.bazel) must add `//packages/envoy/internal/fanout/markcheck:__pkg__`.

## Decisions
- JudgeRule is mine (claimed to VCopyB/VCopyC ~10:40Z); VCopyB renamed its own type to `SeriesSample`, so `markcheck.Sample` is the plan's (FiringAt can reuse it).
- JudgeRule judges firing at the LAST sample: two promtool tests at that time, "no alert" (pass → false) and "the rule's alert with its annotations" (pass → true); neither → error. Input series at 1 s steps from the first sample, `_` where no scrape; `evaluation_interval: 1s`. "Not before its for" is judged by truncating the samples (cases (4), (11)).
- Promtool: `PROMTOOL_RUNFILE` (absolute as is, else under `$TEST_SRCDIR`, version checked as test-rules.sh does); unset → pinned archive fetched once per process, SHA-256 checked, promtool alone kept in an `os.MkdirTemp` dir (JudgeRule's signature has no t; the pod always sets PROMTOOL_RUNFILE).
- Crash on the rig (`vcopyCrash`): `Proxy.Cut()` (cuts storage + pinned, refuses new dials), release the case's holds, then drain+close in the background. The first draft drained in the test goroutine and hung (rt1, killed).
- Takeover in (11): close the deposed owner's storage connection (`f.conn.Close()`), as scan's `deposedBelow` does, so its pinned connection still carries the held create; the new owner runs on member 1.

## Departures from the block text (each to confirm)
- (3): V17's (3) has no "then the same with the setting off" (only the plan v60/v66 block text has it, and a mark with the setting off is refused: off, so it cannot be "the same"); I follow V17. `envoy_fanout` is not recreated empty: both stores get new identities in place (`fanouttest.Reidentify`), as the lowest test `TestDecisionFourRuleOneAtReconcile` does; the six records are planted standing with no copy (the restore's stand-in). "The restored-record series names the end (b) record": the owner's marks touch the other three standing records, and the case reads `marks-repair.0`'s `untouched` = 1 at the window's close.
- (7): the bucket is filled by `PutRolesFence` of at most 4 KB plus filler keys (`filler.N`, read by no fan-out reader), as mm-restore found a whole-bucket roles-fence starves requests through the proxy. The reconcile's fence put is held (MarkStore wrapper) from the restore until the bucket is full, as the lowest test does. "The end reader reads from sequence 1" is not asserted separately; the held end applying after the gate opens is.
- (2): the end is an end (c) (record goes a stream's age after it, shorter than EndKeyKeep).
- (5)/(9): "within a minute" kept at one minute in the scaled run too.

## Open questions (for Main)
1. `mm-vcopy-skip-by-version` (existing) skips only where a record stands (`rec != nil`); case (1)'s crashed mark is a create over an older tombstone (V17: "its create keeps the copy's prior"), with no record, so that patch likely cannot fail (1). Proposed re-cut: `c.Record != nil && (rec == nil || c.Record.Version > rec.Version)`. Not yet run.
2. `mm-vcopy-no-tombstone` (missing, mine to write): the reconcile already deletes a record standing alone after a repair of envoy_session_marks alone (`recordAlone`, `MarkHeldChangeMarks` → DeleteRecord), with or without a tombstone, so a "keeps no tombstone" fault may not fail (2). Needs a decision on what the control breaks.
3. `mm-vcopy-stop-copying` (row name) vs existing `mm-vcopy-full-stops-copying.patch` (same fault, "no patch name given"): copy it under the row's name and delete the old one, or keep the old name?

## Checks run
- `go -C packages/envoy vet -tags natslive ./internal/fanout/markcheck/` (podgo) → clean (cases 1–6 draft).
- `go -C packages/envoy vet -tags natslive,markcheck_scaled ./internal/fanout/markcheck/` (podgo) → rc=0 on (1)–(8), then rc=0 on (1)–(9) (223.8 s). (10)–(14) NOT vetted.
- Promtool fetched per plan into `/legion/scratch/tmp/tmp.zvzH2Taeqp` (sha256 OK), then
  `PROMTOOL_RUNFILE=/legion/scratch/tmp/tmp.zvzH2Taeqp/prometheus-3.16.0.linux-amd64/promtool go -C packages/envoy test -p 2 -parallel 1 -count=1 -v -run '^TestJudgeRuleFiresAfterItsHold$' ./internal/fanout/markcheck`
  → `--- PASS: TestJudgeRuleFiresAfterItsHold (1.16s)`. Red by mutation (render at hold+2 s): `judgerule_test.go:55: held 31 s: envoy_marks_reconcile_held at for: 30s fired false, want true` / `--- FAIL (3.70s)`; reverted (grep 0).

## Remote runs (scaled, at 3bf74098, two chained `--sh` jobs started ~11:33Z; source bundle took 754 s to stage)
Command form: `"$LEGION_REMOTE_TEST" --ref 3bf7409832fc0d5a453ce0ff712fafa6f130517c --class build-nosandbox-spot --mem 8Gi --out rt2-a.full.log --sh 'M=packages/envoy/internal/fanout/markcheck/remote-case.sh; $M Copy1 scaled; $M Copy8 scaled; $M Copy6 scaled; $M Copy4 scaled'` and rt2-b with `Copy3 Copy7 Copy2 Copy5 Copy9`. Logs in `/legion/scratch/tmp/vcopya.919e/`.
- `--- PASS: TestMarksVCopy8 (26.19s)` (the fast loop's second case).
- `--- PASS: TestMarksVCopy3 (50.91s)`: `stored_heads_as_retired (25.99s)`, `stored_heads_keeping_Lost (24.93s)`.
- `--- FAIL: TestMarksVCopy1 (39.95s)`: run (iii) PASS (8.00s); runs (i) 16.01s and (ii) 15.94s failed ONLY at `marks_vcopy_live_test.go:314/334: the restart: the owner's lane holds the restore wake {Bucket:envoy_fanout …} at 3, want none` — the first turn-on's own restore wake (seq 3), the test's fault. FIXED in the shared tree after the run (`vcopyNoRestoreWake` now reads only wakes after the mark's P); not yet re-run.
- Copy6, Copy4 (job A) and Copy7, Copy2, Copy5, Copy9 (job B) were still running at the stop; their runs die with this session. Read their lines in `rt2-a.full.log` / `rt2-b.full.log` if present, else re-run.

## Where to resume
1. Vet once (`podgo.sh go -C packages/envoy vet -tags natslive ./internal/fanout/markcheck/`) — (10)–(14) and the (1) fix are unvetted; fix compile errors. Likely spots: case (11) (`marks`, `logtest`, `slog` imports added; `scan.EndReaderConsumerConfig`), case (14) (`natsgo`).
2. Copy the three files into the worktree, commit, push to `scratch/INFRA-9512-vcopya`, and run scaled in at most two chained jobs: Copy1, Copy6, Copy4, Copy10, Copy12, Copy13 / Copy14, Copy11, Copy7, Copy2, Copy5, Copy9. Case (11) has 13 sub-runs (runs 1–4, two held-reconcile, two fifth, aged-out, three lost-write); expect debugging there. Copy4/Copy11 fetch promtool on the runner (x86_64 `--arch` per legion-remote-test.md for the record runs).
3. Then record runs of each case (no `scaled`), `--timeout` per "One test per case".
4. Controls: 8 to write (`no-tombstone` (2) → `TestADeletedRecordDoesNotComeBackAfterARepair`, see question 2; `rule-no-guard` (4): `> ${records}` → `>= ${records}` in delivery.rules.yaml and the rendered file → the rule tests of `//packages/envoy/alerts:test_rules` (pod: promtool on PATH, `alerts/test-rules.sh --part rules`); `stop-copying` (see question 3), `retire-while-held`, `gate-no-answer` (7) → `TestAFullBucketHoldsOnlyThePartitionsMarkWork`; `keep-restored-copy`, `tombstone-over-prior` (10) → `TestAnEnvoyFanoutRestoreWritesARefusedCreateBack`; `copy-older-than-record` (11) → `TestADeposedOwnersLateCreateIsCopied`). Then prove each of the row's ~70 controls: `git apply --check`, its lowest test in the pod (one at a time, podgo), then the case at a control commit on the remote route (`legion/INFRA-9512.control-<patch>` per _how-confirm, or the scratch ref), recording the failing line.
5. Measured times so far (scaled, remote): Copy8 26.19 s, Copy3 50.91 s, Copy1 39.95 s (3 sub-runs).
