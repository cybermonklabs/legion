## Part D at `81925484`, its approved head

Judged against spec v54 and Verification v45.

- **Product:** `81925484899de66d16a62efc0644ca49889b5685` (#16935). The product with a hold on the record store is `a21bec7944e23b3b57a82a45167f4a55bc2cc113`: the same code and one patch that can stop the store at a named step.
- **Driver:** `3a764026ed91fe57385e23c5b275adf1131c7a27`. The rows that ran again used `2166e4f4da39e0617a553fec6eea7d4fc539eec8`.
- **Every row has its result, and none shows a fault of part D.** It is not a pass of a whole check: each check named by these rows also has runs that later parts deliver.
- **"Pod" in a row's name** means a Codex on the CI machine with a pod's session id. Only the replacement containers are real containers.

### Codex at `81925484`

[52780462610](https://github.com/cybermonklabs/legion/actions/runs/52780462610), the plain product: every row passes except the four in the table "Red at first". [52780515725](https://github.com/cybermonklabs/legion/actions/runs/52780515725), the product with the hold: every row passes except two in that table.

**Red at first**

| Row | Cause | Now |
| --- | --- | --- |
| `expiry/unread-losses` | The listener's `frontTold` takes the second loss as told. Part D does not change it | Red until the listener is repaired |
| `conformance/store-unavailable` | My matrix ran it on the product without the hold, and it refused to run | `outage/before-admission` makes the same test, and passes |
| `upgrade/torn-sent-upgrade`, `upgrade/torn-sent-return-and-back` | The rows waited for the old words of a warning | Pass: [52785916899](https://github.com/cybermonklabs/legion/actions/runs/52785916899) |
| `handled/codex-delayed-person` | Its real half passes. Its own control waited 35 s, and this head lets a queue run name its line for 40 s | Pass with its own control: [52785957716](https://github.com/cybermonklabs/legion/actions/runs/52785957716) |
| `handled/codex-first-row-only` | Codex wrote both rows before the row could stop it, so the run showed nothing | Pass: [52785957716](https://github.com/cybermonklabs/legion/actions/runs/52785957716) |

**The rows whose red at an earlier head is their control:**

| Row | Red at | Green at `81925484` |
| --- | --- | --- |
| `handled/worker-plugin-restart` | `a4de762f`, [52700554863](https://github.com/cybermonklabs/legion/actions/runs/52700554863) | yes |
| `upgrade/source-event-under-another-envelope`, `handled/worker-killed-before-the-add` | `a4de762f`, [52703797539](https://github.com/cybermonklabs/legion/actions/runs/52703797539) | yes |
| `upgrade/queue-history-unreadable-once` | `a4de762f`, [52707421382](https://github.com/cybermonklabs/legion/actions/runs/52707421382) | yes |
| `follows/resume-hook-cut` | `a4de762f`, [52709613702](https://github.com/cybermonklabs/legion/actions/runs/52709613702) | yes |
| `handled/new-thread-role-waiting` | `a4de762f`, [52698613097](https://github.com/cybermonklabs/legion/actions/runs/52698613097) | yes |
| `follows/resume-shared-topic`, `follows/resume-shared-topic-role` | `06306b86`, [52744902799](https://github.com/cybermonklabs/legion/actions/runs/52744902799) and [52747381171](https://github.com/cybermonklabs/legion/actions/runs/52747381171) | yes |

### Replacement containers at `81925484`

All five pass on their raw evidence. After each cut every message has one line and one record.

| Cut | Run |
| --- | --- |
| None: four messages wait while the container is replaced, and each shows once. A topic that the session does not follow never shows. The control without the volume is refused with "no rollout found" | [52780755526](https://github.com/cybermonklabs/legion/actions/runs/52780755526) |
| Before the line | [52781242626](https://github.com/cybermonklabs/legion/actions/runs/52781242626) |
| Between line and record | [52781911426](https://github.com/cybermonklabs/legion/actions/runs/52781911426) |
| Between record and answer | [52782304396](https://github.com/cybermonklabs/legion/actions/runs/52782304396) |
| After the answer | [52782566579](https://github.com/cybermonklabs/legion/actions/runs/52782566579) |

A side question that is cut before its line gets a record and no answer, and is not asked again. It was the same at `a4de762f`.

### Controls at `81925484`

Each control changes one rule in the product. Unless the table says otherwise, it is red with the sentence that was written down before its run.

[52782624537](https://github.com/cybermonklabs/legion/actions/runs/52782624537), 37 controls:

| Row | The broken rule | Sentence |
| --- | --- | --- |
| `handled/answer-waits` | notice-at-the-first-refusal | told of the waiting answer after |
| `handled/later-attempts` | retry-by-message-id | 2 rows for HOST-RECORDS-retry-under-its-own-key |
| `follows/new-session` | one-list-for-all-sessions | rows for HOST-RECORDS-one-event-to-two-sessions |
| `handled/answer-not-taken` | record-before-notice | whose message is recorded |
| `outage/records-damaged` | records-told-again | told exactly once that its records give no answer |
| `outage/records-damaged` | records-told-at-once | that its records give no answer |
| `handled/topic-message` | own-rows-before-the-start-not-read | A message showed 2 times |
| `lost-record/unseen-post` | no-adopted-follows | rows for HOST-RECORDS-never-shown |
| `handled/answer-waits` | sign-in-untold | not told of the waiting answer as often |
| `handled/kill-at-the-row` | own-rows-before-the-start-not-read | showed again |
| `handled/after-answer` | answer-before-record | answered before the completion was in the file |
| `handled/pod-restart-and-kills` | thread-is-the-session | Codex plugin registration for |
| `handled/pod-restart-and-kills` | current-thread-only | showed again in a new thread after a kill between its line and its record |
| `handled/pod-restart-and-kills` | own-rows-before-the-start-not-read | changed the rows of HOST-RECORDS-after-confirmRow |
| `handled/pod-new-thread` | new-thread-is-a-new-session | the session to show HOST-RECORDS-waiting-at-the-new-thread |
| `handled/pod-new-thread` | older-thread-keeps-the-mail | The thread that has the message did not show it once: HOST-RECORDS-waiting-at-the-new-thread |
| `handled/pod-thread-unloaded` | unload-is-not-seen | the session to show HOST-RECORDS-waiting-at-the-new-thread |
| `handled/pod-thread-deleted` | stops-at-a-deleted-thread | the session to show HOST-RECORDS-after-the-delete |
| `handled/pod-thread-archived` | archived-is-deleted | showed again though an archived thread shows it |
| `handled/pod-new-thread-queued` | taken-from-loaded | The thread that has the message did not show it once: HOST-RECORDS-in-the-older-threads-queue |
| `handled/pod-new-thread-interrupted` | interrupted-stays | the session to show HOST-RECORDS-in-the-interrupted-threads-queue |
| `handled/pod-thread-unloaded-queued` | unloaded-stays | the session to show HOST-RECORDS-in-the-unloaded-threads-queue |
| `handled/pod-thread-unloaded-queued` | older-end-unmarked | the session to show HOST-RECORDS-in-the-unloaded-threads-queue |
| `follows/fork-topics` | fork-copied | The fork showed its copied card again after its repeat |
| `handled/new-thread-role-held` | role-as-none | A message that Codex did not have at /new did not reach the new session that holds the role. `handled/new-thread-role-absent` passes beside it, as it must |
| `handled/new-thread-role-person` | role-as-none | did not reach the new session |
| `handled/dropped-hook` | no-note | The hook gave its message and left no "finished" note |
| `handled/pod-thread-archived-queued` | archived-queue-counts | Other words than I wrote down, the same fault: "A message that waited in the queue of a thread that a person archived was lost: the new thread does not show it" |
| `handled/pod-thread-deleted-queued` | deleted-queue-counts | The same, for a thread that a person deleted |

**The torn `sent` file:** its control in that run waited for old warning words and counts for nothing. [52786008535](https://github.com/cybermonklabs/legion/actions/runs/52786008535) replaces it: both upgrade rows are red with "A torn sent file prevented valid old history and pending mail from migrating".

**Seven controls stayed green.** At this head the rule that they broke does not decide those rows alone, so taking it out changed nothing. New ones replace them:

| Row | The rule that the new control breaks | Result |
| --- | --- | --- |
| `handled/new-thread-unloaded`, `handled/new-thread-interrupted`, `handled/new-thread-unloaded-queued`, `handled/new-thread-unloaded-shared` | A new thread outside a pod is a session of its own | Red as written, "the session to show HOST-RECORDS-…": [52786277410](https://github.com/cybermonklabs/legion/actions/runs/52786277410) |
| `handled/new-thread-role-moved-kill` | A message that Codex had at a kill, and that is nowhere now, is given again | Red as written, "did not show in the resumed new thread": [52788441973](https://github.com/cybermonklabs/legion/actions/runs/52788441973) |
| `handled/pod-thread-unloaded-own-process` | The end of an older thread is not the end of the current one | Red as written, "the session to show HOST-RECORDS-waiting-at-the-new-thread": [52788441973](https://github.com/cybermonklabs/legion/actions/runs/52788441973) |
| `handled/new-thread-role-absent` | A session without a role leaves the older session's mail alone | Red as written, "Without a role, a message of the older session showed before a person resumed it": [52789367888](https://github.com/cybermonklabs/legion/actions/runs/52789367888) |
| `handled/pod-thread-unreadable` | A thread's file that cannot be read stops the records | Red as written, "A message showed while the records gave no answer": [52791812497](https://github.com/cybermonklabs/legion/actions/runs/52791812497) |

- **What the first of these does not show:** it stops the new session's own mail, before the row looks at the older session's queue. That the three rows with a queue notice such mail in the wrong thread was shown at `a4de762f`, with the same rows: [52692755163](https://github.com/cybermonklabs/legion/actions/runs/52692755163). Outside a pod no single rule keeps that mail apart, since each thread has a mailbox of its own.
- **Two more controls of the unreadable file stayed green** ([52786277410](https://github.com/cybermonklabs/legion/actions/runs/52786277410), [52789367888](https://github.com/cybermonklabs/legion/actions/runs/52789367888)). Three places read that file, and each of them took out only some. The last one takes out the rule where all three read.
- **Three more controls that stayed green, [52786353223](https://github.com/cybermonklabs/legion/actions/runs/52786353223):** the same rule about a role on the three rows with a queue. It does not decide there, because Codex already has the message.

### Claude Code at `81925484`

It keeps no records of its own in part D, so only the first half of the four upgrades ran: what today's release leaves behind.

- **2.1.358:** complete, [52782759582](https://github.com/cybermonklabs/legion/actions/runs/52782759582).
- **2.1.311 and 2.1.355:** complete, [52785916899](https://github.com/cybermonklabs/legion/actions/runs/52785916899). A Legion worker has 2.1.355 since main moved its pin during this list, so part E's rows have to follow.

### What the rows at `81925484` cannot show

- **The first tool call after `/new`** is refused until the new session is ready, for up to a minute. It is the same on main: [52751982314](https://github.com/cybermonklabs/legion/actions/runs/52751982314).
- **No row drives these:** a fork that reads a copied hook context, items without a saved identity, `/new` while the old session's save hangs, a return to the older session before the move, a role that is not known at the take, the prompt hook's wait of 2 s, and a notice after a single refusal.
- **`c-receipt-time` and `c-take-back`** have no Codex run in part D.
