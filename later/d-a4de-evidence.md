## Part D at `a4de762f`

- **Product:** `a4de762f7048e7dbe75f596426b2956a81f5b22b` (#16935), on part C's `d8a888da`. The product with a hold on the record store is `b7f270fa06ef507e443e24704b68a6e5399b035b`.
- **Driver:** `30cb831d0a8f316223c2942ec2ea4e527e7540fa` for runs 52688438954 and 52688525698 and for the containers, else `dfdfda0decbea4421404a695a700f27ecad0b7eb`.
- **This is not a pass of part D or of a whole check.** [The review of this head](dispatch://INFRA-8612/comment/a9800e82-9759-41eb-ae26-831c8d39f020) found five cases that none of the rows below drives. Rows for them are being written.
- **One row is red:** `expiry/unread-losses`. Its cause is open.

### Codex, real packed hosts

| Run | Tested commit | Result |
| --- | --- | --- |
| [52688438954](https://github.com/cybermonklabs/legion/actions/runs/52688438954) | `c8d9a13e` | 12 rows pass |
| [52688525698](https://github.com/cybermonklabs/legion/actions/runs/52688525698) | `07f2ee56`, with the hold | 10 rows pass. Four hook rows are red through the row's own fault: it looked for a hook's note after the plugin had rightly deleted it |
| [52691739694](https://github.com/cybermonklabs/legion/actions/runs/52691739694) | `9cb69aeb`, with the hold | 19 rows pass, the four repaired hook rows among them |
| [52691807188](https://github.com/cybermonklabs/legion/actions/runs/52691807188) | `fbf0be02` | 41 rows pass, 1 fails |

- **52688438954:** `handled/cut-off-turn`, `follows/fork-topics-new-process`, `handled/source-collisions`, `follows/loaded-fork-resume`, `follows/loaded-new-resume`, `handled/new-thread-role-absent`, `handled/new-thread-role-held`, `handled/loaded-role-resume`, `handled/new-thread-interrupted`, `handled/pod-new-thread-interrupted`, `handled/pod-turn-interrupted`, `handled/turn-interrupted`.
- **52688525698:** `handled/code-mode-turn-end`, `handled/dropped-hook`, `handled/effect-before-record`, `handled/record-before-answer`, `follows/fork-topics-save-before-register`, `follows/fork-topics`, `handled/queued-before-next`. `handled/dropped-hook` ran here with Escape and with a kill, in ordinary mode and in code mode.
- **52691739694:** `handled/code-mode-escape`, `handled/code-mode-first-output`, `handled/dropped-hook`, `lost-record/marked-card-fork`, `handled/before-effect`, `handled/nats-restore`, `handled/topic-message`, `handled/answer-not-taken`, `handled/codex-delayed-person`, `handled/codex-first-row-only`, `handled/spilled-message`, `handled/codex-go-back`, `handled/pod-restart-and-kills`, `handled/pod-thread-archived`, `handled/custom-endpoint`, `handled/hook-context`, `handled/shared-server`, `handled/nats-restore-person-and-topic`. `handled/dropped-hook` ran here as the row without a fault, in both modes.
- **52691807188:** `handled/burst-admission`, `expiry/reconnect-losses`, `expiry/two-losses-quiet-control`, `follows/new-session`, `follows/restart-backlog`, `follows/role-message`, `handled/after-answer`, `handled/later-attempts`, `handled/over-20000-records`, `handled/side-question`, `handled/answer-waits`, `handled/codex-queue-refused`, `handled/new-thread-unloaded`, `handled/pod-new-thread`, `handled/pod-thread-deleted`, `handled/pod-thread-unloaded-own-process`, `handled/pod-thread-unloaded`, `handled/new-thread-unloaded-queued`, `handled/new-thread-unloaded-shared`, `handled/pod-new-thread-queued`, `handled/pod-thread-unloaded-queued`, `handled/kill-at-the-row`, `handled/pod-thread-unloaded-queued-shared`, `handled/retry-in-the-other-mode`, `upgrade/killed-after-the-hook`, `handled/late-while-dispatch-is-away`, `follows/lost-controller-lane`, `origin/session-dispatch-collision`, `lost-record/quoted-native-line`, `lost-record/record-deleted`, `upgrade/replay-inode-follows`, `upgrade/attempt-two-after-72h`, `upgrade/torn-sent-return-and-back`, `upgrade/torn-sent-upgrade`, `lost-record/unseen-post`, `upgrade/killed-at-the-take`, `upgrade/other-mode-after-the-upgrade`, `upgrade/legacy-takeover`, `upgrade/return-and-back`, `handled/corrected-words`, `handled/retry-with-its-own-key`.

**The red row, `expiry/unread-losses`:** a message expired unread while Codex and the listener were down, and Codex was told of it. Codex was killed 100 ms after the plugin had recorded that notice. A second message expired unread. Codex started again and handled a new message, and was not told of the second loss within three minutes. The plugin's records hold no trace of a second notice. The run kept no listener log, so it does not show which side lost it. [52697978114](https://github.com/cybermonklabs/legion/actions/runs/52697978114) runs the row again with that log.

**The fork's copied card, `follows/fork-topics`:** the fork's completion of that card was written 18 seconds before the repeat. It names neither the source event nor the dedupe key, and the source's own completion names both. So it comes from the card's text and not from the other session's records.

### Codex in a replacement container that got only the issue volume

In each run the old container was gone, and `/home/legion`, `/tmp` and `/run/legion` were empty in the new one. The raw evidence was read for each.

| Run | Deleted | What was seen |
| --- | --- | --- |
| [52692310962](https://github.com/cybermonklabs/legion/actions/runs/52692310962) | while idle | Four waiting messages show once each. A topic that the session does not follow never comes. Without the volume nothing shows |
| [52692368481](https://github.com/cybermonklabs/legion/actions/runs/52692368481) | before the line | No line and no record at the deletion, one of each after the replacement |
| [52692419978](https://github.com/cybermonklabs/legion/actions/runs/52692419978) | between line and record | One line and no record, then one of each |
| [52692472161](https://github.com/cybermonklabs/legion/actions/runs/52692472161) | between record and answer | One of each, unchanged. The side question is not asked again |
| [52692536330](https://github.com/cybermonklabs/legion/actions/runs/52692536330) | right after the answer | The same |

**Controls:**

| Run | The broken rule | What was seen |
| --- | --- | --- |
| [52695655500](https://github.com/cybermonklabs/legion/actions/runs/52695655500) | The record is written before the line | The message shows 0 times: "Duplicate or missing conversation effect after replacement" |
| [52695691210](https://github.com/cybermonklabs/legion/actions/runs/52695691210), [52695738584](https://github.com/cybermonklabs/legion/actions/runs/52695738584) | A side question's answer is not kept | The model is asked once more: "Replacement re-asked side question model" |

### Controls of the Codex rows

Each one changes one rule in the product. Each is red with the sentence that was written down before the run.

[52692755163](https://github.com/cybermonklabs/legion/actions/runs/52692755163), 26 jobs:

| Row | The broken rule | Sentence |
| --- | --- | --- |
| `handled/answer-waits` | notice-at-the-first-refusal | told of the waiting answer after |
| `handled/later-attempts` | retry-by-message-id | 2 rows for HOST-RECORDS-retry-under-its-own-key |
| `follows/new-session` | one-list-for-all-sessions | rows for HOST-RECORDS-one-event-to-two-sessions |
| `handled/answer-not-taken` | record-before-notice | whose message is recorded |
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
| `handled/pod-thread-unloaded-own-process` | not-asked | The thread that has the message did not show it once |
| `handled/new-thread-unloaded` | not-asked | The thread that has the message did not show it once |
| `handled/new-thread-interrupted` | not-asked | The thread that has the message did not show it once: HOST-RECORDS-in-the-interrupted-threads-queue |
| `handled/new-thread-unloaded-queued` | not-asked | The thread that has the message did not show it once: HOST-RECORDS-in-the-unloaded-threads-queue |
| `handled/new-thread-unloaded-shared` | not-asked | The thread that has the message did not show it once: HOST-RECORDS-in-the-older-sessions-queue |

[52693790917](https://github.com/cybermonklabs/legion/actions/runs/52693790917), 4 jobs:

| Row | The broken rule | Sentence |
| --- | --- | --- |
| `follows/fork-topics` | Cards from the copied part of a fork's conversation are not read | The fork showed its copied card again after its repeat |
| `handled/new-thread-role-held` | A held role counts as none | A message that Codex did not have at /new did not reach the new session that holds the role: topic. `handled/new-thread-role-absent` passes beside it, as it must |
| `upgrade/torn-sent-upgrade`, `upgrade/torn-sent-return-and-back` | A torn `sent` file stops the takeover | A torn sent file prevented valid old history and pending mail from migrating |

[52691877042](https://github.com/cybermonklabs/legion/actions/runs/52691877042): a hook that writes no note makes the repaired `handled/dropped-hook` red with "The hook gave its message and left no "finished" note".

### Claude Code in part D

It keeps no records of its own there, so these rows only show that it does what main does. [52689017975](https://github.com/cybermonklabs/legion/actions/runs/52689017975), tested commit `6ebb7288`:

| Rows | Versions | Result |
| --- | --- | --- |
| Fork in the same process, killed before its registration, and in a new process | 2.1.311, 2.1.358 | Pass |
| Early and late Stop | 2.1.311 | Pass |
| First half of the four upgrades | 2.1.311, 2.1.358 | Complete |
| `/clear` after a fork | 2.1.311, 2.1.358 | The new session gets no mail of topics that it does not follow. Red at a later step: "The first session after its /resume lost previously owed mail". Main has that fault too, and [part E repairs it](dispatch://INFRA-8612/comment/5bb49c88-ec6e-4ed0-9112-00930cd66a61) |
| The same on main, as the control | 2.1.311 | Red at the first step: the session after `/clear` got mail on a topic that it does not follow |

[52689139406](https://github.com/cybermonklabs/legion/actions/runs/52689139406): main's own eleven Claude Code suites on part D's code, 112 tests, 0 failed.

### What these rows cannot show

- Rows that wait for part D's next push did not run: `outage/*`, `handled/outage-line`, `conformance/read-failure`, `handled/pod-thread-unreadable`, and a fork whose own file refuses its first save.
- No row starts Codex as a Legion worker.
- These rows allow one extra copy, so they cannot show that a repeat is hidden: `upgrade/killed-at-the-take`, `upgrade/killed-after-the-hook`, `handled/corrected-words`, `handled/retry-in-the-other-mode`, and the topic message of the two loaded `/resume` rows in the thread that was left.
