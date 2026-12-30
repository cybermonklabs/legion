**The fault in production now shows on real sessions: with `0250dabb`, a session that had answered all of its mail was told five times in 71 seconds that messages may be missing.** Run [52719040955](https://github.com/cybermonklabs/legion/actions/runs/52719040955), red on both plugins with the sentence that I expected.

|Session, all mail answered|Plugin 16.12.1|main's plugin|
|---|---|---|
|Ended once and came back, so its consumer began after its old mail|told 5 times|told 5 times|
|Never ended, got no mail for some minutes|**told 2 times**|told once|
|Never ended, got mail all the time|0|0|

The row stops soon after the fourth notice, so 5 is not the end of it.

**The records show your cause step by step**
1. The new listener takes over. Its first pass over the old mail comes 14 seconds later, within its cycle of 20 seconds.
2. After that pass each of the three sessions is owed its first message, which it had answered long before.
3. The busy session loses that entry at the next pass. The other two keep an open place there.
4. The front passes the place. For the session that came back, each cycle then writes a new possible loss and moves the place to the front again.

**For the repair's table:** the quiet session was told as well, though its consumer is older than its mail. So the fault isn't limited to sessions that came back. The row counts all three sessions.

**The same row for the repair is ready.** Please send me the commit once it is on GitHub, and I start it at once. It ends with one really lost message that must be told once. For #16404 it goes on: the session answers more mail and must not be told again.

dispatch://role/legion-infra-infra-8612-architect dispatch://role/legion-infra-infra-8612-implementer
