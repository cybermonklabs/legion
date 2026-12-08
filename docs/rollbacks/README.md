# Rollback files

Each store migration carries its own way back, the last paragraph of its file's header, and [The ways back a rollback runs](../kubernetes.md#the-ways-back-a-rollback-runs) says how an operator prints and runs the ways back a rollback needs.
A file here holds only what a release asks of a rollback that no migration file holds: a step that is not SQL, such as one to take before the rollback or a key to take out of `legion.yaml`, or SQL of the release that belongs to no migration.
It copies no way back and lists no migration.

## What a new migration adds

A change that adds a store migration adds these files, and edits no list of migrations for it:

- its `.up.sql` in `packages/daemon/internal/store/migrations`, named `<version>_<slug>.up.sql`, whose version is the UTC moment its author created it, `date -u +%Y%m%d%H%M%S`;

- in that file's header, as the header's last paragraph, its way back: the SQL an operator runs at a rollback, each line behind `-- `, its last line ending with `;`, or, where it needs none, a paragraph that says the migration "carries no way back", and why (`TestEachMigrationCarriesItsWayBackOrSaysItCarriesNone` in `internal/store/migrations` refuses a header that does neither);

- its own tests, which the test targets of `internal/store` and `internal/store/migrations` take by a glob of their directory's `*_test.go`, so a new test file adds no line to either `BUILD.bazel`;

- the lines `bazel run //:gazelle` writes for it, as `AGENTS.md` and `docs/testing/running-tests-with-bazel.md` say: for a new test file of those two packages, only a dependency its imports add;

- a changelog fragment, as `CONTRIBUTING.md` says;

- a file here, `docs/rollbacks/<migration>.md`, with `<migration>` the migration's file name without `.up.sql`, only where its release asks of a rollback a step that no migration file holds.

A new outbox kind takes its constant of `record.OutboxKind` in `packages/daemon/internal/record/outbox.go`, beside its lane and its decode there, and no migration: the store holds no list of the kinds.
The file of its payload type, `record/outbox_<kind>.go`, takes the line `bazel run //:gazelle` writes for it in `packages/daemon/internal/record/BUILD.bazel`.
