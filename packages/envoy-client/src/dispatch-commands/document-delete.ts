// packages/envoy-client/src/dispatch-commands/document-delete.ts
//
// `dispatch artifact-delete` and `dispatch artifact-restore` (`dispatch_artifact_delete` and
// `dispatch_artifact_restore` in `@legion/contracts`): the delete of a document of an issue or a
// project, which Dispatch marks deleted and keeps whole, and its restore. Both name the document
// as every document command does, by its id, slug or filename, and find a deleted one by each too
// (`resolveArtifact` with `deleted`), since a default read of the owner leaves a deleted document
// out. Dispatch answers a delete 204 with no body, the first and every later one alike, so the
// delete reads who deleted the document and when from the owner's list of its deleted documents.

import { actorText } from "../actor-text";
import { commandLine } from "../dispatch-command";
import { documentLabel } from "../dispatch-owner";
import {
  type CommandContext,
  type DispatchToolResult,
  type ResolvedArtifact,
  stringArg,
} from "./context";
import { listWithDeleted, resolveArtifact } from "./document-targets";
import { withWriteRecipients, writeResultDetails } from "./results";

/** How the commands name `resolved`'s document: the arguments that name it by its slug under its
 *  owner, and the words a result names it with, its name and slug and its issue, or the
 *  `<project>/<slug>` label of a project document. The owner's issue is its key
 *  (`documentOwner`). */
function documentNames(resolved: ResolvedArtifact): {
  readonly args: Record<string, string>;
  readonly text: string;
} {
  const { owner, artifact } = resolved;
  const named = `${artifact.name} (${artifact.slug}) of`;
  return owner.kind === "project"
    ? {
        args: { project: owner.project, artifact: artifact.slug },
        text: `${named} ${documentLabel(owner.project, artifact.slug)}`,
      }
    : { args: { issue: owner.issue, artifact: artifact.slug }, text: `${named} ${owner.issue}` };
}

/**
 * `dispatch artifact-delete`: marks a document deleted. A document already deleted is deleted
 * again, which Dispatch answers 204 and which changes nothing, so the command says who deleted it
 * and when and exits 0 either way. The mark is read back from the owner's list of its deleted
 * documents; a list that does not hold it, as one of a Dispatch that predates the mark, leaves the
 * line without it.
 */
export async function artifactDeleteCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, documentOwner } = context;
  const owner = documentOwner();
  const resolved = await resolveArtifact(client, owner, stringArg(args, "artifact"), {
    deleted: true,
  });
  const wasDeleted = resolved.artifact.deleted_at !== undefined;
  const answer = await client.deleteArtifact(resolved.artifact.id, actor);
  const listed = await listWithDeleted(client, owner);
  const marked = listed.find((candidate) => candidate.id === resolved.artifact.id);
  const at = marked?.deleted_at;
  const by = marked?.deleted_by;
  const mark = at === undefined || by === undefined ? "" : ` by ${actorText(by)} at ${at}`;
  const names = documentNames(resolved);
  const restore = commandLine("dispatch_artifact_restore", names.args);
  return withWriteRecipients(
    {
      text: wasDeleted
        ? `${names.text} was already deleted${mark}; this delete changed nothing. ${restore} brings it back.`
        : `Deleted ${names.text}${mark}. Dispatch keeps its versions, comments, asks, reviews, check results and links; ${restore} brings it back.`,
      details: writeResultDetails(resolved, {
        artifact: resolved.artifact.id,
        ...(at === undefined ? {} : { deleted_at: at }),
        ...(by === undefined ? {} : { deleted_by: by }),
        ...(wasDeleted ? { changed: false } : {}),
      }),
    },
    answer
  );
}

/**
 * `dispatch artifact-restore`: clears a deleted document's mark and prints the document as the
 * restore left it. A document that is not deleted is restored too, which Dispatch answers with
 * the document and which changes nothing, so the command says so and exits 0.
 */
export async function artifactRestoreCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, documentOwner } = context;
  const named = await resolveArtifact(client, documentOwner(), stringArg(args, "artifact"), {
    deleted: true,
  });
  const wasDeleted = named.artifact.deleted_at !== undefined;
  const { write_recipients, ...restored } = await client.restoreArtifact(named.artifact.id, actor);
  const resolved: ResolvedArtifact = { ...named, artifact: restored };
  const names = documentNames(resolved);
  const read = commandLine("dispatch_doc_read", names.args);
  return withWriteRecipients(
    {
      text: wasDeleted
        ? `Restored ${names.text}: it reads again with every version, comment, ask, review and link it kept. ${read} reads it.`
        : `${names.text} is not deleted: the restore changed nothing. ${read} reads it.`,
      details: writeResultDetails(resolved, {
        artifact: resolved.artifact.id,
        ...(wasDeleted ? {} : { changed: false }),
      }),
    },
    { write_recipients }
  );
}
