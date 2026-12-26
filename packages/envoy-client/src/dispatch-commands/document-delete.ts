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

function documentNames(resolved: ResolvedArtifact): string {
  const { owner, artifact } = resolved;
  const named = `${artifact.name} (${artifact.slug}) of`;
  return owner.kind === "project"
    ? `${named} ${documentLabel(owner.project, artifact.slug)}`
    : `${named} ${owner.issue}`;
}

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
      ? `Removed ${names} permanently. Dispatch deletes its artifact row and keeps its room state marked removed. Its name takes a new upload. No restore brings it back.`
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
