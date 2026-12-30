## The fault in production: sessions told again and again that messages may be missing

- **Row:** `expiry/listener-change`, on a real Oh My Pi. Three sessions answer all of their mail under listener 59.3.0 (`aa4eb952`). Then another listener takes its place while they run. Mail lives 6 minutes in place of 72 hours, and the new listener's cycle is 20 seconds in place of 60.
- **Bars,** counted from the last listener's start (dispatch://INFRA-8612/comment/77a7f581-fd36-4afe-89e5-58ade07f25d9):

| Form | Came back | Busy | Quiet |
| --- | --- | --- | --- |
| Directly from 59.3.0, without old records | 0 | 0 | 0 |
| Roll-out from `0250dabb` with its wrong records, one copy of the stream | at most 1 | at most 1 | 3 or 4 don't hold the merge |
| Roll-out from `0250dabb`, three copies, as in production | at most 1 | at most 1 | 0 |

- After that, three new connections bring no notice, and one message that really expires unread is told once. In the roll-out form it goes to the session that already had its false notice.
- With one copy, a third or fourth notice for the quiet session doesn't hold the merge (dispatch://INFRA-8612/comment/27906fc6-f605-4b07-bd8c-9f09320aa0ef). The next small listener change ends it.
- **Production's listener `0250dabb`:** red in [52719040955](https://github.com/cybermonklabs/legion/actions/runs/52719040955), driver `06daae2ce177c16da5b9c3756a0ba6bdb37f9af7`, with "Sessions that had answered all of their mail were told again and again that messages may be missing".

| Session | Plugin 16.12.1 (`d2167016`) | main's plugin (`e3cdd5b3`) |
| --- | --- | --- |
| Ended once and came back | 5 notices | 5 notices |
| Never ended, quiet | 2 notices | 1 notice |
| Never ended, busy | 0 | 0 |

- **Cause, shown by the listener's records:** its first pass over the old mail comes while the sessions' relays are starting. Each session then counts as having read nothing, so its answered mail is recorded as owed.
- **A green that proves nothing:** [52713198447](https://github.com/cybermonklabs/legion/actions/runs/52713198447) had a listener with a cycle of 2 seconds, and its first pass came too late to meet starting relays. The row now refuses in that case.
- **A second fault, seen in 52713198447:** one message that really expired brought a second false notice after the session's next answer. By the architect's decision, #16404 ends it.
- **Control of the roll-out form:** `0250dabb` in both places is red on both plugins in [52723484590](https://github.com/cybermonklabs/legion/actions/runs/52723484590). The session that came back was told 5 more times.
- **The first form of the repair,** `0bf17ef869aea3d7877ed97c9aa93314345762c3`: the direct form is green on both plugins in [52723956471](https://github.com/cybermonklabs/legion/actions/runs/52723956471). In the roll-out form the counts were 1, 0 and 2, over the bar of that time and within the bar above.
- **The final repair `d75e229e98b9d56e1505f9558b7535b191385b01` with three copies, as in production:** [52732168167](https://github.com/cybermonklabs/legion/actions/runs/52732168167), driver `e152aa65f31294997bf98094986f572bc9923ff5`. Each cell is came back / busy / quiet, counted from the last listener's start.

| Form | Plugin | With the repair | Control, `0250dabb` at the end |
| --- | --- | --- | --- |
| Directly from 59.3.0 | 16.12.1 | 0 / 0 / 0, green | 5 / 0 / 0, red |
| Directly from 59.3.0 | main's | 0 / 0 / 0, green | 5 / 0 / 0, red |
| Roll-out from `0250dabb` | 16.12.1 | 1 / 0 / 0, green | 5 / 0 / 0, red |
| Roll-out from `0250dabb` | main's | 1 / 0 / 0, last part not run | 5 / 0 / 0, red |

- **The last part that didn't run:** the driver sent the message 2 ms after it had asked for the pause of the session's mail, and with three servers the pause wasn't in force yet. So the message wasn't lost, and the session showed it. The driver now waits for the pause (`59bee14fc3ea5015018f6f5244297ed87c548574`), and that job runs again in [52738217182](https://github.com/cybermonklabs/legion/actions/runs/52738217182).
- **The final repair with one copy:** the direct form is green on both plugins in [52729107243](https://github.com/cybermonklabs/legion/actions/runs/52729107243). @@ONE@@
- **Really lost mail on the final repair `d75e229e98b9d56e1505f9558b7535b191385b01`:** `expiry/two-losses-quiet-control`, `expiry/reconnect-losses` and `expiry/unread-losses` are green on file and on database in [52729257363](https://github.com/cybermonklabs/legion/actions/runs/52729257363).
- **Runs that count for nothing:** 52728762693, and the four `-3copies` jobs of 52729107243. The rig started one NATS server in place of three, so they stopped before their first step.
