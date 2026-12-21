import type { PlanUpdateInput } from "../dispatch-http";
import { type DispatchToolResult, optionalString, type SessionContext, stringArg } from "./context";

export async function planUpdateCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args } = context;
  const { changes } = args;
  const issue = stringArg(args, "issue");
  const answer = await context
    .newClient()
    .postPlanUpdate(
      issue,
      { note: stringArg(args, "note"), changes: changes as PlanUpdateInput["changes"] },
      optionalString(args, "idempotency_key")
    );
  return { text: JSON.stringify(answer, null, 2), details: { issue, answer } };
}

export async function itemsCommand(context: SessionContext): Promise<DispatchToolResult> {
  const issue = stringArg(context.args, "issue");
  const answer = await context.newClient().getIssueItems(issue);
  return { text: JSON.stringify(answer, null, 2), details: { issue, answer } };
}
