# A test seeds workflow state through the moves that reach it

A daemon test that needs an issue, a task of its plan or a run standing somewhere reaches that state through the writers and moves the daemon itself uses, never with rows of its own shape.

The store's writers refuse a shape the daemon never writes, and name the field they refuse.
`record.Store.PutPlan` writes each task of a version waiting at no act, and refuses a version with no task and a task that sets any field of where it stands: its state, place, counts, branch, hold, wait or what its walk keeps.
`record.Store.MoveTask` refuses a running task at no act: a start moves a task to its first step.
`record.Store.PutStanding` refuses a phase or a hold that the workflow never derives from the rows: a hold at a phase other than held, held with no hold, awaiting_children with no wait on the children, verifying without the issue's own state verifying, and every phase but admitted, awaiting_person, verifying and done where the issue's generation holds no task row.

- A plan whose tasks stand somewhere is written with `recordtest.PutPlan` (`packages/daemon/internal/record/recordtest`).
  It writes the version with every task waiting, then takes each task where the test says through the daemon's writes: its move, its branch, its counts, its hold or its stop.
  It refuses a standing those writes cannot leave, naming the task.
  A test inside `internal/record`, which cannot import `recordtest`, takes the package's own `putPlanThenMoveTasks`, which does the same.

- An issue is then written where its rows put it.
  Above the workflow (`internal/daemon`, `internal/api`, `internal/admit`), `daemontest.WriteIssue` writes it through the workflow's one writer, and `daemontest.SeedAt` seeds an issue of one task at a phase and fails where that writer would put it elsewhere.
  Below the workflow, which cannot import `daemontest`, `recordtest.SeedAt` seeds an issue of one task, or of the default plan, at a phase.

- A test of an earlier release's records seeds them on the schema that release holds, named by its tag (`storeOfRelease` in `internal/daemon`), and then applies every later migration, as a real upgrade does: a migration added later is never in the seeded schema, so a column it adds takes the value the upgrade gives an old row.

- A store migration test writes the old shapes it migrates with SQL, on purpose, and keeps doing so.
