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
import { dispatchAnswered } from "./failures";
import { withWriteRecipients, writeResultDetails } from "./results";

function documentNames(resolved: ResolvedArtifact): {
  readonly args: Record<string, string>;
  readonly text: string;
} {
  const { owner, artifact } = resolved;
  const named = `${artifact.name} (${artifact.slug}) of`;
  if (owner.kind === "project") {
    return {
      args: { project: owner.project, artifact: artifact.id },
      text: `${named} ${documentLabel(owner.project, artifact.slug)}`,
    };
  }
  const issue = resolved.issue?.key ?? owner.issue;
  return { args: { issue, artifact: artifact.id }, text: `${named} ${issue}` };
}

export async function artifactDeleteCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, documentOwner } = context;
  const resolved = await resolveArtifact(client, documentOwner(), stringArg(args, "artifact"), {
    deleted: true,
  });
  const { artifact } = resolved;
  const answer = await client.deleteArtifact(artifact.id, actor);

  const owner = resolved.owner;
  const listed = await listWithDeleted(
    client,
    owner.kind === "project" ? owner : { kind: "issue", issue: resolved.issue?.key ?? owner.issue }
  ).catch(() => undefined);
  const current = listed?.find((entry) => entry.id === artifact.id);
  const mark = current?.deleted_at === undefined ? undefined : current;
  const read =
    mark === undefined
      ? await client.getArtifact(artifact.id).then(
          () => undefined,
          (error: unknown) => error
        )
      : undefined;
  const marked =
    mark !== undefined || (dispatchAnswered(read, 410) && read.code === "ARTIFACT_DELETED");
  const removed =
    listed !== undefined &&
    current === undefined &&
    dispatchAnswered(read, 404) &&
    read.code === "ARTIFACT_NOT_FOUND";
  const at = mark?.deleted_at;
  const by = mark?.deleted_by;
  const unchanged = at !== undefined && at === artifact.deleted_at;
  const names = documentNames(mark === undefined ? resolved : { ...resolved, artifact: mark });
  let text: string;
  if (marked) {
    if (mark === undefined) {
      text = `${names.text} is deleted.`;
    } else {
      const recorded = at === undefined || by === undefined ? "" : ` by ${actorText(by)} at ${at}`;
      text = unchanged
        ? `${names.text} was already deleted${recorded}. This delete changed nothing.`
        : `Deleted ${names.text}${recorded}.`;
    }
    text += " Dispatch keeps its versions, comments, asks, reviews, check results and links.";
    text += ` If the document_delete flag enables restore for this project, run:\n${commandLine("dispatch_artifact_restore", names.args)}`;
  } else if (removed) {
    text = `Removed ${names.text} permanently. You cannot restore it. You can upload a document with the same name.`;
  } else {
    text = `Dispatch completed the delete request for ${names.text}. The follow-up read could not confirm whether it can be restored.`;
  }
  return withWriteRecipients(
    {
      text,
      details: writeResultDetails(resolved, {
        artifact: artifact.id,
        ...(at === undefined ? {} : { deleted_at: at }),
        ...(by === undefined ? {} : { deleted_by: by }),
        ...(unchanged ? { changed: false } : {}),
      }),
    },
    answer
  );
}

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
  const text = wasDeleted
    ? `Restored ${names.text}. It reads again with every version, comment, ask, review and link it kept.`
    : `${names.text} is not deleted. The restore changed nothing.`;
  return withWriteRecipients(
    {
      text: `${text} Read it with:\n${read}`,
      details: writeResultDetails(resolved, {
        artifact: restored.id,
        ...(wasDeleted ? {} : { changed: false }),
      }),
    },
    { write_recipients }
  );
}
