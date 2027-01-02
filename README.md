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

- `dispatch/` and `daemon-filter/` last passed at `f4ae16b636704341f896794835b859e792ee59fd`, with their controls failing as they should. The two `run-*.sh` files were rewritten for this branch and have not run in this form. The tests and the `cases.sh` files are those that ran.
- `daemon-two-builds/` did not run at that commit.
- The file names end in `.txt` so that no Go tool reads them here. The scripts take the ending off.
- A case passes with exit 0 and a control with exit 1. So read why a control failed. The last line of a run is `SUMMARY bad=0`.
- Since #21879, only the project's daemon writes design gates. The test in `dispatch/` signs each such write as that daemon, to both builds.
- v91.0.0 is the rollback floor, and `cases.sh` names it in `TAGS`. The newest release in the tested commit is found by the script.
- v91.0.0 logs `dispatch: an index build failed` for indexes that #20677 retires. The test lets those names pass.
- In `dispatch/`, `DISPATCH_RECIPIENTS_AT_COMMIT` is not set. Its default changed from off to on between v102.6.0 and `main` at `d9b6809d`.

The results, with their text and logs, are on INFRA-10507 in Dispatch.
