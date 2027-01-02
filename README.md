# Test drivers of the check c-values-kept, task step-values of INFRA-10507

This branch is not for a merge. It shares no history with `main`.

| Directory | What it runs |
| --- | --- |
| `dispatch/` | An older Dispatch and the head's Dispatch on one PostgreSQL database, with the five migrations `20270101052001` to `20270101052005`. Seven cases and three controls. |
| `daemon-filter/` | The head's daemon, with rows of the old step `decisions` in its store, against the head's Dispatch. One case and one control. |
| `daemon-two-builds/` | An older daemon and a newer one on one store. It is from the time when the daemon's migration was in this pull request, and can serve the task `daemon-step`. |

Run on the build cluster, each with a commit that is on origin:

    ./run-dispatch.sh <commit> <name>
    ./run-daemon.sh daemon-filter <commit> <name>
    ./run-daemon.sh daemon-two-builds <commit> <name>

The log goes to `$OUT`, or to the current directory. Read a log of `dispatch/` with `python3 -I dispatch/table.py <log>`.

- `dispatch/cases.sh` last ran whole at `f4ae16b636704341f896794835b859e792ee59fd`. All seven cases passed and the controls failed as they should.
- `dispatch/cases-floor-v102.sh` ran at `b4296b2d794783998767776180981f49d06bbb2b`: three cases and one control, beside v102.0.0 and v106.0.1. To run it, put it in the place of `cases.sh`.
- In that run both cases beside v102.0.0 end with exit 1, for one log line: `dispatch: an index build failed` for `ci_merged_head_runs_pull_request`. Main's #22353 dropped the table of that index. To get exit 0, add the name to `ztExpectedIndexAlarm` in the test.
- `daemon-filter/` passed at `b4296b2d794783998767776180981f49d06bbb2b`, and its control failed as it should. Since #22054 the daemon sends its gates with `PATCH /api/v2/issues/{key}`. The test now records that request and the older `PUT`.
- `daemon-two-builds/` did not run at that commit.
- The file names end in `.txt` so that no Go tool reads them here. The scripts take the ending off.
- A case passes with exit 0 and a control with exit 1. So read why a control failed. The last line of a run is `SUMMARY bad=0`.
- Since #21879, only the project's daemon writes design gates. The test in `dispatch/` signs each such write as that daemon, to both builds.
- The rollback floor is v102.0.0, and was v91.0.0 when `cases.sh` was written. `cases.sh` still names v91.0.0, which may no longer run beside `main`: change it there before you run it. The newest release in the tested commit is found by the script.
- Older releases log `dispatch: an index build failed` for indexes that #20677 retires. The test lets those names pass.
- In `dispatch/`, `DISPATCH_RECIPIENTS_AT_COMMIT` is not set. Its default changed from off to on between v102.6.0 and `main` at `d9b6809d`.

The results, with their text and logs, are on INFRA-10507 in Dispatch.
