import type { Actor, ArtifactUploadResponse } from "@legion/contracts/dispatch-api";
import type { CreateArtifactInput } from "@legion/contracts/dispatch-api-requests";
import { type DispatchOrigin, defaultExec, resolveOrigin } from "../dispatch-cwd";
import { DispatchWriteLandedError } from "../dispatch-http";
import { shownPictures, textWithPictures } from "../dispatch-picture-tools";
import { ToolInputError } from "../tool-input-errors";
import type { Reading } from "./as-of";
import {
  type CommandContext,
  optionalString,
  type ResolvedArtifact,
  type SessionContext,
} from "./context";
import { documentTargets } from "./document-targets";

/** The actor a write of the call carries: this session, by its id as `hostSession` reads it
 *  (trimmed as Dispatch trims it), or `unknown` for a call that names no session or names one
 *  blank to Go; with the host it runs under, and none where no host runs it. */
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

/**
 * The context a command that acts for this session runs on, built once per call: the origin a
 * write is recorded against (a subprocess, which is why no command that answers without one
 * reaches this), the client every request goes through, the owner the call names with Dispatch's
 * own key for it, and the pictures helpers a write posts with. A read command (`reads` in the
 * command table) hands its `reading`: it resolves the owner and its documents as they stood at its
 * cut, where it names one, and a document it names among the retired ones too
 * (`documentTargets`).
 */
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
  // An external issue reference beside an issue ref is compared here, once Dispatch has resolved
  // it to the key the ref spells (`ownerConflictProblems` compares native keys before any request).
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
    upload: (upload: CreateArtifactInput) => Promise<ArtifactUploadResponse>
  ): Promise<string> =>
    textWithPictures(
      text,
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
      actor
    );
  const writePictures = (resolved: ResolvedArtifact | undefined, text: string): Promise<string> => {
    if (resolved?.owner.kind === "project") {
      const { project } = resolved.owner;
      return postWithPictures(text, project, (upload) => client.projectArtifact(project, upload));
    }
    const issueKey = issue();
    return postWithPictures(text, issueKey, (upload) => client.artifact(issueKey, upload));
  };
  const { hostSession } = session;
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
    shown: hostSession ? shownPictures(hostSession) : undefined,
  };
}
