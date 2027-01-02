import type { AskWithTrees } from "@legion/contracts";
import { actorActText } from "@legion/contracts";
import type { AskV2 } from "@legion/contracts/dispatch-api-v2";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { commandLine } from "../dispatch-command";
import type { DispatchClient } from "../dispatch-http";
import { dispatchChildRef, dispatchDocumentRef, dispatchIssueRef } from "../dispatch-owner";
import { ToolInputError } from "../tool-input-errors";
import { refuseAskOffRef } from "./asks";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalString,
  optionalStringArray,
  stringArg,
} from "./context";
import { dispatchAnswered, refusalWithCode } from "./failures";
import { askId, normalizeUUID } from "./refs";
import { askOwnerDetails, withWriteRecipients } from "./results";

async function askOwner(
  client: DispatchClient,
  ask: AskV2
): Promise<{ readonly details: Record<string, unknown>; readonly ref: string }> {
  if (ask.issue_key !== null) {
    return { details: await askOwnerDetails(client, ask), ref: dispatchIssueRef(ask.issue_key) };
  }
  if (ask.artifact_id === undefined || ask.artifact_id === null) {
    throw new Error("document ask is missing its artifact ID");
  }
  const document = await client.getArtifact(ask.artifact_id);
  return {
    details: await askOwnerDetails(client, ask, document),
    ref: dispatchDocumentRef(document.project, document.slug),
  };
}

function approvalRefusal(ask: AskV2): string {
  const what =
    ask.approval === undefined
      ? "a document"
      : `${ask.approval.name} at version ${ask.approval.version}`;
  return (
    `ask ${ask.id} is an approval request: its answer is a review of ${what}, which dispatch ` +
    "answer does not record. The person reviews that version on the document's page in " +
    "Dispatch, which answers the request."
  );
}

export async function answerCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input } = context;
  const given = stringArg(args, "ask");
  const id = normalizeUUID(askId(args));
  if (id === undefined) throw new Error(`ask ${given} names no whole ask id`);
  const { ask } = await client.getAsk(id);
  await refuseAskOffRef(input.tool, client, given, ask);
  if (ask.kind === "approval") {
    throw new ToolInputError(input.tool, [approvalRefusal(ask)], { aboutAFlag: false });
  }
  const owner = await askOwner(client, ask);
  const text = optionalString(args, "text");
  const editedAt = stringArg(args, "edited_at");
  const read = editedAt === "null" ? null : editedAt;
  let answered: AskWithTrees;
  try {
    answered = await client.answerAsk(id, {
      selected: optionalStringArray(args, "options") ?? [],
      text: text === undefined || goTrimSpace(text) === "" ? null : text,
      expected_edited_at: read,
      actor,
    });
  } catch (error) {
    if (dispatchAnswered(error, 409) && error.code === "ASK_EDITED") {
      const ref = given.startsWith("dispatch://") ? given : dispatchChildRef(owner.ref, "ask", id);
      throw refusalWithCode(
        error,
        `ask ${id} changed after you read it at edited_at ${read ?? "null (never edited)"}, so nothing was recorded`,
        `read it again with ${commandLine("dispatch_read", { ref })} and answer what it asks now`
      );
    }
    throw refusalWithCode(error);
  }
  const answer = answered.answer;
  if (answer === null) throw new Error(`Dispatch answered ask ${answered.id} with no answer`);
  const selected = answer.selected ?? [];
  const where = answered.issue_key === null ? "" : ` on ${answered.issue_key}`;
  return withWriteRecipients(
    {
      text: [
        `Answered ask ${answered.id}${where} as ${actorActText(`user ${answer.user}`, answer.act)}.`,
        ...(selected.length === 0 ? [] : [`Selected: ${selected.join(", ")}`]),
        ...(answer.text === null ? [] : [`Text: ${JSON.stringify(answer.text)}`]),
      ].join("\n"),
      details: { ...owner.details, state: answered.state },
    },
    answered
  );
}
