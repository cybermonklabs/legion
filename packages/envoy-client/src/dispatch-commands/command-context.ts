import type { Actor, CreateArtifactInput } from "@legion/contracts";
import type { ArtifactUploadV2 } from "@legion/contracts/dispatch-api-v2";
import { type DispatchOrigin, defaultExec, resolveOrigin } from "../dispatch-cwd";
import { DispatchWriteLandedError } from "../dispatch-http";
import type { Owner } from "../dispatch-owner";
import { shownPictures, textWithPictures } from "../dispatch-picture-tools";
import { ToolInputError } from "../tool-input-errors";
import type { Reading } from "./as-of";
import { type CommandContext, optionalString, type SessionContext } from "./context";
import { documentTargets } from "./document-targets";

function toolActor(origin: DispatchOrigin, session: SessionContext): Actor {
  const { input, hostSession } = session;
  return {
    kind: "session",
    id: hostSession || "unknown",
    origin: {
      ...origin,
      ...(input.host === undefined ? {} : { host: input.host }),
      ...(input.sessionTitle === undefined ? {} : { session_title: input.sessionTitle }),
    },
  };
}

export async function commandContext(
  session: SessionContext,
  reading?: Pick<Reading, "cut">
): Promise<CommandContext> {
  const { input, ownerArguments, pictures } = session;
  const actor = toolActor(
    await resolveOrigin(input.env ?? process.env, input.exec ?? defaultExec, input.cwd),
    session
  );
  const client = session.newClient();
  const { owner, documentOwner, resolveDocument } = await documentTargets(
    client,
    ownerArguments,
    reading
  );
  const issueArgument = optionalString(input.args, "issue");
  const refText = optionalString(ownerArguments.args, "ref");
  if (
    input.tool !== "dispatch_ask" &&
    owner?.kind === "issue" &&
    issueArgument !== undefined &&
    refText !== undefined &&
    ownerArguments.ref?.owner.kind === "issue" &&
    owner.issue !== ownerArguments.ref.owner.issue
  ) {
    throw new ToolInputError(input.tool, [
      `issue ${issueArgument} and ref ${refText} name two owners; --ref ${refText} alone acts on ${ownerArguments.ref.owner.issue}, and --issue ${issueArgument} alone acts on ${owner.issue}`,
    ]);
  }
  const issue = () => {
    if (owner?.kind !== "issue") throw new Error("issue is required");
    return owner.issue;
  };
  const postWithPictures = (
    text: string,
    owner: string,
    upload: (upload: CreateArtifactInput) => Promise<ArtifactUploadV2>
  ): Promise<string> =>
    textWithPictures(
      text,
      pictures,
      owner,
      (picture) =>
        upload(picture).catch((error: unknown) => {
          if (!(error instanceof DispatchWriteLandedError)) throw error;
          throw new Error(
            `${error.message} That was a picture uploaded before this call's own write, so nothing else was written: run the call again, which uploads it again under a free name.`,
            { cause: error }
          );
        }),
      actor
    );
  const writePictures = (to: Owner, text: string): Promise<string> =>
    to.kind === "project"
      ? postWithPictures(text, to.project, (upload) =>
          client.projectArtifact(to.project, upload, { freeName: true })
        )
      : postWithPictures(text, to.issue, (upload) =>
          client.artifact(to.issue, upload, { freeName: true })
        );
  const localSession = input.localSessionId ?? session.hostSession;
  return {
    ...session,
    client,
    actor,
    owner,
    documentOwner,
    resolveDocument,
    issue,
    postWithPictures,
    writePictures,
    shown: localSession ? shownPictures(localSession) : undefined,
  };
}
