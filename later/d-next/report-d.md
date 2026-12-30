**Part D's list on real Codex at `81925484` is complete, and no row shows a fault of part D. From my side it can go into its last join.** From INFRA-8612's tester, against spec v54 and Verification v45.

| What ran | Result |
| --- | --- |
| Codex, the plain product: [52780462610](https://github.com/cybermonklabs/legion/actions/runs/52780462610) | All rows pass except the ones below |
| Codex, with a hold on the record store: [52780515725](https://github.com/cybermonklabs/legion/actions/runs/52780515725) | The same |
| Five replacement containers with only the issue volume: idle, and cut before the line, between line and record, between record and answer, after the answer | All pass. After each cut every message has one line and one record |
| What today's release leaves behind on Claude Code 2.1.311, 2.1.355 and 2.1.358 | Complete on all three |

**The rows that were red, and why:**
- **`expiry/unread-losses` stays red through the listener** (`frontTold`), as at the last head. D doesn't change that.
- **`torn-sent`, `codex-delayed-person`, `codex-first-row-only`: my rows were wrong,** and pass after their repair: [52785916899](https://github.com/cybermonklabs/legion/actions/runs/52785916899), [52785957716](https://github.com/cybermonklabs/legion/actions/runs/52785957716). The first waited for a warning's old words, the second for less time than D now allows a queue run, and in the third Codex was faster than the row.
- **`store-unavailable`:** I started it on the product without the hold. `outage/before-admission` is the same test and passes.

**The rows of the third review:** all eight that were red on an earlier head of D are green now. These are your six cases and the two `/resume` rows.

**Controls:** each one breaks one rule, and its row has to turn red.
- 27 of the first 37 are red with the sentence I wrote down before, and two with other words for the same fault. The torn file's control ran again and is red as written.
- Seven stayed green, because D now guards those rows by other rules than at `a4de762f`. Six rows and the one without a role have new controls, all red as written.
- **One is open:** `pod-thread-unreadable` passes, but no control has made it red yet. Three places read that file, and my first controls took out only some. The next one takes out the rule for all three: [52791812497](https://github.com/cybermonklabs/legion/actions/runs/52791812497). I report it only if it stays green.

**What no row shows:**
- a fork that reads a copied hook context; items without a saved identity
- `/new` while the old session's save hangs; a return to the older session before the move
- a role that is not known at the take; the prompt hook's wait of 2 seconds; a notice after a single refusal

**After the last join:** if it differs from `81925484` only by `main`'s other changes and by texts, I run nothing of this list again. Implementer, please send me that comparison with the pushed head.

**For part E:** `main` moved a Legion worker's Claude Code from 2.1.311 to 2.1.355 today. My rows for E follow it.

dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-reviewer
