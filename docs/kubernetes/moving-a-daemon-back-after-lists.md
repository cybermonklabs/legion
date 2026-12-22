# Moving a daemon back after lists

Once lists exist in a Dispatch that a Legion daemon reads, no daemon is moved back below the contract of the daemon API contract entry `20261221072851_gate-blocks-from-dispatch`: not by re-pinning an earlier image, and not by a rollback of the daemon that crosses that entry.
Read the contract an image holds with that image's `legion version --contracts`, which prints each entry's number in the build it runs from.
Lists exist once Dispatch's `document_read_floors` holds a row (`select count(*) from document_read_floors;` answers more than 0), since a document gets a read floor before its first list in a requirement, a check, a plan task or a reading commits.

A daemon moved back below that contract after lists exist skips a person's approval: a root that holds requirements of its own, each holding a list, and whose other checks serve only its ancestor's requirements, passes as a view when its architect registers it on that ancestor's approval, so nobody is asked to approve the root's own requirements.

Why: a daemon below that contract builds a spec gate's basis from its own parse of the spec's Markdown (`requirementsOf` and `viewOf` in `packages/daemon/internal/api/gate_basis.go`), and reads a typed block that holds a list as literal text, so it drops a requirement or a check that holds a list from the basis, silently.
A daemon at that contract or later takes requirements, checks and their `serves` from Dispatch's own block read instead.
The skipped approval is one effect of the misread; the others are these:

- It refuses a child's check that serves an ancestor's requirement holding a list, since that requirement drops out of `requirementsOf`.

- Its reparenting finds no requirement where every requirement holds a list (`reparentBasisVersion` in `packages/daemon/internal/daemon/outbox.go`).

- A check of the root's own that holds a list drops out of its view: where every check holds one, the registration is refused (`VIEW_NO_CHECK`), and otherwise the dropped check's `serves` are never checked against the basis.

- A spec step registered with no basis writes an empty view fact over a real view's stored one, so that view's phase tasks lose the sentence that says its Coverage line is no gap, and gives a root that the skipped approval lets pass a false view fact, so its phase tasks tell its workers that its requirements are its ancestor's.

Dispatch's creation hold does not end these effects.
It holds only a document's first list while a daemon that `legion_settings` names has not declared that contract, so the moved-back daemon declares the lower number, or none, at its first request, and every document's first list waits again.
Dispatch still accepts more lists in a document that already holds one, so the effects grow for as long as the daemon runs, and refusing every list would not end them, since the lists that exist cause them.

Do not remove the `legion_settings` row that names a daemon (`DELETE /api/v2/projects/{key}/legion/daemon`) while that daemon runs, or will run again, below that contract.
Dispatch counts only the daemons `legion_settings` names, so the removal stops the hold from waiting for that daemon, and the daemon's misreads of the lists that follow are the same effects.

A daemon that must go back for another reason goes back only to an image at that contract or later.
[Rolling back lists in typed blocks](../rollbacks/sections/rolling-back-lists-in-typed-blocks.md#rolling-back-lists-in-typed-blocks) says what a rollback of Dispatch itself keeps and freezes.
