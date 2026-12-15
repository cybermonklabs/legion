# A test seeds workflow state through the moves that reach it

A daemon test that needs an issue, a task of its plan or a run standing somewhere reaches that state through the writers and moves the daemon itself uses, never with rows of its own shape.

The store's writers refuse a shape the daemon never writes, and name the field they refuse.
`record.Store.PutPlan` writes each task of a version waiting at no act, and refuses a version with no task and a task that sets any field of where it stands: its state, place, counts, branch, hold, wait or what its walk keeps.
`record.Store.PutStanding` refuses a phase or a hold that the workflow never derives from the rows: a hold at a phase other than held, held with no hold, awaiting_children with no wait on the children, verifying without the issue's own state verifying, and every phase but admitted, awaiting_person, verifying and done where the issue's generation holds no task row.

- Above the workflow (`packages/daemon/internal/daemon`, `internal/api`, `internal/admit` and any package that does not sit below `internal/workflow`), a test takes `packages/daemon/internal/daemon/daemontest`.
  `SeedTo` takes an issue to a named place, `Admitted`, `StepRunning(task, position)` or `OwnerAcceptance(task)`, and then writes the issue through the workflow's one writer, so the test never names the phase its rows give.
  `SeedAt` seeds an issue of one task at a phase, and fails where the workflow's writer would put the issue elsewhere.

- Below the workflow (`internal/workflow`, `internal/record` and the packages they import), which cannot import `daemontest`, a test takes `packages/daemon/internal/record/recordtest`.
  `SeedAt` seeds an issue of one task, or of the default plan, at a phase.
  `SeedTaskAt` puts one task of a plan of several at a place, with its branch and its runs, as the version that gives it and the move of its start leave it: write the plan's tasks waiting with `PutPlan`, put each task with `SeedTaskAt`, then write the issue with `SeedAt` or the workflow's writer.

- A test of an earlier release's records seeds them on the schema that release holds, named by its tag, and then applies every later migration, as a real upgrade does: a migration added later is never in the seeded schema, so a column it adds takes the value the upgrade gives an old row.

- A store migration test writes the old shapes it migrates with SQL, on purpose, and keeps doing so.
