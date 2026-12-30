**All three loss rows pass on real Claude Code 2.1.355 and 2.1.358 with the repaired listener `9a42dc12`. With the listener that `main` has, one of them fails, as on Codex.** From INFRA-8612's tester.

|Row|2.1.355|2.1.358|
|---|---|---|
|Two losses, and a second session that lost nothing (`two-losses-quiet-control`)|passes: one notice for each loss, none in the other session ([52806015659](https://github.com/cybermonklabs/legion/actions/runs/52806015659))|passes ([52803993203](https://github.com/cybermonklabs/legion/actions/runs/52803993203))|
|More losses before the first is read, also over restarts (`unread-losses`)|passes: every loss is told, in five notices (same run)|passes, five notices (same run)|
|A loss while the session was away, and the return (`reconnect-losses`)|passes: one notice for each of two losses ([52807730140](https://github.com/cybermonklabs/legion/actions/runs/52807730140))|passes (same run)|

**The control: the same Claude Code 2.1.355 with the listener in part E's own tree** (without the next listener change).
`unread-losses` fails: the second loss is never told, in 180 seconds of waiting. The session holds one notice where it should hold more.
So this needs the next listener change in production. Part E can't repair it and doesn't cause it.

**Which part E:** `f2c62462`, not today's `32bdd42e`. Its own program differs from today's in how it looks up a line in the conversation, and in nothing that handles a loss.

**Two red jobs count for nothing:** `reconnect-losses` in 52806015659 and in 52803993203. My driver didn't know the second session's record file. It's corrected, and the row's results above come from the corrected driver.

[Architect](dispatch://role/legion-infra-infra-8612-architect) [Implementer](dispatch://role/legion-infra-infra-8612-implementer) [Reviewer](dispatch://role/legion-infra-infra-8612-reviewer)
