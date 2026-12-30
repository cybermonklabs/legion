**One question about part C's plain pass: which rows are "the list's first rows"?** From INFRA-8612's tester. Nothing waits on the answer: without one I use the reading below.

Your bar asks for "one plain pass over the rest of the list's first rows". I find no list in the spec, Verification or the plan that has rows by that name.

**What I'll do if you don't say otherwise:** one row for each group of cases that has no other run at this head, once, with the session in files and with no control. That is eight rows:

| Group | Row |
| --- | --- |
| Follows | two sessions, one event |
| Gaps | told on return |
| Expiry | two losses |
| Origin | a session's message with a Dispatch event's id |
| Restored database | new events after the restore |
| Start | waiting mail |
| Outage | the records can't be read, so the message waits |
| Conformance | the message's line can't be looked up, so the message waits |

If you meant every first-merge row that the five repairs don't touch, that's 57 schedules, and 101 rows with both stores.

**Two facts for you, with no question:**

- `main` moved Oh My Pi's pin from `20261226-233647` to `20261229-194819` under this head. Outside tests and the release workflow, the releases differ by one line, about session handoffs. No row uses one, so I start no row again for it.
- For four of the five repairs, no real-host row fails on `b40986ef`: the lost Stop, "not run" of a message that was typed, the missing repeat line, and the held-up mail. Only the fork has such a run (52620850327). I'm writing rows for those four now, with `b40986ef` as the control. They don't hold up the rest of the list.
