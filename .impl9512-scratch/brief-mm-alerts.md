# Brief: block mm-alerts (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then your block `blocks/mm-alerts.md` (plan v60; read the current plan's `mm-alerts` block for later changes: `dispatch doc-read --issue INFRA-9512 --artifact plan-md`), `blocks/_global-constraints.md`, `blocks/_how-confirm.md`, `blocks/rows-header.md` and `blocks/rows-mm-alerts.md`, spec v19 component 7, and `packages/envoy/alerts/` (its `README.md`, `delivery.rules.yaml`, `delivery.rules.test.yaml`, the rendered file, `check/` and `alertrules/`), which #8544 brought and which the branch now holds through its merge of main `a1e28d8b` (the block's first wait is met; record that in your report).

Goal: the five rules the block names in `packages/envoy/alerts/delivery.rules.yaml` (`envoy_marks_copy_unhandled_hour`, `envoy_marks_restored_untouched`, `envoy_marks_reconcile_held`, `envoy_marks_guard_failing`, `envoy_marks_fanout_lag`), each with its threshold as a parameter with value and reason and its `for` in `Values`, the `owner: marks` annotation, their promtool tests (each rule a test that fires and one that does not; the `or` rule firing on each series alone), the runbooks, the committed render and the lag rule's generated tests, and every test, row and control the block names, each test written first and seen failing (or failing through its named control).

The series the rules read are fan-out's (spec v19 component 7; MmService exports them in `internal/fanout/service` and owns the service's served-series list `internal/fanout/service/testdata/served-series.txt`: read it, and ask MmService by `write agent://MmService` for any series it lacks rather than editing that file). `envoy_fanout_partition_lag_seconds` is INFRA-8633's and is not served yet: write the lag rule and its promtool tests against its name as the block gives it; a check that the series is served waits on INFRA-8633's gauge and is listed in your report as waiting (an unconditional skip naming the missing piece, never a runtime-detected one).

Other writers in the same workspace work in `internal/fanout/`; your files are `packages/envoy/alerts/` and its tests. Re-read each file just before each edit.

Pod limits: memory is tight: one process at a time, every go command with `-p 2`, tests by name, no Bazel. promtool: use the repository's way of running it (`alerts/test-rules.sh` or the `check` program); if it needs a tool the pod lacks, run it pinned through a runner the image has, under `$TMPDIR`.

Checks: the alerts package's tests by name; `test-rules.sh` (or the promtool form the README gives); `gofmt -l` on your Go files; each control proven in a scratch copy and reversed; every patch under `packages/envoy/internal/fanout/controls/` that touches your files applies.

Report path: `/legion/scratch/tmp/impl9512/report-mm-alerts.md`, kept current, ending with "Where to resume".
