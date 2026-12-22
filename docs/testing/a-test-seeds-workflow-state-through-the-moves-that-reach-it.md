# A test seeds workflow state through the moves that reach it

A daemon test that needs an issue, a task of its plan or a run standing somewhere reaches that state through the writers and moves the daemon itself uses, never with rows of its own shape.

The writers below check the fields they write and name the field they refuse.
`record.Store.PutPlan` writes each task of a version waiting at no act, and refuses a version with no task and a task that sets any field of where it stands: its state, place, counts, branch, hold, wait or what its walk keeps.
`record.Store.MoveTask` refuses a running task at no act: a start moves a task to its first step.
`record.Store.StartTask` refuses the start while a need has not finished its own steps, moves the task to running and gives it a branch, then writes the step's wait for the join where the task works on its own branch or needs others.
`record.Store.EndJoin` is the one write of the end of a join: what the join found, the clear of what the start that waited kept, the end of the step's wait and, in a run that takes task attestations, the head the join left and the inputs it read.
`record.Store.PassStep` writes the head a passing step joined and, for a pass that advances the task's passed head, records that head too; neither write replaces the join's recorded inputs.
Two writes of an attestation also write the joined head: the read of a task's own head (the workflow's `attestationJoined`) and a completion that keeps its attestations (`keepCompletionAttestations`); a test reaches those through the engine, and the helper makes neither.
`record.DoneState` is the one rule of the state a move to done leaves: passed in a run that takes task attestations for a task that does not merge, and done otherwise.
`record.Store.PutStanding` refuses a hold outside the held phase, held with no hold, awaiting_children with no children wait, awaiting_person with no person wait, verifying without the issue's own state verifying, and done with neither a task row nor the issue's own state done.
It also refuses any other phase without task rows, except admitted.

- A plan whose tasks stand somewhere is written with `recordtest.PutPlan` (`packages/daemon/internal/record/recordtest`).
  It writes the version with every task waiting, then starts each task that stands at a place through `StartTask`, ends its join through `EndJoin` unless the test asks for the step's wait on the join (and ends a join a running task still waits for before it moves on), takes the task to its place, writes its pass through `PassStep` where the test names a passed head, and takes it to its counts, its hold, its stop or its end.
  `recordtest.PutTasks` does the same for tasks of a plan the store holds already, and takes a running task named waiting or stopped at no act back there as the daemon's wait at no act moves it.
  A test names only where a task stands and, in a run that takes task attestations, the heads its join and its pass leave;
  the branch, the join, the passed heads of its needs the join read and what the start keeps are what those writes leave.
  It refuses heads in legacy runs, passed tasks that merge, starts before needs finish, and joined inputs that do not match the needs' passed heads.
  A conflicted or unmerged join can record only the inputs its head contains.
  Omit the input map to use all recorded inputs; an explicit empty map means the join found none.
  Tests outside `record` import `recordtest` directly.
  Internal record tests that need unexported names use the test-only bridge in `seed_at_test.go` to call the same functions without an import cycle.

- An issue is then written where its rows put it.
  Above the workflow (`internal/daemon`, `internal/admit`), `daemontest.WriteIssue` writes it through the workflow's one writer, and `daemontest.SeedAt` seeds an issue at a phase and fails where that writer would put it elsewhere.
  Below the workflow, which cannot import `daemontest`, `recordtest.SeedAt` seeds an issue at a phase: of one task, of the default plan, or of a plan of several tasks the test wrote first, the one task placed through `recordtest.PutTasks`.

- A test of an earlier release's records seeds them on the schema that release holds, named by its tag (`storeOfRelease` in `internal/daemon`), and then applies every later migration, as a real upgrade does: a migration added later is never in the seeded schema, so a column it adds takes the value the upgrade gives an old row.

- A store migration test writes the old shapes it migrates with SQL, on purpose, and keeps doing so.
