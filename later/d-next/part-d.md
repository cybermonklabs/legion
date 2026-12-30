## Part D at `81925484`

Judged against spec v54 and Verification v45.

- **Product:** `81925484899de66d16a62efc0644ca49889b5685` (#16935). The product with a hold on the record store is `a21bec7944e23b3b57a82a45167f4a55bc2cc113`: the same code and one patch that can stop the store at a named step.
- **Driver:** `3a764026ed91fe57385e23c5b275adf1131c7a27`. The rows that ran again used `2166e4f4da39e0617a553fec6eea7d4fc539eec8`.
- **This is not a pass of a whole check.** Each check named by these rows also has runs that later parts deliver.
- **"Pod" in a row's name** means a Codex on the CI machine with a pod's session id. Only the replacement containers are real containers.

### Codex, real packed hosts

[52780462610](https://github.com/cybermonklabs/legion/actions/runs/52780462610), the plain product: every row passes except the four in the table "Red at first". [52780515725](https://github.com/cybermonklabs/legion/actions/runs/52780515725), the product with the hold: every row passes except two in that table.

**Red at first**

| Row | Cause | Now |
| --- | --- | --- |
| `expiry/unread-losses` | The listener's `frontTold` takes the second loss as told. Part D does not change it | Red until the listener is repaired |
| `conformance/store-unavailable` | My matrix ran it on the product without the hold, and it refused to run | `outage/before-admission` makes the same test, and passes |
| `upgrade/torn-sent-upgrade`, `upgrade/torn-sent-return-and-back` | The rows waited for the old words of a warning | @@TORN@@ |
| `handled/codex-delayed-person` | Its real half passes. Its own control waited 35 s, and this head lets a queue run name its line for 40 s | @@DELAYED@@ |
| `handled/codex-first-row-only` | Codex wrote both rows before the row could stop it, so the run showed nothing | @@FIRSTROW@@ |

**The rows whose red at an earlier head is their control:**

| Row | Red at | Green at `81925484` |
| --- | --- | --- |
| `handled/worker-plugin-restart` | `a4de762f`, [52700554863](https://github.com/cybermonklabs/legion/actions/runs/52700554863) | yes |
| `upgrade/source-event-under-another-envelope`, `handled/worker-killed-before-the-add` | `a4de762f`, [52703797539](https://github.com/cybermonklabs/legion/actions/runs/52703797539) | yes |
| `upgrade/queue-history-unreadable-once` | `a4de762f`, [52707421382](https://github.com/cybermonklabs/legion/actions/runs/52707421382) | yes |
| `follows/resume-hook-cut` | `a4de762f`, [52709613702](https://github.com/cybermonklabs/legion/actions/runs/52709613702) | yes |
| `handled/new-thread-role-waiting` | `a4de762f`, [52698613097](https://github.com/cybermonklabs/legion/actions/runs/52698613097) | yes |
| `follows/resume-shared-topic`, `follows/resume-shared-topic-role` | `06306b86`, [52744902799](https://github.com/cybermonklabs/legion/actions/runs/52744902799) and [52747381171](https://github.com/cybermonklabs/legion/actions/runs/52747381171) | yes |

### Codex in a replacement container that got only the issue volume

All five pass on their raw evidence. After each cut every message has one line and one record.

| Cut | Run |
| --- | --- |
| None: four messages wait while the container is replaced, and each shows once. A topic that the session does not follow never shows. The control without the volume is refused with "no rollout found" | [52780755526](https://github.com/cybermonklabs/legion/actions/runs/52780755526) |
| Before the line | [52781242626](https://github.com/cybermonklabs/legion/actions/runs/52781242626) |
| Between line and record | [52781911426](https://github.com/cybermonklabs/legion/actions/runs/52781911426) |
| Between record and answer | [52782304396](https://github.com/cybermonklabs/legion/actions/runs/52782304396) |
| After the answer | [52782566579](https://github.com/cybermonklabs/legion/actions/runs/52782566579) |

A side question that is cut before its line gets a record and no answer, and is not asked again. It was the same at `a4de762f`.

### Controls of the Codex rows

@@CONTROLS@@

### Claude Code

It keeps no records of its own in part D, so only the first half of the four upgrades ran: what today's release leaves behind.

- **2.1.358:** complete, [52782759582](https://github.com/cybermonklabs/legion/actions/runs/52782759582).
- **2.1.311 and 2.1.355, the version a Legion worker now has:** @@CLAUDE@@

### What these rows cannot show

- **The first tool call after `/new`** is refused until the new session is ready, for up to a minute. It is the same on main: [52751982314](https://github.com/cybermonklabs/legion/actions/runs/52751982314).
- **No row drives these:** a fork that reads a copied hook context, items without a saved identity, `/new` while the old session's save hangs, a return to the older session before the move, a role that is not known at the take, the prompt hook's wait of 2 s, and a notice after a single refusal.
- **`c-receipt-time` and `c-take-back`** have no Codex run in part D.
