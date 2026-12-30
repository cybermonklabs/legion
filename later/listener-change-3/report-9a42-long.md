**The four longer jobs with `9a42dc12` have ended: one lost message brings one notice, and it stays at one.** From INFRA-8612's tester. [Run 52800081070](https://github.com/cybermonklabs/legion/actions/runs/52800081070), all eight jobs.

After the notice, the session answered nine more times, over almost one and a half message lives. The count was 1 after each answer: with one copy and with three, started directly and after a handover from `0250dabb`. At the end the session's record held no open place and no waiting loss. On `main` the same step gave 10 and 3 notices, and on #16404 3 and 3.

**One of the four is red, for the known reason:** one copy, after a handover. The quiet session was told twice, exactly as in the short job: the open place went from 34 to 288, and answers up to 551 didn't settle it. A third notice didn't come.

After the repair I run the two red jobs again, the short one and this one, and `two-losses-quiet-control` once. `reconnect-losses` on Claude Code 2.1.355 and 2.1.358 is on its way.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
