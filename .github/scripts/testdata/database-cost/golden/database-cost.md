# Database cost of run 47304795518, attempt 1

## Method and sources

This document is written by `.github/scripts/database_cost.py report`, and `database_cost.py check` holds it to the same artifacts. Its header says how each figure is read.

### The run

| fact | value |
| --- | --- |
| run | 47304795518 |
| attempt | 1 |
| event | merge_group |
| head SHA | f3f6e061f920ef824361ed5f8a89dcd0a8d0f435 |
| jobs in the attempt | 14 |
| jobs whose go test events were read | 14 |
| jobs that ran with no events read | 0 |
| the wrapper's checkpoint readings | 47 |
| the wrapper's seconds reading them | 1.25 |
| span lines | 5471 |
| second attempt | not given |
| jobs in the second attempt | not given |
| users SHA-256 | 9afa68bb6c3bad656bcd40b1dca22e59f9282c08386d4cfd3d6038f145f81c77 |
| users made at | not read: no --users-head given, and the file names no head |

### The commit each job checked out

| job | commit | first parent |
| --- | --- | --- |
| dispatch-memory / dispatch-memory | not read: the log shows no checkout | not read: the checkout is no merge commit |
| envoy-go / envoy-go (skip counter) | not read: the log shows no checkout | not read: the checkout is no merge commit |
| pi-legion / pi-legion | not read: the log shows no checkout | not read: the checkout is no merge commit |
| envoy-go-race-api / envoy-go-race-api (leg 3) | not read: the log shows no checkout | not read: the checkout is no merge commit |
| envoy-go-race-api / envoy-go-race-api (leg 1) | not read: the log shows no checkout | not read: the checkout is no merge commit |
| envoy-go / envoy-go (leg 5) | not read: the log shows no checkout | not read: the checkout is no merge commit |
| envoy-go / envoy-go (leg 2) | not read: the log shows no checkout | not read: the checkout is no merge commit |
| envoy-go / envoy-go (leg 3) | not read: the log shows no checkout | not read: the checkout is no merge commit |
| envoy-go / envoy-go (leg 4) | not read: the log shows no checkout | not read: the checkout is no merge commit |
| envoy-go-race / envoy-go-race (leg 5) | not read: the log shows no checkout | not read: the checkout is no merge commit |
| envoy-go-race / envoy-go-race (leg 6) | not read: the log shows no checkout | not read: the checkout is no merge commit |
| daemon-go / daemon-go (leg 2) | not read: the log shows no checkout | not read: the checkout is no merge commit |
| daemon-go / daemon-go (leg 1) | not read: the log shows no checkout | not read: the checkout is no merge commit |

A job whose log the run does not hold is not listed: collect reads only the logs of the changes job, the skip counter's, each job's whose cache restore step may have run and each job's its --log names.

### The jobs read

| job | suite | go test events | bun report | log |
| --- | --- | --- | --- | --- |
| text-checks / text-checks | text-checks | downloaded | no | no |
| dispatch-memory / dispatch-memory | dispatch-memory | downloaded | no | yes |
| envoy-go / envoy-go (skip counter) | envoy-go | downloaded | no | yes |
| pi-legion / pi-legion | pi-legion | downloaded | yes | yes |
| envoy-go-race-api / envoy-go-race-api (leg 3) | envoy-go-race-api | downloaded | no | yes |
| envoy-go-race-api / envoy-go-race-api (leg 1) | envoy-go-race-api | downloaded | no | yes |
| envoy-go / envoy-go (leg 5) | envoy-go | downloaded | no | yes |
| envoy-go / envoy-go (leg 2) | envoy-go | downloaded | no | yes |
| envoy-go / envoy-go (leg 3) | envoy-go | downloaded | no | yes |
| envoy-go / envoy-go (leg 4) | envoy-go | downloaded | no | yes |
| envoy-go-race / envoy-go-race (leg 5) | envoy-go-race | downloaded | no | yes |
| envoy-go-race / envoy-go-race (leg 6) | envoy-go-race | downloaded | no | yes |
| daemon-go / daemon-go (leg 2) | daemon-go | downloaded | no | yes |
| daemon-go / daemon-go (leg 1) | daemon-go | downloaded | no | yes |

### The workload each job's workflow gives it

| job | variable | counts | value |
| --- | --- | --- | --- |
| daemon-go / daemon-go (leg 2) | LEGION_RUN_FUZZ_ITERS | fuzz iterations | unset: the Go source's own count |
| daemon-go / daemon-go (leg 1) | LEGION_RUN_FUZZ_ITERS | fuzz iterations | unset: the Go source's own count |

Each variable of each job read that its workflow, its job or a step of it that ran sets, valued for the run's event (The run): an empty value leaves the count the Go source holds. The cuts list the same for the jobs each of their runs measures.

### Cache restores of the run's jobs

| job | step | required | key | restore keys | fail on miss | outcome |
| --- | --- | --- | --- | --- | --- | --- |
| text-checks / text-checks | none | yes |  |  |  | no restore step |
| dispatch-memory / dispatch-memory | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-envoy-test-Linux-ARM64-go1.27.3 | go-envoy-test-Linux-ARM64- | false | hit on a fallback key: go-envoy-test-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| envoy-go / envoy-go (skip counter) | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-envoy-test-Linux-ARM64-go1.27.3 | go-envoy-test-Linux-ARM64- | false | hit on a fallback key: go-envoy-test-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| pi-legion / pi-legion | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-daemon-Linux-X64-go1.27.3 | go-daemon-Linux-X64- | false | hit on a fallback key: go-daemon-Linux-X64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| envoy-go-race-api / envoy-go-race-api (leg 3) | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-envoy-race-Linux-ARM64-go1.27.3 | go-envoy-race-Linux-ARM64- | false | hit on a fallback key: go-envoy-race-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| envoy-go-race-api / envoy-go-race-api (leg 1) | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-envoy-race-Linux-ARM64-go1.27.3 | go-envoy-race-Linux-ARM64- | false | hit on a fallback key: go-envoy-race-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| envoy-go / envoy-go (leg 5) | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-envoy-test-Linux-ARM64-go1.27.3 | go-envoy-test-Linux-ARM64- | false | hit on a fallback key: go-envoy-test-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| envoy-go / envoy-go (leg 2) | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-envoy-test-Linux-ARM64-go1.27.3 | go-envoy-test-Linux-ARM64- | false | hit on a fallback key: go-envoy-test-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| envoy-go / envoy-go (leg 3) | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-envoy-test-Linux-ARM64-go1.27.3 | go-envoy-test-Linux-ARM64- | false | hit on a fallback key: go-envoy-test-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| envoy-go / envoy-go (leg 4) | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-envoy-test-Linux-ARM64-go1.27.3 | go-envoy-test-Linux-ARM64- | false | hit on a fallback key: go-envoy-test-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| envoy-go-race / envoy-go-race (leg 5) | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-envoy-race-Linux-ARM64-go1.27.3 | go-envoy-race-Linux-ARM64- | false | hit on a fallback key: go-envoy-race-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| envoy-go-race / envoy-go-race (leg 6) | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-envoy-race-Linux-ARM64-go1.27.3 | go-envoy-race-Linux-ARM64- | false | hit on a fallback key: go-envoy-race-Linux-ARM64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| daemon-go / daemon-go (leg 2) | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-daemon-Linux-X64-go1.27.3 | go-daemon-Linux-X64- | false | hit on a fallback key: go-daemon-Linux-X64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |
| daemon-go / daemon-go (leg 1) | actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 | yes | go-daemon-Linux-X64-go1.27.3 | go-daemon-Linux-X64- | false | hit on a fallback key: go-daemon-Linux-X64-go1.27.3-79fa3b94d1a56355b5eb219da880b242b71dfe78 |

