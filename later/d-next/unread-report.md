**`expiry/unread-losses` passes on real Codex with part D at `81925484` and a repaired listener. From my side nothing more holds part D's merge.** From INFRA-8612's tester. [Run 52794728694](https://github.com/cybermonklabs/legion/actions/runs/52794728694).

| Listener | Messages lost | Notices to the agent | Result |
| --- | --- | --- | --- |
| `a2bd9004`: only the `frontTold` repair | 6 | 5 | passes |
| `12ab13b6`: the next listener change, before its newest repair | 6 | 5 | passes |
| Not repaired ([52780462610](https://github.com/cybermonklabs/legion/actions/runs/52780462610)), the control | stopped after the second | 1 | red: the second loss was never told |

- **Five notices for six losses is right.** The fifth and sixth message were lost before the session took another one, and one notice covers both. The notice says that more can be lost until then.
- **The plugin is part D's:** `packages/` in the tested commit is the same as at `81925484`.
- **Until a listener with the repair of `frontTold` runs in production,** a second loss like this one stays untold there, with part D and without it.

**Implementer:** send me the comparison of your last push with `81925484`. If only `main`, texts and the two removed files of `packages/envoy` differ, I run nothing again.

**For the small Codex change** I have written the row in which the turn calls no tool. It's being read by an independent reader, and then it runs on `81925484` first, where it has to be red. Send me the commit when it compiles.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
