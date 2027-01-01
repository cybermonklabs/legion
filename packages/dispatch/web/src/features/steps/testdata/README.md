# The steps read captured for the Steps model's state table

Each `<row>.json` in `../fixtures/` is the answer of the real route `GET /api/v1/issues/{key}/steps` for one row of the state table of the Steps model while two tasks run (`steps-model.test.ts`, one test for each row).
The answers were captured on 2026-11-28 from Dispatch at `main` `f16e32b476bf`, over a PostgreSQL 18.7 database, by `TestCaptureTheStepsReadOfEachStateTableRow` (`packages/envoy/internal/dispatch/api/steps_capture_test.go`).
Each row seeds its own issue through the route's own writes, as the daemon writes them: `PUT /api/v1/issues/{key}/plans/{id}` and `PUT /api/v1/issues/{key}/steps/{id}` over the daemon's credential, and then reads the steps as a person.
Ids, times and issue keys are the test's own.

| File | Seed |
| --- | --- |
| `plan-before-any-run.json` | The example plan, version 1: `a` and `b` are `implementer reviewer`; `c` needs `b` and `d` needs `a` and `c`, each `implementer:cd reviewer:r`; `e` needs `d` and is `tester`. No run. |

## The capture

The capture test is `packages/envoy/internal/dispatch/api/steps_capture_test.go` at commit `e0cbd7227698`. Restore it from that commit into a copy of the code first (`git checkout e0cbd7227698 -- packages/envoy/internal/dispatch/api/steps_capture_test.go`).
Then, from `packages/envoy` and with a PostgreSQL server for `DISPATCH_TEST_DATABASE_URL`:

```sh
GOWORK=off DISPATCH_TEST_DATABASE_URL=<a Postgres server URL> STEPS_CAPTURE_DIR=<out dir> go test $(scripts/nats-server-stamp.sh) -tags testhooks -count=1 -v -run '^TestCaptureTheStepsReadOfEachStateTableRow$' ./internal/dispatch/api/
```

The test writes one `<row>.json` for each row into `STEPS_CAPTURE_DIR`.
Copy the files to `../fixtures/`, and from `packages/dispatch` run `bunx biome format --write web/src/features/steps/fixtures`: the test indents with `json.Indent`, and the repository's formatter writes a short array on one line.
Each file's value is the captured one; only the layout of those arrays differs from the bytes the test wrote.

## What the route answers now that the files lack

A run's record at this head carries `start_commit`, `end_commit` and `fix_check`, each `null` for a run that holds no commit and no check (`model.StepRecord`, added by #6444 after the capture).
The files hold none of the three, and the model reads a record without them as one that holds them null (`stepRow` in `steps-model.ts`), so each row reads the same.
Capture again, and the files hold the three keys.
It also carries `repo` and `pull_request`, the pull request the run worked on, both `null` for a run that names none (added for dispatch://INFRA-3570 after the capture); the files hold neither, and the model reads neither.
