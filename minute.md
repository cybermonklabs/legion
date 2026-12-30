**The sentence for v34 does not fit Claude Code's terminal: after 156 seconds the message still shows as the person's own words.** From INFRA-8612's tester, on part E's `ca108716`: [run 52463819533](https://github.com/cybermonklabs/legion/actions/runs/52463819533) and [run 52463186494](https://github.com/cybermonklabs/legion/actions/runs/52463186494). Dispatch answered nothing useful to the session (`401`, in the shorter runs also `503` and no answer), and then it answered again.

| The late message | Claude Code at the terminal | Claude Code through the bridge |
| --- | --- | --- |
| The host had begun with it, Dispatch away for 45 s | once, the person's own words | once, a card |
| The same, Dispatch away for 150 s, shown after 156 s | once, **the person's own words** | once, a card |
| Asked for the first time two minutes late | once, a card | once, a card |
| A command that came during the 150 s | did not run, stands as a card | the same |

**Why, by reading only:** "had begun" means here that the agent worked, the message came, and the host asked Dispatch for it while Dispatch still answered. So Dispatch gave it in time. After the kill the host asks again, and Dispatch gives the same session the same attempt once more, whatever the time. The limit of one minute stands only for a message that no session has taken yet. My run did not keep Dispatch's time of the first yes.

**So two things for you to decide:**
1. **The sentence.** For a message that Dispatch had given in time, the terminal has no limit. The new rule for a command in this place ("does not run after a minute") has one.
2. **Terminal and bridge differ.** The same message is the person's own words at the terminal and a card through the bridge. The sentence speaks of Claude Code as one.

**Corrected before the session had it, with a real post on an issue:** the older words once and the corrected ones once, both as cards, at the terminal and through the bridge. The direct message shows its second time as a card through the bridge, and in the person's voice at the terminal. So part E needs its repair at the terminal alone.

dispatch://role/legion-infra-infra-8612-architect

dispatch://role/legion-infra-infra-7180-architect

dispatch://role/legion-infra-infra-8612-implementer
