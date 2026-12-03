import type { AskWithTrees } from "@legion/contracts";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { actorText } from "../actor-text";
import { dispatchChildRef, dispatchDocumentRef, dispatchIssueRef } from "../dispatch-owner";
import { ToolInputError } from "../tool-input-errors";
import { refuseAskOffRef } from "./asks";
import {
  type CommandContext,
  type DispatchToolResult,
  defined,
  optionalString,
  optionalStringArray,
  stringArg,
} from "./context";
import { dispatchAnswered, refusalWithCode } from "./failures";
import { askId, normalizeUUID } from "./refs";
import { askOwnerDetails } from "./results";

/** The reference `dispatch read --ref` reads `ask` again by: the one the call gave, else the
 *  ask's own on its issue or on the document it is anchored to; none for a document ask Dispatch
 *  names no project for. */
function askReference(ask: AskWithTrees, given: string): string | undefined {
  if (given.startsWith("dispatch://")) return given;
  if (ask.issue_key !== null) {
    return dispatchChildRef(dispatchIssueRef(ask.issue_key), "ask", ask.id);
  }
  const document = ask.anchor_artifact ?? ask.approval_artifact;
  return document === undefined
    ? undefined
    : dispatchChildRef(dispatchDocumentRef(document.project, document.slug), "ask", ask.id);
}

/** Why `dispatch answer` records no answer of an approval request, and the review that does:
 *  `dispatch review` of the request's document at the version the request names. That command
 *  reviews an issue's document alone, so a project document's request names its page instead. */
function approvalRefusal(ask: AskWithTrees): string {
  const approval = ask.approval;
  const head = `ask ${ask.id} is an approval request: its answer is a review of`;
  const notAnAnswer = ", which dispatch answer does not record.";
  if (approval === undefined) {
    return `${head} a document${notAnAnswer} Review the document with dispatch review.`;
  }
  if (ask.issue_key === null) {
    return (
      `${head} ${approval.name} at version ${approval.version}${notAnAnswer} ` +
      "dispatch review reviews an issue's document alone, so review this project document on its page in Dispatch."
    );
  }
  const owner =
    ask.approval_artifact?.primary === true
      ? `--issue ${ask.issue_key}`
      : `--issue ${ask.issue_key} --artifact ${approval.artifact_id}`;
  return (
    `${head} ${approval.name} at version ${approval.version}${notAnAnswer} ` +
    "Review the document instead, which answers the request: " +
    `dispatch review ${owner} --version ${approval.version} ` +
    "--verdict <approved|changes_requested> (changes_requested with --reason)."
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
  const ownerDetails = await askOwnerDetails(client, ask);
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
      const reference = askReference(ask, given);
      throw refusalWithCode(
        error,
        `ask ${id} changed after you read it at edited_at ${read ?? "null (never edited)"}, so nothing was recorded`,
        reference === undefined
          ? "read it again and answer what it asks now"
          : `read it again with dispatch read --ref ${reference} and answer what it asks now`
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
  return {
    text: [
      `Answered ask ${answered.id}${where} as ${actorText({ kind: "user", id: answer.user, ...defined("act", answer.act) })}.`,
      ...(selected.length === 0 ? [] : [`Selected: ${selected.join(", ")}`]),
      ...(answer.text === null ? [] : [`Text: ${JSON.stringify(answer.text)}`]),
    ].join("\n"),
    details: { ...ownerDetails, state: answered.state },
  };
}
