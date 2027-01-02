# The walk of the fresh names

`TestTheNamesSayTheyFoundNoneInEveryShortOrder` (`consumernames/names_found_none_walk_test.go`) plays one call of the fresh names and one other process that acts between any two of its requests, in every short order.
It runs in process, with no server, timer or wait.

It judges what the call tells of each consumer that it reads, and of a missing one.
The call must tell of each current that it reads or adopts, before it says "none", and must tell nothing of a current that an open operation takes away, unless it is the delete that deletes it.
It groups the orders by what the call could see: the call must say "none" where there was none in every order that looks the same to it, and must not where there was none in no such order.

When an order is found that the walk does not play, add its event to the walk, and correct the tables below.
They list each thing that the walk leaves out, and why no fault can hide there, and for each limit of size what it cuts off.

## What the walk leaves out

| Left out | Why, or what holds it |
|---|---|
| Whether a `Delete` should have said "none" | One that deleted no consumer says so by its answer. One that failed is made again, and reads again |
| A consumer that the call read as the candidate of an open operation, and that another process adopted first, need not be told | It was no current when it was read. The call starts over from the new record, and tells of the current once it reads it |
| A third process | The call sees only the record and the consumers, so two others look to it like one that acts twice |
| What the call says of a consumer that it replaced or created | That the call tells of each current that it reads, and before a later "none", is judged in every order. One ordinary replacement between the two reads of a call is excused: an order with one more change can look the same |
| A cutover that begins while the call runs | It begins before any record names a current consumer. The walk plays a call that meets one that is open |
| `Select` with a create, `Resolve` and `RecordLastFloor` | They read the record and the consumer with the code that `Ensure`, the restart, `Select` and `Delete` run in the walk |

### Limits of size

| Limit | What it cuts off |
|---|---|
| Two changes in an order. A change is an act of the other process or a request that fails. One act is a whole call of the other process, or that call stopped after any of its writes, creates and deletes | An order that goes wrong only with three changes or more |
| Whether the call should have said "none" is judged in orders of one change | A call that fails to say "none" only after two changes. An order that looks the same can need one change more, and past two the walk has none to give. Whether it said "none" wrongly is judged in orders of two |