Each cache restore of each job the document measures (it reads the job's go test events), which is required, and of each other job whose log the run holds or collect asked for, read from its step's group of the log as the pinned actions print it (actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9, actions/cache@55cc8345863c7cc4c66a329aec7e433d2d1c52a9, actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e): an exact hit names the step's key, a hit on a fallback key an entry of one of its restore keys, and a miss is read only where the log prints one. Only a step the jobs page shows skipped reads `did not run`; a step it shows started, whatever its conclusion, reads what the log shows, and an outcome the log does not show, a step the page does not show and a local action whose steps the reader cannot read all read `not read`, a lack where the restore is required. Each measured job whose workflow job has no restore step is listed too.

Sources: the go test events of each job; the row `.github/scripts/go-cpu-exec.py` writes for each test binary, with the Postgres checkpoint counters it read before and after the binary; the span lines `packages/envoy/testdbcost` writes for each create, drop, migration, seed, template preparation, rename and take of a ready clone a test helper makes, and for each migration a store or pgmigrate applies; and the readings a test takes of a server it starts itself. A reading is of a test binary's execution: the go test run of a package's binary with every copy of itself it starts.

A clone is a create of a database one test uses, from a template or from an empty one; a template is one made once and copied, with its preparation. A seed is a fixture a shared helper writes, timed by a span in that helper, and, in a test that migrated its own database, the time from that database's create to its first migration. A row that a test, or a helper of its own package, writes is that test's own time, so the seed column of a package such as packages/daemon/internal/admit holds only its shared fixtures. A migration is every migration a test binary applies, whoever calls it; one that a Dispatch or daemon process started by a test runs is that process's, and is in the test's time only.

A background clone (the columns background clones and background clone s) is a clone a template's stock made before a test asked for it (packages/daemon/internal/testpg/testdb): a create with no test, off every test's path, as a background drop is. The test that takes it waits a take, whose seconds are in its clone seconds and which is no create, so each database counts one create and its two checkpoint requests.

A scratch Dispatch's boot (the column scratch boot s, and the cost scratch Dispatch boots) is the span of key `daemon scratch dispatch` that scratchDispatch.start in packages/daemon/internal/daemon writes around a scratch Dispatch's first start: the child's boot, with its migration of an empty database, which the test waits for. It is not in the migration seconds, and it ends no seed: the build of the binary between the database's create and the launch is counted nowhere.

The workload of each job read is its workflow's, valued for the run's event (the workload table above): LEGION_KEPT_PROPERTY_RUNS sets daemon-go-race's kept-property seeds and LEGION_RUN_FUZZ_ITERS daemon-go's fuzz iterations, and an unset or empty value leaves the Go source's own count.

The recorder's own cost: the wrapper's readings and their seconds are above; each span is one append of one line, and sends no statement to any server.

Database users that only build-tagged test files make, and so have no row: packages/envoy/infra/core, whose dispatch_permissions_live_test.go is tagged natslive and runs in envoy-infra-go against a Postgres container that test starts itself, which no reader here reads (the method of R1 counts the default build alone).

Evidence that is missing is `not read: <reason>`, never 0. #7108's head is not read here: the document names its state under the carried costs.

## The table

The first three rows are the phases R2 names, counted in no package total; then one row for each package of users.txt and each ci.yaml job that ran its binary, its legs summed; then the total of the package rows, which sums checkpoints requested and not the servers' deltas, since binaries that overlap share them.

### Database cost by package and job

| package | job | legs | tests passed | tests failed | tests skipped | subtests | clones from template | clones from empty | clone s | background clones | background clone s | templates made | template s | seed s | migration s | scratch boot s | tests that migrated their own database | drops on a test's path | drop s | background drops | background drop s | checkpoints requested | servers | server num_done delta | server num_requested delta | server write ms | server sync ms | other binaries on the server | elapsed s | database wall s |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| phase 1: the API's parallel phase | envoy-go-race-api | envoy-go-race-api (leg 1), envoy-go-race-api (leg 3) | 3 | 0 | 0 | 0 | 3 | 0 | 0.27 | 0 | 0.00 | 0 | 0.00 | 6.35 | 0.00 | 0.00 | 0 | 0 | 0.00 | 3 | 0.08 | 6 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | 21.05 | 6.52 |
| phase 2: the legionfacts seed | envoy-go | envoy-go (leg 5) | 2 | 0 | 0 | 8 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 1159.49 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | 1170.01 | 1159.70 |
| phase 3: the dispatch/store migration tests | envoy-go-race | envoy-go-race (leg 5), envoy-go-race (leg 6) | 4 | 0 | 0 | 0 | 2 | 2 | 0.23 | 0 | 0.00 | 2 | 0.16 | 0.07 | 18.71 | 0.00 | 4 | 4 | 0.10 | 0 | 0.00 | 12 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | not read: a phase holds no binary of its own | 25.54 | 19.26 |
| packages/daemon/internal/api | pi-legion | pi-legion | 4 | 0 | 0 | 4 | 6 | 0 | 0.27 | 0 | 0.00 | 4 | 0.13 | 0.00 | 5.93 | 0.00 | 0 | 4 | 0.04 | 6 | 0.25 | 30 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 30 | 30 | 59.00 | 30.00 | 0 | 7.65 | 6.36 |
| packages/daemon/internal/daemon | pi-legion | pi-legion | 4 | 0 | 0 | 4 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.82 | 0.00 |
| packages/daemon/internal/launcher | daemon-go | daemon-go (leg 1) | 1 | 0 | 0 | 0 | 0 | 3 | 0.58 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 1 | 0.08 | 0 | 0.00 | 7 | service LEGION_TEST_PG_DSN fe7181c7d3a2; own:45ce651ce2b1; own:6d48852d8d8b | 7 | 7 | 56.00 | 7.00 | 0 | 5.98 | 0.66 |
| packages/daemon/internal/store | daemon-go | daemon-go (leg 2) | 1 | 0 | 0 | 0 | 0 | 1 | 0.04 | 0 | 0.00 | 0 | 0.00 | 0.02 | 1.28 | 0.00 | 1 | 1 | 0.01 | 0 | 0.00 | 3 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 3 | 3 | 17.00 | 3.00 | 0 | 1.64 | 1.35 |
| packages/daemon/internal/supervise | text-checks | text-checks | 2 | 0 | 0 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | observed, no server | 0 | 0 | 0.00 | 0.00 | observed, no server | 4.87 | 0.00 |
| packages/daemon/internal/workflow | pi-legion | pi-legion | 4 | 0 | 0 | 8 | 10 | 0 | 0.43 | 0 | 0.00 | 4 | 0.19 | 0.00 | 5.46 | 0.00 | 0 | 4 | 0.04 | 10 | 0.19 | 42 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 42 | 42 | 76.00 | 42.00 | 0 | 7.98 | 6.11 |
| packages/envoy/cmd/cipher | envoy-go | envoy-go (skip counter) | 4 | 0 | 0 | 87 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 1 | 5.68 | 0.00 |
| packages/envoy/cmd/dispatch | dispatch-memory | dispatch-memory | 19 | 0 | 1 | 143 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | not read: the job runs no wrapper | not read: the job runs no wrapper | not read: the job runs no wrapper | not read: the job runs no wrapper | not read: the job runs no wrapper | not read: no row | 353.46 | 0.00 |
| packages/envoy/internal/cipher/api | envoy-go | envoy-go (skip counter) | 1 | 0 | 0 | 3 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 1 | 0.17 | 0.00 |
| packages/envoy/internal/cipher/store | envoy-go | envoy-go (leg 2) | 2 | 0 | 0 | 0 | 1 | 1 | 0.11 | 0 | 0.00 | 0 | 0.01 | 0.05 | 0.20 | 0.00 | 2 | 2 | 0.03 | 0 | 0.00 | 6 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2 | 6 | 6 | 20.00 | 6.00 | 0 | 0.63 | 0.40 |
| packages/envoy/internal/cipher/store/storetest | envoy-go | envoy-go (leg 3) | 2 | 0 | 0 | 2 | 0 | 6 | 0.50 | 0 | 0.00 | 2 | 0.14 | 0.00 | 0.67 | 0.00 | 0 | 8 | 0.29 | 0 | 0.00 | 24 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2; own:3f4ea04ab673; own:8654111ee75f | 24 | 24 | 35.00 | 24.00 | 0 | 3.43 | 1.35 |
| packages/envoy/internal/dispatch/api | envoy-go-race-api | envoy-go-race-api (leg 1), envoy-go-race-api (leg 3) | 3 | 0 | 0 | 0 | 3 | 0 | 0.27 | 0 | 0.00 | 2 | 0.13 | 6.35 | 13.72 | 0.00 | 0 | 0 | 0.00 | 5 | 0.19 | 15 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 15 | 15 | 87.00 | 15.00 | 0 | 21.53 | 20.37 |
| packages/envoy/internal/dispatch/api | text-checks | text-checks | 25 | 0 | 0 | 45 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | observed, no server | 0 | 0 | 0.00 | 0.00 | observed, no server | 14.61 | 0.00 |
| packages/envoy/internal/dispatch/legionfacts | envoy-go | envoy-go (leg 5) | 2 | 0 | 0 | 8 | 2 | 0 | 0.21 | 0 | 0.00 | 1 | 0.08 | 1159.49 | 9.22 | 0.00 | 0 | 0 | 0.00 | 3 | 0.09 | 9 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 12 | 9 | 698219.00 | 12.00 | 0 | 1170.27 | 1168.99 |
| packages/envoy/internal/dispatch/store | envoy-go-race | envoy-go-race (leg 5), envoy-go-race (leg 6) | 4 | 0 | 0 | 0 | 2 | 2 | 0.23 | 0 | 0.00 | 2 | 0.16 | 0.07 | 20.20 | 0.00 | 4 | 6 | 0.14 | 0 | 0.00 | 18 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 18 | 18 | 61.00 | 18.00 | 0 | 25.88 | 20.80 |
| packages/envoy/internal/dispatch/store/storetest | envoy-go | envoy-go (leg 4) | 1 | 0 | 0 | 0 | 1 | 2 | 0.09 | 0 | 0.00 | 1 | 0.03 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 4 | 0.05 | 12 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 12 | 12 | 25.00 | 12.00 | 0 | 31.27 | 0.12 |
| packages/envoy/internal/textcheck | text-checks | text-checks | 25 | 0 | 0 | 65 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | observed, no server | 0 | 0 | 0.00 | 0.00 | observed, no server | 12.87 | 0.00 |
| tools/models/internal/runner | text-checks | text-checks | 171 | 0 | 1 | 145 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | observed, no server | 0 | 0 | 0.00 | 0.00 | observed, no server | 34.05 | 0.00 |
| total |  |  | 275 | 0 | 2 | 514 | 25 | 15 | 2.73 | 0 | 0.00 | 16 | 0.86 | 1165.97 | 56.68 | 0.00 | 7 | 26 | 0.62 | 28 | 0.78 | 166 | not summed | not summed | not summed | not summed | not summed | not summed | 1702.80 | 1226.52 |

## The phase rows in detail

### Phase 2: the seeds of plans_test.go's tests

| job | test | elapsed s | seed spans | seed s |
| --- | --- | --- | --- | --- |
| envoy-go / envoy-go (leg 5) | TestReadClosedInReadsTheClosedFactsIndex | 10.32 | 1 | 0.82 |
| envoy-go / envoy-go (leg 5) | TestTheOtherBuildsRowsReadReadsTheWrittenBuildIndex | did not run |  |  |
| envoy-go / envoy-go (leg 5) | TestTheOtherBuildsFilingsReadReadsTheWrittenBuildIndex | did not run |  |  |
| envoy-go / envoy-go (leg 5) | TestTheBoardsReadReadsItsRowsByKeyAndByRootAlone | did not run |  |  |
| envoy-go / envoy-go (leg 5) | TestTheStoredFilingsReadKeepsItsIndexesUnderAGenericPlan | did not run |  |  |
| envoy-go / envoy-go (leg 5) | TestTheChangedPullRequestsReadProbesThePrimaryKey | did not run |  |  |
| envoy-go / envoy-go (leg 5) | TestTheLostMergesReadProbesTheMergedFactsIndex | did not run |  |  |
| envoy-go / envoy-go (leg 5) | TestEachDeletionOfStaleFactsReadsItsListOnce | 1159.69 | 1 | 1158.67 |

### Phase 3: the dispatch/store tests that migrated their own database

| job | test | mode | elapsed s | seed s | migration s |
| --- | --- | --- | --- | --- | --- |
| envoy-go-race / envoy-go-race (leg 5) | TestMigrate0015BackfillsIssueRanksByProjectCreationOrder | parallel | 5.78 | 0.02 | 3.71 |
| envoy-go-race / envoy-go-race (leg 5) | TestTheAnyRoleMigrationKeepsTheStoredHoldersAndTakesTheRoleGrammar | serial | 7.00 | 0.01 | 6.87 |
| envoy-go-race / envoy-go-race (leg 5) | TestTheRefsFormsSeedOwesTextStoredBeforeIt | serial | 5.72 | 0.01 | 3.97 |
| envoy-go-race / envoy-go-race (leg 6) | TestCensusAdmitsTheBackfillIndexes | serial | 7.04 | 0.03 | 0.61 |

### Phase 3 by leg and mode

| job | mode | tests | elapsed s | seed s | migration s |
| --- | --- | --- | --- | --- | --- |
| envoy-go-race / envoy-go-race (leg 5) | parallel | 1 | 5.78 | 0.02 | 3.71 |
| envoy-go-race / envoy-go-race (leg 5) | serial | 2 | 12.72 | 0.02 | 10.84 |
| envoy-go-race / envoy-go-race (leg 6) | serial | 1 | 7.04 | 0.03 | 0.61 |

## Executions

One line per job, leg and binary, with the same figures, so no leg is lost in a sum.

### Each binary

| job | package | binary | tests passed | tests failed | tests skipped | subtests | clones from template | clones from empty | clone s | background clones | background clone s | templates made | template s | seed s | migration s | scratch boot s | tests that migrated their own database | drops on a test's path | drop s | background drops | background drop s | checkpoints requested | servers | server num_done delta | server num_requested delta | server write ms | server sync ms | other binaries on the server | elapsed s | database wall s |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| daemon-go / daemon-go (leg 1) | packages/daemon/internal/launcher | 1796436211357244583-34127 | 1 | 0 | 0 | 0 | 0 | 3 | 0.58 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 1 | 0.08 | 0 | 0.00 | 7 | service LEGION_TEST_PG_DSN fe7181c7d3a2; own:45ce651ce2b1; own:6d48852d8d8b | 7 | 7 | 56.00 | 7.00 | 0 | 5.98 | 0.66 |
| daemon-go / daemon-go (leg 2) | packages/daemon/internal/store | 1796436162916900621-33414 | 1 | 0 | 0 | 0 | 0 | 1 | 0.04 | 0 | 0.00 | 0 | 0.00 | 0.02 | 1.28 | 0.00 | 1 | 1 | 0.01 | 0 | 0.00 | 3 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 3 | 3 | 17.00 | 3.00 | 0 | 1.64 | 1.35 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | 19 | 0 | 1 | 143 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | not read: the job runs no wrapper | not read: the job runs no wrapper | not read: the job runs no wrapper | not read: the job runs no wrapper | not read: the job runs no wrapper | not read: no row | 353.46 | 0.00 |
| envoy-go / envoy-go (leg 2) | packages/envoy/internal/cipher/store | 1796436167242085256-33476 | 2 | 0 | 0 | 0 | 1 | 1 | 0.11 | 0 | 0.00 | 0 | 0.01 | 0.05 | 0.20 | 0.00 | 2 | 2 | 0.03 | 0 | 0.00 | 6 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2 | 6 | 6 | 20.00 | 6.00 | 0 | 0.63 | 0.40 |
| envoy-go / envoy-go (leg 3) | packages/envoy/internal/cipher/store/storetest | 1796436220199430205-34410 | 2 | 0 | 0 | 2 | 0 | 6 | 0.50 | 0 | 0.00 | 2 | 0.14 | 0.00 | 0.67 | 0.00 | 0 | 8 | 0.29 | 0 | 0.00 | 24 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2; own:3f4ea04ab673; own:8654111ee75f | 24 | 24 | 35.00 | 24.00 | 0 | 3.43 | 1.35 |
| envoy-go / envoy-go (leg 4) | packages/envoy/internal/dispatch/store/storetest | 1796436113121065964-33253 | 1 | 0 | 0 | 0 | 1 | 2 | 0.09 | 0 | 0.00 | 1 | 0.03 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 4 | 0.05 | 12 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 12 | 12 | 25.00 | 12.00 | 0 | 31.27 | 0.12 |
| envoy-go / envoy-go (leg 5) | packages/envoy/internal/dispatch/legionfacts | 1796436870636299498-36956 | 2 | 0 | 0 | 8 | 2 | 0 | 0.21 | 0 | 0.00 | 1 | 0.08 | 1159.49 | 9.22 | 0.00 | 0 | 0 | 0.00 | 3 | 0.09 | 9 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 12 | 9 | 698219.00 | 12.00 | 0 | 1170.27 | 1168.99 |
| envoy-go / envoy-go (skip counter) | packages/envoy/cmd/cipher | 1796436200983162124-33748 | 4 | 0 | 0 | 87 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 1 | 5.68 | 0.00 |
| envoy-go / envoy-go (skip counter) | packages/envoy/internal/cipher/api | 1796436200981248474-33749 | 1 | 0 | 0 | 3 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 1 | 0.17 | 0.00 |
| envoy-go / envoy-go (skip counter) case deleted | packages/envoy/internal/dispatch/api | 1796435092942520141-25020 | 1 | 0 | 16 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.30 | 0.00 |
| envoy-go / envoy-go (skip counter) case kept | packages/envoy/internal/dispatch/api | 1796435104253721072-25135 | 1 | 0 | 16 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.22 | 0.00 |
| envoy-go / envoy-go (skip counter) case leg | packages/envoy/internal/dispatch/api | 1796435157484998891-26262 | 1 | 0 | 1 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.19 | 0.00 |
| envoy-go / envoy-go (skip counter) case leg-stale | packages/envoy/internal/dispatch/api | 1796435174651199564-26432 | 1 | 0 | 0 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.21 | 0.00 |
| envoy-go / envoy-go (skip counter) case leg-unicode | packages/envoy/internal/dispatch/api | 1796435191480599755-26671 | 1 | 0 | 0 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.21 | 0.00 |
| envoy-go / envoy-go (skip counter) case no-timeout | packages/envoy/internal/cipher/api | 1796434973894551038-22926 | 2 | 0 | 0 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 3.16 | 0.00 |
| envoy-go / envoy-go (skip counter) case planted-internal-cipher-api | packages/envoy/internal/cipher/api | 1796434686484091766-19262 | 1 | 0 | 1 | 0 | 1 | 0 | 0.07 | 0 | 0.00 | 1 | 0.03 | 0.00 | 0.37 | 0.00 | 0 | 1 | 0.02 | 0 | 0.00 | 5 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 5 | 5 | 11.00 | 5.00 | 0 | 0.79 | 0.48 |
| envoy-go / envoy-go (skip counter) case planted-internal-cipher-api-none | packages/envoy/internal/cipher/api | 1796434697169440000-19436 | 1 | 0 | 0 | 0 | 1 | 0 | 0.05 | 0 | 0.00 | 0 | 0.01 | 0.00 | 0.00 | 0.00 | 0 | 1 | 0.01 | 0 | 0.00 | 3 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 3 | 3 | 3.00 | 3.00 | 0 | 0.28 | 0.07 |
| envoy-go / envoy-go (skip counter) case planted-internal-dispatch-api | packages/envoy/internal/dispatch/api | 1796434894098855445-21215 | 1 | 0 | 17 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.23 | 0.00 |
| envoy-go / envoy-go (skip counter) case planted-internal-dispatch-api-none | packages/envoy/internal/dispatch/api | 1796434904188989004-21328 | 1 | 0 | 16 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.22 | 0.00 |
| envoy-go / envoy-go (skip counter) case table-counted | packages/envoy/internal/cipher/api | 1796435128040693518-25650 | 1 | 0 | 1 | 0 | 1 | 0 | 0.05 | 0 | 0.00 | 0 | 0.01 | 0.00 | 0.00 | 0.00 | 0 | 1 | 0.02 | 0 | 0.00 | 3 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 3 | 3 | 3.00 | 3.00 | 0 | 0.46 | 0.08 |
| envoy-go / envoy-go (skip counter) case table-fail | packages/envoy/internal/cipher/api | 1796435138253433438-25850 | 1 | 0 | 0 | 0 | 1 | 0 | 0.05 | 0 | 0.00 | 0 | 0.01 | 0.00 | 0.00 | 0.00 | 0 | 1 | 0.01 | 0 | 0.00 | 3 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 3 | 3 | 3.00 | 3.00 | 0 | 0.38 | 0.08 |
| envoy-go / envoy-go (skip counter) case table-skip | packages/envoy/internal/cipher/api | 1796435116139147860-25451 | 1 | 0 | 0 | 0 | 1 | 0 | 0.11 | 0 | 0.00 | 0 | 0.01 | 0.00 | 0.00 | 0.00 | 0 | 1 | 0.01 | 0 | 0.00 | 3 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 3 | 3 | 3.00 | 3.00 | 0 | 0.35 | 0.14 |
| envoy-go / envoy-go (skip counter) case timeout | packages/envoy/internal/cipher/api | 1796434967828544889-22815 | 1 | 0 | 0 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 1.16 | 0.00 |
| envoy-go-race / envoy-go-race (leg 5) | packages/envoy/internal/dispatch/store | 1796436069630312614-33066 | 3 | 0 | 0 | 0 | 1 | 2 | 0.14 | 0 | 0.00 | 1 | 0.06 | 0.04 | 14.76 | 0.00 | 3 | 4 | 0.09 | 0 | 0.00 | 12 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 12 | 12 | 27.00 | 12.00 | 0 | 18.66 | 15.09 |
| envoy-go-race / envoy-go-race (leg 6) | packages/envoy/internal/dispatch/store | 1796436147956513842-33330 | 1 | 0 | 0 | 0 | 1 | 0 | 0.09 | 0 | 0.00 | 1 | 0.09 | 0.03 | 5.44 | 0.00 | 1 | 2 | 0.05 | 0 | 0.00 | 6 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 6 | 6 | 34.00 | 6.00 | 0 | 7.22 | 5.71 |
| envoy-go-race-api / envoy-go-race-api (leg 1) | packages/envoy/internal/dispatch/api | 1796436174607971812-33543 | 1 | 0 | 0 | 0 | 1 | 0 | 0.08 | 0 | 0.00 | 1 | 0.07 | 6.35 | 6.85 | 0.00 | 0 | 0 | 0.00 | 2 | 0.09 | 6 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 6 | 6 | 37.00 | 6.00 | 0 | 13.81 | 13.35 |
| envoy-go-race-api / envoy-go-race-api (leg 3) | packages/envoy/internal/dispatch/api | 1796436102785627927-33169 | 2 | 0 | 0 | 0 | 2 | 0 | 0.18 | 0 | 0.00 | 1 | 0.06 | 0.00 | 6.87 | 0.00 | 0 | 0 | 0.00 | 3 | 0.10 | 9 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | 9 | 9 | 50.00 | 9.00 | 0 | 7.72 | 7.02 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435332719805079-29794 | 1 | 0 | 0 | 2 | 2 | 0 | 0.10 | 0 | 0.00 | 1 | 0.03 | 0.00 | 1.53 | 0.00 | 0 | 1 | 0.01 | 2 | 0.02 | 9 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 9 | 9 | 16.00 | 9.00 | 0 | 1.98 | 1.67 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435346338244057-30153 | 1 | 0 | 0 | 0 | 1 | 0 | 0.04 | 0 | 0.00 | 1 | 0.03 | 0.00 | 1.52 | 0.00 | 0 | 1 | 0.01 | 1 | 0.11 | 6 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 6 | 6 | 13.00 | 6.00 | 0 | 1.94 | 1.60 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435355459238047-30391 | 1 | 0 | 0 | 2 | 2 | 0 | 0.09 | 0 | 0.00 | 1 | 0.03 | 0.00 | 1.43 | 0.00 | 0 | 1 | 0.01 | 2 | 0.12 | 9 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 9 | 9 | 17.00 | 9.00 | 0 | 1.96 | 1.56 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435369082261755-30755 | 1 | 0 | 0 | 0 | 1 | 0 | 0.04 | 0 | 0.00 | 1 | 0.03 | 0.00 | 1.46 | 0.00 | 0 | 1 | 0.01 | 1 | 0.01 | 6 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 6 | 6 | 13.00 | 6.00 | 0 | 1.78 | 1.54 |
| pi-legion / pi-legion | packages/daemon/internal/daemon | 1796435331849591228-29732 | 1 | 0 | 0 | 2 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.21 | 0.00 |
| pi-legion / pi-legion | packages/daemon/internal/daemon | 1796435342922180798-30031 | 1 | 0 | 0 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.22 | 0.00 |
| pi-legion / pi-legion | packages/daemon/internal/daemon | 1796435354521524429-30330 | 1 | 0 | 0 | 2 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.20 | 0.00 |
| pi-legion / pi-legion | packages/daemon/internal/daemon | 1796435365589377089-30631 | 1 | 0 | 0 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 0 | 0 | 0.00 | 0.00 | 0 | 0.20 | 0.00 |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435328833109652-29681 | 1 | 0 | 0 | 4 | 4 | 0 | 0.17 | 0 | 0.00 | 1 | 0.08 | 0.00 | 1.43 | 0.00 | 0 | 1 | 0.01 | 4 | 0.04 | 15 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 15 | 15 | 23.00 | 15.00 | 0 | 2.40 | 1.70 |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435338093290011-29916 | 1 | 0 | 0 | 0 | 1 | 0 | 0.04 | 0 | 0.00 | 1 | 0.03 | 0.00 | 1.35 | 0.00 | 0 | 1 | 0.01 | 1 | 0.01 | 6 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 6 | 6 | 13.00 | 6.00 | 0 | 1.67 | 1.43 |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435351640624820-30277 | 1 | 0 | 0 | 4 | 4 | 0 | 0.17 | 0 | 0.00 | 1 | 0.04 | 0.00 | 1.29 | 0.00 | 0 | 1 | 0.01 | 4 | 0.14 | 15 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 15 | 15 | 27.00 | 15.00 | 0 | 2.18 | 1.51 |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435360698225741-30516 | 1 | 0 | 0 | 0 | 1 | 0 | 0.04 | 0 | 0.00 | 1 | 0.03 | 0.00 | 1.39 | 0.00 | 0 | 1 | 0.01 | 1 | 0.01 | 6 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | 6 | 6 | 13.00 | 6.00 | 0 | 1.72 | 1.47 |
| text-checks / text-checks | packages/daemon/internal/supervise | supervise-table.jsonl 1796376932.677 | 2 | 0 | 0 | 0 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | observed, no server | 0 | 0 | 0.00 | 0.00 | observed, no server | 4.87 | 0.00 |
| text-checks / text-checks | packages/envoy/internal/dispatch/api | dispatch-api-source-guards.jsonl 1796376911.664 | 25 | 0 | 0 | 45 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | observed, no server | 0 | 0 | 0.00 | 0.00 | observed, no server | 14.61 | 0.00 |
| text-checks / text-checks | packages/envoy/internal/textcheck | text-envoy.jsonl 1796376621.155 | 25 | 0 | 0 | 65 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | observed, no server | 0 | 0 | 0.00 | 0.00 | observed, no server | 12.87 | 0.00 |
| text-checks / text-checks | tools/models/internal/runner | tools.jsonl 1796376818.490 | 171 | 0 | 1 | 145 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | 0.00 | 0.00 | 0.00 | 0.00 | 0 | 0 | 0.00 | 0 | 0.00 | 0 | observed, no server | 0 | 0 | 0.00 | 0.00 | observed, no server | 34.05 | 0.00 |

### Each binary's servers

| job | package | binary | server | source | num_done delta | num_requested delta | write ms | sync ms | checkpoints requested | server WAL bytes | other binaries on it |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| daemon-go / daemon-go (leg 1) | packages/daemon/internal/launcher | 1796436211357244583-34127 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| daemon-go / daemon-go (leg 1) | packages/daemon/internal/launcher | 1796436211357244583-34127 | own:45ce651ce2b1 | pg_stat_checkpointer | 4 | 4 | 29.00 | 4.00 | 4 | not read: no WAL position in its readings | 0 |
| daemon-go / daemon-go (leg 1) | packages/daemon/internal/launcher | 1796436211357244583-34127 | own:6d48852d8d8b | pg_stat_checkpointer | 3 | 3 | 27.00 | 3.00 | 3 | not read: no WAL position in its readings | 0 |
| daemon-go / daemon-go (leg 2) | packages/daemon/internal/store | 1796436162916900621-33414 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 3 | 3 | 17.00 | 3.00 | 3 | not read: no WAL position in its readings | 0 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | not read: the job runs no wrapper |  | not read |  |  |  | 0 | not read | not read: no row |
| envoy-go / envoy-go (leg 2) | packages/envoy/internal/cipher/store | 1796436167242085256-33476 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 6 | 6 | 20.00 | 6.00 | 6 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (leg 3) | packages/envoy/internal/cipher/store/storetest | 1796436220199430205-34410 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 3 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (leg 3) | packages/envoy/internal/cipher/store/storetest | 1796436220199430205-34410 | own:3f4ea04ab673 | pg_stat_checkpointer | 6 | 6 | 7.00 | 6.00 | 6 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (leg 3) | packages/envoy/internal/cipher/store/storetest | 1796436220199430205-34410 | own:8654111ee75f | pg_stat_checkpointer | 18 | 18 | 28.00 | 18.00 | 15 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (leg 4) | packages/envoy/internal/dispatch/store/storetest | 1796436113121065964-33253 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 12 | 12 | 25.00 | 12.00 | 12 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (leg 5) | packages/envoy/internal/dispatch/legionfacts | 1796436870636299498-36956 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 12 | 9 | 698219.00 | 12.00 | 9 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) | packages/envoy/cmd/cipher | 1796436200983162124-33748 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 1 |
| envoy-go / envoy-go (skip counter) | packages/envoy/internal/cipher/api | 1796436200981248474-33749 | service BROKER_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 1 |
| envoy-go / envoy-go (skip counter) case deleted | packages/envoy/internal/dispatch/api | 1796435092942520141-25020 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case kept | packages/envoy/internal/dispatch/api | 1796435104253721072-25135 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case leg | packages/envoy/internal/dispatch/api | 1796435157484998891-26262 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case leg-stale | packages/envoy/internal/dispatch/api | 1796435174651199564-26432 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case leg-unicode | packages/envoy/internal/dispatch/api | 1796435191480599755-26671 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case no-timeout | packages/envoy/internal/cipher/api | 1796434973894551038-22926 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case planted-internal-cipher-api | packages/envoy/internal/cipher/api | 1796434686484091766-19262 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 5 | 5 | 11.00 | 5.00 | 5 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case planted-internal-cipher-api-none | packages/envoy/internal/cipher/api | 1796434697169440000-19436 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 3 | 3 | 3.00 | 3.00 | 3 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case planted-internal-dispatch-api | packages/envoy/internal/dispatch/api | 1796434894098855445-21215 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case planted-internal-dispatch-api-none | packages/envoy/internal/dispatch/api | 1796434904188989004-21328 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case table-counted | packages/envoy/internal/cipher/api | 1796435128040693518-25650 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 3 | 3 | 3.00 | 3.00 | 3 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case table-fail | packages/envoy/internal/cipher/api | 1796435138253433438-25850 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 3 | 3 | 3.00 | 3.00 | 3 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case table-skip | packages/envoy/internal/cipher/api | 1796435116139147860-25451 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 3 | 3 | 3.00 | 3.00 | 3 | not read: no WAL position in its readings | 0 |
| envoy-go / envoy-go (skip counter) case timeout | packages/envoy/internal/cipher/api | 1796434967828544889-22815 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| envoy-go-race / envoy-go-race (leg 5) | packages/envoy/internal/dispatch/store | 1796436069630312614-33066 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 12 | 12 | 27.00 | 12.00 | 12 | not read: no WAL position in its readings | 0 |
| envoy-go-race / envoy-go-race (leg 6) | packages/envoy/internal/dispatch/store | 1796436147956513842-33330 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 6 | 6 | 34.00 | 6.00 | 6 | not read: no WAL position in its readings | 0 |
| envoy-go-race-api / envoy-go-race-api (leg 1) | packages/envoy/internal/dispatch/api | 1796436174607971812-33543 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 6 | 6 | 37.00 | 6.00 | 6 | not read: no WAL position in its readings | 0 |
| envoy-go-race-api / envoy-go-race-api (leg 3) | packages/envoy/internal/dispatch/api | 1796436102785627927-33169 | service DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 | pg_stat_checkpointer | 9 | 9 | 50.00 | 9.00 | 9 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435332719805079-29794 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 9 | 9 | 16.00 | 9.00 | 9 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435346338244057-30153 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 6 | 6 | 13.00 | 6.00 | 6 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435355459238047-30391 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 9 | 9 | 17.00 | 9.00 | 9 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435369082261755-30755 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 6 | 6 | 13.00 | 6.00 | 6 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/daemon | 1796435331849591228-29732 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/daemon | 1796435342922180798-30031 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/daemon | 1796435354521524429-30330 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/daemon | 1796435365589377089-30631 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 0 | 0 | 0.00 | 0.00 | 0 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435328833109652-29681 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 15 | 15 | 23.00 | 15.00 | 15 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435338093290011-29916 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 6 | 6 | 13.00 | 6.00 | 6 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435351640624820-30277 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 15 | 15 | 27.00 | 15.00 | 15 | not read: no WAL position in its readings | 0 |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435360698225741-30516 | service LEGION_TEST_PG_DSN fe7181c7d3a2 | pg_stat_checkpointer | 6 | 6 | 13.00 | 6.00 | 6 | not read: no WAL position in its readings | 0 |
| text-checks / text-checks | packages/daemon/internal/supervise | supervise-table.jsonl 1796376932.677 | observed, no server |  |  |  |  |  | 0 |  | observed, no server |
| text-checks / text-checks | packages/envoy/internal/dispatch/api | dispatch-api-source-guards.jsonl 1796376911.664 | observed, no server |  |  |  |  |  | 0 |  | observed, no server |
| text-checks / text-checks | packages/envoy/internal/textcheck | text-envoy.jsonl 1796376621.155 | observed, no server |  |  |  |  |  | 0 |  | observed, no server |
| text-checks / text-checks | tools/models/internal/runner | tools.jsonl 1796376818.490 | observed, no server |  |  |  |  |  | 0 |  | observed, no server |

