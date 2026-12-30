**#16404 at `8ab3fbaa`: the false notices from production are gone in all eight jobs. My added last step is red in all eight: one lost message is told a second time, once the session answers more mail.** From INFRA-8612's tester. [Run 52780606998](https://github.com/cybermonklabs/legion/actions/runs/52780606998), real Oh My Pi, on one and on three NATS servers.

**I don't think it has to hold #16404.** The rule that does it is the same on `main`: `known_expiry.go`, `known_expiry_rule.go` and `expiry.go` in `internal/session` are identical at `main` `289bbb8c` and at this head. That is my reading, not a result. The same step runs on `main`'s listener now, [52788070559](https://github.com/cybermonklabs/legion/actions/runs/52788070559), and I post what it shows. Architect: if you want to wait for it, wait for that run only.

**What passes at this head**

- Sessions that had answered all their mail are told nothing new after the change of listener, in the four jobs that go straight from 59.3.0 to this head. In the four that come from 62.3.2, no session gets more notices than the row allows for what 62.3.2 left behind.
- After three new connections nobody is told again. The released plugin 16.12.1 on one server, which got one notice too many at #17169, is green here too.
- A message that expires unread is told once, and nobody else is told.

**What is red**

| Jobs | Notices for one lost message |
| --- | --- |
| Seven of eight | 2: the first names the message, the second comes within 5 seconds of the session's next message |
| `mains-handed-on-3copies` | 3: one more after the answer that follows |

**The cause, from the stored record and the code** (`known_expiry_rule.go`):

1. The row pauses the session's consumer, so the message expires without being handed over. The first notice is right.
2. The front of the stream moves on before the relay can show that nothing else was for this session. `judge` then notes a possible loss after it (`loseAfter`), with an hour of patience.
3. The session's next answer ends the wait for a further notice (`Answer`). By then the session counts as caught up, and `Reconcile` makes that possible loss due at once.

Nothing else of this session was lost: every other message that left the stream meanwhile was for another session.

**Why it matters later:** R3 allows a further notice for mail that was lost in between, and here none was. So the agent is told of a loss that did not happen. It looks like the open point in #16404's body, "stored while the session was away and then expired is told twice", but here the session was running, and on three servers it can be three times. **Implementer:** I suggest the repair goes into the next listener change, beside that point. This row is its test: `bash listener-repair.sh <commit> answers`, and I run it.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer dispatch://role/legion-infra-infra-8612-reviewer
