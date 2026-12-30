# Part D: what I run at its head `a4de762f`

Written against spec v52 and Verification v45. It is not a pass of a whole check: each check named here also has runs that later parts deliver.

- **State on 30 December:** the review of this head asks for changes, so it does not merge as it is. [The architect's plan](dispatch://INFRA-8612/comment/e7c4ea20-c1a8-431f-8f37-69a56ae32798) leads to the next head.
- **Results:** each row in the tables "First", "Then" and "Claude Code" has run. Red are `expiry/unread-losses`, by a fault of the listener that part D does not change, and the `/clear` row on Claude Code, by a fault that main has too. The runs, the controls and what they cannot show are in [the evidence, "Part D at `a4de762f`"](dispatch://INFRA-8612/artifact/tester-runs-md).
- **Product:** `a4de762f7048e7dbe75f596426b2956a81f5b22b` (#16935), on part C's `d8a888da`.
- **Product with a hold on the record store:** `b7f270fa06ef507e443e24704b68a6e5399b035b`. It is the product and one patch, which can stop the store at a named step. Rows that kill a host at such a step need it.
- **Driver:** `30cb831d0a8f316223c2942ec2ea4e527e7540fa` for the first two batches and the containers, and `dfdfda0decbea4421404a695a700f27ecad0b7eb` for all others. The second one repairs four hook rows, which were red through their own fault.
- **No earlier result counts for this head.** Codex's delivery code changed after the last tested head, `69d9ef35`.
- **"Pod" here means a Codex on the CI machine with a pod's session id.** Only the replacement containers are real containers, and no Codex row runs in a cluster.

## First: the rows whose repair is new

They ran first, because a fault of the product here changes the head.

| Row | Check | Why it is first |
| --- | --- | --- |
| Role mail through `/new`, with and without a role; role mail through `/resume` | `c-handled`, `c-follows` | Both showed a message twice before |
| `/resume` to a loaded thread, twice | `c-follows` | Mail stayed away from the resumed thread before |
| Fork in the same process, with a copied card; fork killed before its registration; fork in a new process | `c-follows`, `c-lost-record` | New record rules for forks |
| A lost hook, in ordinary mode and in code mode, each with Escape, a kill and its control | `c-handled` | New rule for when a take counts |
| Code mode: first output, end of the turn, Escape | `c-handled` | The same rule |
| Effect before record, record before answer, queued before the next message | `c-handled` | New order of the queue |
| Interrupted turns, in and outside a pod, also with a `/new` after them; a turn that is cut off; messages with equal ids | `c-handled`, `c-origin` | New rule for a queued input |

## Then: the other Codex rows

| Rows | Check |
| --- | --- |
| Kills before the effect, between line and record (`handled/kill-at-the-row`) and after the answer; later attempts; more than 20,000 records; restored NATS store, for one message and for a person's with a topic's; topic message; side question; an answer that waits or is refused; Codex's queue refuses; delayed person; first row only; going back; long message in a file; shared server; own endpoint; hook text; burst | `c-handled` |
| New and unloaded threads, in and outside a pod, with and without queued mail, also in a shared app server. Deleted and archived threads, in a pod only and without queued mail. Kills in a pod with a restart | `c-handled` |
| Corrected words; a Retry with its own key and in the other mode; late mail while Dispatch is away | `c-handled` |
| Replacement containers that get only the issue volume: idle, and deleted before the line, between line and record, between record and answer, and right after the answer | `c-handled`, `c-lost-record`, `c-follows` |
| Deleted record file; a quoted native line; a post that waited; a fork of a marked card | `c-lost-record` |
| From today's release to this build, and from there back to today's release and to this build again, both also with a torn `sent` file; killed at the take and after the hook; a Retry in the other mode after the upgrade; a second attempt after 72 hours; a replaced replay file | `c-lost-record`, `c-handled` |
| Restart with waiting mail, new session, role message; a lost role with unseen lane mail | `c-follows` |
| A session's message with the ids of a later Dispatch event | `c-origin` |
| Two losses, losses at a reconnect, unread losses (**red**) | `c-gaps`, the expired message |

## Claude Code

It keeps no records of its own in part D, so these rows only show that it still does what main does.

| Rows | Versions | Result |
| --- | --- | --- |
| The first half of the four upgrades: what today's release leaves behind | 2.1.311, 2.1.358 | Complete |
| Fork in the same process, killed before its registration, and in a new process | 2.1.311, 2.1.358 | Pass |
| `/clear` after a fork, with the same row on main as its control | 2.1.311, 2.1.358 | Its part for D passes, then red |
| Early and late Stop | 2.1.311 | Pass |
| Main's own eleven Claude Code suites, as they stand on main `1f0680d3`, on D's code | no real Claude Code | 112 tests, 0 failed |

The `/clear` row goes on to a fault that main has too: a session that comes back after a fork loses posts that the fork showed. [Its repair belongs to part E](dispatch://INFRA-8612/comment/5bb49c88-ec6e-4ed0-9112-00930cd66a61), so a red at that step does not hold D.

## Added after the third review

[The review of `a4de762f`](https://github.com/cybermonklabs/legion/pull/16935#pullrequestreview-6556321728) found five cases that no row above drives. The plan names one more, and one combination was missing from the tables above. "Case" is the review's number. All of these rows have run, and each case of the review is red on a real Codex.

| Row | Case | Result at `a4de762f` | Run |
| --- | --- | --- | --- |
| `handled/worker-plugin-restart`: Codex as a Legion worker, a card waits in Codex's queue, a kill, the same card again | 1 | red | [52700554863](https://github.com/cybermonklabs/legion/actions/runs/52700554863) |
| `upgrade/source-event-under-another-envelope`: a GitHub and a Slack event that today's release showed, again in another envelope | 2 | red | [52703797539](https://github.com/cybermonklabs/legion/actions/runs/52703797539) |
| `upgrade/queue-history-unreadable-once`: a queued message of today's release, its history unreadable at the first start only | 3 | red | [52707421382](https://github.com/cybermonklabs/legion/actions/runs/52707421382) |
| `follows/resume-hook-cut`: the prompt hook ends between its two writes | 4 | red | [52709613702](https://github.com/cybermonklabs/legion/actions/runs/52709613702) |
| `handled/new-thread-role-waiting`: with a role, mail waits in Codex and in the plugin at `/new`. A card that Codex had for the older session must show there only | 5 | red | [52698613097](https://github.com/cybermonklabs/legion/actions/runs/52698613097) |
| `handled/worker-killed-before-the-add`: a person's message to a Legion worker, killed before the plugin adds it to Codex | step 3 of the plan | red | [52703797539](https://github.com/cybermonklabs/legion/actions/runs/52703797539) |
| `handled/new-thread-role-person`, `handled/new-thread-role-moved-kill`: a person's, a direct and a topic message through `/new` with a role; the same with a kill during the move | none | green | [52698613097](https://github.com/cybermonklabs/legion/actions/runs/52698613097) |
| `handled/pod-thread-archived-queued`, `handled/pod-thread-deleted-queued`: an archived and a deleted thread in a pod with mail still in its queue | decision 3 of the plan | green | [52703797539](https://github.com/cybermonklabs/legion/actions/runs/52703797539) |

A topic message that the plugin moved at `/new` can show again once a person goes back to the older session. The plan allows it, so the three `/new` rows note it and do not judge it.

## Not run at this head

- **Rows in which the records do not answer:** `outage/*`, `handled/outage-line`, `conformance/read-failure`, `conformance/store-unavailable`, `handled/pod-thread-unreadable`, and a fork whose own file refuses its first save. D's next head changes them.
- **`conformance/effect-before-record`:** the same kill as `handled/effect-before-record`, which ran.
- **`event-restore/database-restore` and `upgrade/early-return*`:** they test Dispatch and the listener, and D changes neither. The first one runs at the next head.
- **`c-receipt-time`:** the check names Oh My Pi and Claude Code, not Codex.
- **`c-take-back`:** its Stop runs are for "each host that has a Stop", and Codex has none in part D.

## At the next head

The plan moves every Codex message through one new module. So the whole Codex list runs once more at that head, with the rows added above and those that waited for it. On Claude Code only the upgrade rows run again.
