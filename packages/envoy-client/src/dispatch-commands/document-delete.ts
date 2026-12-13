// packages/envoy-client/src/dispatch-commands/document-delete.ts
//
// `dispatch artifact-delete` and `dispatch artifact-restore` (`dispatch_artifact_delete` and
// `dispatch_artifact_restore` in `@legion/contracts`): the delete of a document, a file or an
// image of an issue or a project, or one earlier version of a file or an image with `--version`,
// and the restore of a deleted document. Both name the artifact as every document command does, by
// its id, slug or filename, and find a deleted one by each too (`resolveArtifact` with `deleted`),
// since a default read of the owner leaves a deleted artifact out. Dispatch answers a delete 204
// with no body, the first and every later one alike, so the command tells a second delete from a
// first by the target's mark before the delete (`resolved.artifact.deleted_at` for a whole
// artifact, and the matching version's `deleted_at` for `--version`).

import { linkedItemReferences, linkedItemsCountLine } from "@legion/contracts";
import { actorText } from "../actor-text";
import { commandLine } from "../dispatch-command";
import { dispatchDocumentRef, documentLabel } from "../dispatch-owner";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalNumber,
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
 * `dispatch artifact-delete`: deletes a document, a file or an image, or one earlier version of a
 * file or an image (`--version`). A target already deleted is deleted again, which Dispatch answers
 * 204 and which changes nothing, so the command says who deleted it and when and exits 0 either
 * way. For a document, the mark is read back from the owner's list of its deleted documents; a
 * list that does not hold it, as one of a Dispatch that predates the mark, leaves the line without
 * it. For a file or an image, the command first reads `GET /api/v1/artifacts/{id}/references`
 * (edges and image screenshots), which a delete does not change, and lists each item that links to
 * it (`linkedItemReferences`); a read that fails stops the command before it sends the delete.
 */
export async function artifactDeleteCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, documentOwner } = context;
  const owner = documentOwner();
  const version = optionalNumber(args, "version");
  const resolved = await resolveArtifact(client, owner, stringArg(args, "artifact"), {
    deleted: true,
  });
  // A `--version` of a document goes to the version route with a file's, which Dispatch refuses
  // 409 ARTIFACT_VERSION_DOCUMENT; it never reaches the document's whole delete below.
  if (resolved.artifact.kind === "doc" && version === undefined) {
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
  // The mark before the delete is the whole artifact's, or for `--version` that version's.
  const target =
    version === undefined
      ? resolved.artifact
      : (resolved.artifact.versions ?? []).find((entry) => entry.number === version);
  const at = target?.deleted_at;
  const by = target?.deleted_by;
  const wasDeleted = at !== undefined;
  // Read before the delete: the answer is the same after it, and a read that fails then leaves
  // the file as it was rather than turning a delete that worked into a non-zero exit.
  const linked = linkedItemReferences(await client.getArtifactReferences(resolved.artifact.id));
  const answer =
    version === undefined
      ? await client.deleteArtifact(resolved.artifact.id, actor)
      : await client.deleteArtifactVersion(resolved.artifact.id, version, actor);
  const reference = dispatchDocumentRef(
    owner.kind === "project" ? owner.project : owner.issue,
    resolved.artifact.slug
  );
  const mark = at === undefined || by === undefined ? "" : ` by ${actorText(by)} at ${at}`;
  const head = wasDeleted
    ? version === undefined
      ? `${resolved.artifact.name} was already deleted${mark}.`
      : `Version ${version} of ${resolved.artifact.name} was already deleted${mark}.`
    : version === undefined
      ? `Deleted ${resolved.artifact.name} (${reference}).`
      : `Deleted version ${version} of ${resolved.artifact.name} (${reference}).`;
  return withWriteRecipients(
    {
      text: [head, linkedItemsCountLine(linked.length), ...linked].join("\n"),
      details: writeResultDetails(resolved, {
        artifact: resolved.artifact.id,
        ...(version === undefined ? {} : { version }),
        ...(at === undefined ? {} : { deleted_at: at }),
        ...(by === undefined ? {} : { deleted_by: by }),
        ...(wasDeleted ? { changed: false } : {}),
        linked,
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
