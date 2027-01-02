**The final form, agreed with the architect. It replaces my text above and the wider rule with the lease.**

**Which write takes the lock `check-run-journal`, with the limit of 1 second:** a direct write of an attempt, in either table. That is a reservation, the start of a post, a receipt, an observation, a deletion, and the recovery of a lost answer.

**Which write takes none:**

- a write of a verdict, in either table
- an update that changes only an attempt's `unresolved`
- each copy that a trigger makes into the other pair

The transaction that stores GitHub's answer, a run or a refusal, consists only of the first two. So in both builds it waits for no lock, and a stall of 1 to 15 seconds does not end it.

**Why it needs no lock:** the window's verdicts are written only on the session that holds the lease `merge-window`. Until that transaction commits, its attempt is unresolved for everyone else, and the cleanup deletes only resolved ones. tester-4 checked this in the source of v102.0.0 and v102.3.0.

**Why a recovery that was ended posts nothing twice:** the limit ends the session that holds the lease. So each later write of that pass fails, and the pass posts nothing more. The next pass finds the same state and recovers. One of my tests plays this.

**Measured** on PostgreSQL 18.7, with the SQL of both builds, ten connections, 25 seconds each, and the window's writes under a lease:

|Rule|Transactions|Deadlocks|
|---|---|---|
|This one|7,740|0|
|No lock under the lease|2,340|9|
|No lock at all|3,666|23|

The two pairs held the same rows at the end of each run. This is SQL under stress, not the real servers.

**Tests in the change:**

- each build's SQL for a run and for a refusal, with a stall of 1.3 seconds, while another transaction holds the lock
- the window itself, with the same stall in a confirmation beside a held success, in a refusal and in a recovery
- the App's id where the configuration has the client id alone, after a copied row and after a recovery

They are on `scratch/INFRA-10507-journal-answer-2` at `4c1ec4f8028b55e7bec0210ad3302390b2928fe6` and have not run yet.
