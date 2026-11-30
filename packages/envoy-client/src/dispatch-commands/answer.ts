import type { AskWithTrees } from "@legion/contracts";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { actorText } from "../actor-text";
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
import { answerAskIdProblem, askId, normalizeUUID } from "./refs";
import { askOwnerDetails } from "./results";

/** The reference `dispatch read --ref` reads `ask` by: the one the caller gave, else the ask's
 *  issue's, else its document's; undefined for a document ask whose document the read names not. */
function askReference(ask: AskWithTrees, given: string): string | undefined {
  if (given.startsWith("dispatch://")) return given;
  if (ask.issue_key !== null) return `dispatch://${ask.issue_key}/ask/${ask.id}`;
  const document = ask.anchor_artifact ?? ask.approval_artifact;
  return document === undefined
    ? undefined
    : `dispatch://${document.project}/artifact/${document.slug}/ask/${ask.id}`;
}

/**
 * The refusal of an approval request: its answer is a review of a document version, which
 * `dispatch review` records, at the version the request names for its first document (the version
 * the review route takes while a request is open on the document). A review of that document
 * answers the request, and records the same verdict on every document the request names. The
 * command names the document as `dispatch review` takes it: an issue's spec by its issue alone,
 * another document of the issue by its id too, and a project's document by its project and its
 * current slug (`approval_artifact`, which Dispatch hydrates live).
 */
function approvalRefusal(ask: AskWithTrees): string {
  const approval = ask.approval;
  const head = `ask ${ask.id} is an approval request: its answer is a review of`;
  const notAnAnswer = ", which dispatch answer does not record.";
  if (approval === undefined) {
    return `${head} a document${notAnAnswer} Review the document with dispatch review.`;
  }
  const document = ask.approval_artifact;
  let owner: string;
  if (ask.issue_key !== null) {
    owner =
      document?.primary === true
        ? `--issue ${ask.issue_key}`
        : `--issue ${ask.issue_key} --artifact ${approval.artifact_id}`;
  } else if (document !== undefined) {
    owner = `--project ${document.project} --artifact ${document.slug}`;
  } else {
    // A Dispatch older than `approval_artifact` names no project: the id names the document.
    owner = `--project <KEY> --artifact ${approval.artifact_id}`;
  }
  return (
    `${head} ${approval.name} at version ${approval.version}${notAnAnswer} ` +
    "Review the document instead, which answers the request: " +
    `dispatch review ${owner} --version ${approval.version} ` +
    "--verdict <approved|changes_requested> (changes_requested with --reason)."
  );
}

/**
 * `dispatch answer`: answer an open ask in the name of the person the credential names, as that
 * person's answer on the ask's card in Dispatch does. It sends the caller's `edited_at`, or its
 * own read when none was given, as `expected_edited_at`, which `answerAsk`
 * (packages/envoy/internal/dispatch/api/ask_transitions.go) requires. A changed revision is
 * refused `409 ASK_EDITED`, and nothing is recorded. An approval request is
 * refused before anything is written (`approvalRefusal`). The call sends `selected` and `text`
 * whole, an empty list and null for the one it does not give, and the session as `actor`, which
 * Dispatch records beside the person on a credential that proves no session of its own (a
 * personal token, such as the one `--token-file` names).
 */
export async function answerCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input } = context;
  const given = stringArg(args, "ask");
  const id = normalizeUUID(askId(args));
  if (id === undefined) throw new ToolInputError(input.tool, [answerAskIdProblem]);
  const { ask } = await client.getAsk(id);
  await refuseAskOffRef(input.tool, client, given, ask);
  if (ask.kind === "approval") {
    throw new ToolInputError(input.tool, [approvalRefusal(ask)], { aboutAFlag: false });
  }
  // Resolve display metadata before the write: a later failed read must not hide a kept answer.
  const ownerDetails = await askOwnerDetails(client, ask);
  const text = optionalString(args, "text");
  const editedAt = optionalString(args, "edited_at");
  const read =
    editedAt === undefined ? (ask.edited_at ?? null) : editedAt === "null" ? null : editedAt;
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
        `ask ${id} changed after ${editedAt === undefined ? "this command read it" : "you reviewed it"} at edited_at ${read ?? "null (never edited)"}, so nothing was recorded`,
        reference === undefined
          ? "read it again and answer what it asks now"
          : `read it again with dispatch read --ref ${reference} and answer what it asks now`
      );
    }
    throw refusalWithCode(error);
  }
  const answer = answered.answer;
  const selected = answer?.selected ?? [];
  const where = answered.issue_key === null ? "" : ` on ${answered.issue_key}`;
  const by =
    answer === null
      ? ""
      : ` as ${actorText({ kind: "user", id: answer.user, ...defined("act", answer.act) })}`;
  return {
    text: [
      `Answered ask ${answered.id}${where}${by}.`,
      ...(selected.length === 0 ? [] : [`Selected: ${selected.join(", ")}`]),
      ...(answer?.text == null ? [] : [`Text: ${JSON.stringify(answer.text)}`]),
    ].join("\n"),
    details: { ...ownerDetails, state: answered.state },
  };
}
