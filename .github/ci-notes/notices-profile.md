# Independent cold notices diagnostic

This scratch ref prepares a manual run of the registered CI caches workflow, not a production cache change.
It launches nothing by itself and proves no timing bound without the four runner measurements.
The production parent is 81d08fb705024318f4a99bcfc76c4dfdc8f3b0b7.
The timer is unchanged from the successful whole-target diagnostic, run 47931159252.
Its workflow steps, command instrumentation, BEP readers and component reports are reused around the production part selector.

## Four independent jobs

The notices matrix uses four fresh standard ubuntu-24.04 x86-64 runners, one explicit production target each:

| Part suffix | Target under //.github/scripts | Expected release rows |
| --- | --- | ---: |
| legion_linux | go_release_notices_legion_linux | 12 |
| legion_darwin | go_release_notices_legion_darwin | 4 |
| envoy_infra_linux | go_release_notices_envoy_infra_linux | 6 |
| envoy_infra_darwin | go_release_notices_envoy_infra_darwin | 6 |

The first part covers the two linux legion builds and notices, the listener and agent-secrets pair notices of both architectures, and the two darwin agent-secrets client builds and notices.
The second covers the two darwin legion builds and notices.
Each envoy-infra part covers two builds of ./cmd/... and four separate notices, for its OS.
Their expected populations partition the BASE population of 28 release rows exactly once.
No release command, argument order, GOOS, GOARCH, CGO_ENABLED, -trimpath, link assertion, license check or separate license report is removed.
The production selection and its unknown-platform and empty-part refusals remain in .github/scripts/go-release-notices.sh.

Every other workflow job is declared but has a literal false job condition, including every superseded-cache deletion job.
The diagnostic exports no job output for a superseded job.
Only a workflow_dispatch off main with the all choice admits the notices job.
No automatic run or measured outcome is claimed by this preparation.

## Cold state and identity

Setup-bazel receives restore-cache, restore-disk-cache and restore-fills all false.
No cache input names a bucket, region or reader role.
The diagnostic has contents read only, no id-token grant or secret, and checkout persists no credential.
Its preflight runs before any Go or Bazel command, refuses a nonempty inherited Go or Bazel cache, and refuses any set identity-bearing variable by name without printing its value.
It creates empty Go module, Go build and XDG directories using a part-specific mktemp template.
They are independent across jobs; normal reuse inside one part is retained as in BASE.
The Bazel output root follows that fresh XDG directory.
The SDK fetch and test both explicitly disable remote result acceptance, result upload, backend, executor and disk cache.
The test also disables test-result reuse.
No cache is restored, saved, deleted or uploaded; no fill artifact is made.

The sysctl step and Bazel-fetched pinned Go SDK setup are retained.
The job failure bound stays 90 minutes.
The test command retains the actual x86-64-go-release-notices configuration flags, --test_timeout=60,300,900,1800.
The 480-second acceptance bound is not a timeout kill that could censor a measurement.

Current declared workflow_run filters are inspected across .github/workflows: cache-upload.yaml accepts CI, and image-candidate.yaml accepts Release Envoy Listener.
Neither accepts CI caches, so completing this diagnostic does not trigger either writer through those declared filters.
This is a source check, not a claim about undeclared external automation.

## Recorded times and artifacts

The complete cold work path is the first line of the job's first shell step through bazel-test-end.
It includes checkout, tool setup, preflight, sysctl, cold Bazel startup and SDK fetch, target loading and analysis, compilation, test execution and Bazel teardown.
Phases report setup and SDK time separately; BEP reports pre-attempt work, the test body, post-attempt teardown and timing metrics.
Neither summed release component times nor the test body substitutes for complete time.
Report generation and test-log collection occur after Bazel and are reported separately.
Artifact upload and runner pickup are not filled in: the parent later reads their step and created_at/started_at times from the jobs API.

Each artifact uses the diagnostic-only notices-head-proof prefix, part suffix, runner architecture and attempt, with three-day retention.
It contains source hashes, environment/cache policy, both invocations' native BEP, compact logs and Bazel profiles, the test log and testlogs, phases, component records, expected population, manifest and report.
It contains neither a production cache artifact nor the checkout.
One UPLOADS list names exactly the diagnostic directory.
The identity-out guard immediately precedes the sole upload, whose path is the guard's output from that list.

The report names every expected row of its selected part, including not-reached and begun-but-not-ended rows and their lower bounds.
Missing, extra, duplicated, failed or censored component records fail report completeness without discarding the report.
The report also refuses a missing, cached, unsuccessful or multiple test attempt.
Record completeness is not a timing verdict.

## Parent-owned measurement and verdict

The parent owns the scratch-ref commit, push and manual launch, and all GitHub and Dispatch writes.
After the run it must check all four artifacts, their source hashes and cold preflight, and compare their populations with BASE: 28 rows, each once.
Each measured complete part must be at most 480 seconds, and the sum of the four measured complete paths must be at most 1095.4 seconds.
If the measured sum exceeds that bound, the parent reports the numbers before pushing the production split.
Source-derived part predictions remain estimates; they do not prove either bound.
Nothing in this preparation measures the head's release performance.
