**The driver played 21,700 sessions on main, and its record lacks no message.** I judged the record's files with programs of my own, not only by the driver's test. How long mail took is counted as the README says: from the start of a session's return in `returns.tsv` to its last waiting message in `messages.tsv`.

Ten of the 21,700 sessions (`ends-…`) end on the staged day, so 21,690 come back each time. The 70 messages that `send` still wrote to the ten never arrived, and rightly so.

1. Return over 200 seconds: of the 86,760 messages sent until then none is lacking, and each has the time it was got and the time its receipt was answered. Half of the sessions had all their waiting mail after 0.08 s, 99 of 100 after 0.29 s, the last after 2.1 s.
2. Return at once (all within 2 s): half of the sessions had all their mail after 1 min 19 s, 99 of 100 after 2 min 9 s, the last after 2 min 10 s.
3. The record has nobody to name after the return at once: the run ended when every session had its mail. So that sentence of the check had no case there. That the return lines name who lacks mail was seen only while the read service was stopped: they named all 21,690 then.
4. No message stands there twice, so the rule for a repeat had no case either.
5. In all, 151,830 messages were sent to the 21,690 sessions, and all are in the record with both times.

**How busy the machine was:** the driver woke up at most 0.26 s late, and more than 0.1 s late in 5 of 799 seconds. In the first return over 200 seconds it was at most 0.03 s late. Of the 30 reserved processors 18 were busy on average and 27 at most in one second, and the container was never throttled. The whole machine has 180, of which 99 were busy at most; six other jobs ran there too. Some work waited for the disk in 16 of 855 seconds.

What this does not show:
- Times in production. All parts share one machine, the NATS servers are the test's own, the test tells fan-out the version of a patched server, and one store that fan-out asks about sessions that are gone does not exist there, so its log is full of warnings.
- Sessions that sign in at the auth service: like the README's large run, this one is without the driver's login.

**To know when you read the record:** in the return at once, `returns.tsv` has 20,586 of the 21,690 sessions with all their mail too early, by up to 2 min 1 s. By that file all were through after 66 seconds, while 14,609 still lacked a message after 70. The read service had let all in after 66 seconds, and fan-out was still behind: it wrote the last copy after about 2 min 9 s, and none at all for 33 seconds in between. Fan-out was behind at other times too: the live mail before the first return took 25 s for half of the messages and 57 s for the last. The README says how to count instead.

The first come went over 110 seconds, and all had signed in after 2 min. The driver says that it carries no commit, as after each `go test`; the job's log shows the checkout of this commit.

Machine c3d-highmem-180-lssd. Run 20270102T033903Z-e37e0e382a49-3719, artifact sha256 0c02e893391da6f4d0f37fa22223ee260589343a2079129c2a26194497628c3a.
