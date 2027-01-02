With the read service stopped while all 21,690 sessions came back, the record lacked each of the 21,690 messages that waited, and its return lines named all 21,690 sessions as without their mail. After the service had started again, each session had its message within 2.7 s of its return.

A small observer beside the run asked NATS once a second:
- All 21,690 copies stood in the mailbox stream 2.3 s before the first session came back. So fan-out was not behind.
- In each look from 0.9 s after that return until the service started again, NATS said that nobody listens to the read service's calls. So it was stopped, and not only overloaded. In the look just before the return, somebody still listened.

With 21,690 sessions at once, a running service too would have given most of them nothing in the few seconds before they left again. So the clean comparison is the trial in the same job, in which 38 sessions came back: with the service running, all had their mail within 0.2 s of a return at once; with it stopped, none had any in the 3 seconds that they were given.

My judge of the record was tried on copies of the trial's record with a fault each: a missing line, a message that stands twice after its receipt, and a session wrongly named as without mail. It noticed each.
