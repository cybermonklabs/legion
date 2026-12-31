import type { ArtifactReview } from "@legion/contracts";
import { actorText } from "../actor-text";
import { commandLine } from "../dispatch-command";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  numberArg,
  optionalString,
  stringArg,
} from "./context";
import { refusalWithCode } from "./failures";
import { withWriteRecipients } from "./results";

export async function reviewCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, documentOwner, resolveDocument } = context;
  const resolved = await resolveDocument(documentOwner(), optionalString(args, "artifact"));
  const { artifact } = resolved;
  let review: ArtifactReview;
  try {
    review = await client.reviewArtifact(artifact.id, numberArg(args, "version"), {
      actor: context.actor,
      state: stringArg(args, "verdict") as "approved" | "changes_requested",
      ...defined("reason", optionalString(args, "reason")),
    });
  } catch (error) {
    throw refusalWithCode(error);
  }
  const issue = resolved.issue?.key;
  const owner = resolved.owner.kind === "project" ? { project: resolved.owner.project } : { issue };
  const answered =
    review.ask_id === null
      ? []
      : [
          `It also answered the open approval request (ask ${review.ask_id}), so Dispatch recorded the same verdict on every document that request named, each at the version the request named for it. Dispatch answered with the review of ${artifact.name} alone, so no other document's review is shown here; ${commandLine("dispatch_doc_read", owner)} --artifact <document> prints the approval each of them now reads.`,
        ];
  return withWriteRecipients(
    {
      text: [
        `Recorded the review of ${artifact.name} (document id ${artifact.id}): ${review.state} at version ${review.version}, by ${actorText(review.actor)}.`,
        ...(review.reason === null ? [] : [`Reason: ${JSON.stringify(review.reason)}`]),
        ...answered,
      ].join("\n"),
      details: {
        ...owner,
        artifact: artifact.id,
        version: review.version,
        state: review.state,
        ...(review.ask_id === null ? {} : { ask: review.ask_id }),
      },
    },
    review
  );
}
