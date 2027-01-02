import type { AskApprovalDocument, AskV2 } from "@legion/contracts/dispatch-api-v2";
import { actorText } from "../actor-text";
import type { DecisionWrite, DispatchClient, DocumentArtifact } from "../dispatch-http";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  numberArg,
  optionalString,
  stringArg,
} from "./context";
import { dispatchAnswered, refusalWithCode } from "./failures";
import { withWriteRecipients } from "./results";

async function openRequestOf(
  client: DispatchClient,
  { approval, id }: DocumentArtifact
): Promise<{ readonly ask: AskV2; readonly others: readonly AskApprovalDocument[] } | undefined> {
  if (approval?.state !== "awaiting" || approval.ask_id === undefined) return undefined;
  const { ask } = await client.getAsk(approval.ask_id);
  const documents = ask.approval?.documents ?? [];
  return { ask, others: documents.filter((document) => document.artifact_id !== id) };
}

function handedOverAgain({ name, requested_version }: AskApprovalDocument): string {
  return `read each document of the approval request again; where ${name} changed, the session that asked must first hand it over again with dispatch request-approval, because a review names it at version ${requested_version}, which the request asks for`;
}

export async function reviewCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, documentOwner, resolveDocument } = context;
  const resolved = await resolveDocument(documentOwner(), optionalString(args, "artifact"));
  const { artifact } = resolved;
  const version = numberArg(args, "version");
  let others: readonly AskApprovalDocument[] = [];
  let review: DecisionWrite;
  try {
    const request = await openRequestOf(client, artifact);
    others = request?.others ?? [];
    review = await client.reviewArtifact(artifact.id, version, {
      actor: context.actor,
      state: stringArg(args, "verdict") as "approved" | "changes_requested",
      ...defined("reason", optionalString(args, "reason")),
      ...(request === undefined
        ? {}
        : {
            request: {
              ask: request.ask.id,
              expected_edited_at: request.ask.edited_at,
              others: others.map((document) => ({
                id: document.artifact_id,
                version: document.requested_version,
              })),
            },
          }),
    });
  } catch (error) {
    if (dispatchAnswered(error, 409) && error.code === "REVIEW_VERSION_MOVED") {
      throw refusalWithCode(error, ...others.map(handedOverAgain));
    }
    throw refusalWithCode(error);
  }
  const issue = resolved.issue?.key;
  const owner = resolved.owner.kind === "project" ? { project: resolved.owner.project } : { issue };
  const giver = actorText(review.actor);
  const reason = review.artifacts[0]?.reason ?? null;
  return withWriteRecipients(
    {
      text: [
        ...review.artifacts.map((reviewed) =>
          review.recorded
            ? `Recorded the review of ${reviewed.name} (document id ${reviewed.id}): ${review.outcome} at version ${reviewed.version}, by ${giver}.`
            : `The review of ${reviewed.name} (document id ${reviewed.id}) stands already: ${review.outcome} at version ${reviewed.version}, by ${giver}. Nothing was recorded.`
        ),
        ...(reason === null ? [] : [`Reason: ${JSON.stringify(reason)}`]),
        ...(review.ask_id === null
          ? []
          : [
              `This answers the approval request (ask ${review.ask_id}), which names each document above.`,
            ]),
      ].join("\n"),
      details: {
        ...owner,
        artifact: artifact.id,
        version,
        state: review.outcome,
        ...(review.ask_id === null ? {} : { ask: review.ask_id }),
      },
    },
    review
  );
}
