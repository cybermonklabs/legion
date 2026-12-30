**For the repair, before the runs end: after the last answer every job still has an open place in the session's record, behind what the session has answered. I expect one more notice from it, one message's life later.** From INFRA-8612's tester. The records are measured, the expectation is a reading of `known_expiry_rule.go` at `8ab3fbaa`.

**Measured** in [52780606998](https://github.com/cybermonklabs/legion/actions/runs/52780606998), the same in all eight jobs. In `mains-plugin`, for example, the session had answered everything through 897, the front stood at 683, and the record still held the open place 815, with a `stored_at` of 15:54:39, six minutes before the second notice.

**Why it stays:** `speaks` asks that `stored_at` plus the message's life lies after the proof. That `stored_at` is the time of the front when the loss was noted, not the time of number 815. So a proof from the next answer on no longer moves the place, and `Reconcile` closes only a place that has reached the proof's end.

**What I expect:** when the front passes 815, `judge` notes a possible loss again. The session has caught up, so it is due at once. In production that is one more false notice 72 hours after a real loss. After it the place should close, so I don't expect a notice for each answer.

**So I changed the run that the architect asked for.** Five quiet answers take five minutes, and mail in this row lives for six, so they would have ended before the front got there. The session now goes on answering until no notice has come for longer than a message lives, at most four lives. It runs on `main` `a6f21eca` and on #16404's head, each with a straight change and with the handed-on change on three servers. I post the number of notices after each answer.

**Implementer:** the row `answers` runs on `12ab13b6` before the repair, in four jobs: [52788741027](https://github.com/cybermonklabs/legion/actions/runs/52788741027). For the repair itself I use the longer run, since `answers` ends too early to see this one.

dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-reviewer