## Each job's own service over its tests

The log each job's own Postgres service wrote from the reading right before the job's first test to the one right after its last (`.github/scripts/pg-service-readings.py`), for each job whose workflow gives it a Postgres service. It is the whole server's log over the job's test phase, so it overlaps every binary window above and is added to none of them. A reading that is missing, or of another run of the server, is not read, never 0.

### Each job's own service over its tests

| job | server | WAL bytes |
| --- | --- | --- |
| daemon-go / daemon-go (leg 1) |  | not read: the artifact holds no pg-service/before.json |
| daemon-go / daemon-go (leg 2) |  | not read: the artifact holds no pg-service/before.json |
| dispatch-memory / dispatch-memory |  | not read: the artifact holds no pg-service/before.json |
| envoy-go / envoy-go (leg 2) |  | not read: the artifact holds no pg-service/before.json |
| envoy-go / envoy-go (leg 3) |  | not read: the artifact holds no pg-service/before.json |
| envoy-go / envoy-go (leg 4) |  | not read: the artifact holds no pg-service/before.json |
| envoy-go / envoy-go (leg 5) |  | not read: the artifact holds no pg-service/before.json |
| envoy-go / envoy-go (skip counter) |  | not read: the artifact holds no pg-service/before.json |
| envoy-go-race / envoy-go-race (leg 5) |  | not read: the artifact holds no pg-service/before.json |
| envoy-go-race / envoy-go-race (leg 6) |  | not read: the artifact holds no pg-service/before.json |
| envoy-go-race-api / envoy-go-race-api (leg 1) |  | not read: the artifact holds no pg-service/before.json |
| envoy-go-race-api / envoy-go-race-api (leg 3) |  | not read: the artifact holds no pg-service/before.json |

