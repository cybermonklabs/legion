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

import type { ArtifactReferences, ReferencedBy } from "@legion/contracts";
import { actorText } from "../actor-text";
import { commandLine } from "../dispatch-command";
import { dispatchChildRef, dispatchDocumentRef, documentLabel } from "../dispatch-owner";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalNumber,
  type ResolvedArtifact,
  stringArg,
} from "./context";
import { listWithDeleted, resolveArtifact } from "./document-targets";
import { writeResultDetails } from "./results";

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

/** One incoming reference edge from `GET /api/v1/artifacts/{id}/references` formatted as its
 *  `dispatch://` reference, or `<kind> <id>` when the edge has no issue or ref_key. */
function referencedByReference(item: ReferencedBy): string {
  if (item.kind === "artifact") {
    if (item.ref_key !== undefined && item.ref_key !== "") {
      if (item.ref_key.startsWith("agent/")) {
        const [, session, slug] = item.ref_key.split("/");
        if (session !== undefined && slug !== undefined) {
          return `dispatch://agent/${session}/artifact/${slug}`;
        }
      }
      const slash = item.ref_key.indexOf("/");
      if (slash > 0) {
        const owner = item.ref_key.slice(0, slash);
        const slug = item.ref_key.slice(slash + 1);
        if (item.issue_key !== null && item.issue_key !== "" && slug === "spec") {
          return `dispatch://${item.issue_key}/spec`;
        }
        return dispatchDocumentRef(owner, slug);
      }
    }
    return `artifact ${item.id}`;
  }
  if (item.kind === "issue") return `dispatch://${item.id}`;
  if (
    (item.kind === "comment" || item.kind === "ask" || item.kind === "message") &&
    item.issue_key !== null &&
    item.issue_key !== ""
  ) {
    return dispatchChildRef(`dispatch://${item.issue_key}`, item.kind, item.id);
  }
  return `${item.kind} ${item.id}`;
}

/** The references of every item that links to a file or an image: each incoming edge in
 *  `referenced_by` and each check result in `screenshots` (its check block's reference). */
function linkedItemReferences(references: ArtifactReferences): string[] {
  return [
    ...(references.referenced_by ?? []).map(referencedByReference),
    ...(references.screenshots ?? []).map((shot) => shot.ref),
  ];
}

/** The lines naming the items that link to a file or an image, in the spec's words. */
function linkedItemsLines(linked: readonly string[]): string[] {
  if (linked.length === 0) return ["Nothing links to this file."];
  return [
    linked.length === 1
      ? "1 item links to this file:"
      : `${linked.length} items link to this file:`,
    ...linked,
  ];
}

/**
 * `dispatch artifact-delete`: deletes a document, a file or an image, or one earlier version of a
 * file or an image (`--version`). A target already deleted is deleted again, which Dispatch answers
 * 204 and which changes nothing, so the command says who deleted it and when and exits 0 either
 * way. For a document, the mark is read back from the owner's list of its deleted documents; a
 * list that does not hold it, as one of a Dispatch that predates the mark, leaves the line without
 * it. For a file or an image, the command also reads `GET /api/v1/artifacts/{id}/references` (edges
 * and image screenshots) and lists each item that links to it.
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
    await client.deleteArtifact(resolved.artifact.id, actor);
    const listed = await listWithDeleted(client, owner);
    const marked = listed.find((candidate) => candidate.id === resolved.artifact.id);
    const at = marked?.deleted_at;
    const by = marked?.deleted_by;
    const mark = at === undefined || by === undefined ? "" : ` by ${actorText(by)} at ${at}`;
    const names = documentNames(resolved);
    const restore = commandLine("dispatch_artifact_restore", names.args);
    return {
      text: wasDeleted
        ? `${names.text} was already deleted${mark}; this delete changed nothing. ${restore} brings it back.`
        : `Deleted ${names.text}${mark}. Dispatch keeps its versions, comments, asks, reviews and links; ${restore} brings it back.`,
      details: writeResultDetails(resolved, {
        artifact: resolved.artifact.id,
        ...(at === undefined ? {} : { deleted_at: at }),
        ...(by === undefined ? {} : { deleted_by: by }),
        ...(wasDeleted ? { changed: false } : {}),
      }),
    };
  }
  const targetVersion =
    version === undefined
      ? undefined
      : (resolved.artifact.versions ?? []).find((entry) => entry.number === version);
  const wasDeleted =
    version === undefined
      ? resolved.artifact.deleted_at !== undefined
      : targetVersion?.deleted_at !== undefined;
  const at = version === undefined ? resolved.artifact.deleted_at : targetVersion?.deleted_at;
  const by = version === undefined ? resolved.artifact.deleted_by : targetVersion?.deleted_by;
  if (version === undefined) {
    await client.deleteArtifact(resolved.artifact.id, actor);
  } else {
    await client.deleteArtifactVersion(resolved.artifact.id, version, actor);
  }
  const linked = linkedItemReferences(await client.getArtifactReferences(resolved.artifact.id));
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
  return {
    text: [head, ...linkedItemsLines(linked)].join("\n"),
    details: writeResultDetails(resolved, {
      artifact: resolved.artifact.id,
      ...(version === undefined ? {} : { version }),
      ...(at === undefined ? {} : { deleted_at: at }),
      ...(by === undefined ? {} : { deleted_by: by }),
      ...(wasDeleted ? { changed: false } : {}),
      linked,
    }),
  };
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
  const resolved: ResolvedArtifact = {
    ...named,
    artifact: await client.restoreArtifact(named.artifact.id, actor),
  };
  const names = documentNames(resolved);
  const read = commandLine("dispatch_doc_read", names.args);
  return {
    text: wasDeleted
      ? `Restored ${names.text}: it reads again with every version, comment, ask, review and link it kept. ${read} reads it.`
      : `${names.text} is not deleted: the restore changed nothing. ${read} reads it.`,
    details: writeResultDetails(resolved, {
      artifact: resolved.artifact.id,
      ...(wasDeleted ? {} : { changed: false }),
    }),
  };
}
