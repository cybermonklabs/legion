# Rolling back lists in typed blocks

This Dispatch release lets a requirement, a check, a plan task and a reading hold any block a decision holds, a list among them: each type's `content_versions` entry `block+` is read and created from block schema version 20 (`internal/dispatch/pmdoc/schema/blocks.json`).
Content that such an entry admits and the type's own `paragraph+` does not is widened content.
A document gets its first widened content only while the creation hold allows it, and a document that already holds some takes more at any time ([Two builds at once](https://github.com/cybermonklabs/legion/blob/main/docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once), "Stored documents: the creation hold").
The build before this release reads widened content as outside its schema.

A rollback here is an operator's start of the earlier image on the database this release migrated.
The Compose deployer refuses that start by its own rule (`packages/envoy/deploy/README.md`).
Its migrations need no SQL to roll back: `document_read_floors`, `legion_daemon_declarations`, the read columns of `doc_guarded_ranges` and the `content_versions` entries are additive, and the earlier build ignores them, as each migration's header says.
The storage guard is the one migration the rollback keeps working against the earlier build.

**Keep the storage guard through the rollback.**
Migration `20261221193000_document_storage_guard` refuses a write to a document's stored rows from a connection whose declared schema version (`dispatch.schema_version`) is below the document's read floor, with SQLSTATE `DSG01`.
Every connection of a process of this release declares its version; the earlier build declares none, which the guard reads as 0.
That build offers every reader of a document outside its schema a repair upload that replaces the whole document, takes that upload from any signed-in caller, and may store a page's deletion of a block it cannot read.
The guard refuses each of those writes, whatever the earlier build does, so the migration ships no down script and an operator never drops the guard or its triggers.
Run no tool of the earlier build with `dispatch.schema_version` set, in `PGOPTIONS` or anywhere else: its database driver reads `PGOPTIONS`, and a process of it started with the setting would pass the guard ([`packages/envoy/internal/dispatch/store/README.md`](../../../packages/envoy/internal/dispatch/store/README.md#rolling-releases), "A tool that writes to the database outside a Dispatch process declares the version on its own command").

**A rollback freezes some documents until the roll forward.**
On the earlier build, each document that holds or held widened content, or whose read floor this release stored, cannot be changed until the roll forward.
A document that holds widened content answers `409 DOC_SCHEMA` on that build's routes, and its document socket closes with `4409` before any sync.
A document that held widened content and lost it keeps its read floor, since a floor never falls, so it opens on that build, and each save there is refused.
So is each save of a document whose read floor a guarded part of this release raised with no list in it, such as a part with a top-level heading whose place the room could not tell.
That build's settlement and catch-up write nothing to such a document, and its block index and excerpt passes cannot record it as holding no blocks, so after the roll forward this release indexes it.
Agents' and the daemon's reads of a document that holds widened content answer `DOC_SCHEMA` on that build, so work whose plan holds widened content waits for the roll forward.
Every other document works on the earlier build as before.

While a process of the earlier build is live, the creation hold holds every document's first widened content by the roll, so no document gets its first list.
A page of this release that the earlier build closes as outside its schema, or answers with `DOC_SCHEMA`, keeps its editor, takes typing as pending rows as it does offline, offers no repair upload and sends them once a process of this release admits it again.
It keeps those rows in an IndexedDB database of its own, `dispatch-pending-rows`, which the earlier build's page never opens, so a reload onto that page never restores an edit that holds widened content.
While the roll holds creation or the fleet cannot be read, a process of this release refuses with `409 CREATION_HELD` every whole-document replacement of a document that holds widened content or has a read floor, and at any time it refuses a page's replacement of such a document when the replacement names no precondition: only a page that cannot read the document sends one.

**Roll forward by starting this release's image again.**
Every document the rollback froze is present and editable again, and this release indexes each one the earlier build could not, so coverage, references and search include its widened content.

**A rollback of Dispatch moves no Legion daemon, and no daemon is moved back once lists exist.**
A daemon below the daemon API contract entry `20261221072851_gate-blocks-from-dispatch` builds a spec gate's basis from its own parse of the spec's Markdown (`requirementsOf` and `viewOf` in `packages/daemon/internal/api/gate_basis.go`, through `dispatchblocks`).
It reads a typed block that holds a list as literal text, so it drops a requirement or a check that holds a list from the basis, silently.
A daemon at that entry or later takes a document's requirements, checks and their `serves` from Dispatch's own block read (`?blocks=true`), in its gate basis and in its reparenting, and refuses where Dispatch answers without blocks.
Treat lists as existing once `document_read_floors` holds a row (`select count(*) from document_read_floors;` answers more than 0): a document gets a floor before its first widened content commits.
A daemon moved back below that entry's contract after lists exist misreads them, with these effects.

A daemon moved back below `gate-blocks-from-dispatch`'s contract after lists exist skips a person's approval: a root that holds requirements of its own, each holding a list, and whose other checks serve only its ancestor's requirements, passes as a view (`VIEW_HOLDS_REQUIREMENT` in `gate_basis.go` finds no requirement of its own) when its architect registers it on that ancestor's approval, so nobody is asked to approve the root's own requirements.

- It refuses a child's check that serves an ancestor's requirement holding a list, since that requirement drops out of `requirementsOf`.

- Its reparenting finds no requirement where every requirement holds a list (`reparentBasisVersion` in `packages/daemon/internal/daemon/outbox.go`).

- A check of the root's own that holds a list drops out of its view: where every check holds one, the registration is refused (`VIEW_NO_CHECK`), and otherwise the dropped check's `serves` are never checked against the basis.

- A spec step registered with no basis takes its view fact from the same reads and writes an empty one over the stored fact when they drop out, so a real view loses its view fact, and its phase tasks lose the sentence that says its Coverage line is no gap.
  A root that the skipped approval lets pass gains a false view fact on such a registration, so its phase tasks tell its workers that its requirements are its ancestor's and that its Coverage line is no gap.

Dispatch still accepts new widened content in a document that already holds some, and only a document's first widened content is held again, so those effects grow while such a daemon runs.
Refusing every list write would not end them, since the lists that exist cause them.
So no daemon is moved back below `gate-blocks-from-dispatch`'s contract once lists exist ([Moving a daemon back after lists](../../kubernetes/moving-a-daemon-back-after-lists.md#moving-a-daemon-back-after-lists)).

No `legion_settings` row naming a daemon is removed while that daemon runs, or will run again, below that contract.
Dispatch counts only the daemons `legion_settings` names, so the removal uncounts that daemon, the hold no longer waits for it, and its misreads of the lists that follow are the same effects.
Any signed-in caller whose credential is not scoped to one project can remove such a row (`DELETE /api/v2/projects/{key}/legion/daemon`).