## What the artifacts lack

Each lack `database_cost.py check` names; while any is here, check exits 1.

### Lacks

| lack |
| --- |
| none |

## Suites over 8 minutes and each cost on them

A suite is a ci.yaml job; its work path is its longest chain of job times through needs:, with changes left out, each job's time its work, from its first step's start to its last step's end, the slower of its runs in this attempt and in the second attempt where one is given. A suite over 480 s is over the bar, and so is each of its jobs whose own chain is.

Each job over the bar that holds database work is one of two kinds. Database work decides it when its time less its whole database wall share, carried costs included, is at most 480 s: its other costs are taken largest first while the time that decides (its time, or its after time at the last kept cut), less the wall share that open pull requests carry and the costs taken since, passes 480 s. Otherwise other work holds it over the bar: each other cost whose wall share is at least its line, the larger of 15 s and the difference between its two runs, is taken, and each smaller one is below its run-to-run spread. A carried cost (a disposition that starts with `carried`) and the tests' subject (one that starts with `what the test checks`) are passed over on both kinds.

A cost is a package's clones, templates, seeds, migrations, scratch Dispatch boots or drops in a job, in one part: `template`, on a template database that no storetest.OpenFrom callback prepares (Open's template and the filled templates cloned from it); `corpus template`, on a template database such a callback prepares; and `test database`, on any other. Each part has its own wall share and disposition.

