**The driver held 21,700 sessions on main, and its record lacks no message.** I judged the record's files with programs of my own, not only by the driver's test.

21,690 sessions stay; ten (`ends-…`) end on the staged day, and the 70 messages that `send` still wrote to them rightly never arrived.

1. Return over 200 seconds: of the 86,760 messages sent until then none is lacking, and each has the time it was got and the time its receipt was answered. A session had all its waiting mail 0.08 s after it asked (half of them), 0.34 s (99 of 100), 1.41 s (the last).
2. Return at once (all within 1 s): half of the sessions had all their mail after 3 min 16 s, 99 of 100 after 4 min 24 s, the last after 4 min 51 s. So the read service had let all in by the end. No session lacks a message then, and the record names none. That it names those that lack one was therefore not put to the test here; it was while the read service was stopped (see the control).
3. No message stands there twice, so the rule for a repeat had no case in this run.
4. In all, 151,830 messages were sent to the 21,690 sessions, and all are in the record with both times.

**How busy the machine was:** the driver woke up at most 0.19 s late, and more than 0.1 s late in 3 of 1,209 seconds. In the first return over 200 seconds it was at most 0.04 s late. Of the 30 reserved processors 18 were busy on average and 29.5 at most in one second, and the container was throttled for 8 ms in all. The whole machine has 60, of which 42 were busy at most; another job ran there too. How busy the disk was, nobody measured.

What this does not show:
- Times in production. All parts share one machine, the NATS servers are the test's own, and the test tells fan-out the version of a patched server.
- That a return at once is always through in 5 minutes. In the implementer's run at 3c8bf5d4e6 only 6 sessions had their mail by then. The repair of the read service (#21946) is not in this commit, and neither is the driver's login (#21898).

**To know when you read the record:** `returns.tsv` can say that a session had all its mail although a message was still on its way through fan-out. That is so for 2,497 sessions in the return at once, by up to 1 min 46 s, and for 2,342 in the second return over 200 seconds, by up to 34 s. The README says that this file goes by what the read service said was waiting. So take the times from `messages.tsv` and `sent.tsv`; the times above hold by those two files.

Machine c3d-standard-60-lssd. Run 20270102T015352Z-47963a6005ec-889e, artifact sha256 cf62c30d58ce05c811c694bfefaa26c2b059f761c63c48a5bfc297664c0014e2.

A fresh reader found the same verdict from the record, the logs and the test.
