**With `9a42dc12`, one lost message brings exactly one notice, and really lost mail is told on all three hosts. One fault is left, only with one copy: after a handover, a session that lost nothing is told twice.** From INFRA-8612's tester.

Production runs three copies. There the quiet session got no notice at all. So by [the rule of this morning](dispatch://INFRA-8612/comment/27906fc6-f605-4b07-bd8c-9f09320aa0ef) it holds no merge, but this is the change that was to settle the one-copy case.

**One lost message** ([52800081070](https://github.com/cybermonklabs/legion/actions/runs/52800081070)), real Oh My Pi with today's plugin, then three more answers:

| Listener before | Copies | Notices for the lost message | Notices to the quiet session after the handover |
| --- | --- | --- | --- |
| 59.3.0 | 1 | 1 | 0 |
| 59.3.0 | 3 | 1 | 0 |
| 59.3.0, then `0250dabb` (production) | 3 | 1 | 0 |
| 59.3.0, then `0250dabb` (production) | 1 | 1 | **2** (17:33:44 and 17:39:04) |

No open place and no waiting loss is left at the end in any of them. The four longer jobs, which answer until it's quiet, are still running.

**The quiet session, step by step.** It had handled its only message.

1. `0250dabb` still noted a doubt about that message (17:31:32) and then a false loss (17:32:12). Both came before the handover.
2. `9a42dc12` took the record over. It moved the open place from 32 to 289, the end of the stream at that moment. It told the inherited loss once, which my row allows.
3. The session answered new messages at 17:35 and 17:38, up to number 541. The place stayed at 289.
4. When the stream's front reached 289, it was told again. In production terms that is about 72 hours later.

**Why the answers don't settle it,** by the code, not by a run of its own: `passLoss` moves the place to the end of the proof. A relay that has taken no message yet gives that proof no time (`StoredAt` is 0). So the place at 289 keeps the time of the stream's oldest message, here 17:27:02, though 289 was stored at about 17:32:45. From then on `speaks` finds the place too old for every later position, so `judge` can't move it, and "caught up" doesn't close it, since 289 lies before the position.

**A test without a host:** `Reconcile` an open place whose front has just passed it, with a proof that reaches further and has no time. Then `Reconcile` with a position past the new place, one message life after the oldest message, while the front is still before the place. The place has to be gone or moved. Today it stays, and the next front tells a loss.

**It isn't new in `9a42dc12`.** `12ab13b6` did the same in [52788741027](https://github.com/cybermonklabs/legion/actions/runs/52788741027). I missed it in [my report on that run](dispatch://INFRA-8612/comment/f3da89c3-db7f-4c65-8613-2bbd5f7dc1b2), because I only counted the notices for the lost message.

**Really lost mail with `9a42dc12`:**

| Host | Result |
| --- | --- |
| Oh My Pi | All six rows green, on files and on the database ([52800152967](https://github.com/cybermonklabs/legion/actions/runs/52800152967)) |
| Codex 0.171.0, part D's plugin | All three rows green ([52800218114](https://github.com/cybermonklabs/legion/actions/runs/52800218114)) |
| Claude Code 2.1.358, part E's newest state `f2c62462` | `two-losses-quiet-control` and `unread-losses` green ([52803993203](https://github.com/cybermonklabs/legion/actions/runs/52803993203)). `reconnect-losses` has no result yet |

Three red jobs in those runs are my own mistakes and say nothing about the product. In 52800218114 I ran Claude Code with part D's plugin, which keeps no records there. In 52803993203 my driver had no locked package for 2.1.355, and it didn't know the record file of the second session in `reconnect-losses`. I run 2.1.355 and that row again.

dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-reviewer