### Suites

| suite | work path s | jobs over the bar | over the bar |
| --- | --- | --- | --- |
| envoy-go | 912.00 | envoy-go (leg 5) (912 s), envoy-go (leg 3) (712 s) | yes |
| envoy-go-race | 838.00 | envoy-go-race (leg 6) (838 s) | yes |
| envoy-go-race-api | 672.00 | envoy-go-race-api (leg 3) (672 s), envoy-go-race-api (leg 1) (535 s) | yes |
| dispatch-memory | 513.00 | dispatch-memory (513 s) | yes |
| daemon-go | 513.00 | daemon-go (leg 2) (513 s) | yes |
| pi-legion | 498.00 | pi-legion (498 s) | yes |
| text-checks | 360.00 |  | no |

### Jobs over the bar

| job | this run s | second run s | time s | database wall share s | without database work s | kind | line s |
| --- | --- | --- | --- | --- | --- | --- | --- |
| envoy-go / envoy-go (leg 5) | 912.00 | not read: no second attempt given | 912.00 | 1169.00 | -257.00 | database work decides |  |
| envoy-go / envoy-go (leg 3) | 712.00 | not read: no second attempt given | 712.00 | 1.35 | 710.65 | other work holds | not read: no second attempt given |
| envoy-go-race / envoy-go-race (leg 6) | 838.00 | not read: no second attempt given | 838.00 | 5.71 | 832.29 | other work holds | not read: no second attempt given |
| envoy-go-race-api / envoy-go-race-api (leg 3) | 672.00 | not read: no second attempt given | 672.00 | 7.02 | 664.98 | other work holds | not read: no second attempt given |
| envoy-go-race-api / envoy-go-race-api (leg 1) | 535.00 | not read: no second attempt given | 535.00 | 13.35 | 521.65 | other work holds | not read: no second attempt given |
| dispatch-memory / dispatch-memory | 513.00 | not read: no second attempt given | 513.00 | 0.00 | 513.00 | other work holds | not read: no second attempt given |
| daemon-go / daemon-go (leg 2) | 513.00 | not read: no second attempt given | 513.00 | 1.35 | 511.65 | other work holds | not read: no second attempt given |
| pi-legion / pi-legion | 498.00 | not read: no second attempt given | 498.00 | 12.49 | 485.51 | other work holds | not read: no second attempt given |

