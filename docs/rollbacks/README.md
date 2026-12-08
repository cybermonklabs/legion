# Rollback files

The way back of store migration `20261111225552_phase_entry` in [`docs/kubernetes.md`](../kubernetes.md) is followed by a list of the migrations recorded above it, each with what the phase entry's block does to it.
That list ends on a line that names its last guide entry.
Each migration recorded after that one has its entry in a file of its own in this directory instead, so two changes that each add a migration change no line in common.
Sorted by name, these files are the rest of the list, in version order.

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

The entries of the migrations up to the guide list's last guide entry, and their releases' rollback sections, stay in `docs/kubernetes.md`.

A migration that adds an outbox kind inserts one row into `outbox_kinds`, `insert into outbox_kinds (kind) values ('<kind>') on conflict do nothing`, and rewrites no list of kinds.

The tests in `packages/daemon/internal/textcheck` read the guide's list and these files as one list and hold both to the migrations the daemon embeds.
