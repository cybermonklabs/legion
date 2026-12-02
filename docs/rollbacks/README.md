# Rollback files

The way back of store migration `20261111225552_phase_entry` remains in [`docs/kubernetes.md`](../kubernetes.md).
Each migration recorded above it has an entry in a file in this directory, with what the phase entry's block does to it.
Where a release has a rollback procedure, that procedure is in the first eligible migration's file or a page under [`sections/`](sections/).
Sorted by name, the migration files are in version order.

A file is named for its migration as the guide writes the name, the migration's file name without `.up.sql`: `docs/rollbacks/<migration>.md`, such as `docs/rollbacks/20261202010000_example.md`.

A file opens with its migration's entry.
The first line opens on the migration's name and says, as an entry of the guide does, what the migration adds or changes and what the phase entry's block does to it.
The entry may run on for more lines, up to the first blank line.

Where the migration's release has a rollback section, the section follows the entry in the file of the release's first migration, under its one heading `Rolling back …` or `Rolling out and rolling back …`, at any level.
That file's first line links the section by its anchor alone, `[Rolling back …](#<anchor>)`.
The first line of each other migration of the release links it in that file, `[Rolling back …](<migration>.md#<anchor>)`, where `<migration>` is the release's first migration.
An anchor is the heading in lower case, each space a hyphen, and every character but a letter, a digit, a hyphen and an underscore dropped.

Every migration name the entry carries is that of a migration recorded above the phase entry, as in an entry of the guide's list.
The rollback section after the entry may name any migration, the phase entry and the migrations below it among them, as a section of the guide may.
A name inside an HTML comment counts for nothing.

The guide keeps each rollback heading and links to its procedure.
The tests in `packages/daemon/internal/textcheck` read the guide's phase entry and these files together.
