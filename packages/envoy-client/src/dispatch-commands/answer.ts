import type { AskWithTrees } from "@legion/contracts";
import { actorText } from "../actor-text";
import { parseDispatchRef } from "../dispatch-owner";
import { ToolInputError } from "../tool-input-errors";
import {
  type CommandContext,
  type DispatchToolResult,
  optionalString,
  optionalStringArray,
  stringArg,
} from "./context";
import { resolveArtifact } from "./document-targets";
import { dispatchAnswered, refusalWithCode } from "./failures";
import { answerAskIdProblem, askId, normalizeUUID, refuseItemOffRef } from "./refs";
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
  const head = `ask ${ask.id} is an approval request`;
  if (approval === undefined) {
    return `${head}: its answer is a review of a document, which dispatch answer does not record. Review the document with dispatch review.`;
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
    `${head}: its answer is a review of ${approval.name} at version ${approval.version}, which ` +
    "dispatch answer does not record. Review the document instead, which answers the request: " +
    `dispatch review ${owner} --version ${approval.version} ` +
    "--verdict <approved|changes_requested> (changes_requested with --reason)."
  );
}

/**
 * `dispatch answer`: answer an open ask in the name of the person the credential names, as that
 * person's answer on the ask's card in Dispatch does. It reads the ask first, and sends the
 * `edited_at` it read as `expected_edited_at`, which `answerAsk`
 * (packages/envoy/internal/dispatch/api/ask_transitions.go) requires: an ask reworded between the
 * read and the write is refused `409 ASK_EDITED`, and nothing is recorded. An approval request is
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
  const ref = given.startsWith("dispatch://") ? parseDispatchRef(given) : null;
  if (ref !== null) {
    await refuseItemOffRef(input.tool, "ask", ref, given, ask, async () => {
      const document = await resolveArtifact(client, ref.owner, ref.artifact, { canonical: true });
      return document.artifact.id;
    });
  }
  if (ask.kind === "approval") {
    throw new ToolInputError(input.tool, [approvalRefusal(ask)], { aboutAFlag: false });
  }
  const read = ask.edited_at ?? null;
  let answered: AskWithTrees;
  try {
    answered = await client.answerAsk(id, {
      selected: optionalStringArray(args, "options") ?? [],
      text: optionalString(args, "text") ?? null,
      expected_edited_at: read,
      actor,
    });
  } catch (error) {
    if (dispatchAnswered(error, 409) && error.code === "ASK_EDITED") {
      const reference = askReference(ask, given);
      throw refusalWithCode(
        error,
        `ask ${id} changed after this command read it at edited_at ${read ?? "null (never edited)"}, so nothing was recorded`,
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
      : ` as ${actorText({ kind: "user", id: answer.user, ...(answer.act === undefined ? {} : { act: answer.act }) })}`;
  return {
    text: [
      `Answered ask ${answered.id}${where}${by}.`,
      ...(selected.length === 0 ? [] : [`Selected: ${selected.join(", ")}`]),
      ...(answer?.text == null ? [] : [`Text: ${JSON.stringify(answer.text)}`]),
    ].join("\n"),
    details: { ...(await askOwnerDetails(client, answered)), state: answered.state },
  };
}
