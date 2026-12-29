# A test that a read does no more work as data grows

`requireNoMoreWork` (`packages/envoy/internal/dispatch/api/as_of_threads_test.go`) counts the rows that a read's statements scan, adds rows that the answer does not need, and counts again.
Such a test passes on a statement that reads a whole table unless four things hold.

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

- **The test fails on the faulty statement.**
  Put the plain join, or the statement without its narrowing condition, back into the code, and watch the test fail.

A small database can hold a sort or a hash in memory that a large one writes to disk, so `readAtTheCut` also counts temporary blocks, and a run at full size still looks for them.

When no small database makes the planner choose the faulty scan, test the cause in its estimate: tell the planner of more rows with `pg_restore_relation_stats`, and require that the estimated cost of the step does not grow with them.
`TestTheTestOfATextAtACutCostsNoMoreInAProjectOfMoreIssues` (`packages/envoy/internal/dispatch/api/search_as_of_reads_test.go`) does so.
