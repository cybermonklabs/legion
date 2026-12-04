---
title: Background loop shapes and leases
parent: dispatch-server
depends_on: {dispatch-store: runtime}
paths: [packages/envoy/internal/dispatch/duty]
---
`duty` holds the shapes that the background loops of Dispatch run in, and the lease that stops two processes from doing the work of one loop at the same time. `RunWoken` is the loop that a change wakes, and `RunJittered`, `RunLeased` and `RunLeasedAfterEachPass` are the loops that a timer paces. `Exclusive` is the lease that a pass of each of these loops can run under. `Hold` is the shape for work that one process does for as long as it can: the holder keeps a named row in `duty_holds`, and the other processes stand by.