### Database costs on envoy-go / envoy-go (leg 5)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/legionfacts | seeds | test database | 1159.49 | 1159.49 | take | TBD |
| packages/envoy/internal/dispatch/legionfacts | migrations | template | 9.22 | 9.22 | no cost needed | TBD |
| packages/envoy/internal/dispatch/legionfacts | clones | test database | 0.21 | 0.21 | no cost needed | TBD |
| packages/envoy/internal/dispatch/legionfacts | templates | template | 0.08 | 0.08 | no cost needed | TBD |

envoy-go / envoy-go (leg 5): the time that decides is its chain in this run, 912.00 s. It passes 480 s, so the next cost to take is packages/envoy/internal/dispatch/legionfacts seeds (test database) (1159.49 s of wall). Taking each cost marked take brings it to -247.49 s. Database work decides it: its run took 912.00 s here and no second attempt is given, so its time is 912.00 s; without all 1169.00 s of its database wall share it would take -257.00 s, at most 480 s.

### Database costs on envoy-go / envoy-go (leg 3)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/cipher/store/storetest | migrations | template | 0.67 | 0.67 | not read: no line | TBD |
| packages/envoy/internal/cipher/store/storetest | clones | test database | 0.50 | 0.34 | not read: no line | TBD |
| packages/envoy/internal/cipher/store/storetest | drops | test database | 0.21 | 0.14 | not read: no line | TBD |
| packages/envoy/internal/cipher/store/storetest | templates | template | 0.14 | 0.14 | not read: no line | TBD |
| packages/envoy/internal/cipher/store/storetest | drops | template | 0.08 | 0.06 | not read: no line | TBD |

