# Where things stand at 08:36Z on 2027-01-02, before the pod was replaced

Read this first. `README.md` has the commits and the tools.

## 1. The repair of `dispatch_settings_readers_test` is done

- Head of #20252: `b4296b2d794783998767776180981f49d06bbb2b`, accepted by the architect at 08:35Z. It lands by itself when `ci` is green. Push nothing more to it. Its description has the peaks.
- My run of the target at that head with `--shm 1Gi` was going on at 08:36Z. If it fails, write to the architect at once.
- Measured: run `20270102T081748Z-f26e72af82a8-394f`. 2 cases at a time need 409 to 450 MiB, 8 need 820 to 868.

## 2. The App id change

- `5b5ab250` passed: 7 of 7 targets, run `20270102T071556Z-5b5ab250bd1e-60bc`. Each App test passed in the reports.
- The control `eef58cb5` failed as it has to, run `20270102T073233Z-eef58cb53b55-4769`: `TestARunHasTheAppThatTheSnapshotNames` and `TestAConfirmedRunOfTheReleaseBeforeGetsItsApp` find App 0 where 1 is right. No other test failed. reviewer-4 and the architect do not have this result yet.
- `notes/app.body.md` is the text of its pull request. Open are `@@REBASE@@` and `@@HEAD@@`. Open it once #20257 is on `main`, on a fresh branch. Ask the architect for the branch's name.

## 3. #20257

- Head `4c1ec4f8`, `ci` passed, every target passed. Push nothing to it.
- One edit of its text is left, when tester-4 has recorded `c-values-kept` and sent the link: the start of "Not proven" has to say what that result says, and "A run with no App" has to say that the issue stays open until the App id change is on `main`. Then tell reviewer-4, who approves after it. The text is `notes/body.m6.md`.

## 4. The deletion

- `6c3cc161` on `scratch/INFRA-10507-w2-journal-6` is pushed and has not run. Run `tools/last7.sh <work directory> deletion` next. It reads the commit from `<work directory>/w5.commit`.
- Then fill in `@@RESULT@@` and `@@LOCK@@` in `notes/w5.comment.md` and post it under `dispatch://INFRA-10507/comment/3750fafb-d556-45d3-b27e-d976043b1c7d`.
