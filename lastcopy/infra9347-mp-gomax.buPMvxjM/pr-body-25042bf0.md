**Outcome:** Five Dispatch multiprocess cases took less time than on pinned main in all three trials, excluding process-slot waits.

**Why:** INFRA-9347. Tests that stopped and replaced servers waited for an unconfigured durable event subscription. Each unstamped child read its entire executable to identify its build. The stale-schema test slept after each refused edit.

**Change:** Configure the durable JetStream subscription and reuse the test executable's embedded build identity. Keep the unstamped release tests and default stream fixture. The page test still starts 30 servers: seven initial pairs and eight pair restarts across independently runnable cases. Check build announcements against database rows and stream messages, and read the live document over the same WebSocket that sent the stale edit. No production code, test size, deadline, shard count, or exception row changed.

**Proven by:** All 48 candidate shards passed uncached. The 71 top-level cases kept all 147 original test names and added three names for existing stale-write stages. The five planted faults triggered the intended assertions. An unstamped migration that exited zero but reported the wrong build identity also failed its assertion.

**Not proven:** Draft pull-request CI was skipped. The separate cluster runs below measure this target, not the full CI run. Seven timed measurements still exceeded 30 seconds excluding slot waits; one pinned-main run does not justify tightening any exception.

## Verification

`bazel test --config=ci --nocache_test_results //packages/envoy/cmd/dispatch:dispatch_multiprocess_test` ran 16 uncached shards per run: one at main `1ea46dc51e839b846ed66dab3f4fd26d7ca43bd0` and three at `25042bf059d48d1e3a59ed51d8f54b9019a4e9ce`. Both revisions used the same measurement-only patch to record process-slot waits (SHA-256 `1993533f6fa19e1646a7f4014152e64e81e572025313401bc671f3553fdb9f3c`); it is not in the pull request. The table reports seconds excluding that wait, not CPU time.

| Case | Pinned main | Trial 1 | Trial 2 | Trial 3 |
| --- | ---: | ---: | ---: | ---: |
| Staged key rotation | 55.00 | 34.47 | 26.47 | 23.79 |
| Build announcement | 49.55 | 15.64 | 30.40 | 22.97 |
| Out-of-schema page update | 43.15 | 23.54 | 34.83 | 39.98 |
| Refusal beside a live peer with different keys | 38.70 | 17.38 | 9.69 | 20.01 |
| Stale-schema write | 41.87 | 34.96 | 30.95 | 34.00 |

The target window, from the first shard's start to the last shard's finish in Bazel's Build Event Protocol summary, was 109.35 seconds on main and 96.33 / 101.51 / 103.50 seconds in the three trials. It excludes build, worker queue and the rest of CI.

Build announcement ranged from 15.64 to 30.40 seconds on identical code. Including slot waits, the page case rose from 50.21 seconds on main to 53.37 and 54.16 in trials 2 and 3; refusal rose from 38.70 to 44.69 in trial 3. The sum of all 71 case times excluding slot waits fell by 132.72 and 45.57 seconds, then rose by 1.61 seconds.

Real child startup, especially database open, migration checks and OpenAPI rendering, dominated measured setup in a separate cluster trace. Startup occupied 5.27–14.23 seconds of each case's wall time, versus 0.18–0.70 seconds for cloning databases. Even subtracting all clone time from the earlier slow trials left their timing misses. In matched local probes, the stamp removed eight full executable reads and the subscription cut `SIGTERM`-to-exit time from 5.68 to 0.58 seconds. Those probes do not estimate a cluster saving.

`bazel run --config=ci //:gazelle` produced no generated changes. `//:gazelle_test`, `//bazel:size_ratchet_test`, `//bazel/casecap:check_test`, and `//bazel/casecap:graph_test` each passed uncached on the exact head.

Cluster trial IDs: `20261225T155758Z-1ea46dc51e83-1a9f`, `20261225T172436Z-25042bf059d4-64e5`, `20261225T172452Z-25042bf059d4-b7c6`, `20261225T172514Z-25042bf059d4-d4ba`. Separate repository checks: `20261225T172534Z-25042bf059d4-186a`.