envoy-go / envoy-go (leg 3): other work holds it over the bar: its run took 712.00 s here and no second attempt is given, so its time is 712.00 s; without all 1.35 s of its database wall share it would still take 710.65 s, over 480 s. Its line is not read: no second attempt given. With each cost it takes taken it would still take 712.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 1.35 s whose line is not read and 710.65 s not database work.

### Tests on envoy-go whose spans explain less than half their elapsed

| job | package | binary | test | elapsed s | span s |
| --- | --- | --- | --- | --- | --- |
| envoy-go / envoy-go (leg 4) | packages/envoy/internal/dispatch/store/storetest | 1796436113121065964-33253 | TestATestsAdminStatementPastTheConnectEndStillRuns | 31.13 | 0.00 |
| envoy-go / envoy-go (leg 5) | packages/envoy/internal/dispatch/legionfacts | 1796436870636299498-36956 | TestReadClosedInReadsTheClosedFactsIndex | 10.32 | 0.92 |
| envoy-go / envoy-go (skip counter) | packages/envoy/cmd/cipher | 1796436200983162124-33748 | TestTheChainSkipsAbsenceAndStopsOnABrokenSource | 5.37 | 0.00 |
| envoy-go / envoy-go (skip counter) | packages/envoy/cmd/cipher | 1796436200983162124-33748 | TestUseCommandOutsideASessionReachesTheMachineSource | 4.10 | 0.00 |
| envoy-go / envoy-go (leg 3) | packages/envoy/internal/cipher/store/storetest | 1796436220199430205-34410 | TestTheTemplateLockIsTheServersWhateverDatabaseTheURLNames | 2.11 | 0.50 |
| envoy-go / envoy-go (leg 3) | packages/envoy/internal/cipher/store/storetest | 1796436220199430205-34410 | TestABuilderBehindAHeldTemplateLockGivesUpNamingIt | 1.00 | 0.29 |

And 3 more such tests under 1 s each, 0.15 s in all.

### Database costs on envoy-go-race / envoy-go-race (leg 6)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/store | migrations | template | 4.84 | 4.84 | not read: no line | TBD |
| packages/envoy/internal/dispatch/store | migrations | test database | 0.61 | 0.61 | not read: no line | TBD |
| packages/envoy/internal/dispatch/store | clones | test database | 0.09 | 0.09 | not read: no line | TBD |
| packages/envoy/internal/dispatch/store | templates | template | 0.09 | 0.09 | not read: no line | TBD |
| packages/envoy/internal/dispatch/store | drops | template | 0.03 | 0.03 | not read: no line | TBD |
| packages/envoy/internal/dispatch/store | seeds | test database | 0.03 | 0.03 | not read: no line | TBD |
| packages/envoy/internal/dispatch/store | drops | test database | 0.02 | 0.02 | not read: no line | TBD |

envoy-go-race / envoy-go-race (leg 6): other work holds it over the bar: its run took 838.00 s here and no second attempt is given, so its time is 838.00 s; without all 5.71 s of its database wall share it would still take 832.29 s, over 480 s. Its line is not read: no second attempt given. With each cost it takes taken it would still take 838.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 5.71 s whose line is not read and 832.29 s not database work.

### Tests on envoy-go-race whose spans explain less than half their elapsed

| job | package | binary | test | elapsed s | span s |
| --- | --- | --- | --- | --- | --- |
| none |  |  |  |  |  |

And 0 more such tests under 1 s each, 0.00 s in all.

### Database costs on envoy-go-race-api / envoy-go-race-api (leg 3)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/api | migrations | template | 6.87 | 6.87 | not read: no line | TBD |
| packages/envoy/internal/dispatch/api | clones | test database | 0.18 | 0.09 | not read: no line | TBD |
| packages/envoy/internal/dispatch/api | templates | template | 0.06 | 0.06 | not read: no line | TBD |

envoy-go-race-api / envoy-go-race-api (leg 3): other work holds it over the bar: its run took 672.00 s here and no second attempt is given, so its time is 672.00 s; without all 7.02 s of its database wall share it would still take 664.98 s, over 480 s. Its line is not read: no second attempt given. With each cost it takes taken it would still take 672.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 7.02 s whose line is not read and 664.98 s not database work.

### Database costs on envoy-go-race-api / envoy-go-race-api (leg 1)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/envoy/internal/dispatch/api | migrations | template | 6.85 | 6.85 | not read: no line | TBD |
| packages/envoy/internal/dispatch/api | seeds | test database | 6.35 | 6.35 | not read: no line | TBD |
| packages/envoy/internal/dispatch/api | clones | test database | 0.08 | 0.08 | not read: no line | TBD |
| packages/envoy/internal/dispatch/api | templates | template | 0.07 | 0.07 | not read: no line | TBD |

envoy-go-race-api / envoy-go-race-api (leg 1): other work holds it over the bar: its run took 535.00 s here and no second attempt is given, so its time is 535.00 s; without all 13.35 s of its database wall share it would still take 521.65 s, over 480 s. Its line is not read: no second attempt given. With each cost it takes taken it would still take 535.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 13.35 s whose line is not read and 521.65 s not database work.

### Tests on envoy-go-race-api whose spans explain less than half their elapsed

| job | package | binary | test | elapsed s | span s |
| --- | --- | --- | --- | --- | --- |
| envoy-go-race-api / envoy-go-race-api (leg 1) | packages/envoy/internal/dispatch/api | 1796436174607971812-33543 | TestTheDeliveryHistoryAnswersTheDeliveryRoutes | 13.55 | 6.43 |
| envoy-go-race-api / envoy-go-race-api (leg 3) | packages/envoy/internal/dispatch/api | 1796436102785627927-33169 | TestIssueDetailOpenAsksCarryLastReply | 7.49 | 0.09 |
| envoy-go-race-api / envoy-go-race-api (leg 3) | packages/envoy/internal/dispatch/api | 1796436102785627927-33169 | TestIssueDetailCarriesOpenAsks | 7.34 | 0.09 |

And 0 more such tests under 1 s each, 0.00 s in all.

### Database costs on dispatch-memory / dispatch-memory

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| none |  |  |  |  |  |  |

dispatch-memory / dispatch-memory: other work holds it over the bar: its run took 513.00 s here and no second attempt is given, so its time is 513.00 s; without all 0.00 s of its database wall share it would still take 513.00 s, over 480 s. Its line is not read: no second attempt given. With each cost it takes taken it would still take 513.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 0.00 s whose line is not read and 513.00 s not database work.

### Tests on dispatch-memory whose spans explain less than half their elapsed

| job | package | binary | test | elapsed s | span s |
| --- | --- | --- | --- | --- | --- |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBound | 210.10 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestAStoredHistoryCostsAColdReadOnlyTheDocumentItLeaves | 136.96 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestTheHeaviestStoredDocumentsStayWithinTheMemoryBound | 129.46 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestAWriteCannotGrowADocumentPastWhatOneUploadMayHold | 111.99 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestVersionsPastTheDecodeCapRebuildTheDocument | 104.89 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestConcurrentColdReadsStayWithinTheMemoryBound | 48.09 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestColdReadCacheEvictionPlateaus | 32.33 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestEveryUploadAtTheCapStaysWithinTheMemoryBound | 16.96 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestAskEditsAndAnswersCannotGrowADocumentPastWhatOneUploadMayHold | 16.53 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestBlockPathsOfTheHeaviestTablesStayWithinTheMemoryBound | 15.13 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestTheMarginStaysWithinTheMemoryBound | 13.52 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestReturnedAnswersCannotGrowADocumentPastWhatOneUploadMayHold | 11.50 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestAColdReadOfAHeavyMultiUpdateHistoryStaysWithinTheMemoryBound | 7.13 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestTwoUploadsAtOnceStayWithinTheMemoryBound | 6.16 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestASpecOfFrontMatterAndTheMostHeadingsIsStored | 4.91 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestEveryQuoteAtTheCapStaysWithinTheMemoryBound | 4.89 | 0.00 |
| dispatch-memory / dispatch-memory | packages/envoy/cmd/dispatch | dispatch-memory.jsonl 1796376702.681 | TestAnAsksTextIsWeighedBeforeItIsRendered | 4.61 | 0.00 |

