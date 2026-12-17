import type { HeadApproval } from "@legion/contracts";
import { printsJson } from "./as-of";
import type { CommandContext, DispatchToolResult } from "./context";
import { numberArg, stringArg } from "./context";
import { withWriteRecipients } from "./results";

/** The line `dispatch approve-head` prints for the approval Dispatch holds: the pull request, the
 *  head, the session that approved it and the row a reader names it by. */
function headApprovalText(approval: HeadApproval): string {
  return `Approved ${approval.repo}#${approval.number} at ${approval.head_sha} as session ${approval.session} (head_approvals:${approval.id}).`;
}

/** `dispatch approve-head`: this session's approval of a pull request's current head. The CLI's
 *  shared dry-run path checks the arguments and never calls this writer. */
export async function approveHeadCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const input = {
    repo: stringArg(args, "repo"),
    number: numberArg(args, "pr"),
    head_sha: stringArg(args, "head"),
  };
  const result = await client.approveHead(input);
  const json = printsJson(args);
  return withWriteRecipients(
    {
      text: json ? JSON.stringify(result, null, 2) : headApprovalText(result),
      details: { approval: result },
    },
    result,
    { json }
  );
}
