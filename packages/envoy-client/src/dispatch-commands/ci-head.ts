import type { CiHeadCheckV2, CiHeadStatusV2, CiHeadV2 } from "@legion/contracts/dispatch-api-v2";
import type { DispatchToolResult, SessionContext } from "./context";
import { optionalBoolean, stringArg } from "./context";
import { refusalWithCode } from "./failures";

/** Why a head that is not held reads unread, by Dispatch's `unread`: neither reason is a pass. */
function unreadReason(unread: string | null): string {
  switch (unread) {
    case "absent":
      return "Dispatch's copy of CI evidence holds no record of this head";
    case "not_held":
      return "the copy holds this head's record and no revision of it yet";
  }
  return "the answer names no reason this command knows";
}

/** One check run as its line prints it: each part GitHub gave none of named as missing, never
 *  left out, and its output text never printed. */
function checkLine(check: CiHeadCheckV2): string {
  const slug = check.app_slug ?? "no App slug";
  const parts = [
    `run ${check.check_run_id} by ${slug} (app ${check.app_id})`,
    check.status,
    check.conclusion ?? "no conclusion",
    check.url ?? "no URL",
  ];
  if (check.workflow_event !== null) parts.push(`event ${check.workflow_event}`);
  if (check.unresolved) {
    parts.push("unresolved: two completed observations differ, so it proves no pass");
  }
  return `- ${check.name}: ${parts.join(", ")}`;
}

/** One commit status as its line prints it, each part GitHub gave none of named as missing; its
 *  description is not in the answer. */
function statusLine(status: CiHeadStatusV2): string {
  const creator =
    status.creator_login === null ? "no creator login" : `creator ${status.creator_login}`;
  const id = status.creator_id === null ? "no creator id" : `creator id ${status.creator_id}`;
  return `- ${status.context}: ${status.state}, ${status.target_url ?? "no target URL"}, created ${status.created_at}, ${creator}, ${id}, revision ${status.revision}`;
}

function ciHeadText(head: CiHeadV2): string {
  const name = `${head.repo}@${head.sha}`;
  if (!head.held || head.revision === null || head.checks === null) {
    return `${name}: unread (${head.unread ?? "unknown"}): ${unreadReason(head.unread)}. Nothing here is a pass.`;
  }
  // A Dispatch server older than these two members leaves them out of its answer.
  const madeAt: string | null | undefined = head.revision_at;
  const statuses: readonly CiHeadStatusV2[] | null | undefined = head.statuses;
  const lines = [
    madeAt == null
      ? `${name}: revision ${head.revision}; the answer names no time of it.`
      : `${name}: revision ${head.revision}, which intake made at ${madeAt}.`,
    "Not proven current: it is the newest revision the copy applied, and a later one may not have reached it.",
    head.settled === true
      ? "Settled: every check had finished and its settlement was ready at that revision."
      : "Not settled: at that revision a check had not finished or its settlement was pending, so this view proves no pass.",
    head.complete === true
      ? "Complete: a whole read of GitHub made that revision."
      : "Not complete: a partial view, which may lack a run or a status GitHub has, so nothing here proves a check passed.",
  ];
  if (head.checks.length === 0) lines.push("Check runs: none in the copy.");
  else lines.push(`Check runs: ${head.checks.length}`, ...head.checks.map(checkLine));
  if (statuses == null) lines.push("Commit statuses: not in this answer, so unknown.");
  else if (statuses.length === 0) lines.push("Commit statuses: none in the copy.");
  else lines.push(`Commit statuses: ${statuses.length}`, ...statuses.map(statusLine));
  return lines.join("\n");
}

/** `dispatch ci-head`: what Dispatch's copy of intake's CI evidence holds of one commit of a
 *  repository (`GET /api/v2/ci/heads/{owner}/{repo}/{sha}`). */
export async function ciHeadCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args, newClient } = context;
  const repo = stringArg(args, "repo");
  const sha = stringArg(args, "sha");
  let head: CiHeadV2;
  try {
    head = await newClient().ciHead(repo, sha);
  } catch (error) {
    throw refusalWithCode(error);
  }
  return {
    text: optionalBoolean(args, "json") === true ? JSON.stringify(head, null, 2) : ciHeadText(head),
    details: {
      repo: head.repo,
      sha: head.sha,
      held: head.held,
      unread: head.unread,
      revision: head.revision,
      revision_at: head.revision_at ?? null,
      settled: head.settled,
      complete: head.complete,
      checks: head.checks?.length ?? null,
      statuses: head.statuses?.length ?? null,
    },
  };
}
