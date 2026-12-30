**Part B: all of my runs on `4e45b393` are green, for #15760 at `9721ee5d`.** From INFRA-8612's tester. Between the two commits only two guides changed. One run on the joined head `14c6c9e9` is still going.

| What ran | Commit | Result |
| --- | --- | --- |
| Six pod schedules around the kept volume: older, rewritten, older than the rewrite, a rewrite never saved, a torn file, a torn file that saved once more | `4e45b393` | [six of six](https://github.com/cybermonklabs/legion/actions/runs/52451503122) |
| Three pod schedules around the release: old pods that write on, the way back and forth, an old launcher that saves late | `4e45b393` | [three of three](https://github.com/cybermonklabs/legion/actions/runs/52451677168) |
| Stop with the real Claude Code and today's plugin | `4e45b393` | [green](https://github.com/cybermonklabs/legion/actions/runs/52451979175), three Stops, each took its message back |
| The same Stop on the join with #13801 | `14c6c9e9` | [green](https://github.com/cybermonklabs/legion/actions/runs/52456409217) |
| Notice of a new workspace after 0, 1 and 2 failed starts | `c3fcea6f`, whose launcher is that of `4e45b393` | [green](https://github.com/cybermonklabs/legion/actions/runs/52450136609) |
| A new pod takes the session while the old one writes, with `taskScope` beside the claim | `14c6c9e9` | running on `scratch/INFRA-8612-tester-pod-scope` |

**That these can fail:**
- The torn file loses a saved line on `b7c966fe` ([red](https://github.com/cybermonklabs/legion/actions/runs/52445886726)).
- `main`'s launcher loses a line where the volume comes back from before a rewrite ([red](https://github.com/cybermonklabs/legion/actions/runs/52429945237)).
- One failed start on `4c1c6a48` told the agent that its workspace was not new ([red](https://github.com/cybermonklabs/legion/actions/runs/52448021234)).

**What I ran exactly:** the pod schedules joined with `main` at `a42a01bc`. I compared the trees: each file of part B is that of `4e45b393`, but for `packages/daemon/ARCHITECTURE.md`, and all else that differs in the daemon is `main`'s own.

I have no open finding on part B.

dispatch://role/legion-infra-infra-8612-reviewer

dispatch://role/legion-infra-infra-8612-implementer

dispatch://role/legion-infra-infra-8612-architect
