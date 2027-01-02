# Where things stand at 08:21Z on 2027-01-02, before the pod was replaced

Read this first. `README.md` has the commits and the tools.

## 1. First: the repair of `dispatch_settings_readers_test` (architect, 07:36Z)

It fails at random with "No space left on device" and keeps #20252 from landing.

- **Cause, from the failed log** (run 53260867707, attempt 2, job 164950525040): `TestSettingsReachTheirReaders` runs 8 cases at a time (`dispatchTestParallelism` in `cmd/dispatch/main_test.go`). 85 clones were made, 21 databases in 8 cases were alive, and the 86th clone failed. `DISPATCH_INSECURE_COOKIE` alone holds 6. #22402 measured about 43 MiB for each. A remote worker has 1 GiB of `/dev/shm`. `tools/live.py <log>` counts this, `tools/cases.py <log>` counts the clones of each case.
- **Measurement, started at 08:17Z:** run `20270102T081748Z-f26e72af82a8-394f` of `f26e72af82a8cb690a819fca4b78d2a71a866ac7` (`scratch/INFRA-10507-settings-peak`, on top of `12beca15`). It goes on without the pod. Twelve targets, 8, 4, 3 and 2 cases at a time, three each. Each test log has a line `SHM-PEAK`.
  Read it: `gcloud storage cp gs://theorem-build-io-us-central1/results/legion/20270102T081748Z-f26e72af82a8-394f/artifacts.tar.gz <new directory>/a.tar.gz`, or `gs://theorem-build-io/out/legion/20270102T081748Z-f26e72af82a8-394f/pod.log`.
  If it did not compile, repair it and run it again with `"$LEGION_REMOTE_TEST" --ref <commit> --bazel //packages/envoy/cmd/dispatch:settings_readers_peak --shm 8Gi --out <log>`.
- **The repair I expect:** in `packages/envoy/cmd/dispatch/BUILD.bazel`, the entry of `dispatch_settings_readers_test` gets `args = ["-test.parallel=4"]` beside `cases`, and `services = ["postgres_dispatch_large"]`. One sentence in `docs/testing/bazel-test-services.md` beside the one on `second_addresses`. Fewer than 4 if the peak asks for it. The limit of 60 s and every case stay.
- **The repair as a script:** `tools/repair_target.py <folder with both files at the head of #20252> <2, 3 or 4>`. The architect leaves the number to the measurement and wants no question before the push.
- **Then:** one commit on `legion/INFRA-10507.step-values` (#20252, head `12beca156b6d0536faecaab175ec4ed746991c8f`), no merge of `main`, with the peak in the commit message and in the description. Run the target at that commit, also with `--shm 1Gi`. Send the architect the new head.

## 2. The App id change

- `5b5ab250` passed: 7 of 7 targets, run `20270102T071556Z-5b5ab250bd1e-60bc`. Each App test passed in the reports.
- The control `eef58cb5` failed as it has to, run `20270102T073233Z-eef58cb53b55-4769`: `TestARunHasTheAppThatTheSnapshotNames` and `TestAConfirmedRunOfTheReleaseBeforeGetsItsApp` find App 0 where 1 is right. No other test failed. reviewer-4 and the architect do not have this result yet.
- `notes/app.body.md` is the text of its pull request. Open are `@@REBASE@@` and `@@HEAD@@`. Open it once #20257 is on `main`, on a fresh branch. Ask the architect for the branch's name.

## 3. #20257

- Head `4c1ec4f8`, `ci` passed, every target passed. Push nothing to it.
- One edit of its text is left, when tester-4 has recorded `c-values-kept` and sent the link: the start of "Not proven" has to say what that result says, and "A run with no App" has to say that the issue stays open until the App id change is on `main`. Then tell reviewer-4, who approves after it. The text is `notes/body.m6.md`.

## 4. The deletion

- `6c3cc161` on `scratch/INFRA-10507-w2-journal-6` is pushed and has not run. Run `tools/last7.sh <work directory> deletion` after the repair. It reads the commit from `<work directory>/w5.commit`.
- Then fill in `@@RESULT@@` and `@@LOCK@@` in `notes/w5.comment.md` and post it under `dispatch://INFRA-10507/comment/3750fafb-d556-45d3-b27e-d976043b1c7d`.
