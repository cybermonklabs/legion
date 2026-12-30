import type { Actor, ArtifactUploadResponse, CreateArtifactInput } from "@legion/contracts";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { defaultExec, resolveOrigin } from "../dispatch-cwd";
import { DispatchWriteLandedError } from "../dispatch-http";
import type { Owner } from "../dispatch-owner";
import {
  shownPictures,
  type UploadedPicture,
  uploadPictures,
  withUploadedPictures,
} from "../dispatch-picture-tools";
import { ToolInputError } from "../tool-input-errors";
import type { Reading } from "./as-of";
import {
  type CommandContext,
  type ExecuteDispatchToolInput,
  optionalString,
  type SessionContext,
} from "./context";
import { documentTargets } from "./document-targets";

export async function toolActor(
  input: Pick<
    ExecuteDispatchToolInput,
    "cwd" | "env" | "exec" | "host" | "sessionId" | "sessionTitle"
  >
): Promise<Actor> {
  const origin = await resolveOrigin(
    input.env ?? process.env,
    input.exec ?? defaultExec,
    input.cwd
  );
  return {
    kind: "session",
    id: goTrimSpace(input.sessionId ?? "") || "unknown",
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
  const actor = await toolActor(input);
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
  const uploadToOwner = (
    owner: string,
    upload: (input: CreateArtifactInput) => Promise<ArtifactUploadResponse>,
    planned?: readonly UploadedPicture[]
  ) =>
    uploadPictures(
      pictures,
      owner,
      (picture) =>
        upload(picture).catch((error: unknown) => {
          if (!(error instanceof DispatchWriteLandedError)) throw error;
          throw new Error(
            `${error.message} That was a picture uploaded before this call's own write, so nothing else was written: run the call again, which uploads it as its next version.`,
            { cause: error }
          );
        }),
      actor,
      planned
    );
  const uploadTo = (to: Owner, planned?: readonly UploadedPicture[]) =>
    to.kind === "project"
      ? uploadToOwner(to.project, (upload) => client.projectArtifact(to.project, upload), planned)
      : uploadToOwner(to.issue, (upload) => client.artifact(to.issue, upload), planned);
  const { hostSession } = session;
  return {
    ...session,
    client,
    actor,
    owner,
    documentOwner,
    resolveDocument,
    issue,
    postWithPictures: async (text, owner, upload) =>
      withUploadedPictures(text, await uploadToOwner(owner, upload)),
    writePictures: async (to, text) => withUploadedPictures(text, await uploadTo(to)),
    uploadPictures: uploadTo,
    shown: hostSession ? shownPictures(hostSession) : undefined,
  };
}
