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
  readonly args: { artifact: string } & ({ project: string } | { issue: string });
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
          (value) => ({ value }) as const,
          (error: unknown) => ({ error }) as const
        )
      : undefined;
  const observed = mark ?? (read !== undefined && "value" in read ? read.value : undefined);
  const refusal = read !== undefined && "error" in read ? read.error : undefined;
  const at = observed?.deleted_at;
  const by = observed?.deleted_by;
  const names = documentNames(
    observed === undefined ? resolved : { ...resolved, artifact: observed }
  );
  let text: string;
  if (at !== undefined || (dispatchAnswered(refusal, 410) && refusal.code === "ARTIFACT_DELETED")) {
    const recorded = at === undefined || by === undefined ? "" : ` by ${actorText(by)} at ${at}`;
    text =
      `${names.text} is deleted${recorded}. Dispatch keeps its versions, comments, asks, reviews, check results and links.` +
      ` If the document_delete flag enables restore for this project, run:\n${commandLine("dispatch_artifact_restore", names.args)}`;
  } else if (observed !== undefined) {
    text = `${names.text} is live.`;
  } else if (
    listed !== undefined &&
    current === undefined &&
    dispatchAnswered(refusal, 404) &&
    refusal.code === "ARTIFACT_NOT_FOUND"
  ) {
    text = `${names.text} was permanently removed. You cannot restore it. You can upload a document with the same name.`;
  } else {
    const check = commandLine("dispatch_api", { path: `/api/v1/artifacts/${artifact.id}/text` });
    text =
      `Dispatch accepted the delete request for ${names.text}. The follow-up read could not confirm the document's state.` +
      ` Check the same document before retrying:\n${check}\nIf it returns 404, also check the owner's document list.`;
  }
  return withWriteRecipients(
    {
      text,
      details: writeResultDetails(resolved, {
        artifact: artifact.id,
        ...(at === undefined ? {} : { deleted_at: at }),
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
  const { write_recipients, ...restored } = await client.restoreArtifact(named.artifact.id, actor);
  const resolved: ResolvedArtifact = { ...named, artifact: restored };
  const names = documentNames(resolved);
  const read = commandLine("dispatch_doc_read", names.args);
  return withWriteRecipients(
    {
      text: `${names.text} is live. Read it with:\n${read}`,
      details: writeResultDetails(resolved, { artifact: restored.id }),
    },
    { write_recipients }
  );
}
