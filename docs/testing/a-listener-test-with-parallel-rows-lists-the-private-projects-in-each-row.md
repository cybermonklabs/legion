# A listener test with parallel rows lists the private projects in each row

In a listener test whose rows run in parallel, make the list of private projects (`privateProjects` in `packages/envoy/internal/programcalls`) in the row, not once for all rows.
A row can wait so long for its turn that the listener takes an older list as unread.
