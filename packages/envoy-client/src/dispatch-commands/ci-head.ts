import type { CiHeadCheckV2, CiHeadV2 } from "@legion/contracts/dispatch-api-v2";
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

function ciHeadText(head: CiHeadV2): string {
  const name = `${head.repo}@${head.sha}`;
  if (!head.held || head.revision === null || head.checks === null) {
    return `${name}: unread (${head.unread ?? "unknown"}): ${unreadReason(head.unread)}. Nothing here is a pass.`;
  }
  const lines = [
    `${name}: revision ${head.revision}.`,
    head.settled === true
      ? "Settled: every check had finished at that revision."
      : "Not settled: a check had not finished at that revision, so this view proves no pass.",
    head.complete === true
      ? "Complete: a whole read of GitHub made that revision."
      : "Not complete: a partial view, which may lack a run GitHub has, so no run here proves a check passed.",
  ];
  if (head.checks.length === 0) lines.push("The copy holds no check run of this head.");
  for (const check of head.checks) lines.push(checkLine(check));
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
      settled: head.settled,
      complete: head.complete,
      checks: head.checks?.length ?? null,
    },
  };
}
