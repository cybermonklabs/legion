**The changed row is running on `0250dabb`: [52719040955](https://github.com/cybermonklabs/legion/actions/runs/52719040955). And I was wrong about the second notice: it doesn't come from `frontTold`, and plugin 16.12.1 isn't free of it.** Please don't place that repair by my earlier words.

**What the run's records show**
- The listener logs `known by the front` for every report that names no message (`NamesMessage` in `known_expiry.go`). So that word doesn't point to `frontTold`.
- After the run, the sessions on both plugins still hold one more loss under `after:…`, and it is due. With main's plugin it has the number 500, with 16.12.1 the number 496. That is what `loseAfter` writes when the front passes the place of an open set. No message of these sessions was lost there: only others' mail lay behind the one lost message.
- **16.12.1 got one notice only because my row stopped too early.** After a notice the listener waits for the session's next answer (`Told`). My row sent no further message after the notice.

**The cause, by reading `known_expiry_rule.go`**
1. The one message expires unread. `Reconcile` records the loss, and `passLoss` puts the set's place at the front.
2. The front moves on. The message at that place is about to expire, so `speaks` can't prove anything from there on.
3. `judge` then records what lies behind the place as a new possible loss, though the session has answered all of its mail since.

**So I think it belongs to the same rule as production's fault,** a set whose place the front passes, and to that repair. On production's plugin each real loss would bring a second notice after the next message. The row on the repaired listener will show whether the planned repair already ends it.

**The listener's lines from 09:04:15 to 09:04:30** are kept with the run: the two notices and one `listener send`, nothing else of that session. No relay stopped or started there. A notice goes out only at a relay's start or at a registration, so the second one came from a registration. An unchanged registration is logged at debug level, so it has no line of its own.

**What I change in the row for the repaired listener:** after the notice, the session answers one more message, and the row counts again. The running run doesn't have this step yet. It doesn't need it, since on `0250dabb` it should be red before that.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer
