## The small Codex change #17519 at `94abd9a0`

Real Codex 0.171.0. The runs used `32d2999f7a531e016116bc9b6b05474e825d251e`. The pull request's head `94abd9a0fd015d8d25fd13f9f86f7f6aeac57bb9` differs from it only in formatting and one test file, so the results count for it.

| Row | Result | Run |
| --- | --- | --- |
| `outage/notice-without-a-tool` (new) | green: a turn without a tool call shows "cannot use" once, the next turn doesn't repeat it, and "can use again" shows in the turn of the message that had waited, twice out of two | [52801462032](https://github.com/cybermonklabs/legion/actions/runs/52801462032) |
| The same row on part D's `fbb8fe48`, the control | red as intended: "The next turn called no tool, and the model did not get the notice once that the records do not answer" | [52801349920](https://github.com/cybermonklabs/legion/actions/runs/52801349920) |
| `handled/outage-line`, `outage/records-damaged`, `follows/loaded-fork-resume`, `follows/loaded-new-resume`, `follows/resume-hook-cut`, `handled/loaded-role-resume`, a kill after the hook, `follows/fork-topics` in a new process, an unloaded thread on a shared app server (after `/new`, and in a pod) | green | [52801462032](https://github.com/cybermonklabs/legion/actions/runs/52801462032) |
| With the hold in the plugin: `outage/records-silent`, `outage/line-stops-nothing`, `handled/pod-thread-unreadable`, `handled/hook-context`, `handled/shared-server`, `handled/dropped-hook` (with a kill, and with the hook untouched), `lost-record/marked-card-fork`, `follows/fork-topics` | green | [52801581581](https://github.com/cybermonklabs/legion/actions/runs/52801581581) |

- **Only package tests show** that no message waits until a shared app server ends, that the fork's minute starts at the right time, and that a source header with a bad `history_base` doesn't wait out the minute.
- **No result yet:** `outage/records-removed`, in which the agent removes the damaged file while the session runs, and restarts the session.
