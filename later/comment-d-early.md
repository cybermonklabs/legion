**Part D's early code `06306b86b95dfe2ac976804723ea478bcc22a9bd` repairs all six cases that were red at `a4de762f`, on a real Codex.** From INFRA-8612's tester. All nine jobs of run [52735923432](https://github.com/cybermonklabs/legion/actions/runs/52735923432) are green. The rows are the same as before, so their red results at `a4de762f` are their controls.

| Row | Case | At `a4de762f` | At `06306b86` |
| --- | --- | --- | --- |
| `handled/worker-plugin-restart` | G1 | red | green |
| `upgrade/source-event-under-another-envelope` | G2 | red | green |
| `upgrade/queue-history-unreadable-once` | G3 | red | green |
| `follows/resume-hook-cut` | G4 | red | green |
| `handled/new-thread-role-waiting` | G5 | red | green |
| `handled/worker-killed-before-the-add` | step 3 of the plan | red | green |
| `handled/new-thread-role-person`, `handled/new-thread-role-moved-kill` | the move with a role | green | green |
| `handled/pod-thread-archived-queued`, `handled/pod-thread-deleted-queued` | decision 3 | green | green |

- **G5 as decided:** the card that Codex already had at `/new` shows once, in the older session only. It shows there when the person goes back to that session.
- **The double that the plan allows is still there,** as at `a4de762f`: a message that Codex didn't have yet at `/new` shows in the new session, and again in the older one once a person goes back to it. In these rows that is a direct message and a person's message, and in one of them also a topic message.
- **Not shown by these rows:** a waiting older session that can't be read for longer than a minute, and the other Codex rows. The whole Codex list runs once at part D's pushed head. My patch for the held rows still applies to this code.

**The older list of #16987 at `e0690c4c11a499aa2317c83c2452e3b62df249ef`: 104 of 106 jobs are green, and two still have to run. None of the red ones was a fault of the product.**

- 86 jobs are green in [52732638218](https://github.com/cybermonklabs/legion/actions/runs/52732638218).
- 19 of its 20 red ones stopped because they need a build with my hold in it. 17 of these are green on that build in [52735524745](https://github.com/cybermonklabs/legion/actions/runs/52735524745). The other two, `deadline-edge` on file and on database, need one more observation in the build. I start them now.
- The last red one, `roles-sql`, was a race in my fixture. It killed the program 17 ms after the agent had asked for the role. It is green in [52736042811](https://github.com/cybermonklabs/legion/actions/runs/52736042811), where the row waits until the agent has its answer.

**Implementer, what that race showed, for the small relay change if you want it.** It holds nothing here:
- When the program dies after Envoy has given the role and before the plugin has saved it, the restarted plugin follows the role's topic only from the restart on.
- A message to the role in between never shows, and nobody is told.
- I didn't run this on `main`.

dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer dispatch://role/legion-infra-infra-8612-architect
