// packages/envoy-client/src/dispatch-commands/document-delete.ts
//
// `dispatch artifact-delete` and `dispatch artifact-restore` (`dispatch_artifact_delete` and
// `dispatch_artifact_restore` in `@legion/contracts`). Dispatch removes an untouched document of an
// open issue for good and refuses every other delete, and refuses every restore 409
// RESTORE_NOT_AVAILABLE (503 TRANSACTION_TIMEOUT where it waits past the 5 s bound of one server
// transaction), which the restore prints as Dispatch's refusal. Both name the document as
// every document command does, by its id, slug or filename, and find one a database already holds
// marked deleted by each too (`resolveArtifact` with `deleted`), since a default read of the owner
// leaves such a document out. Dispatch answers a delete 204 with no body, and the resolve's mark
// says whether the delete found the document already deleted.

import { actorText } from "../actor-text";
import { documentLabel } from "../dispatch-owner";
import {
  type CommandContext,
  type DispatchToolResult,
  type ResolvedArtifact,
  stringArg,
} from "./context";
import { resolveArtifact } from "./document-targets";
import { withWriteRecipients, writeResultDetails } from "./results";

/** The words a result names `resolved`'s document with: its name and slug and its issue, or the
 *  `<project>/<slug>` label of a project document. The owner's issue is its key
 *  (`documentOwner`). */
function documentNames(resolved: ResolvedArtifact): string {
  const { owner, artifact } = resolved;
  const named = `${artifact.name} (${artifact.slug}) of`;
  return owner.kind === "project"
    ? `${named} ${documentLabel(owner.project, artifact.slug)}`
    : `${named} ${owner.issue}`;
}

/**
 * `dispatch artifact-delete`: removes an untouched document for good. A document a database
 * already holds marked deleted, found by the resolve with its mark, is answered 204 and changes
 * nothing, so the command says who deleted it and when; any other 204 is the removal. Either way
 * it exits 0.
 */
export async function artifactDeleteCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, documentOwner } = context;
  const owner = documentOwner();
  const resolved = await resolveArtifact(client, owner, stringArg(args, "artifact"), {
    deleted: true,
  });
  const { deleted_at: at, deleted_by: by } = resolved.artifact;
  const answer = await client.deleteArtifact(resolved.artifact.id, actor);
  const names = documentNames(resolved);
  const text =
    at === undefined
      ? `Removed ${names} permanently: Dispatch keeps no row of it, and its name takes a new upload.`
      : `${names} was already deleted${by === undefined ? "" : ` by ${actorText(by)}`} at ${at}; this delete changed nothing, and this Dispatch does not restore documents yet.`;
  return withWriteRecipients(
    {
      text,
      details: writeResultDetails(resolved, {
        artifact: resolved.artifact.id,
        ...(at === undefined ? {} : { deleted_at: at, changed: false }),
        ...(by === undefined ? {} : { deleted_by: by }),
      }),
    },
    answer
  );
}

/**
 * `dispatch artifact-restore`: Dispatch refuses every restore 409 RESTORE_NOT_AVAILABLE (503
 * TRANSACTION_TIMEOUT past the bound of one server transaction) and changes nothing, which the
 * command prints as Dispatch's refusal and exits non-zero on. An answer that is no refusal is
 * printed as the document Dispatch answered, and nothing more is said of it.
 */
export async function artifactRestoreCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, documentOwner } = context;
  const named = await resolveArtifact(client, documentOwner(), stringArg(args, "artifact"), {
    deleted: true,
  });
  const { write_recipients, ...answered } = await client.restoreArtifact(named.artifact.id, actor);
  const resolved: ResolvedArtifact = { ...named, artifact: answered };
  return withWriteRecipients(
    {
      text: `Dispatch answered the restore of ${documentNames(resolved)}.`,
      details: writeResultDetails(resolved, { artifact: resolved.artifact.id }),
    },
    { write_recipients }
  );
}
