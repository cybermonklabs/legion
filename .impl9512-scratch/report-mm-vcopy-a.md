# Report: block mm-vcopy, worker VCopyA (cases (1) to (14))

Status: in progress (started ~10:35Z).
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit and no jj/git write there.
Scratch worktree: `/legion/scratch/tmp/vcopya.919e/tree` (from e4c1642c), pushes to `refs/heads/scratch/INFRA-9512-vcopya`.

## Files (shared tree)
- `packages/envoy/internal/fanout/markcheck/marks_vcopy_live_test.go` (natslive): `TestMarksVCopy1` … (written so far: 1), helpers prefixed `vcopy`.
  It also calls MmVstorageB's `registered`, `markApplied`, `fanoutKey` (marks_vstorage_live_test.go).
- `packages/envoy/internal/fanout/markcheck/judgerule.go` (untagged): `Sample{Series, At, Value}`, `JudgeRule(rule alertrules.Rule, hold time.Duration, samples []Sample) (bool, error)`.
- `packages/envoy/internal/fanout/markcheck/judgerule_test.go` (untagged): `TestJudgeRuleFiresAfterItsHold`.

## Decisions
- JudgeRule is mine (claimed to VCopyB/VCopyC ~10:40Z); VCopyB renamed its own `Sample` to `SeriesSample` (~11:05Z) so `markcheck.Sample` is the plan's.
- JudgeRule judges firing at the last sample: two promtool tests at that time, "no alert" (pass → false) and "the rule's alert with its annotations" (pass → true); neither → error. Input series at 1 s steps from the first sample, `_` where no scrape reached; `evaluation_interval: 1s`.
- Promtool path: `PROMTOOL_RUNFILE` (absolute as is, else `$TEST_SRCDIR`-relative, as test-rules.sh), version checked; unset → the pinned archive fetched once per process, SHA-256 checked, promtool alone kept in an `os.MkdirTemp` dir (no t in JudgeRule's signature, so that dir outlives the process; the pod always sets PROMTOOL_RUNFILE).

## Checks run
- `go -C packages/envoy vet -tags natslive ./internal/fanout/markcheck/` (podgo) → clean, 2m0s (cold).
- Promtool fetched per plan into `/legion/scratch/tmp/tmp.zvzH2Taeqp` (sha OK), then
  `PROMTOOL_RUNFILE=…/promtool go -C packages/envoy test -p 2 -parallel 1 -count=1 -v -run '^TestJudgeRuleFiresAfterItsHold$' ./internal/fanout/markcheck`
  → `--- PASS: TestJudgeRuleFiresAfterItsHold (1.16s)`.
  Red by mutation (render at hold+2 s): `judgerule_test.go:55: held 31 s: envoy_marks_reconcile_held at for: 30s fired false, want true` / `--- FAIL (3.70s)`; reverted (grep 0).

## Remote runs
- 0bc1d175 (= e4c1642c + case (1)): Copy1 scaled started ~10:58Z, log `/legion/scratch/tmp/vcopya.919e/rt1-copy1-scaled.full.log`.

## Open questions
- `mm-vcopy-skip-by-version` (existing) skips only where a record stands (`rec != nil`); case (1)'s crashed mark is a create over an older tombstone (the Verification's "its create keeps the copy's prior"), where no record stands, so that patch may not fail (1). To check at its control run; if so, a re-cut (`rec == nil ||` …) goes to Main.

## Where to resume
- Read rt1 Copy1 scaled; write (2)…(14).
