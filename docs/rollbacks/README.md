# Rollback files

The way back of store migration `20261111225552_phase_entry` remains in [`docs/kubernetes.md`](../kubernetes.md).
Each migration recorded above it has an entry in its own file in this directory, with what the phase entry's block does to it.
A migration page may link to a rollback procedure in the same page, another migration page, or [`sections/`](sections/), and may carry supplemental rollback instructions outside a `Rolling back …` section.
A procedure that is not part of a migration page belongs under [`sections/`](sections/).
Sorted by name, the migration files are in version order.

A file is named for its migration as the guide writes the name, the migration's file name without `.up.sql`: `docs/rollbacks/<migration>.md`, such as `docs/rollbacks/20261202010000_example.md`.

A migration page opens with that migration's entry.
Its first line opens on the migration's name and says what the migration adds or changes and what the phase entry's block does to it.
The entry may run on for more lines, up to the first blank line.

A `Rolling back …` or `Rolling out and rolling back …` section may follow an entry in any migration page or stand on a page under `sections/`.
Different migration pages may link to one shared procedure.
Migrations from one commit do not require a shared procedure, heading, or migration page: controller publication and controller-publication recovery are distinct procedures.
An anchor is the heading in lower case, each space a hyphen, and every character but a letter, a digit, a hyphen and an underscore dropped.

Every migration name the entry carries is that of a migration recorded above the phase entry.
A rollback section or supplemental rollback instruction may name any migration, the phase entry and the migrations below it among them.
A name inside an HTML comment counts for nothing.

Historical guide headings link to moved procedures; other inline rollback prose remains in the guide.
The tests in `packages/daemon/internal/textcheck` read the guide's phase entry and these files together.
