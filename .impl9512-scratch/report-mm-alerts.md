# Report: block mm-alerts (INFRA-9512), worker MmAlerts

Status: in progress (started 2026-12-25 ~05:40Z).
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write, no Bazel.

## The block's first wait
Met. #8544 (INFRA-8516's alert rules, commit 17e6ae69892a) is an ancestor of main's a1e28d8b4f2c ("fix(ci): isolate
Go checksum proxy inputs (INFRA-6469) (#13631)"), which the branch merged and which is an ancestor of `@`
(`jj log -r '17e6ae6989 & ::a1e28d8b'` and `jj log -r 'a1e28d8b & ::@'` each print the commit). The current plan's
`mm-alerts` block (Dispatch plan-md, read 05:40Z) equals `blocks/mm-alerts.md` (plan v60) byte for byte.
INFRA-9901's `owner` field and `TestTheRenderWritesTheOwnerAnnotation` are in `alertrules`.

## Baseline
`GOFLAGS=-p=2 TEST_SRCDIR=$promtooldir PROMTOOL_RUNFILE=prometheus-3.16.0.linux-amd64/promtool bash
packages/envoy/alerts/test-rules.sh` passes before any change (20 s; promtool 3.16.0 fetched into
`/legion/scratch/tmp/mmalerts-promtool.WkF0YN`, SHA-256 checked as test-rules.sh does).

## Decisions
- `for` in `Values`: the key `alertrules.For` ("for") of a rule's `Values` sets its `for` in seconds, rendered as a
  Prometheus duration of h/m/s/ms; `Values` keeps its type, so INFRA-9520's policy build compiles unchanged. A
  parameter named `for` is refused at Parse; a for that is negative, NaN, infinite or finer than 1 ms is refused at
  Render, naming the rule.
- Guard range: each guarded rule's guard is `max(absent_over_time(X[10m]) and on () count_over_time(X[20h]))`; the
  block leaves `<range>` open. 10 minutes is twenty of fan-out's 30-second scrapes, the probe rule's absent range.
- `envoy_marks_reconcile_held` carries a guard for each of its two series.
- Fan-out's scrape interval in the check: 30 s, from INFRA-8633's spec ("at fan-out's 30-second scrape interval, the
  interval of fan-out's PodMonitoring").
- `envoy_fanout_partition_lag_seconds` (INFRA-8633's, not served): `waitingSeries` in the check reads it as fan-out's,
  a subtest `envoy_fanout_partition_lag_seconds is served` skips unconditionally naming INFRA-8633's gauge, and
  servedSeries fails once fan-out's list holds it, telling to delete the entry.
- Control names the block leaves open: `mm-alerts-no-guard` (a rule with no guard term) and
  `mm-alerts-fires-at-threshold` (a threshold at which the rule fires).

## Files
- `packages/envoy/alertrules/alertrules.go`: `For`, Render takes a rule's for from Values, `promDuration`, Parse
  refuses a parameter named for.
- `packages/envoy/alertrules/alertrules_test.go`: `TestTheRenderTakesEachRulesFor`; the `-update` flag's text.
- `packages/envoy/alertrules/lagrule_test.go` (new): `TestTheLagRuleTestsAreAFreshGeneration` and its table.
- `packages/envoy/alerts/check/rules_test.go`: programs table with fan-out (30 s), waitingSeries, form rows,
  threshold rows, any binary operation of two operands that each keep no target label.
- `packages/envoy/alerts/delivery.rules.yaml`, `delivery.rules.rendered.yaml`, `delivery.rules.test.yaml`.
- `packages/envoy/internal/fanout/controls/mm-alerts-render-ignores-for.patch`.

## Tests
| Test | Red seen | Pass |
| --- | --- | --- |
| TestTheRenderTakesEachRulesFor (alertrules) | every row but "no entry": `render: a value for parameter "for" of rule "first", which that rule does not have`; refusal rows `the refusal does not name "whole number of milliseconds"`; `refuses_a_parameter_named_for: accepted` | PASS 0.00s |
| TestEveryRuleAggregatesAwayTargetLabels rows | `and on () between two aggregated vectors` and `count of a count by (partition) compared with max of another series` refused (`targetLabelsKept(...) = ..., and wants a refusal false`); the other rows pass at once, as the code already read them | PASS 0.02s |
| guarded rules' promtool groups | promtool on the old render: FAILED, each of the 10 firing groups `got:[]` | promtool SUCCESS |
| TestEveryRuleNamesOnly... with fan-out's series | `it names the series envoy_marks_copy_unhandled_age_seconds, which neither the listener ... nor the probe ... serves` | PASS 0.02s |
| TestEveryRuleHasARuleTest... | `served by neither the listener nor the probe`, `lists the alert ... which no rule ... has` | PASS 0.12s |
| TestTheLagRuleTestsAreAFreshGeneration | `has no rule envoy_marks_fanout_lag`; with the rule, `the groups ... after its marker are not a fresh generation`; `-update` wrote 13 groups (file 638 → 12,593 lines) | PASS 0.05s |
| lag rule's promtool groups | on the render without the lag rule: 14 firing evaluations FAILED (`got:[]`) across 6 groups | promtool SUCCESS (whole file 2m56s in the pod) |

## Controls
| Control | Failing line | Reversed |
| --- | --- | --- |
| mm-alerts-render-ignores-for → TestTheRenderTakesEachRulesFor | `rule "first" renders the for "5m", and wants "30s"` (4 rows fail) | `git apply -R`, tree equal |
| mm-alerts-no-guard → the guarded rules' groups (`--run` part `rules`) | promtool FAILED: the 5 "stood and went" groups (copy, guard, held-session, reconcile-hold, restored) | `git apply -R`, tree equal |
| mm-alerts-fires-at-threshold → the same | promtool FAILED in 12 groups, the at-threshold ones among them (`a copy unhandled for exactly the hour`, `guards that answer, at 0`, `no restored record untouched`, `a hold and a held session under the hour`) | reversed, equal |
| mm-vmail-no-hour-alert → `--run '^envoy_marks_copy_unhandled_hour: '` | FAILED: `a copy unhandled past the hour`, `the age series stood and went` | reversed, equal |
| mm-vlongstop-no-lag-rule → `a reporting partition at 49 hours of lag` | FAILED: `alertname: envoy_marks_fanout_lag, time: 0s` (and 5m, 10m) | reversed, equal |
| mm-vlongstop-absence-alone → the same group | FAILED at 0s, 5m, 10m | reversed, equal |
| mm-vlongstop-ends-lag-ignored → `a reporting partition at 0 lag and 49 hours of lag on ends` | FAILED at 0s, 5m, 10m | reversed, equal |
| mm-vlongstop-absent-as-zero → `a fan-out that stops at 30 hours of lag` | FAILED: `time: 18h10m30s` | reversed, equal |

Each control was applied in a scratch copy of `packages/envoy/alerts` (`git apply --check`, apply, promtool 3.16.0,
`git apply -R`, `diff -r -q` against the tree: equal), and each of the 8 patches passes `git apply --check` at the
tree's root. The record runs (TestMarksVMail1, TestMarksVLongStop1/2) belong to mm-vmail and mm-vlongstop.

## The split of test_rules (Main's decision (a))
- `packages/envoy/alerts/rule-test-parts.txt` (new): 7 parts, each `<part> <promtool --run regex>`.
- `test-rules.sh`: `--checks` (render and lag groups fresh, the check module's five tests, `promtool check rules`),
  `--targets <parts>` (refuses parts other than the file's), `--part <part>`; no argument runs the checks and every
  group. The lag generation check (`TestTheLagRuleTestsAreAFreshGeneration`) now runs in `--checks` beside the render.
- `BUILD.bazel`: `RULE_TEST_PARTS` and one `small` sandboxed harness_test `test_rules_<part>` per part (data: render,
  rule tests, parts file, promtool); `test_rules` runs `--checks --targets rules,<RULE_TEST_PARTS> --part rules`.
- Census: `TestEveryRuleTestGroupRunsInOnePart` (check module, fifth test). Red: with the silent part's line removed,
  `group "envoy_marks_fanout_lag: one partition silent at 0 lag while the other reports" runs in the parts [], and a
  group runs in exactly one part`; green PASS 0.24s with the line back.
- Wrong inputs: `--part nope` → `no part nope in rule-test-parts.txt, whose parts are ...`, exit 1; `--targets
  rules,fanout_lag_reports` → `Bazel targets run the parts ... give each part one target`, exit 1; `--bogus` → usage.
- promtool version whose `--run` the targets use: 3.16.0 (the promtool row; `--run` matches a group's name with a Go
  regular expression, unanchored).

Pod times (shared pod, ±50%; one promtool process; `--run` of the part):

| Target | Groups | Pod time |
| --- | --- | --- |
| test_rules (checks + part rules) | 41 non-lag groups | 38.2 s (go compile of the check module included); promtool part alone ~11 s |
| test_rules_fanout_lag_reports | 8 (49/48/47 h lag and lag on ends, two takeovers) | 8.5 s |
| test_rules_fanout_lag_stops_at_30h | 1 (to 18h10m30s) | 28.3 s |
| test_rules_fanout_lag_stops_at_30h_on_ends | 1 (to 18h10m30s) | 12.2 s |
| test_rules_fanout_lag_stops_at_0 | 1 (to 48h10m) | 43.4 s |
| test_rules_fanout_lag_silent_partition | 1 (to 48h10m, a partition live throughout) | 85.7 s |
| test_rules_fanout_lag_finished_takeover | 1 (to 30h10m, a partition live throughout) | 27.5 s |

The four-subquery form `max by (partition) (last_over_time(S[24h55m]) + time() - (N == on (partition) group_left max
by (partition) (N)))` passes every lag group (promtool SUCCESS, 190 s for the 13 groups in the pod, no faster than the
block's form there; the pod is too noisy to compare). Remote numbers pending (Main's step 2).

## Main's decisions (2026-12-25 ~06:15Z)
- Split `//packages/envoy/alerts:test_rules` by promtool `--run` into separate `small` harness_test targets, each
  well under budget in the pod and under ~35 s remote; group the 13 lag groups to fit; name each target for its
  rule or group; keep every group's values; keep a census that fails when a group belongs to no target; report each
  target's time and the promtool version whose `--run` they rely on (3.16.0). The architect accepted (Envoy
  bffb439c).
- `mm-vmail-no-hour-alert` is mine, against the rule test. `mm-vmail-alert-on-unread-wake` goes to mm-vmail: the
  rules file holds no series of an unread wake, so a promtool rule test cannot see that fault; its control belongs in
  the series' computation, proven against the lowest test that reads that series, and case (1).
- Main, later: measure on the remote route before the architect is asked; (iii) (dropping the 30 h/48 h
  evaluations) is not ours, since INFRA-8516's test needs every 30-second evaluation and "still firing at 30 and at
  48 hours" is the Verification's. Steps: (1) finish the split with the block's form (done); (2) worktree at Main's
  snapshot `origin/scratch/INFRA-9512-implementer` 31296f050e9d9a280d017bc71505f3002d7ea9f3, copy my files in, commit,
  push only `HEAD:refs/heads/scratch/INFRA-9512-alerts`, run `"$LEGION_REMOTE_TEST" --ref <sha> --bazel <label>...`
  for each heavy part, keep the log; (3) the same with the four-subquery form in a second commit.

## Last check run (final edits)
- `gofmt -l packages/envoy/alertrules packages/envoy/alerts/check`: no output.
- `go -C packages/envoy vet ./alertrules/`, `GOWORK=off go -C packages/envoy/alerts/check vet .`: clean.
- `go -C packages/envoy test -p 2 -parallel 1 -count=1 -v ./alertrules -run '^(TestTheRenderWritesTheOwnerAnnotation|TestTheRenderTakesEachRulesFor|TestTheLagRuleTestsAreAFreshGeneration|TestTheCommittedRenderIsAFreshRender)$'`:
  all four PASS, `ok github.com/sjawhar/envoy/alertrules 0.042s`.
- Check module's five tests: all PASS, `ok github.com/sjawhar/envoy/alerts/check 0.200s`.
- `test-rules.sh --checks --targets rules,<6 parts> --part rules`: exit 0, 38.2 s; `--part fanout_lag_reports`: 8.5 s.
- Whole rule tests (every group, one promtool run): SUCCESS, 2m56s in the pod.

## Departures and open points
- The copy-hour and guard-failing runbooks' steps are mine (the block names only the restored, held and lag
  headings' content); the held runbook uses spec v19's "ask INFRA-7052 for its repair of envoy_session_marks".
- The exact-48-hour groups of a reporting partition list whole minutes only: the subquery's 1-minute step reads a live
  report up to 90 s high between whole minutes (early, never late), so at a :30 evaluation 48 h reads 48 h 30 s and
  fires. Stopped series read exact, so the stopped exact-18-hour evaluations list :00 and the next :30 fires.
- Not done (Dispatch writes are the caller's): the comments to INFRA-8516's architect (alertrules' `For` key and the
  refusal of a parameter named `for`; the check module's programs table, fan-out's list and 30 s interval,
  `waitingSeries`, the new forms, the fifth test; the split of test_rules) and to INFRA-9520's architect (`Values`
  keeps its type and gains `alertrules.For`; the lag rule's candidate form for its Cloud Monitoring render; the lag
  policy only on stacks that deploy fan-out).
- `envoy_fanout_partition_lag_seconds` is still not served (INFRA-8633's stage-b 5043396c has no gauge): the served
  check waits (skipped subtest), and every rule test of the lag rule reads it as fan-out's.
- Bazel was not run: Gazelle, the new targets and `bazel/test-inventory.sh` are the caller's; `alertrules/BUILD.bazel`
  gained `lagrule_test.go` and the rule tests as data by hand.

## Where to resume
1. Remote measurement (Main's steps 2-3): DONE, see "Remote measurement" below; the steps kept for a rerun:
   - `git -C /legion/workspaces/cybermonklabs/legion/infra-9512 fetch origin scratch/INFRA-9512-implementer`, then a
     worktree under `$TMPDIR` at 31296f050e9d9a280d017bc71505f3002d7ea9f3.
   - Copy in: `packages/envoy/alertrules/{alertrules.go,alertrules_test.go,lagrule_test.go,BUILD.bazel}`,
     `packages/envoy/alerts/{BUILD.bazel,README.md,delivery.rules.yaml,delivery.rules.rendered.yaml,delivery.rules.test.yaml,rule-test-parts.txt,test-rules.sh,check/rules_test.go}`,
     and the 8 control patches `packages/envoy/internal/fanout/controls/mm-{alerts-*,vmail-no-hour-alert,vlongstop-no-lag-rule,vlongstop-absent-as-zero,vlongstop-absence-alone,vlongstop-ends-lag-ignored}.patch`.
     Commit A; push `HEAD:refs/heads/scratch/INFRA-9512-alerts` (30-minute timeout); run
     `"$LEGION_REMOTE_TEST" --ref <A> --bazel //packages/envoy/alerts:test_rules_fanout_lag_silent_partition --bazel :test_rules_fanout_lag_stops_at_0 --bazel :test_rules_fanout_lag_stops_at_30h --bazel :test_rules_fanout_lag_stops_at_30h_on_ends --bazel :test_rules_fanout_lag_finished_takeover --bazel :test_rules_fanout_lag_reports --bazel :test_rules`
     (full labels each), keeping the log.
   - Commit B, the four-subquery form: the scratch copy `/legion/scratch/tmp/mmalerts-ctl.KM0jyq/variant/packages/envoy`
     already has `alerts/delivery.rules.yaml` in that form; still to do there: change `newestLag` in
     `alertrules/lagrule_test.go` (line 47) to `max by (partition) (last_over_time(%s[24h55m]) + time() - (%s == on
     (partition) group_left max by (partition) (%s)))`, then `go test -run '^(TestTheCommittedRenderIsAFreshRender|TestTheLagRuleTestsAreAFreshGeneration)$' ./alertrules/ -update`
     there, copy the four files into the worktree, commit, push, and run the same labels.
   - Report each heavy target's remote time in both forms.
2. If a heavy part stays over ~35 s remote in both forms, Main takes the numbers to the architect; the parts file and
   `RULE_TEST_PARTS` regroup without other change.
3. Scratch to delete when done (mine only): `/legion/scratch/tmp/mmalerts-ctl.KM0jyq`,
   `/legion/scratch/tmp/mmalerts-promtool.WkF0YN` (pinned promtool 3.16.0, SHA-256 checked),
   `/legion/scratch/tmp/tmp.YhvoRqYuk5` (plan and INFRA-8633 spec copies).

## Remote measurement (done 06:56Z)
- Worktree `/legion/scratch/tmp/mmalerts-wt.5k3Xz2/tree` at Main's snapshot 31296f050e9d9a280d017bc71505f3002d7ea9f3,
  which held every file of mine but the split (BUILD.bazel, README.md, check/rules_test.go, test-rules.sh,
  rule-test-parts.txt), copied in.
- Commit A, block form: 04438344e5c5a5a441fc96cbe3548cb2e9678d1f (the split on the snapshot).
- Commit B, four-subquery form: c5b9a39696af62ffcd8b3b7486834a74719c2b64 (on A: delivery.rules.yaml, its render,
  the 12 promql_expr_test lines of the rule tests, and `newestLag`; the rule tests differ from A's only in expr lines;
  TestTheCommittedRenderIsAFreshRender and TestTheLagRuleTestsAreAFreshGeneration pass in the scratch copy).
- Push of A: the first attempt was refused by the leak check ("the source ref moved during the checks", since I
  committed B meanwhile; nothing was sent). The second, with HEAD held at A, passed (`* [new branch] HEAD ->
  scratch/INFRA-9512-alerts`, 232 s).
- Remote run of A (04438344e5c5): exit 0, `Executed 7 out of 7 tests: 7 tests pass.`, `--config=ci
  --nocache_test_results`, class build-nosandbox-spot default, the 7 tests running side by side on the pod's 7 CPUs
  ("7 actions running"), Bazel's own test times: test_rules 23.4 s, fanout_lag_reports 6.2 s, stops_at_30h 12.4 s,
  stops_at_30h_on_ends 12.2 s, stops_at_0 21.1 s, silent_partition 35.9 s, finished_takeover 26.0 s. Log
  `/legion/scratch/tmp/mmalerts-wt.5k3Xz2/remote-A.log`; artifacts
  gs://theorem-build-io/out/legion/20261225T063824Z-04438344e5c5-1d57/artifacts.tar.gz; run record
  …/run-record.json generation 1798181199565415.
- Push of B: passed (`04438344e5..c5b9a39696 HEAD -> scratch/INFRA-9512-alerts`, 429 s).
- Remote run of B (c5b9a39696af): exit 3, `Executed 7 out of 7 tests: 6 tests pass and 1 fails locally.`:
  `test_rules_fanout_lag_silent_partition TIMEOUT in 60.0s` (its test.log: promtool started the part, `Processing
  test file: delivery.rules.test.yaml`, then `-- Test timed out --`). Log
  `/legion/scratch/tmp/mmalerts-wt.5k3Xz2/remote-B.log`; artifacts
  gs://theorem-build-io/out/legion/20261225T064545Z-c5b9a39696af-cba7/artifacts.tar.gz; run record generation
  1798181872862220.
- The two pods differ: A's used a mean 2.94 cores (busiest minute 3.76), B's a mean 1.17 (busiest 1.82), and B's
  every lag target ran slower than A's, test_rules faster, so the forms cannot be compared from one run each; the
  four-subquery form showed no gain here.

| Target (Bazel's own test time) | A, block form | B, four-subquery form |
| --- | --- | --- |
| test_rules | 23.4 s | 16.0 s |
| test_rules_fanout_lag_reports | 6.2 s | 9.1 s |
| test_rules_fanout_lag_stops_at_30h | 12.4 s | 13.9 s |
| test_rules_fanout_lag_stops_at_30h_on_ends | 12.2 s | 13.8 s |
| test_rules_fanout_lag_stops_at_0 | 21.1 s | 29.9 s |
| test_rules_fanout_lag_finished_takeover | 26.0 s | 36.9 s |
| test_rules_fanout_lag_silent_partition | 35.9 s | TIMEOUT at 60.0 s |

Both runs: the 7 tests ran side by side on one pod (7 CPU limit). Against ~35 s on the route,
`test_rules_fanout_lag_silent_partition` is over in both forms (35.9 s at best, a timeout at worst), and
`finished_takeover` is over in B. The worktree stays registered (`git worktree list`); remove it with
`git -C /legion/workspaces/cybermonklabs/legion/infra-9512 worktree remove /legion/scratch/tmp/mmalerts-wt.5k3Xz2/tree`
when no further run needs it.
