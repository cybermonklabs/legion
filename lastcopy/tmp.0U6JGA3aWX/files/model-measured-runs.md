### Measured Bazel replay

**Editing `model.go` reran 99 fewer cacheable targets: 414 → 315 (23.9%)** among the targets with results. The jobs were `reach-model-20261223t020142z-mergebase-5dtnm` at the exact merge base [`6ac1341446a`](https://github.com/cybermonklabs/legion/commit/6ac1341446a047250606ddaf6729e42c0ccca2f7) and `reach-model-20261223t020142z-b-zx2jg` at [`45df7ee44dca`](https://github.com/cybermonklabs/legion/commit/45df7ee44dcac84ed95cdea7641fe92711d70247). See the [replay job logs](https://dispatch.tail12ec1c.ts.net/issues/INFRA-9347/artifacts/phase2-reach-model-jobs-tar-gz), lines 5660–5668 and 6607–6616 of the two jobs’ `log.txt` files respectively.

| Revision and edited file | Cacheable reruns (historical seconds; labels timed) | External reruns (historical seconds; labels timed) | Total reruns (historical seconds; labels timed) | Replay edit phase, wall seconds |
| --- | ---: | ---: | ---: | ---: |
| Merge base: `model.go` | 414 (26,161.8305 s; 234/414) | 126 (5,678.4015 s; 93/126) | 540 (31,840.2320 s; 327/540) | 910 |
| Measured head: `model.go` | 315 (21,988.9945 s; 166/315) | 126 (5,678.4015 s; 93/126) | 441 (27,667.3960 s; 259/441) | 775 |
| Measured head: `blockwire.go` | 415 (26,161.8305 s; 234/415) | 126 (5,678.4015 s; 93/126) | 541 (31,840.2320 s; 327/541) | 913 |

Historical seconds sum each rerun label’s median uncached CI duration when one is available (`baseline-tests.json`); untimed labels are unknown, not zero. They are not elapsed CI time. Replay wall seconds are from the edit phase’s start to the revert phase’s start, including builds and artifact upload. The jobs replaced test bodies with a no-op to count cache misses; they did not time ordinary test execution. The same 126 external labels reran even with no edit and are not a saving from the change.

On the **2,090 labels with results on both revisions** (1,964 cacheable and 126 external), 99 labels left the cacheable `model.go` rerun set, none joined, and 315 remained. The selected population grew from 2,094 to 2,096: `//packages/envoy/internal/dispatch/blockwire:blockwire_test` and `//packages/envoy/internal/dispatch/blockwire:envoy_gofmt_test` are the only additions, and no selected target disappeared. Neither addition reran for `model.go`. Both reran for `blockwire.go`; compared with the base `model.go` set, the only label that stopped rerunning for that wire edit was `//packages/envoy/internal/dispatch/model:envoy_gofmt_test`.

Controls: the unchanged runs had **zero cacheable reruns** ([base](https://storage.cloud.google.com/theorem-build-io/out/infra9347/reach-measure-v3/model-mergebase-base-again.count.txt), [head](https://storage.cloud.google.com/theorem-build-io/out/infra9347/reach-measure-v3/model-b-base-again.count.txt)). The forced-rerun runs reused no cached results and reran **1,964/1,968** eligible cacheable labels at [base](https://storage.cloud.google.com/theorem-build-io/out/infra9347/reach-measure-v3/model-mergebase-positive.count.txt) and **1,966/1,970** at [head](https://storage.cloud.google.com/theorem-build-io/out/infra9347/reach-measure-v3/model-b-positive.count.txt). Each revert reproduced the edit's rerun label set exactly. The whole-population verdict remains `UNKNOWN`: these same four labels failed to build and gave no result in either job:

- `//bazel/tools:tool_prepush_strace_test`
- `//bazel/tools:tool_prepush_strace_x86_64_test`
- `//packages/daemon/internal/leakguard:leakguard_prepush_step_test`
- `//scripts:convert_uncached_tests_test`
