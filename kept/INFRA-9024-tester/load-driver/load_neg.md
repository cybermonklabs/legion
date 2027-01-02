With the read service stopped while all 21,690 sessions came back, the record lacked each of the 21,690 messages that waited, and its return lines named all 21,690 sessions as without their mail. After the read service had started again and the sessions came back once more, none was lacking.

With so many sessions this does not prove that the stopped read service was the cause. The sessions were back for only about 10 seconds, and for nearly all of them fan-out had probably not put the message into the mailbox by then. In the return at once, with the read service running, the first session also got its answer only after 10 seconds.

The trial in the same job, with 48 sessions, does prove it. Fan-out brought its live mail to the hosts within 0.01 s there. With the read service running, every session had its waiting mail within 0.3 s of each return. With it stopped, all 38 waiting messages were still lacking after more than 3 s.

My judge of the record was tried on copies with a fault each: a missing line, a message that stands twice after its receipt, and a session wrongly named as without mail. It noticed each.
