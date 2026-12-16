# A test seeds workflow state through the moves that reach it

A daemon test that needs an issue, a task of its plan or a run standing somewhere reaches that state through the writers and moves the daemon itself uses, never with rows of its own shape.

The store's writers refuse a shape the daemon never writes, and name the field they refuse.
`record.Store.PutPlan` writes each task of a version waiting at no act, and refuses a version with no task and a task that sets any field of where it stands: its state, place, counts, branch, hold, wait or what its walk keeps.
`record.Store.MoveTask` refuses a running task at no act: a start moves a task to its first step.
`record.Store.StartTask` is the one write of a task's start, which the workflow makes and a test makes the same way: it gives the task its branch, refuses the start while a need has not finished its own steps, moves the task to running, and writes its step's wait for the join of its needs where the task works on a branch of its own or needs others.
`record.Store.EndJoin` is the one write of the end of a join.
`record.Store.PutStanding` refuses a phase or a hold that the workflow never derives from the rows: a hold at a phase other than held, held with no hold, awaiting_children with no wait on the children, awaiting_person with no wait on a person, verifying without the issue's own state verifying, and every phase but admitted, awaiting_person, verifying and done where the issue's generation holds no task row.

- A plan whose tasks stand somewhere is written with `recordtest.PutPlan` (`packages/daemon/internal/record/recordtest`).
  It writes the version with every task waiting, then starts each task that stands at a place through `StartTask`, ends its join through `EndJoin` unless the test asks for the step's wait on the join, and takes the task to its place, its counts, its hold, its stop or its end.
  A test names only where a task stands; the branch, the join and what they keep are what those writes leave.
  It refuses, naming the task and the field, any field the test sets to something those writes do not leave, and a start before a need has finished, so a test puts each need before the task that needs it.
  Every test of `internal/record` that writes such a plan is in the external package `record_test`, which imports `recordtest`.

- An issue is then written where its rows put it.
  Above the workflow (`internal/daemon`, `internal/admit`), `daemontest.WriteIssue` writes it through the workflow's one writer, and `daemontest.SeedAt` seeds an issue at a phase and fails where that writer would put it elsewhere.
  Below the workflow, which cannot import `daemontest`, `recordtest.SeedAt` seeds an issue at a phase: of one task, of the default plan, or of a plan of several tasks the test wrote first.

- A test of an earlier release's records seeds them on the schema that release holds, named by its tag (`storeOfRelease` in `internal/daemon`), and then applies every later migration, as a real upgrade does: a migration added later is never in the seeded schema, so a column it adds takes the value the upgrade gives an old row.

- A store migration test writes the old shapes it migrates with SQL, on purpose, and keeps doing so.
