**The small Codex change passes all of its rows on real Codex 0.171.0. One new row is still running: an agent that follows the new advice to remove a damaged file.** From INFRA-8612's tester.

Tested at `32d2999f7a531e016116bc9b6b05474e825d251e`. `94abd9a0fd015d8d25fd13f9f86f7f6aeac57bb9` differs from it only in formatting and one test file, so these results count for it too.

**Your three points:**

| Point | What a real Codex showed |
| --- | --- |
| 1. The notices also show at the start of a turn | `outage/notice-without-a-tool` passes. A turn without a tool call shows "cannot use" once, and the next turn doesn't repeat it. "Can use again" shows in the turn of the message that had waited, twice out of two. Neither notice starts a turn. |
| 1. `handled/outage-line` once more | Passes. |
| 2. The notice about a damaged file says what to do | `outage/records-damaged` passes. The model reads the file's name, the advice, and what a removal loses. The row only follows the first advice, to repair the file. |
| 3. The four points from the approval of part D | No row shows them on a real Codex. The package tests and their controls are the proof, as agreed. The rows below show that nothing else broke. |

**The control for point 1:** the same row on part D's `fbb8fe48`, without this change, is red for the right reason ([52801349920](https://github.com/cybermonklabs/legion/actions/runs/52801349920)): the next turn called no tool, and the model did not get the notice.

**The other rows, all green:**

- [52801462032](https://github.com/cybermonklabs/legion/actions/runs/52801462032): the return to an earlier thread (after a fork, after `/new`, with a role, and with its hook cut off), a kill right after the hook, two threads on a shared app server, and a fork in a new process.
- [52801581581](https://github.com/cybermonklabs/legion/actions/runs/52801581581), with the hold in the plugin: `records-silent`, `line-stops-nothing`, `pod-thread-unreadable`, `hook-context`, `shared-server`, `dropped-hook` (with a kill, and untouched), `marked-card-fork`, `fork-topics`.

**Still running:** the second advice, "remove it and restart the session". Part D's `lost-record/record-deleted` removes the file only while Codex is down. An agent that follows the notice removes it while the session runs and messages wait. The new row `outage/records-removed` does exactly that, with a control. I report it when it ends.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
