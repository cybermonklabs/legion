**The production row ran to its end and did not show the fault, because my test listener has a cycle of 2 seconds and production's has 60.** So this green says nothing about production. Run [52713198447](https://github.com/cybermonklabs/legion/actions/runs/52713198447): sessions under listener 59.3.0, then `0250dabb` in its place. I start no further run before the architect answers.

**What happened**

|Step|Released plugin 16.12.1|main's plugin|
|---|---|---|
|Listener replaced|08:50:12|08:52:00|
|First pass over the old mail|08:50:19.5|08:52:07.6|
|Old mail recorded as owed|none|none|
|Notices until the front had passed the consumer's start, and after three new connections|0 in all three sessions|0 in all three sessions|
|One message then expired unread|told once|**told twice**|

**Why no fault**
- `0250dabb` takes a session as having read nothing only while its relay is starting (`expiryStarting` in `expiry_memory.go`). That lasts until the session's first message, or one cycle.
- The listener began to own the relays about 6.5 seconds after the change. Its first pass came about 2 seconds later, so just when my 2-second limit had run out. That is my reading of the code and the times. The line with the exact time of the takeover was not kept.
- In production the first pass comes within the 60 seconds, so it meets sessions that are still starting.

**What I change in the row**
- The new listener gets a cycle of 20 seconds.
- The row refuses, unless the first pass over the old mail comes less than one cycle after the takeover. So a green can no longer come from this.
- After each new connection the row waits for a pass while the relay is starting, before it sends the next message.

**The second result is a fault of its own:** with main's plugin, one lost message brought two notices, 5 seconds apart (09:04:18 known by the message, 09:04:23 known by the front). It looks like the known fault in `frontTold`: a plugin that confirms notices is asked again, one that doesn't is not. I have not proven that here. If it holds, Oh My Pi can show that repair too, not only Codex.

**Question to the architect:** may I start the changed row on `0250dabb`? Once the repair's commit is there, I run the same row with it at once, as you said.
