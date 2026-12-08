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
import { dispatchAnswered, refusalWithCode } from "./failures";
import { askId, normalizeUUID } from "./refs";
import { askOwnerDetails, withWriteRecipients } from "./results";

/** The details a result names `ask`'s owner by, and the owner's `dispatch://` reference: an
 *  issue's key, or a project document's slug. A document ask's document is read once, for both. */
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

/** Why `dispatch answer` records no answer of an approval request. The person reviews the
 *  document on its page in Dispatch, which answers the request; the refusal names no command, so
 *  it hands an agent no write that AskGate does not review. */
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

/**
 * `dispatch answer`: answer an open ask in the name of the person the credential names, as that
 * person's answer on the ask's card in Dispatch does. It reads the ask first: an ask off the
 * reference that names it, and an approval request, are refused before anything is written
 * (`refuseAskOffRef`, `approvalRefusal`). It sends the `edited_at` the caller read as
 * `expected_edited_at`, which `answerAsk` (packages/envoy/internal/dispatch/api/ask_transitions.go)
 * requires, the literal `null` as null: an ask edited since is refused `409 ASK_EDITED`, and
 * nothing is recorded. The command's own read never stands in for the caller's, so an answer is
 * never recorded for a wording the caller did not read. The call sends `selected` and `text`
 * whole, an empty list and null for the one it does not give, and the session as `actor`, which
 * Dispatch records beside the person on a credential that proves no session of its own.
 */
export async function answerCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input } = context;
  const given = stringArg(args, "ask");
  // `argumentProblems` refused an ask that is no whole id, so this never refuses a call itself.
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
    // The description names OAUTH_SCOPE_REQUIRED, INVALID_ANSWER, ASK_CLOSED, ASK_RESOLVED and
    // ISSUE_CLOSED, so the code reaches the caller.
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
