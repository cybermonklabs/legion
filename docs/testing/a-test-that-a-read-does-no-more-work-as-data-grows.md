# A test that a read does no more work as data grows

`apitest.RequireNoMoreWork` (`packages/envoy/internal/dispatch/api/apitest/as_of_threads.go`) counts the rows that a read's statements scan, adds rows that the answer does not need, and counts again.
Such a test passes on a statement that reads a whole table unless five things hold.

- **The planner can prefer the whole table.**
  Give the scope that the test reads enough rows, on enough different parents.
  With a few rows, PostgreSQL looks each parent up by its key whatever the statement says.
  With many rows on one parent, it looks the parent up once and keeps it.

- **Every table that the statement can join grows, and every table is counted.**
  A count of the events alone misses a join that reads every document.
  Where you name the tables to count, say why the read may scan each other table whole.

- **The first count is of a database that already holds as many of the added rows.**
  On a shorter table the planner can take another scan of the same rows.
  If the second count is then lower than the first, the difference hides that many added rows: log both counts, and lengthen the tables again before the first one.

- **A bound that is a multiple of the first count has a second bound, from the data.**
  "At most twice the first count" also passes where the first count is high already, and a new index can make it high for the faulty statement too.
  Bound the count also by what the answer needs, such as the number of its rows that stand in the data.

- **The test fails on the faulty statement.**
  Put the plain join, or the statement without its narrowing condition, back into the code, and watch the test fail.
  Keep the change's new index in place for that run, because a later fault would meet it too.

A small database can hold a sort or a hash in memory that a large one writes to disk, so `ReadAtTheCut` (`packages/envoy/internal/dispatch/api/apitest/testserver/as_of_threads.go`) also counts temporary blocks, and a run at full size still looks for them.

Where a route answers 404 or an empty page to a reader who may see none of it, test that answer too, as such a reader, and time it at the size that the route must hold.
The pages can keep their limits while the refusal reads everything.
A refusal whose time grows with the data also tells the reader that the thing exists.

## A page that checks candidates in order

A read that fills a page by checking candidates, newest first, costs what it passes over, not what it shows.
Data whose newest candidates are all rows makes each way to choose the next check look good.
So put many candidates that give no row in front as well, and limit how many the read checks.
`TestReferencedByFirstPageChecksOnlyItsOwnCandidates` (`packages/envoy/internal/dispatch/refs/referenced_by_test.go`) does both.

## A read that must take all it needs from an index

A plan names the index also when the read still fetches each row from the table for one column that the index lacks.
Where a read must leave the table alone, ask the plan for the node type `Index Only Scan`, as `TestTheLinksIntoANodeAreReadByTheIndexesThatHoldTheirSources` (`packages/envoy/internal/dispatch/refs/link_targets_test.go`) does.
To ask for no heap fetches too, run `apitest.VacuumUntilAllVisible` on the table first: one vacuum can leave pages that are not marked all-visible.
