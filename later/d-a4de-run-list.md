# Part D: what I run at its head `a4de762f`

Written against spec v52 and Verification v45. It is not a pass of a whole check: each check named here also has runs that later parts deliver.

- **Product:** `a4de762f7048e7dbe75f596426b2956a81f5b22b` (#16935), on part C's `d8a888da`.
- **Product with a hold on the record store:** `b7f270fa06ef507e443e24704b68a6e5399b035b`. It is the product and one patch, which can stop the store at a named step. Rows that kill a host at such a step need it.
- **Driver:** `30cb831d0a8f316223c2942ec2ea4e527e7540fa` for the first two batches and the containers, and `dfdfda0decbea4421404a695a700f27ecad0b7eb` for all others. The second one repairs four hook rows: they looked for a hook's note after the plugin had rightly deleted it. Each job checks the driver's types and its row names before a host starts.
- **Nothing carries.** Codex's delivery code changed after the last tested head `69d9ef35`, so every Codex row runs.

## First: the rows whose repair is new

A red here makes the other rows useless, since the head then changes.

| Row | Check | Why it is first |
| --- | --- | --- |
| Role mail through `/new`, with and without a role; role mail through `/resume` | `c-handled`, `c-follows` | Both showed a message twice before |
| `/resume` to a loaded thread, twice | `c-follows` | Mail stayed away from the resumed thread before |
| Fork in the same process, with a copied card; fork killed before its registration; fork in a new process | `c-follows`, `c-lost-record` | New record rules for forks |
| A lost hook, in ordinary mode and in code mode, each with Escape, a kill and its control | `c-handled` | New rule for when a take counts |
| Code mode: first output, end of the turn, Escape | `c-handled` | The same rule |
| Effect before record, record before answer, queued before the next message | `c-handled` | New order of the queue |
| Interrupted turns, in and outside a pod; a turn that is cut off; messages with equal ids | `c-handled`, `c-origin` | New rule for a queued input |

## Then: the other Codex rows

| Rows | Check |
| --- | --- |
| Kills before the effect and after the answer; later attempts; more than 20,000 records; restored NATS store, for one message and for a person's with a topic's; topic message; side question; an answer that waits or is refused; Codex's queue refuses; delayed person; first row only; going back; long message in a file; shared server; own endpoint; hook text; burst | `c-handled` |
| New, unloaded, deleted and archived threads, in and outside a pod, with and without queued mail; kills in a pod with a restart | `c-handled` |
| Corrected words; a Retry with its own key and in the other mode; late mail while Dispatch is away | `c-handled` |
| Replacement containers that get only the issue volume: idle, and deleted before the line, between line and record, between record and answer, and right after the answer | `c-handled`, `c-lost-record`, `c-follows` |
| Deleted record file; a quoted native line; a post that waited; a fork of a marked card | `c-lost-record` |
| Today's release and back in both orders, also with a torn `sent` file; killed at the take and after the hook; a second attempt after 72 hours; a replaced replay file | `c-lost-record`, `c-handled` |
| Restart with waiting mail, new session, role message; a lost role with unseen lane mail | `c-follows` |
| A session's message with the ids of a later Dispatch event | `c-origin` |
| Two losses, losses at a reconnect, unread losses | `c-gaps`, the expired message |

## Claude Code

It keeps no records of its own in part D, so these rows only show that it still does what main does.

| Rows | Versions |
| --- | --- |
| The first half of the four upgrades | 2.1.311, 2.1.358 |
| Fork in the same process, killed before its registration, and in a new process | 2.1.311, 2.1.358 |
| `/clear` after a fork, with the same row on main as its control | 2.1.311, 2.1.358 |
| Early and late Stop | 2.1.311 |
| Main's own eleven Claude Code suites, as they stand on main `1f0680d3`, on D's code | none |

The `/clear` row goes on to a fault that main has too: a session that comes back after a fork loses posts that the fork showed. [Its repair belongs to part E](dispatch://INFRA-8612/comment/5bb49c88-ec6e-4ed0-9112-00930cd66a61), so a red at that step does not hold D.

## Added after the third review

The review of `a4de762f` found five cases that no row above drives. These rows drive them on a real Codex. They must be red at `a4de762f`, and they run again at the repaired head.

| Row | Case |
| --- | --- |
| `handled/worker-plugin-restart`: Codex as a Legion worker, a card waits in Codex's queue, a restart, the same card again | 1 |
| `upgrade/source-event-under-another-envelope`: a GitHub and a Slack event that today's release showed, again in another envelope | 2 |
| `upgrade/queue-history-unreadable-once`: a queued message of today's release, its history unreadable at the first start only | 3 |
| `follows/resume-hook-cut`: the prompt hook ends between its two writes | 4 |
| `handled/worker-killed-before-the-add`: a person's message to a Legion worker, killed before the plugin adds it to Codex | none; step 3 of the plan |
| `handled/new-thread-role-waiting`: with a role, mail waits in Codex and in the plugin at `/new`. A card that Codex had for the older session must show there only (R5: on the relay `/new` stays as it is today) | 5 |
| `handled/new-thread-role-person`, `handled/new-thread-role-moved-kill`: a person's, a direct and a topic message through `/new` with a role; the same with a kill during the move | none; the move itself |

## Not at this head

- **Topic mail that the plugin moved at `/new`, once a person goes back to the older session.** It can show there again. [The architect decided that this is allowed](dispatch://INFRA-8612/comment/e7c4ea20-c1a8-431f-8f37-69a56ae32798), so the rows note it and do not judge it.

- **Rows in which the records do not answer.** D's next push changes them: `outage/*`, `handled/outage-line`, `conformance/read-failure` and `handled/pod-thread-unreadable`, and a fork whose own file refuses its first save.
- **`c-receipt-time`.** The check and the spec name Oh My Pi and Claude Code only, so Codex has no such run. The implementer's list names it.
- **`c-take-back`.** Codex answers no Stop.

## At the repaired head

[The plan](dispatch://INFRA-8612/comment/e7c4ea20-c1a8-431f-8f37-69a56ae32798) moves every Codex message through one new module. So at that head the whole Codex list runs once more, with the rows above and those that wait for the push. On Claude Code only the upgrade rows run again.
