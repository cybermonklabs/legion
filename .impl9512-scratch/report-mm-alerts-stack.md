# Report: the mark rules' stack matchers (INFRA-9512, block mm-alerts' defect), worker MmAlertsStack

Status: round 2 done (Main's (1) as option (d), and (2)); remote run of every changed part passed at db3d41762c. See
"Round 2" below; it supersedes "Open: the silent-partition part" and step 1 of "Where to resume".
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write in the workspace, no Bazel in the pod.
Scratch (mine): `/legion/scratch/tmp/alertsstack.NG5k9X` (#9133/#13244 copies, pinned promtool 3.16.0 fetched and SHA-256 checked, logs, `rendertool`, helpers), worktree `/legion/scratch/tmp/alertsstack-wt.1l7Xuq/tree`.

## Round 2 (Main's message after the first report)
- (1) as Main's option (d), after (a)/(b) were ruled out by `bazel/size_ratchet.py`: the silent-partition scenario is two
  groups. The 30-second group `one partition silent at 0 lag while the other reports` keeps the fine timing (fires at
  24h10m after every empty 30-second evaluation, not at 23h10m) and its reports end at 24h10m. The horizon group `...,
  past the look-back` checks it still fires at 30h10m and 48h10m (and 24h10m, not 23h10m) in the new generated file
  `delivery.rules.test-horizon.yaml`, `evaluation_interval: 5m`, series stepped at 5m. Same rule, ranges, threshold and
  render; only the cadence of that check differs (the rule's `for` is 0s, so the alert at an evaluation depends on that
  evaluation alone). The Verification's line (verification-v17.md line 25, "one partition that goes silent at 0 lag
  while the others report fires the same way": 24 hours after its last report, not at 23, "still firing at 30 and at 48
  hours") names no evaluation interval, so (d) keeps its words.
- (2) four new 30-second lag groups, each in a part of its own: `ours stopped at 0 lag beside another namespace|project
  that reports` (our absence fires at 24h10m with our stack's labels; the other's partitions 0 and 1 report on, count 2)
  and `our partition 1 silent beside another namespace's|project's partition 1 that reports` (our silence fires at
  24h10m; the other reports its partition 1 under a count of 3).
- Files: `alertrules/lagrule_test.go` (lagGroup `horizon`, `horizonStep`, `horizonHead`, `every`, generator per file,
  `besideReporting`, `silentBeside`, the six groups), `alerts/delivery.rules.test-horizon.yaml` (new, generated),
  `alerts/delivery.rules.test.yaml` (regenerated), `alerts/rule-test-parts.txt` (format now `<part> <rule-test file>
  <regex>`; parts `fanout_lag_silent_partition_horizon` and the four `fanout_lag_*_beside_*`), `alerts/test-rules.sh`
  (reads the file column; no-argument run covers both files), `alerts/check/rules_test.go` (census over both files),
  `alerts/BUILD.bazel` (RULE_TEST_PARTS gains five parts; exports and data gain the horizon file),
  `alertrules/BUILD.bazel` (data), `alerts/README.md`, controls `mm-alerts-bare-selector` (header) and
  `mm-alerts-bare-guard` (also bares the lag rule's absence and silence-count selectors).
- Pod promtool times, one part at a time (`test-rules.sh --part`): fanout_lag_silent_partition 52 s (the old 48 h
  group: 105-124 s); fanout_lag_silent_partition_horizon 4 s; fanout_lag_stopped_beside_namespace 17 s, _project 17 s;
  fanout_lag_silent_beside_namespace 33 s, _project 26 s; all SUCCESS.
- Controls: mm-alerts-bare-selector (patch body unchanged) fails all four new groups at `time: 0s` (the other stack's
  larger partition count fires the silence term); mm-alerts-bare-guard (regenerated) fails the four new groups at
  `time: 1d10m` with `got:[]`, and still fails the 8 guarded firing rows (15m/1h15m/20m) and both 49-hour rows (11m).
  Both `git apply --check` at the workspace root.
- Remote route, scratch commit **db3d41762c3c9f7a40dcb8c224c9350e36638c58** (on 56c897a437, base 31bcd028), pushed to
  `refs/heads/scratch/INFRA-9512-alertsstack`; two runs, both exit 0:
  - run 1 (`--bazel` test_rules, alertrules_test, test_rules_fanout_lag_silent_partition, ..._horizon): `Executed 4 out
    of 4 tests: 4 tests pass.` alertrules_test 0.1 s; test_rules 25.8 s (runs `--checks`: the two generation tests, the
    check module's five tests incl. the new census, `--targets` against RULE_TEST_PARTS); silent_partition **39.6 s**;
    silent_partition_horizon **10.3 s**. Pod mean 1.82 cores, busiest minute 3.88. Run record
    gs://theorem-build-io/out/legion/20261225T140246Z-db3d41762c3c-56f7/run-record.json generation 1798207977795943.
  - run 2 (the four beside parts): `Executed 4 out of 4 tests: 4 tests pass.` silent_beside_namespace 28.4 s,
    _project 26.9 s; stopped_beside_namespace 16.3 s, _project 14.8 s. Pod mean 0.81 cores. Run record
    gs://theorem-build-io/out/legion/20261225T140245Z-db3d41762c3c-e5e9/run-record.json generation 1798207969964371.
- Margin: the 30-second silent group still takes 2,901 evaluations with partition 0 live (its first fire is 24 h after
  the silent partition's last report, so its span cannot be shorter); 39.6 s with 4 tests side by side is under 60 s,
  not far under, on a pod running ten such tests. The four 24-hour beside groups (15-28 s) could move into the horizon
  file too (about tenfold fewer evaluations), at the cost of their 30-second empty lists; not done, Main's call.
- Local Go checks of round 2 did not run: my podgo job waited 40 minutes for the one slot and timed out (bg_774);
  the same checks passed on the remote route (run 1). `gofmt -l alertrules alerts/check`: no output. The horizon
  file's comment was regenerated by hand (the generator's wrap at 96 columns) and the remote generation test
  passed on it.
- All 13 alert controls `git apply --check` at the workspace root after round 2.

## Round 3 (the architect's 35 s bound on the 30-second silent group)
- Measured first, in the pod, scratch copies of that one group (`/legion/scratch/tmp/alertsstack.NG5k9X/silent.k9ED`):
  as committed 42 s and 45 s; without the lag-on-ends series 52 s and 40 s (no gain); with partition 0 and the partition
  count from 23h 30 s, all checks passing; with no series but partition 1's first 10 minutes 33 s. So about 30 s of the
  group is promtool's fixed work per evaluation (the lag rule's six 24h55m subqueries at every 30-second step, from 0 to
  24h10m, which neither the rule nor promtool lets shorten: promtool starts every group at 0), and the rest is data.
- Change: in the 30-second group, replica a's partition 0, its lag on ends and the partition count (now replica a's alone)
  start at 23h; partition 1 still reports 0..10m. The rule's 24-hour ranges read the same at 23h10m and 24h10m, every
  evaluation from 23h to 24h10m has both partitions in range (quiet), and before 23h no partition count stands (quiet).
  Exact checks kept: empty at every 30-second evaluation 0s..24h9m30s (23h10m among them), fires at 24h10m with no
  partition label; a promql_expr_test now also shows the count of reporting partitions at 2 at 23h10m. The horizon group
  keeps reports from 0. The generated YAML of that group was written by hand (generator form; the remote generation test
  checks it). README states the late start.
- Pod: `test-rules.sh --part fanout_lag_silent_partition` SUCCESS in 28 s and 30 s.
- Scratch commit **a38d76e2305b0a045f3fc4e9d5fe214c25f26173** (on db3d41762c), pushed. Remote:
  - `--bazel //packages/envoy/alerts:test_rules_fanout_lag_silent_partition` alone: exit 0, **PASSED in 23.3s**
    (pod mean 0.47 cores). Run log `/legion/scratch/tmp/alertsstack-wt.1l7Xuq/remote-C1.log`.
  - test_rules, alertrules_test, silent_partition_horizon side by side: alertrules_test PASSED 0.2 s (its generation
    test passed on the hand-written group), horizon PASSED 16.3 s, **test_rules TIMEOUT in 60.3 s**: its log shows the
    checks passing (`ok .../alertrules`, `ok .../alerts/check`, both `promtool check rules` SUCCESS) after a cold
    Go module download of the check module's graph (prometheus v0.316.0 and 13 more), then the part `rules` promtool
    run cut by the timeout. Same pod staged the source in 651 s and ran the horizon part 1.6x slower than at
    db3d41762c, where test_rules passed in 25.8 s; round 3 changed nothing test_rules runs but the lag table it
    compiles. Rerun of test_rules alone at a38d76e2: exit 0, **PASSED in 12.5s** (`remote-C3.log`; staged in 182 s).
- Result: the 30-second silent group runs 23.3 s alone on the remote route (was 39.6 s beside three other targets at
  db3d41762c), under plan v64's ~35 s, with its exact checks unchanged.

## Sources read
- Defect: dispatch://INFRA-9512/comment/2a842012-8f17-47e7-9996-5cf9c98849a9 and its reply 2f220b08 (architect: every selector of each of the five mark rules matches the three placeholders by `=`, no other placeholder).
- #9133: `git log 1d2a45893f..429d0156b3 -- packages/envoy/alertrules packages/envoy/alerts`. Every reservation hunk came with **bee01a90f0** (`git blame -L 25,60 429d0156b3 -- packages/envoy/alerts/README.md` names bee01a90f04 for README lines 29, 34, 46-60; `git diff 186d2ae1cc bee01a90f0 -- packages/envoy/alertrules ...` holds the code hunks). Later #9133 commits (ff98f25705, 4b619e4f3a, cab3113e16 from main, 429d0156b3) touch catch-up rules and the Bazel form only.

## Hunks taken from #9133 (all from bee01a90f0)
| File | Hunk |
| --- | --- |
| alertrules/alertrules.go | package doc ("... and each stack placeholder as written or, for a caller's stack, at that stack's value ... committed renders"); `Stack` type and `stackPlaceholders` (byte for byte); Parse refusal "rule %q has a parameter named %q, which is a stack placeholder that only a render's stack fills"; Parse and `expand` skip stack placeholders; `RenderForStack` (byte for byte, refusal "the stack's %s %q is no value a quoted PromQL label value holds as it is"); `unicode` import; Rule/Parse/Render doc sentences on placeholders, merged with our For/owner sentences |
| alertrules/alertrules_test.go | `-update` flag text and `testStackFile`; `TestTheCommittedRenderIsAFreshRender` in #9133's two-render form (byte for byte) |
| alertrules/stack_test.go (new) | `testStack`, `stackRule`, `TestTheProductionRenderKeepsTheStackPlaceholders`, `TestTheStackRenderRefusesAValueAQuotedLabelCannotHold`: byte-identical to #9133's catchup_test.go lines 36-42, 47-58, 156-217 (`diff` printed nothing) |
| alertrules/BUILD.bazel | data `//packages/envoy/alerts:delivery.rules.test-stack.yaml`; srcs `stack_test.go` (by hand; Gazelle is the caller's) |
| alerts/check/rules_test.go | `renderedFile = "delivery.rules.test-stack.yaml"`, `testStack`, `freshRender` and `thresholds` call `RenderForStack`, rule_files message, doc comment |
| alerts/BUILD.bazel | exports and `test_rules` data gain the test-stack render; part targets read it in place of the production render |
| alerts/test-rules.sh | "the committed renders"; `promtool check rules` on both renders |
| alerts/README.md | the `expr` row, the refusal sentence, the four render sentences and the two-renders paragraph with its command, byte for byte; our own sentences kept beside them |

Left out as catch-up's: `catchupOwner` and the whole-minute `for` refusal, `catchupServedSeries`, check/stack_test.go and catchup_test.go, the README.md data dependency, the `deadline_test`/check-binary form (#13628, main). The merge of #9133 deletes stack_test.go (catchup_test.go then holds the same tests).

## Files changed (workspace)
- `packages/envoy/alertrules/{alertrules.go, alertrules_test.go, lagrule_test.go, stack_test.go (new), BUILD.bazel}`
- `packages/envoy/alerts/{delivery.rules.yaml, delivery.rules.rendered.yaml, delivery.rules.test-stack.yaml (new), delivery.rules.test.yaml, rule-test-parts.txt, BUILD.bazel, README.md, test-rules.sh, check/rules_test.go}`
- `packages/envoy/internal/fanout/controls/`: new `mm-alerts-bare-selector`, `mm-alerts-bare-guard`, `mm-alerts-bare-history`; regenerated `mm-alerts-no-guard`, `mm-alerts-fires-at-threshold`, `mm-vcopy-rule-no-guard`, `mm-vlongstop-{absence-alone,absent-as-zero,ends-lag-ignored,no-lag-rule}`, `mm-vmail-{alert-at-once,no-hour-alert}` (headers unchanged; each now patches all three files).
- `alerts/BUILD.bazel` also holds MmTurnon's `go_library` for its `alerts/rules.go` (theirs, not mine).

## The change
- Every selector of the five mark rules (thresholds, each guard's absent_over_time and count_over_time, every term of `envoy_marks_fanout_lag`) selects `{project_id="${project_id}",cluster="${cluster}",namespace="${namespace}"}`; the five exprs are single-quoted YAML. Rendered: production render keeps placeholders; test-stack render fills test-project/test-cluster/test-namespace.
- Rule tests read `delivery.rules.test-stack.yaml`; every fan-out input series carries the test stack's labels; every mark promql_expr_test selects them.
- Lag generator (`lagrule_test.go`): `selector`, `stackLabels`, `placeholderStack`, `otherNamespace`/`otherProject`, report `stack`, samples keyed by label text, firings with label maps; the absence term's alert now carries the three stack labels in promtool (absent_over_time takes them from equality matchers).
- New rows, each named in the README:
  - per guarded rule, namespace and project: ours stood and went beside the other stack's series past the threshold (fires exactly when ours alone fires); groups `...: ours stood and went beside another namespace's ...`, `... another project's ...` (reconcile: `our reconcile-hold series ... another namespace's holds`, `our held-session series ... another project's holds`).
  - `the four guarded mark rules: ours never stood beside another namespace's/project's series that stood and went` (nothing fires at 0s, 5m, 1h, 1h20m).
  - lag (generated): `ours stopped at 49 hours of lag beside another namespace's/project's newer report` (our partition 0 fires 0s..30m alone).
- New part `guarded_beside_other_stack` (regex `^(<four guarded rules>|the four guarded mark rules): our`), target `:test_rules_guarded_beside_other_stack`; part rules' regex ends `: ([^o]|o[^u])`; lag rows join `fanout_lag_reports`.

## Tests (last runs, final edits)
- `go -C packages/envoy test -count=1 -parallel 1 -v -run '^(TestTheRenderSubstitutesEachParameterAndRefusesAnUnknownOne|TestAParameterWithNoReasonIsRefused|TestAParameterNoPlaceholderUsesIsRefused|TestTheRenderWritesTheOwnerAnnotation|TestTheRenderTakesEachRulesFor|TestAFileOutsideTheSchemaIsRefused|TestAFileOfMoreThanOneDocumentIsRefused|TestTheCommittedRenderIsAFreshRender|TestTheLagRuleTestsAreAFreshGeneration|TestTheProductionRenderKeepsTheStackPlaceholders|TestTheStackRenderRefusesAValueAQuotedLabelCannotHold)$' ./alertrules/` (podgo): all 11 PASS (each 0.00-0.29 s), `ok github.com/sjawhar/envoy/alertrules 0.396s`. `gofmt -l alertrules alerts/check`: no output.
- Red first: the ported tests failed to build (`undefined: alertrules.Stack`), then with `Stack`/`RenderForStack` alone failed with `parse: rule "stack"'s expr names ${project_id}, which is no parameter of the rule`.
- `GOWORK=off go -C packages/envoy/alerts/check test -count=1 -parallel 1 -v -run '^(TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter|TestEveryRuleAggregatesAwayTargetLabels|TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot|TestEveryRuleTestGroupRunsInOnePart|TestThePromQLParserIsTheReleaseOfThePromtoolRow)$' .`: all five PASS (the waiting-series subtest skips as before), `ok github.com/sjawhar/envoy/alerts/check 0.666s`. (The census caught my first rules regex `: [^o]`, which dropped "envoy_probe_delivery_overdue: one path ..."; fixed.)
- Red rows: all 10 new guarded groups FAILED against a bare test-stack render (log `red-rules.log`; first failures copy/C rows at 0s, restored/reconcile at 1h, guard at 5m); existing groups passed.
- promtool parts in the pod (`PATH=<pinned promtool>:$PATH bash packages/envoy/alerts/test-rules.sh --part <p>`): rules SUCCESS 14-17 s; guarded_beside_other_stack SUCCESS 14 s; fanout_lag_reports SUCCESS 13 s; fanout_lag_stops_at_0 SUCCESS 64 s.
- `go -C packages/envoy test -count=1 -parallel 1 -v -run '^TestThePolicyNamesAreTheMarksRulesAsRendered$' ./internal/fanout/turnon/` (podgo, workspace): `--- PASS: TestThePolicyNamesAreTheMarksRulesAsRendered (0.01s)`, `ok github.com/sjawhar/envoy/internal/fanout/turnon 0.218s`; also PASS on the remote route (turnon_test PASSED 3.0 s at 56c897a4).

## Remote run (pushed scratch commit)
- Worktree at Main's snapshot 31bcd028e4bdec7a3e73d8e57e085cdb6382bac8 + my files (+ MmTurnon's alerts/rules.go, since alerts/BUILD.bazel names it): commits f03400468c, then **56c897a437f94c832d9a42f287ac0981fb8896ba** (parts regex fix); pushed `HEAD:refs/heads/scratch/INFRA-9512-alertsstack`.
- `"$LEGION_REMOTE_TEST" --ref 56c897a4... --bazel` 10 labels: exit 3, `9 tests pass and 1 fails locally`. Bazel times: alertrules_test 0.3 s; test_rules 38.6 s; guarded_beside_other_stack 6.9 s; fanout_lag_reports 12.3 s; stops_at_30h 12.5 s; stops_at_30h_on_ends 14.3 s; stops_at_0 41.3 s; finished_takeover 31.4 s; turnon_test 3.0 s; **silent_partition TIMEOUT in 60.0 s**. Pod: 10 tests side by side, mean 2.38 cores. Log `/legion/scratch/tmp/alertsstack-wt.1l7Xuq/remote-A.log`; artifacts gs://theorem-build-io/out/legion/20261225T130149Z-56c897a437f9-3861/artifacts.tar.gz; run record generation 1798204326949853.

## Controls (each: `git apply --check` at the workspace root OK; applied in my worktree, promtool 3.16.0, reversed with `git checkout`, worktree clean)
| Control | Run | Failing line(s) |
| --- | --- | --- |
| mm-alerts-bare-selector (new; threshold selectors + lag partition count) | parts guarded_beside_other_stack, fanout_lag_reports | all 10 guarded groups and both lag groups FAILED (copy/C rows `time: 0s`, restored/reconcile `time: 1h`, guard `time: 5m`, lag `time: 0s`); part rules still SUCCESS |
| mm-alerts-bare-guard (new; absent_over_time selectors, lag's newest-report max) | same | the 8 firing guarded groups at their firing time (`time: 15m`/`1h15m`/`20m`, `got:[]`), both lag groups `time: 11m`, `got:[]` |
| mm-alerts-bare-history (new; count_over_time selectors) | guarded_beside_other_stack | the two "ours never stood" groups, each rule at 0s/5m/1h/1h20m |
| mm-alerts-no-guard (regen) | part rules | the 5 "stood and went" groups at 15m/1h15m/1h15m/1h15m/20m |
| mm-alerts-fires-at-threshold (regen) | part rules | 12 groups, the at-threshold ones among them (`a copy unhandled for exactly the hour` 0s, `no restored record untouched` 1h30s, `guards that answer, at 0` 5m30s, ...) |
| mm-alerts-render-ignores-for (unchanged, still applies) | TestTheRenderTakesEachRulesFor | `rule "first" renders the for "5m", and wants "0s"` |
| mm-vcopy-rule-no-guard (regen) | part rules | `a restored record untouched ... above 0` 1h; `no restored record untouched` 1h30s (TestMarksVCopy4 not run: mm-vcopy's) |
| mm-vmail-alert-at-once (regen) | `--run '^envoy_marks_copy_unhandled_hour: '` | `a copy unhandled past the hour` 0s; `... for exactly the hour` 0s |
| mm-vmail-no-hour-alert (regen) | same | past the hour 5m30s; stood and went 15m; both beside-other-stack rows 15m |
| mm-vlongstop-absence-alone (regen) | 49 hours group | `time: 0s` |
| mm-vlongstop-absent-as-zero (regen) | stops at 30 hours group | `time: 18h10m30s` |
| mm-vlongstop-ends-lag-ignored (regen) | 49 hours on ends group | `time: 0s` |
| mm-vlongstop-no-lag-rule (regen) | 49 hours group | `time: 0s` |
Form used: proven in the pod (promtool parts are not Go), not on the remote route.

## #13244 finding
#13244 (head 92e52f0b22) does **not** exempt the reserved placeholders. Its `matcherProblems` (check/rules_test.go lines 150-168 at that head) checks every non-`__name__` matcher: `if !slices.ContainsFunc(by.samples, func(s labels.Labels) bool { return s.Get(m.Name) == v })` -> `"%s: its matcher %s names %s=%q, which no sample of %s carries in %s, the %s's scrape"` (line 165), and its `freshRender` renders with `file.Render(nil)` (line 61), so it would read `project_id="${project_id}"` and report it (served-series lists hold no project_id/cluster/namespace; Managed Prometheus adds them). `git grep project_id/cluster/namespace/stackPlaceholders/RenderForStack` at that head finds nothing in alerts/check or alertrules. Also its served lists are the listener's and probe's only (no fan-out). INFRA-8516 needs to skip `project_id`, `cluster`, `namespace` (and `catchup_deployment`'s `deployment`) matchers, or render for the test stack and skip those labels, before it can merge beside these rules.

## Departures and open points
- Main's decision (a) widened my paths to the six vlongstop/vmail controls and any control patching the rules; I also regenerated mm-vcopy-rule-no-guard (it patches the rules; not in the six).
- Placement: ported tests in stack_test.go, not catchup_test.go (no catch-up here); README keeps our structure with #9133's sentences inserted.
- `TestTheCommittedRenderIsAFreshRender` uses `t.Errorf` per file (#9133's form), not `t.Fatalf`.
- Lag rule rows: no 24-hour row for the absence and silence terms beside another stack (those selectors can only be quieted by another stack, and a 24 h group costs ~10-20 s remote per variant); the absence/silence selectors carry the matchers and the bare-* controls exercise the other selectors. Ask if wanted.
- Remote times grew against the earlier run A (test_rules 23.4 -> 38.6 s, stops_at_0 21.1 -> 41.3 s) on a pod running 10 tests at 2.38 mean cores; not yet known whether the matchers or the load cause it.

## Open: the silent-partition part
`test_rules_fanout_lag_silent_partition` timed out at 60 s remote (it was 35.9 s at best before, and timed out in the earlier run B too). A local before/after timing of that one group (old render at 31bcd028 vs new) was running as job bg_722 when I stopped; result in its output.

## Where to resume
1. Silent-partition timing, done: the one group under promtool in the pod, back to back, took old render (31bcd028) 105 s, new render 124 s, old again 121 s, each SUCCESS. The matchers do not slow it beyond the pod's noise; the remote timeout is that group's own length under load (35.9 s at best before, a timeout in the earlier run B). Main decides: split the 48 h silent group, raise its target's size or timeout, or rerun it alone: `"$LEGION_REMOTE_TEST" --ref 56c897a437f94c832d9a42f287ac0981fb8896ba --bazel //packages/envoy/alerts:test_rules_fanout_lag_silent_partition`.
2. (Done) `TestThePolicyNamesAreTheMarksRulesAsRendered` passes in the workspace and remotely.
3. Caller: Gazelle (alertrules srcs/data were added by hand), commit, and tell INFRA-8516 the #13244 finding and INFRA-9520 that the rules now carry the three matchers.
4. Scratch to delete when done (mine): `/legion/scratch/tmp/alertsstack.NG5k9X`, worktree `git -C /legion/workspaces/cybermonklabs/legion/infra-9512 worktree remove /legion/scratch/tmp/alertsstack-wt.1l7Xuq/tree` then `/legion/scratch/tmp/alertsstack-wt.1l7Xuq`.