And 1 more such tests under 1 s each, 0.08 s in all.

### Database costs on daemon-go / daemon-go (leg 2)

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/daemon/internal/store | migrations | test database | 1.28 | 1.28 | not read: no line | TBD |
| packages/daemon/internal/store | clones | test database | 0.04 | 0.04 | not read: no line | TBD |
| packages/daemon/internal/store | seeds | test database | 0.02 | 0.02 | not read: no line | TBD |
| packages/daemon/internal/store | drops | test database | 0.01 | 0.01 | not read: no line | TBD |

daemon-go / daemon-go (leg 2): other work holds it over the bar: its run took 513.00 s here and no second attempt is given, so its time is 513.00 s; without all 1.35 s of its database wall share it would still take 511.65 s, over 480 s. Its line is not read: no second attempt given. With each cost it takes taken it would still take 513.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 1.35 s whose line is not read and 511.65 s not database work.

### Tests on daemon-go whose spans explain less than half their elapsed

| job | package | binary | test | elapsed s | span s |
| --- | --- | --- | --- | --- | --- |
| daemon-go / daemon-go (leg 1) | packages/daemon/internal/launcher | 1796436211357244583-34127 | TestPGDiskUnderTheFloorResetsAServerThatAnswersAndNamesWhatItHeld | 5.79 | 0.66 |

And 0 more such tests under 1 s each, 0.00 s in all.

### Database costs on pi-legion / pi-legion

| package | cost | part | seconds | wall share s | S6 outcome | disposition |
| --- | --- | --- | --- | --- | --- | --- |
| packages/daemon/internal/api | migrations | template | 5.93 | 5.93 | not read: no line | TBD |
| packages/daemon/internal/workflow | migrations | template | 5.46 | 5.46 | not read: no line | TBD |
| packages/daemon/internal/workflow | clones | test database | 0.43 | 0.43 | not read: no line | TBD |
| packages/daemon/internal/api | clones | test database | 0.27 | 0.27 | not read: no line | TBD |
| packages/daemon/internal/workflow | templates | template | 0.19 | 0.19 | not read: no line | TBD |
| packages/daemon/internal/api | templates | template | 0.13 | 0.13 | not read: no line | TBD |
| packages/daemon/internal/api | drops | template | 0.04 | 0.04 | not read: no line | TBD |
| packages/daemon/internal/workflow | drops | template | 0.04 | 0.04 | not read: no line | TBD |

pi-legion / pi-legion: other work holds it over the bar: its run took 498.00 s here and no second attempt is given, so its time is 498.00 s; without all 12.49 s of its database wall share it would still take 485.51 s, over 480 s. Its line is not read: no second attempt given. With each cost it takes taken it would still take 498.00 s, over 480 s: 0.00 s carried, 0.00 s the tests' subject, 12.49 s whose line is not read and 485.51 s not database work.

### Tests on pi-legion whose spans explain less than half their elapsed

| job | package | binary | test | elapsed s | span s |
| --- | --- | --- | --- | --- | --- |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435328833109652-29681 | TestRigWorld | 2.18 | 0.17 |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435351640624820-30277 | TestRigWorld | 2.02 | 0.17 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435332719805079-29794 | TestRigPlanCheck | 1.79 | 0.10 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435355459238047-30391 | TestRigPlanCheck | 1.67 | 0.09 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435346338244057-30153 | TestRigPlanCheck | 1.65 | 0.04 |
| pi-legion / pi-legion | packages/daemon/internal/api | 1796435369082261755-30755 | TestRigPlanCheck | 1.59 | 0.04 |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435360698225741-30516 | TestRigWorld | 1.56 | 0.04 |
| pi-legion / pi-legion | packages/daemon/internal/workflow | 1796435338093290011-29916 | TestRigWorld | 1.51 | 0.04 |

And 2 more such tests under 1 s each, 0.03 s in all.

## Cuts

Each side's time is the slower of its runs; a cut whose after time is not lower saves nothing. Its main tip is the first parent of the merge commit each of its runs checked out: every run, before and after, merged its head into that commit of main.

A cut that --wal-trial names is a WAL trial. For each run of each side, the first table of WAL trials lists the cut job's own service log over its tests where its resolved workflow and job give it a Postgres service. When both resolve and give it no Postgres service, the server cell names `not applicable` and the workflow file and job, leaving the service WAL value blank, never 0. An unresolved workflow or job does not establish inapplicability, so missing service readings still fail `check`. Jobs with their own Postgres service still need valid service readings. The second table lists each binary of the cut's package in that job with each of its servers' log during its window and the number of the job's other binaries on that server. Every binary window still needs its server's WAL readings, including for a job with no own Postgres service. Each figure is the whole server's log, and none is summed with another window or with the job's figure. This changes no historical missing reading, failed run or trial verdict.

A cut measures a job only where it is a measurement, the run lacks none of the evidence its steps and executions call for, and each of its executions of the package ran its binary (not cached, no `[no test files]`, a build that did not fail): report and check refuse any other. Its verdict counts only where kept's comparison of each before attempt with each after attempt finds no lost test, new skip or failure or changed result; otherwise the cut is not a measurement, and check names each difference.

A cut that --trial names is declared a whole-suite trial, one that changes every test database (the plan's WAL_LOG and tmpfs trials); the reader takes the declaration as given and does not read which packages the change reaches. Every job of its runs that ran a package of users.txt is affected, each measured as the cut's job is over every such package and read on both runs of each side by its work time, from its first step's start to its last step's end, the slower run a side's. It is kept only where the affected jobs' after less before sums to below 0 and no job newly crosses 480 s (at most 480 s before, over it after), both decided on the unrounded times the table shows to two decimals; a side with one run, or a run with no measured run, or no go test events, of an affected job, refuses.

The attempts of the cuts give each run's event and head and, for a whole re-run, the jobs it ran that no cut reads there and their runner-minutes, by the same work time; the measured jobs give each job's workload for that run's event and the tests and subtests of the packages it measures that reached a result; and the cache restores give each measured job's restore outcomes, as the method's table reads them. check fails on any of them that is not read.

### Cuts

| cut | package | job | main tip | before run 1 s | before run 2 s | after run 1 s | after run 2 s | before s | after s | job before s | job after s | verdict |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| none |  |  |  |  |  |  |  |  |  |  |  |  |

### Whole-suite trials

| cut | job | before run 1 s | before run 2 s | after run 1 s | after run 2 s | before s | after s | after less before s | crosses 480 s |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| none |  |  |  |  |  |  |  |  |  |

### WAL trial job totals

| cut | side | run | server | WAL bytes |
| --- | --- | --- | --- | --- |
| none |  |  |  |  |

### WAL trial binary windows

| cut | side | run | binary | server | server WAL bytes | other binaries on the server |
| --- | --- | --- | --- | --- | --- | --- |
| none |  |  |  |  |  |  |

### The attempts of the cuts

| cut | side | run | event | head SHA | re-run jobs no cut reads | their runner minutes |
| --- | --- | --- | --- | --- | --- | --- |
| none |  |  |  |  |  |  |

### The measured jobs of the cuts

| cut | side | run | job | workload | tests | subtests |
| --- | --- | --- | --- | --- | --- | --- |
| none |  |  |  |  |  |  |

### Cache restores of the cuts' measured jobs

| cut | side | run | job | step | key | restore keys | fail on miss | outcome |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| none |  |  |  |  |  |  |  |  |

## Carried costs

### Carried costs

| cost | carrier | issue | state |
| --- | --- | --- | --- |
| none |  |  |  |
