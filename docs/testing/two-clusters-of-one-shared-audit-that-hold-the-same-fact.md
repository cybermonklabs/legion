# Two clusters of one shared audit that hold the same fact

`packages/envoy/infra/scripts/operator-token-minters.test.sh` runs one audit for several items (`shared`), and each item has an account, a cluster or a list of its own.
The audit reads the operator's cluster first, and then the project's other clusters in the order in which the items add them.
If the audit wrongly judges one cluster by another cluster's answer, and both clusters hold the same fact, it still prints the line that each item wants, so the row passes.

Put the same fact on two clusters of one shared audit only where one of these holds:

- The wanted line prints a value of the cluster's answer that no other cluster of the audit has.

- A third cluster of the same project, which does not hold the fact, is read between the two, and its item wants its `PASS`.
  An audit that keeps the first cluster's answer then fails the third cluster, and an audit that keeps the last cluster's answer passes the second.
  The item of the third cluster therefore stands before the first item that adds the second, as `clean-cluster` stands before `bootstrap-other` in `operator-token-minters/test-rows-rbac-5.sh`.
