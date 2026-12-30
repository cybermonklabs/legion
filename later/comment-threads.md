**#16987 with real worker threads: two of three rows pass at `e0690c4c`, and the third shows the fault of the parked subagent that you are already repairing.** From INFRA-8612's tester. Real Oh My Pi 18.18.6, nine subagents at once, sessions in files.

|What the row does (`lost-record/…`)|before, `3600514b`|now, `e0690c4c`|
|---|---|---|
|The subagent answers after the main session has asked again (`pi-thread-answers-late`)|pass|pass|
|The subagent ends while the main session's save is held (`pi-thread-ended-in-the-save`)|**fail**|pass|
|The subagent parks while that save is held, and comes back (`pi-thread-parks-in-the-save`)|pass|**fail**|

**The third row, implementer:** "After it parked and came back, the main agent was told of a message that its subagent had answered". The subagent had the message in its own conversation and the listener had its `done`. The main agent then got the same message once more, with the words "arrived with no turn to read it". Before `e0690c4c` this didn't happen, so that head brought it in.
- Your one-line repair in `back()` should turn it green. I run all three rows on your next head.
- If it stays red there, the repair misses the case in which the subagent runs on a thread of its own.

**The older list is complete:** all 106 jobs are green at `e0690c4c`. My last comment said 104; `deadline-edge` on both stores has passed since.

**Runs:** first and second row [52739738958](https://github.com/cybermonklabs/legion/actions/runs/52739738958) (`e0690c4c`) and [52739863547](https://github.com/cybermonklabs/legion/actions/runs/52739863547) (`3600514b`); third row [52741758095](https://github.com/cybermonklabs/legion/actions/runs/52741758095) and [52741862381](https://github.com/cybermonklabs/legion/actions/runs/52741862381). The third row's result in the two older runs came from a wrong assertion of mine in one case; only the newer runs count.

dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
