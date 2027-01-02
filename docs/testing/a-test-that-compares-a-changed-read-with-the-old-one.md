# A test that compares a changed read with the old one

Such a test passes wherever its data does not tell the two reads apart, so give it these cases.

- **A row that only one of the sources holds.**
  Where the change reads a set from another table than before, write down the old and the new source of the set.
  Give the data one row that only the old source holds and one that only the new source holds.

- **Each rule on each read.**
  Where the change answers some readers with a new read and the others with the old one, say for each test which of the two it runs.
  A test that makes a project private first runs only the read for a reader from whom something is hidden.
  Give each rule a case on the other read too, and watch that case fail without the rule.

- **The largest offsets.**
  Ask for the page at the largest offset that the route takes, and at that offset minus the limit plus 1.
  Where the route takes offsets up to the largest `bigint`, a statement that adds the limit and the offset in SQL fails at both, because the sum passes it.
  `packages/envoy/internal/dispatch/api/tests/issuelists/priority_page_test.go` asks at both.
