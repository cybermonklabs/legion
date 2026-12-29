import type { AskWithTrees } from "@legion/contracts";
import { actorActText } from "@legion/contracts";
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
import {
  dispatchAnswered,
  refusalWithCode,
  unsettledWithAccount,
  unsettledWrite,
} from "./failures";
import { askId, normalizeUUID } from "./refs";
import { askOwnerDetails, withWriteRecipients } from "./results";

async function askOwner(
  client: DispatchClient,
  ask: AskWithTrees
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

function approvalRefusal(ask: AskWithTrees): string {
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
    const unsettled = unsettledWrite(error);
    const answer = unsettled?.last ?? error;
    if (dispatchAnswered(answer, 409) && answer.code === "ASK_EDITED") {
      const ref = given.startsWith("dispatch://") ? given : dispatchChildRef(owner.ref, "ask", id);
      const readAgain = commandLine("dispatch_read", { ref });
      const edited = read ?? "null (never edited)";
      if (unsettled !== undefined) {
        throw unsettledWithAccount(
          unsettled,
          `The outcome of the answer to ask ${id} submitted with edited_at ${edited} is unknown. Read the ask with ${readAgain} before sending another answer.`
        );
      }
      throw refusalWithCode(
        error,
        `ask ${id} changed after you read it at edited_at ${edited}, so nothing was recorded`,
        `read it again with ${readAgain} and answer what it asks now`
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
