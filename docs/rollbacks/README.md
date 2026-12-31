# Rollback files

Each store migration carries its own way back, the last paragraph of its file's header, and [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs) says how an operator prints and runs the ways back a rollback needs.

## What a new migration adds

A change that adds a store migration adds these files; it edits no shared list of migrations or tests, except as the paragraph after this list says:

- its `.up.sql` in `packages/daemon/internal/store/migrations`, named `<version>_<slug>.up.sql`, whose version is the UTC moment its author created it, `date -u +%Y%m%d%H%M%S`;

- in that file's header, as the header's last paragraph, its way back: the SQL an operator runs at a rollback, each line behind `--` and one space, its last line ending with `;`, or, where it needs none, a paragraph that says the migration "carries no way back", and why (`TestEachMigrationCarriesItsWayBackOrSaysItCarriesNone` in `internal/store/migrations` refuses a header that does neither);

- its own tests;

- a changelog fragment, as `CONTRIBUTING.md` says;

From the repository root, run `bazel run //:gazelle` and include any `BUILD.bazel` changes it writes, as `AGENTS.md` requires.
The migration SQL and store test sources use Gazelle-preserved globs, so a new migration and its tests need no shared list edit.
A new Go package needs no other edit either: its own `BUILD.bazel` puts it in the tree aggregates above it (`bazel/go/all_files.bzl`, `all_files`).

One kind of migration does edit tests: one that changes what an earlier migration's way back drops or writes again, such as a check on a column that way back drops and its roll forward adds back.
`20261215102522_plan_run_generation_bounds` is one: it replaces the check `20261207052831_step_runs` writes on `step_starts.generation`.
A test that runs the earlier way back without the new one leaves the new migration recorded while that way back drops what it changed, so the roll forward never applies it again and the test runs on the earlier schema.
Add the new migration's way back before the earlier one in every test that selects ways back by hand, and count it in that test's roll forward; `git grep` the earlier migration's version and the name of its file to find them.
Add it too wherever a test builds a database of a release that never ran the earlier migration by leaving migrations out (`notOnMainVersions` in `internal/store`, and the helpers in `internal/daemon` that list what the release before lacks).

A migration that carries no way back keeps what it made across a rollback, except a fence trigger: the way back of `20261222035058_tree_fence` drops `legion_tree_fence()` with cascade, and with it every fence trigger, and the roll forward does not apply the migration again.
So a migration above the tree fence that carries no way back and fences a table comes with a second migration whose way back deletes only its version row and that makes each of those triggers where it is missing, as `20261231045510_task_fence_triggers` does for the tables of `20261228153458_task_workflow_imports` and `20261228153502_task_launch_custody`.
A rollback below the fence leaves the second migration unrecorded, so each roll forward applies it again.

A new outbox kind takes its constant of `record.OutboxKind` in `packages/daemon/internal/record/outbox.go`, beside its lane and its decode there, and no migration: the store holds no list of the kinds.
