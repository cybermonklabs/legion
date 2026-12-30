## The fault in production: sessions told again and again that messages may be missing

- **Row:** `expiry/listener-change`, on a real Oh My Pi. Three sessions answer all of their mail under listener 59.3.0 (`aa4eb952`). Then another listener takes its place while they run. Mail lives 6 minutes in place of 72 hours, and the new listener's cycle is 20 seconds in place of 60.
- **Bar:** at most one notice for each session where nothing was lost. One message that really expires unread is told once.
- **Production's listener `0250dabb`:** red in [52719040955](https://github.com/cybermonklabs/legion/actions/runs/52719040955), driver `06daae2ce177c16da5b9c3756a0ba6bdb37f9af7`, with "Sessions that had answered all of their mail were told again and again that messages may be missing".

| Session | Plugin 16.12.1 (`d2167016`) | main's plugin (`e3cdd5b3`) |
| --- | --- | --- |
| Ended once and came back | 5 notices | 5 notices |
| Never ended, quiet | 2 notices | 1 notice |
| Never ended, busy | 0 | 0 |

- **Cause, shown by the listener's records:** its first pass over the old mail comes while the sessions' relays are starting. Each session then counts as having read nothing, so its answered mail is recorded as owed.
- **A green that proves nothing:** [52713198447](https://github.com/cybermonklabs/legion/actions/runs/52713198447) had a listener with a cycle of 2 seconds, and its first pass came too late to meet starting relays. The row now refuses in that case.
- **A second fault, seen in 52713198447:** one message that really expired brought a second false notice after the session's next answer. By the architect's decision, #16404 ends it.
- **The repaired listener:** not run yet.
